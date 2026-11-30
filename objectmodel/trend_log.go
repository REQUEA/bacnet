package objectmodel

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
)

// ErrLogDisabled is returned by TrendLog.Append and TrendLog.Trigger while
// the log is disabled.
var ErrLogDisabled = errors.New("trend log disabled")

// TrendLogConfig configures a Trend Log.
type TrendLogConfig struct {
	// BufferSize is the number of records the log holds (Buffer_Size), at
	// least 1.
	BufferSize uint32
	// StopWhenFull disables the log when it is full; otherwise the oldest
	// record is dropped for each new one.
	StopWhenFull bool
	// LoggingType tells how records are acquired from the monitored
	// property: at every LogInterval (polled, after Start), when the
	// property changes (cov), or when Trigger is written TRUE (triggered).
	LoggingType bacnet.LoggingTypeValue
	// LogInterval is the polling period, to the hundredth of a second.
	// Required for a polled log with a monitored property.
	LogInterval time.Duration
	// Object and Property name the monitored property, in the same device
	// as the log (Log_DeviceObjectProperty). Without them, the application
	// adds the records with Append.
	Object   Object
	Property bacnet.PropertyIdentifier
	// Enable starts the log enabled.
	Enable bool
	// StartTime and StopTime limit logging to StartTime <= t < StopTime
	// (Start_Time, Stop_Time); zero leaves that end open.
	StartTime, StopTime time.Time
}

// TrendLog implements the Trend Log object type (ASHRAE 135, 12.25): a
// buffer of BACnetLogRecords, read with ReadRange, filled from a property of
// another object of the device, or by the application with Append.
//
// Properties: Enable (W), Start_Time (W), Stop_Time (W), Stop_When_Full
// (W), Buffer_Size, Log_Buffer, Record_Count (W: writing 0 empties the
// buffer), Total_Record_Count, Logging_Type, Status_Flags, Event_State,
// Reliability; Log_Interval (W) for a polled log, and for a COV log with a
// monitored property; Trigger (W) for a triggered log; and
// Log_DeviceObjectProperty when it monitors a property.
//
// Logging happens while Enable is TRUE and the time is within Start_Time and
// Stop_Time. A log-status record is added when logging starts or stops, for
// either reason, and when the buffer is emptied. Writing 0 to the
// Log_Interval of a polled log with a monitored property makes it a COV log,
// and writing a non-zero value to that of a COV log makes it a polled one
// (12.25.9). Intrinsic reporting (BUFFER_READY notifications) is not
// implemented. Time-change records do not apply: the stack never sets the
// clock.
type TrendLog struct {
	*ObjectBase
	buffer     *RangeListProperty
	now        func() time.Time
	size       int
	source     Object
	sourceProp bacnet.PropertyIdentifier
	reset      chan struct{} // tells the polling goroutine Log_Interval changed

	mu           sync.Mutex
	enable       bool
	loggingType  bacnet.LoggingTypeValue
	start, end   time.Time // Start_Time, Stop_Time; zero: unspecified
	active       bool      // logging, as last recorded in a log-status record
	window       *time.Timer
	stopWhenFull bool
	interval     time.Duration
	stop         chan struct{} // closed by Stop; nil while not polling
	last         []byte        // value of the last record logged on change
	lastFlags    []byte
	haveLast     bool
}

// NewTrendLog returns a Trend Log. A polled log with a monitored property
// acquires records once Start is called.
func NewTrendLog(instance uint32, name string, cfg TrendLogConfig) (*TrendLog, error) {
	if cfg.BufferSize == 0 {
		return nil, errors.New("trend log: buffer size 0")
	}
	if cfg.LoggingType > bacnet.LoggingTriggered {
		return nil, fmt.Errorf("trend log: logging type %d", cfg.LoggingType)
	}
	if cfg.Object != nil {
		if cfg.Object.GetProperty(cfg.Property) == nil {
			return nil, fmt.Errorf("trend log: the monitored object has no property %v", cfg.Property)
		}
		if cfg.LoggingType == bacnet.LoggingPolled && cfg.LogInterval < 10*time.Millisecond {
			return nil, fmt.Errorf("trend log: log interval %v, at least 10 ms", cfg.LogInterval)
		}
	}
	t := &TrendLog{
		ObjectBase:   NewObjectBase(bacnet.Trendlog, instance, name),
		buffer:       &RangeListProperty{now: time.Now, size: int(cfg.BufferSize)},
		now:          time.Now,
		size:         int(cfg.BufferSize),
		loggingType:  cfg.LoggingType,
		start:        cfg.StartTime,
		end:          cfg.StopTime,
		source:       cfg.Object,
		sourceProp:   cfg.Property,
		reset:        make(chan struct{}, 1),
		enable:       cfg.Enable,
		stopWhenFull: cfg.StopWhenFull,
		interval:     cfg.LogInterval.Truncate(10 * time.Millisecond),
	}
	t.active = t.enable && t.inWindow(time.Now())
	t.update() // schedules the first Start_Time or Stop_Time
	p := t.properties
	p[bacnet.Enable] = NewBooleanFuncProperty(locked(&t.mu, func() bool { return t.enable }), t.SetEnable)
	p[bacnet.StartTime] = &dateTimeProperty{get: locked(&t.mu, func() time.Time { return t.start }), set: t.setStartTime}
	p[bacnet.StopTime] = &dateTimeProperty{get: locked(&t.mu, func() time.Time { return t.end }), set: t.setStopTime}
	p[bacnet.StopWhenFull] = NewBooleanFuncProperty(locked(&t.mu, func() bool { return t.stopWhenFull }), t.setStopWhenFull)
	p[bacnet.BufferSize] = NewUnsignedProperty(true, uint(cfg.BufferSize))
	p[bacnet.LogBuffer] = t.buffer
	p[bacnet.RecordCount] = NewUnsignedFuncProperty(func() (uint64, error) {
		return uint64(t.buffer.count()), nil //nolint:gosec // at most Buffer_Size
	}, t.setRecordCount)
	p[bacnet.TotalRecordCount] = NewUnsignedFuncProperty(func() (uint64, error) {
		return uint64(t.buffer.total()), nil
	}, nil)
	p[bacnet.LoggingType] = NewEnumeratedFuncProperty(locked(&t.mu, func() uint32 { return uint32(t.loggingType) }), nil)
	p[bacnet.StatusFlags] = NewStatusFlagsProperty()
	p[bacnet.EventState] = NewEnumeratedProperty(true, uint32(bacnet.EventStateNormal))
	p[bacnet.Reliability] = &reliabilityProperty{t.ObjectBase}
	switch {
	case cfg.LoggingType == bacnet.LoggingPolled || cfg.LoggingType == bacnet.LoggingCOV && cfg.Object != nil:
		p[bacnet.LogInterval] = NewUnsignedFuncProperty(locked(&t.mu, func() uint64 {
			if t.loggingType != bacnet.LoggingPolled {
				return 0 // 12.25.9
			}
			return uint64(t.interval / (10 * time.Millisecond)) //nolint:gosec // positive
		}), t.setLogInterval)
	case cfg.LoggingType == bacnet.LoggingTriggered:
		p[bacnet.Trigger] = NewBooleanFuncProperty(func() (bool, error) { return false, nil }, t.setTrigger)
	}
	if cfg.Object != nil {
		ref, err := objectPropertyReference(cfg.Object, cfg.Property)
		if err != nil {
			return nil, err
		}
		p[bacnet.LogDeviceObjectProperty] = &constructedProperty{value: ref}
		if cfg.LoggingType != bacnet.LoggingTriggered {
			cfg.Object.base().watch(t.sourceChanged) // a polled log can become a COV one
		}
	}
	return t, nil
}

// locked returns a getter calling f with mu held.
func locked[V any](mu *sync.Mutex, f func() V) func() (V, error) {
	return func() (V, error) {
		mu.Lock()
		defer mu.Unlock()
		return f(), nil
	}
}

// Enabled reports whether the log is enabled.
func (t *TrendLog) Enabled() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.enable
}

// SetEnable enables or disables the log, as writing Enable does, and adds a
// log-status record when it changes. A full log that stops when full cannot
// be enabled: write 0 to Record_Count first.
func (t *TrendLog) SetEnable(v bool) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if v == t.enable {
		return nil
	}
	if v && t.stopWhenFull && t.full() {
		return NewAccessError(bacnet.ObjectError, bacnet.LogBufferFull, nil)
	}
	t.enable = v
	t.update()
	return nil
}

// setStopWhenFull sets Stop_When_Full. Setting it on a full log drops the
// oldest record and disables the log, which is recorded (12.25.12).
func (t *TrendLog) setStopWhenFull(v bool) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if v && !t.stopWhenFull && t.full() {
		t.buffer.dropOldest()
		t.enable, t.active = false, false
		t.appendStatus(false)
		t.update()
	}
	t.stopWhenFull = v
	return nil
}

func (t *TrendLog) setStartTime(v time.Time) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.start = v
	t.update()
	return nil
}

func (t *TrendLog) setStopTime(v time.Time) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.end = v
	t.update()
	return nil
}

// inWindow reports whether at is within Start_Time and Stop_Time. t.mu is
// held.
func (t *TrendLog) inWindow(at time.Time) bool {
	return (t.start.IsZero() || !at.Before(t.start)) && (t.end.IsZero() || at.Before(t.end))
}

// logging reports whether the log acquires records now, after recording a
// change. t.mu is held.
func (t *TrendLog) logging() bool {
	t.refresh(t.now())
	return t.active
}

// refresh adds a log-status record when logging starts or stops, Enable or
// the time window having changed. t.mu is held.
func (t *TrendLog) refresh(now time.Time) {
	if active := t.enable && t.inWindow(now); active != t.active {
		t.active = active
		t.haveLast = false
		t.appendStatus(false)
	}
}

// update refreshes the logging state, and schedules the next refresh at the
// next Start_Time or Stop_Time, so that crossing it is recorded when it
// happens. t.mu is held.
func (t *TrendLog) update() {
	now := t.now()
	t.refresh(now)
	if t.window != nil {
		t.window.Stop()
		t.window = nil
	}
	if !t.enable {
		return
	}
	var next time.Time
	for _, b := range []time.Time{t.start, t.end} {
		if b.After(now) && (next.IsZero() || b.Before(next)) {
			next = b
		}
	}
	if next.IsZero() {
		return
	}
	t.window = time.AfterFunc(max(next.Sub(now), time.Millisecond), func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		t.update()
	})
}

// setRecordCount empties the buffer when 0 is written, and adds a
// log-status record telling so. Other values are refused.
func (t *TrendLog) setRecordCount(v uint64) error {
	if v != 0 {
		return NewAccessError(bacnet.PropertyError, bacnet.ValueOutOfRange,
			fmt.Errorf("Record_Count can only be written 0"))
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buffer.purge()
	t.appendStatus(true)
	return nil
}

// setLogInterval writes Log_Interval. With a monitored property, 0 makes a
// polled log a COV one, and a non-zero value makes a COV log a polled one,
// which starts polling (12.25.9).
func (t *TrendLog) setLogInterval(centiseconds uint64) error {
	if centiseconds > math.MaxUint32 {
		return NewAccessError(bacnet.PropertyError, bacnet.ValueOutOfRange,
			fmt.Errorf("Log_Interval %d", centiseconds))
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case centiseconds == 0 && t.source == nil:
		return NewAccessError(bacnet.PropertyError, bacnet.ValueOutOfRange,
			errors.New("Log_Interval 0 without a monitored property"))
	case centiseconds == 0:
		if t.loggingType == bacnet.LoggingPolled {
			t.loggingType = bacnet.LoggingCOV
			t.haveLast = false
		}
	default:
		t.interval = time.Duration(centiseconds) * 10 * time.Millisecond
		if t.loggingType == bacnet.LoggingCOV {
			t.loggingType = bacnet.LoggingPolled
			if t.stop == nil {
				t.stop = make(chan struct{})
				go t.poll(t.stop)
			}
		}
	}
	select {
	case t.reset <- struct{}{}:
	default: // the goroutine has not seen the previous change yet
	}
	return nil
}

func (t *TrendLog) setTrigger(v bool) error {
	if !v {
		return nil
	}
	if err := t.Trigger(); err != nil && !errors.Is(err, ErrLogDisabled) {
		return err
	}
	return nil
}

// Trigger acquires a record from the monitored property now, as writing
// Trigger TRUE does.
func (t *TrendLog) Trigger() error {
	if t.source == nil {
		return NewAccessError(bacnet.PropertyError, bacnet.NotConfiguredForTriggeredLogging, nil)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.logging() {
		return ErrLogDisabled
	}
	_, datum, flags := t.sample()
	t.appendLocked(t.now(), datum, flags)
	return nil
}

// Start starts acquiring records at every Log_Interval, for a polled log
// with a monitored property; it does nothing for other logs, or if already
// started. A COV log switched to polled by a write of Log_Interval starts
// by itself.
func (t *TrendLog) Start() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.loggingType != bacnet.LoggingPolled || t.source == nil || t.stop != nil {
		return
	}
	t.stop = make(chan struct{})
	go t.poll(t.stop)
}

// Stop stops the acquisition started by Start.
func (t *TrendLog) Stop() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stop != nil {
		close(t.stop)
		t.stop = nil
	}
}

func (t *TrendLog) poll(stop chan struct{}) {
	for {
		t.mu.Lock()
		var tick <-chan time.Time
		var timer *time.Timer
		if t.loggingType == bacnet.LoggingPolled { // else wait for a switch back
			timer = time.NewTimer(t.interval)
			tick = timer.C
		}
		t.mu.Unlock()
		select {
		case <-stop:
			if timer != nil {
				timer.Stop()
			}
			return
		case <-t.reset:
			if timer != nil {
				timer.Stop()
			}
		case <-tick:
			t.mu.Lock()
			if t.loggingType == bacnet.LoggingPolled && t.logging() {
				_, datum, flags := t.sample()
				t.appendLocked(t.now(), datum, flags)
			}
			t.mu.Unlock()
		}
	}
}

// sourceChanged logs the monitored value when it, or the monitored object's
// Status_Flags, changes: a numeric Present_Value only once it has moved by
// the object's COV_Increment since the last record.
func (t *TrendLog) sourceChanged(id bacnet.PropertyIdentifier) {
	if id != t.sourceProp && id != bacnet.StatusFlags {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.loggingType != bacnet.LoggingCOV || !t.logging() {
		return
	}
	value, datum, flags := t.sample()
	if t.haveLast && bytes.Equal(flags, t.lastFlags) &&
		(bytes.Equal(value, t.last) || t.belowIncrement(value)) {
		return
	}
	t.last, t.lastFlags, t.haveLast = value, flags, true
	t.appendLocked(t.now(), datum, flags)
}

// belowIncrement reports whether value, a numeric Present_Value, differs from
// the last one logged by less than the monitored object's COV_Increment.
func (t *TrendLog) belowIncrement(value []byte) bool {
	if t.sourceProp != bacnet.PresentValue {
		return false
	}
	incProp := t.source.GetProperty(bacnet.CovIncrement)
	if incProp == nil {
		return false
	}
	b, err := incProp.MarshalValue()
	if err != nil {
		return false
	}
	inc, ok1 := number(b)
	v, ok2 := number(value)
	last, ok3 := number(t.last)
	return ok1 && ok2 && ok3 && inc > 0 && math.Abs(v-last) < inc
}

// number decodes a numeric or enumerated application-tagged value.
func number(b []byte) (float64, bool) {
	v, err := encoding.DecodeApplicationValue(b)
	if err != nil {
		return 0, false
	}
	switch n := v.(type) {
	case uint64:
		return float64(n), true
	case uint32: // ENUMERATED
		return float64(n), true
	case int64:
		return float64(n), true
	case float32:
		return float64(n), true
	case float64:
		return n, true
	}
	return 0, false
}

// sample reads the monitored property: its value, as a log-datum, and the
// monitored object's Status_Flags as the status-flags of a record, nil if it
// has none. A failed read gives a failure log-datum.
func (t *TrendLog) sample() (value, datum, flags []byte) {
	if p := t.source.GetProperty(bacnet.StatusFlags); p != nil {
		if b, err := p.MarshalValue(); err == nil {
			flags, _ = encoding.ApplicationToContext(b, 2)
		}
	}
	p := t.source.GetProperty(t.sourceProp)
	if p == nil {
		return nil, FailureDatum(bacnet.PropertyError, bacnet.UnknownProperty).choice, flags
	}
	value, err := p.MarshalValue()
	if err != nil {
		var ae *AccessError
		if !errors.As(asAccessError(err, bacnet.DeviceError, bacnet.OperationalProblem), &ae) {
			return nil, FailureDatum(bacnet.DeviceError, bacnet.OperationalProblem).choice, flags
		}
		return nil, FailureDatum(ae.Class, ae.Code).choice, flags
	}
	return value, valueDatum(value), flags
}

// Append adds a record taken at time at, for a log filled by the
// application. It returns ErrLogDisabled while the log is disabled.
func (t *TrendLog) Append(at time.Time, d LogDatum) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.logging() {
		return ErrLogDisabled
	}
	t.appendLocked(at, d.choice, d.flags)
	return nil
}

// full reports whether the buffer holds Buffer_Size records. t.mu is held.
func (t *TrendLog) full() bool {
	return t.buffer.count() >= t.size
}

// appendLocked adds a record of the log-datum datum. A log that stops when
// full is disabled once one record is left, which holds the log-status
// record telling so. t.mu is held, and the log enabled.
func (t *TrendLog) appendLocked(at time.Time, datum, flags []byte) {
	if t.stopWhenFull && t.full() {
		t.enable, t.active = false, false
		return
	}
	t.buffer.append(at, logRecord(at, datum, flags))
	if t.stopWhenFull && t.buffer.count()+1 >= t.size {
		t.enable, t.active = false, false
		if !t.full() {
			t.appendStatus(false)
		}
	}
}

// appendStatus adds a log-status record: log-disabled if the log is not
// logging, buffer-purged if purged. t.mu is held.
func (t *TrendLog) appendStatus(purged bool) {
	status := encoding.NewBitStringLen(3)
	if !t.active {
		status.SetBit(0) // log-disabled
	}
	if purged {
		status.SetBit(1) // buffer-purged
	}
	b, err := status.MarshalTagged(0)
	if err != nil {
		return
	}
	at := t.now()
	t.buffer.append(at, logRecord(at, b, nil))
}

// LogDatum is the value of a record added with TrendLog.Append.
type LogDatum struct {
	choice []byte // the log-datum alternative, context-tagged
	flags  []byte // status-flags [2], nil if absent
}

// BooleanDatum, RealDatum, EnumeratedDatum, UnsignedDatum, IntegerDatum and
// NullDatum return a log-datum holding a value of that type.
func BooleanDatum(v bool) LogDatum {
	b := &encoding.Boolean{}
	b.SetValue(v)
	return primitiveDatum(b)
}

func RealDatum(v float32) LogDatum { return primitiveDatum(newReal(v)) }

func EnumeratedDatum(v uint32) LogDatum { return primitiveDatum(encoding.NewEnumerated(v)) }

func UnsignedDatum(v uint64) LogDatum {
	u := &encoding.Unsigned{}
	u.SetValue(v)
	return primitiveDatum(u)
}

func IntegerDatum(v int32) LogDatum {
	i := &encoding.Integer{}
	i.SetValue(v)
	return primitiveDatum(i)
}

func NullDatum() LogDatum { return primitiveDatum(&encoding.Null{}) }

// FailureDatum returns a log-datum telling that the value could not be read.
func FailureDatum(class bacnet.ErrorClass, code bacnet.ErrorCode) LogDatum {
	inner := append(encoding.MarshalEnumerated(uint32(class)), encoding.MarshalEnumerated(uint32(code))...)
	return LogDatum{choice: constructed(8, inner)}
}

// WithStatusFlags returns d with the status flags of the value.
func (d LogDatum) WithStatusFlags(inAlarm, fault, overridden, outOfService bool) LogDatum {
	bs := encoding.NewBitStringLen(statusFlagCount)
	for bit, set := range []bool{inAlarm, fault, overridden, outOfService} {
		if set {
			bs.SetBit(uint(bit))
		}
	}
	d.flags, _ = bs.MarshalTagged(2)
	return d
}

func primitiveDatum(v encoding.Marshalable) LogDatum {
	b, err := v.MarshalPrimitive()
	if err != nil {
		return NullDatum()
	}
	return LogDatum{choice: valueDatum(b)}
}

// logDatumTags maps the application tags of the primitive values to their
// alternative of the log-datum CHOICE of BACnetLogRecord.
var logDatumTags = map[byte]uint{
	0: 7, // null-value
	1: 1, // boolean-value
	2: 4, // unsigned-value
	3: 5, // integer-value
	4: 2, // real-value
	8: 6, // bitstring-value
	9: 3, // enumerated-value
}

// valueDatum returns the log-datum of value, application-tagged: the
// alternative of its type, or any-value [10] for other types and for
// several values.
func valueDatum(value []byte) []byte {
	if tag, ok := encoding.ApplicationTag(value); ok {
		if alt, ok := logDatumTags[tag]; ok {
			if b, err := encoding.ApplicationToContext(value, alt); err == nil {
				return b
			}
		}
	}
	return constructed(10, value)
}

// logRecord encodes a BACnetLogRecord: timestamp [0], log-datum [1], and
// status-flags [2] if flags is not nil.
func logRecord(at time.Time, datum, flags []byte) []byte {
	dt := encoding.NewBACnetDateTime(at.Local())
	ts, _ := dt.MarshalPrimitive() // never fails
	record := constructed(0, ts)
	record = append(record, constructed(1, datum)...)
	return append(record, flags...)
}

// constructed encloses inner in opening and closing tags tag.
func constructed(tag uint8, inner []byte) []byte {
	a := encoding.NewAbstract(inner)
	b, _ := a.MarshalTagged(tag) // never fails below tag 15
	return b
}

// objectPropertyReference encodes the BACnetDeviceObjectPropertyReference of
// property id of o, in the same device: object-identifier [0] and
// property-identifier [1].
func objectPropertyReference(o Object, id bacnet.PropertyIdentifier) ([]byte, error) {
	oid, ok := o.GetProperty(bacnet.ObjectIdentifier).GetValue().(*encoding.BACnetObjectIdentifier)
	if !ok {
		return nil, errors.New("trend log: the monitored object has no object identifier")
	}
	b, err := oid.MarshalTagged(0)
	if err != nil {
		return nil, err
	}
	p, err := encoding.NewEnumerated(uint32(id)).MarshalTagged(1)
	if err != nil {
		return nil, err
	}
	return append(b, p...), nil
}

// constructedProperty is a read-only property holding an encoded value of a
// constructed type.
type constructedProperty struct {
	value []byte
}

func (p *constructedProperty) GetValue() any                 { return p.value }
func (p *constructedProperty) SetValue(any) error            { return fmt.Errorf("read-only") }
func (p *constructedProperty) IsWritable() bool              { return false }
func (p *constructedProperty) MarshalValue() ([]byte, error) { return p.value, nil }
func (p *constructedProperty) UnmarshalValue([]byte) error {
	return NewAccessError(bacnet.PropertyError, bacnet.WriteAccessDenied, nil)
}

// unspecifiedDateTime is a BACnetDateTime whose fields are all unspecified.
var unspecifiedDateTime = []byte{0xA4, 0xFF, 0xFF, 0xFF, 0xFF, 0xB4, 0xFF, 0xFF, 0xFF, 0xFF}

// dateTimeProperty is a writable BACnetDateTime, the zero time being the
// unspecified date and time. A value with only some fields unspecified is
// refused.
type dateTimeProperty struct {
	get func() (time.Time, error)
	set func(time.Time) error
}

func (p *dateTimeProperty) GetValue() any {
	v, _ := p.get()
	return v
}

func (p *dateTimeProperty) SetValue(v any) error {
	t, ok := v.(time.Time)
	if !ok {
		return fmt.Errorf("wrong property value type %T", v)
	}
	return p.set(t)
}

func (p *dateTimeProperty) IsWritable() bool { return true }

func (p *dateTimeProperty) MarshalValue() ([]byte, error) {
	v, err := p.get()
	if err != nil {
		return nil, err
	}
	if v.IsZero() {
		return slices.Clone(unspecifiedDateTime), nil
	}
	dt := encoding.NewBACnetDateTime(v.Local())
	return dt.MarshalPrimitive()
}

func (p *dateTimeProperty) UnmarshalValue(data []byte) error {
	if bytes.Equal(data, unspecifiedDateTime) {
		return p.set(time.Time{})
	}
	var dt encoding.BACnetDateTime
	rest, err := dt.Unmarshal(data)
	if err != nil || len(rest) != 0 {
		return NewAccessError(bacnet.PropertyError, bacnet.InvalidDataType, err)
	}
	v, ok := dt.Time(time.Local)
	if !ok {
		return NewAccessError(bacnet.PropertyError, bacnet.ValueOutOfRange,
			errors.New("a date and time partly unspecified"))
	}
	return p.set(v)
}
