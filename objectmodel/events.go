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

// EventConfig configures the intrinsic reporting of an object (ASHRAE 135,
// 13.2): the event algorithm that fits its type, OUT_OF_RANGE for an analog
// object, CHANGE_OF_STATE for a binary or multi-state input or value, and
// COMMAND_FAILURE for a binary or multi-state output, and fault detection
// from Reliability (CHANGE_OF_RELIABILITY).
type EventConfig struct {
	// NotificationClass is the instance of the Notification Class object,
	// in the same device, giving the priorities, acknowledgment
	// requirements and recipients of the notifications.
	NotificationClass uint32
	// EventEnable tells which transitions are notified: to-offnormal,
	// to-fault, to-normal.
	EventEnable [3]bool
	// NotifyType is NotifyAlarm or NotifyEvent.
	NotifyType bacnet.NotifyTypeValue
	// TimeDelay is how long, in seconds, the monitored value must call for
	// an offnormal or normal state before the transition.
	TimeDelay uint32

	// OUT_OF_RANGE, for Analog Input, Output and Value: the limits, each
	// enabled or not (Limit_Enable), and the deadband of the return to
	// normal.
	HighLimit, LowLimit, Deadband   float32
	HighLimitEnable, LowLimitEnable bool

	// CHANGE_OF_STATE: the Alarm_Value of a Binary Input or Value (one
	// value, BinaryActive or BinaryInactive), or the Alarm_Values of a
	// Multi-state Input or Value.
	AlarmValues []uint32

	// COMMAND_FAILURE, for Binary and Multi-state Output, has no
	// parameter: Present_Value is compared with Feedback_Value, set by the
	// application with SetFeedbackValue.
}

// EventNotification is an event notification for the service layer to send
// (ConfirmedEventNotification or UnconfirmedEventNotification).
type EventNotification struct {
	ObjectType        bacnet.ObjectType
	Instance          uint32
	TimeStamp         time.Time
	NotificationClass uint32
	Priority          uint8
	EventType         bacnet.EventTypeValue
	NotifyType        bacnet.NotifyTypeValue
	AckRequired       bool
	FromState         bacnet.BACnetEventState // not sent with an ack notification
	ToState           bacnet.BACnetEventState
	// Values is the event-values parameter, the alternative of
	// BACnetNotificationParameters for EventType; nil for an ack
	// notification.
	Values     []byte
	Recipients []Destination
}

// EventSink receives the event notifications of the objects of a device,
// and is told of each change of event state (n is then nil if no
// notification is to be sent), so that it can notify COV subscribers of
// the new Status_Flags.
type EventSink func(obj Object, n *EventNotification)

// eventAlgorithm is an event algorithm (ASHRAE 135, 13.3).
type eventAlgorithm interface {
	eventType() bacnet.EventTypeValue
	// target returns the event state the monitored value calls for, the
	// current state being state, and a key telling apart offnormal
	// states: a transition between two of them with different keys is
	// notified (the alarm value of CHANGE_OF_STATE).
	target(o *ObjectBase, state bacnet.BACnetEventState) (bacnet.BACnetEventState, any)
	// values returns the event-values of a transition to state, flags
	// being the encoded Status_Flags.
	values(o *ObjectBase, to bacnet.BACnetEventState, flags []byte) []byte
	// addProperties adds the algorithm's parameters to the object.
	addProperties(r *eventReporter, p map[bacnet.PropertyIdentifier]Property)
}

// eventReporter runs the intrinsic reporting of an object.
type eventReporter struct {
	obj  Object
	o    *ObjectBase
	alg  eventAlgorithm
	now  func() time.Time
	unit time.Duration // of Time_Delay: a second, but in tests

	mu         sync.Mutex
	state      bacnet.BACnetEventState
	key        any
	detection  bool
	nc         uint32
	enable     [3]bool
	acked      [3]bool
	stamps     [3]time.Time // zero: no transition yet
	toStates   [3]bacnet.BACnetEventState
	eventTypes [3]bacnet.EventTypeValue
	notifyType bacnet.NotifyTypeValue
	timeDelay  uint32
	// The transition waiting for Time_Delay.
	pending      bool
	pendingState bacnet.BACnetEventState
	pendingKey   any
	pendingSince time.Time
	timer        *time.Timer
}

// EnableIntrinsicReporting adds intrinsic reporting to obj, an Analog Input,
// Output or Value, a Binary Input, Output or Value, or a Multi-state Input,
// Output or Value. Its Event_State then follows the event algorithm, and the
// IN_ALARM flag of Status_Flags is set while it is not NORMAL.
//
// The object gets the properties Event_Detection_Enable, Notification_Class,
// Event_Enable, Notify_Type, Time_Delay (writable), Acked_Transitions,
// Event_Time_Stamps, and those of its algorithm: High_Limit, Low_Limit,
// Deadband and Limit_Enable, or Alarm_Value, or Alarm_Values (writable), or
// for an output Feedback_Value, which starts equal to Present_Value if the
// application has not set it.
//
// The value is evaluated whenever the application reports a change with
// ServiceHandler.CheckAndNotifyCOV (or ObjectBase.PropertyChanged), when a
// client writes it, when the application sets an output's Feedback_Value,
// and when Reliability changes. Evaluation starts once the object is in a
// device and the service layer handles its events (NewServiceHandler):
// Event_State stays NORMAL until then, and a value already offnormal is
// notified then.
func EnableIntrinsicReporting(obj Object, cfg EventConfig) error {
	o := obj.base()
	var alg eventAlgorithm
	id := objectID(obj)
	if id == nil {
		return errors.New("intrinsic reporting: object without identifier")
	}
	switch t := bacnet.ObjectType(id.ObjType()); t {
	case bacnet.AnalogInput, bacnet.AnalogOutput, bacnet.AnalogValue:
		if cfg.Deadband < 0 || math.IsNaN(float64(cfg.Deadband)) {
			return fmt.Errorf("intrinsic reporting: deadband %v", cfg.Deadband)
		}
		alg = &outOfRange{
			high: cfg.HighLimit, low: cfg.LowLimit, deadband: cfg.Deadband,
			highEnable: cfg.HighLimitEnable, lowEnable: cfg.LowLimitEnable,
		}
	case bacnet.BinaryInput, bacnet.BinaryValue:
		if len(cfg.AlarmValues) != 1 || cfg.AlarmValues[0] > 1 {
			return fmt.Errorf("intrinsic reporting: alarm value %v of a binary object", cfg.AlarmValues)
		}
		alg = &changeOfState{alarm: slices.Clone(cfg.AlarmValues)}
	case bacnet.MultiStateInput, bacnet.MultiStateValue:
		if len(cfg.AlarmValues) == 0 {
			return errors.New("intrinsic reporting: no alarm value")
		}
		alg = &changeOfState{alarm: slices.Clone(cfg.AlarmValues), multiState: true}
	case bacnet.BinaryOutput, bacnet.MultiStateOutput:
		if err := initFeedback(obj); err != nil {
			return err
		}
		alg = commandFailure{}
	default:
		return fmt.Errorf("intrinsic reporting: not supported for %v", t)
	}
	if cfg.NotifyType > bacnet.NotifyEvent {
		return fmt.Errorf("intrinsic reporting: notify type %d", cfg.NotifyType)
	}
	r := &eventReporter{
		obj: obj, o: o, alg: alg, now: time.Now, unit: time.Second,
		detection: true, nc: cfg.NotificationClass, enable: cfg.EventEnable,
		acked: [3]bool{true, true, true}, notifyType: cfg.NotifyType, timeDelay: cfg.TimeDelay,
	}
	p := map[bacnet.PropertyIdentifier]Property{
		bacnet.EventState: NewEnumeratedFuncProperty(locked(&r.mu, func() uint32 { return uint32(r.state) }), nil),
		bacnet.EventDetectionEnable: NewBooleanFuncProperty(locked(&r.mu, func() bool { return r.detection }),
			func(v bool) error { return r.set(func() error { r.detection = v; return nil }) }),
		bacnet.NotificationClassProp: NewUnsignedFuncProperty(locked(&r.mu, func() uint64 { return uint64(r.nc) }),
			func(v uint64) error {
				return r.set(func() error {
					if v > math.MaxUint32 {
						return NewAccessError(bacnet.PropertyError, bacnet.ValueOutOfRange, nil)
					}
					r.nc = uint32(v)
					return nil
				})
			}),
		bacnet.EventEnable: NewBitStringFuncProperty(3, locked(&r.mu, func() []bool { return slices.Clone(r.enable[:]) }),
			func(v []bool) error { return r.set(func() error { copy(r.enable[:], v); return nil }) }),
		bacnet.AckedTransitions: NewBitStringFuncProperty(3, locked(&r.mu, func() []bool { return slices.Clone(r.acked[:]) }), nil),
		bacnet.NotifyType: NewEnumeratedFuncProperty(locked(&r.mu, func() uint32 { return uint32(r.notifyType) }),
			func(v uint32) error {
				return r.set(func() error {
					if v > uint32(bacnet.NotifyEvent) {
						return NewAccessError(bacnet.PropertyError, bacnet.ValueOutOfRange, nil)
					}
					r.notifyType = bacnet.NotifyTypeValue(v)
					return nil
				})
			}),
		bacnet.TimeDelay: NewUnsignedFuncProperty(locked(&r.mu, func() uint64 { return uint64(r.timeDelay) }),
			func(v uint64) error {
				return r.set(func() error {
					if v > math.MaxUint32 {
						return NewAccessError(bacnet.PropertyError, bacnet.ValueOutOfRange, nil)
					}
					r.timeDelay = uint32(v)
					return nil
				})
			}),
		bacnet.EventTimeStamps: &eventTimeStampsProperty{r},
	}
	alg.addProperties(r, p)
	o.mu.Lock()
	if o.events != nil {
		o.mu.Unlock()
		return errors.New("intrinsic reporting: already enabled")
	}
	o.events = r
	for k, v := range p {
		o.properties[k] = v
	}
	o.mu.Unlock()
	o.watch(func(id bacnet.PropertyIdentifier) {
		switch id {
		case bacnet.PresentValue, bacnet.StatusFlags, bacnet.Reliability, bacnet.OutOfService, bacnet.FeedbackValue:
			r.evaluate()
		}
	})
	r.evaluate()
	return nil
}

// reporter returns the object's event reporter, nil without intrinsic
// reporting.
func (o *ObjectBase) reporter() *eventReporter {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.events
}

// set changes the configuration with f, under the lock, and evaluates the
// object again.
func (r *eventReporter) set(f func() error) error {
	r.mu.Lock()
	err := f()
	r.mu.Unlock()
	if err == nil {
		r.evaluate()
	}
	return err
}

// evaluate runs the event algorithm, and makes the transition it calls for
// once its time delay has elapsed.
func (r *eventReporter) evaluate() {
	r.mu.Lock()
	changed, n := r.evaluateLocked()
	r.mu.Unlock()
	if !changed {
		return
	}
	if d := r.o.GetOwner(); d != nil {
		if sink := d.eventSink(); sink != nil {
			sink(r.obj, n)
		}
	}
}

// evaluateLocked returns whether the event state changed, and the
// notification to send. r.mu is held.
//
// Nothing is evaluated before the object is in a device whose database has
// an event sink: a transition made then would be notified to nobody. Adding
// the object and setting the sink evaluate it, so the transition is made
// and notified then, whatever the order of the setup.
func (r *eventReporter) evaluateLocked() (bool, *EventNotification) {
	if !r.detection || !r.reporting() {
		r.cancelPending()
		return false, nil
	}
	now := r.now()
	var target bacnet.BACnetEventState
	var key any
	immediate := true
	switch {
	case r.o.Reliability() != bacnet.ReliabilityNoFaultDetected:
		target = bacnet.EventStateFault
	case r.state == bacnet.EventStateFault:
		target = bacnet.EventStateNormal // then evaluated again
	default:
		target, key = r.alg.target(r.o, r.state)
		immediate = false
	}
	if target == r.state && key == r.key {
		r.cancelPending()
		return false, nil
	}
	if !immediate && r.timeDelay > 0 {
		if !r.pending || r.pendingState != target || r.pendingKey != key {
			r.cancelPending()
			r.pending, r.pendingState, r.pendingKey, r.pendingSince = true, target, key, now
		}
		delay := time.Duration(r.timeDelay) * r.unit
		if remaining := delay - now.Sub(r.pendingSince); remaining > 0 {
			if r.timer == nil {
				r.timer = time.AfterFunc(remaining, r.evaluate)
			}
			return false, nil
		}
	}
	r.cancelPending()
	if r.state == bacnet.EventStateFault && target == bacnet.EventStateNormal {
		// Back from FAULT: the algorithm may call for another state.
		defer func() { go r.evaluate() }()
	}
	return true, r.transition(target, key, now)
}

func (r *eventReporter) cancelPending() {
	r.pending = false
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
}

// transition moves to event state to, and returns the notification to send,
// nil if none. r.mu is held.
func (r *eventReporter) transition(to bacnet.BACnetEventState, key any, now time.Time) *EventNotification {
	from := r.state
	tr := bacnet.TransitionTo(to)
	eventType := r.alg.eventType()
	if to == bacnet.EventStateFault || from == bacnet.EventStateFault {
		eventType = bacnet.EventTypeChangeOfReliability
	}
	r.state, r.key = to, key
	r.stamps[tr], r.toStates[tr], r.eventTypes[tr] = now, to, eventType
	r.o.SetStatusFlag(bacnet.StatusFlagInAlarm, to != bacnet.EventStateNormal)

	nc := r.notificationClass()
	if nc == nil {
		r.acked[tr] = true
		return nil
	}
	priority, ackRequired, recipients := nc.route(now, tr)
	r.acked[tr] = !ackRequired
	if !r.enable[tr] {
		return nil
	}
	var flags []byte
	if p := r.o.GetProperty(bacnet.StatusFlags); p != nil {
		if b, err := p.MarshalValue(); err == nil {
			flags, _ = encoding.ApplicationToContext(b, 1)
		}
	}
	var values []byte
	if eventType == bacnet.EventTypeChangeOfReliability {
		values = r.reliabilityValues(flags)
	} else {
		values = r.alg.values(r.o, to, flags)
	}
	id := objectID(r.obj)
	return &EventNotification{
		ObjectType: bacnet.ObjectType(id.ObjType()), Instance: id.Instance(),
		TimeStamp: now, NotificationClass: r.nc, Priority: priority,
		EventType: eventType, NotifyType: r.notifyType, AckRequired: ackRequired,
		FromState: from, ToState: to, Values: values, Recipients: recipients,
	}
}

// reporting reports whether the object is in a device whose transitions are
// notified.
func (r *eventReporter) reporting() bool {
	d := r.o.GetOwner()
	return d != nil && d.eventSink() != nil
}

// notificationClass returns the Notification Class object of the reporter,
// nil if the device has none with that instance.
func (r *eventReporter) notificationClass() *NotificationClassObject {
	d := r.o.GetOwner()
	if d == nil {
		return nil
	}
	nc, _ := d.GetObject(bacnet.NotificationClass, r.nc).(*NotificationClassObject)
	return nc
}

// reliabilityValues returns the change-of-reliability event-values:
// reliability [0], status-flags [1], and in property-values [2] the
// Present_Value, then the Feedback_Value of an output (Table 13-5).
func (r *eventReporter) reliabilityValues(flags []byte) []byte {
	rel, _ := encoding.NewEnumerated(uint32(r.o.Reliability())).MarshalTagged(0)
	inner := append(rel, flags...)
	var values []byte
	for _, pid := range []bacnet.PropertyIdentifier{bacnet.PresentValue, bacnet.FeedbackValue} {
		p := r.o.GetProperty(pid)
		if p == nil {
			continue
		}
		if v, err := p.MarshalValue(); err == nil {
			id, _ := encoding.NewEnumerated(uint32(pid)).MarshalTagged(0)
			values = append(append(values, id...), constructed(2, v)...)
		}
	}
	inner = append(inner, constructed(2, values)...)
	return constructed(uint8(bacnet.EventTypeChangeOfReliability), inner)
}

// Acknowledge acknowledges the transition of obj to event state state
// (AcknowledgeAlarm, 13.5.2), whose time stamp must satisfy sameTime. A state
// of OFFNORMAL matches any off-normal state. It returns the ack notification
// to send, time stamped at, nil if obj has no Notification Class. An
// acknowledgment of a transition already acknowledged is notified again.
func Acknowledge(obj Object, state bacnet.BACnetEventState, sameTime func(time.Time) bool, at time.Time) (*EventNotification, error) {
	r := obj.base().reporter()
	if r == nil {
		return nil, NewAccessError(bacnet.ObjectError, bacnet.NoAlarmConfigured, nil)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	tr := bacnet.TransitionTo(state)
	to := r.toStates[tr]
	if r.stamps[tr].IsZero() || (to != state && state != bacnet.EventStateOffnormal) {
		return nil, NewAccessError(bacnet.ServicesError, bacnet.InvalidEventState, nil)
	}
	if !sameTime(r.stamps[tr]) {
		return nil, NewAccessError(bacnet.ServicesError, bacnet.InvalidTimeStamp, nil)
	}
	r.acked[tr] = true
	nc := r.notificationClass()
	if nc == nil {
		return nil, nil
	}
	priority, _, recipients := nc.route(at, tr)
	id := objectID(obj)
	return &EventNotification{
		ObjectType: bacnet.ObjectType(id.ObjType()), Instance: id.Instance(),
		TimeStamp: at, NotificationClass: r.nc, Priority: priority,
		EventType: r.eventTypes[tr], NotifyType: bacnet.NotifyAckNotification,
		ToState: to, Recipients: recipients,
	}, nil
}

// EventSummary is the event information of an object (GetEventInformation).
type EventSummary struct {
	ObjectType       bacnet.ObjectType
	Instance         uint32
	EventState       bacnet.BACnetEventState
	AckedTransitions [3]bool
	EventTimeStamps  [3]time.Time // zero: no transition yet
	NotifyType       bacnet.NotifyTypeValue
	EventEnable      [3]bool
	EventPriorities  [3]uint8
}

// EventSummaries returns the summaries of the device's objects whose event
// state is not NORMAL or with a transition not acknowledged, in Object_List
// order.
func (d *Device) EventSummaries() []EventSummary {
	var out []EventSummary
	for _, obj := range d.Objects() {
		r := obj.base().reporter()
		if r == nil {
			continue
		}
		nc := r.notificationClass()
		r.mu.Lock()
		if r.state == bacnet.EventStateNormal && r.acked == [3]bool{true, true, true} {
			r.mu.Unlock()
			continue
		}
		id := objectID(obj)
		s := EventSummary{
			ObjectType: bacnet.ObjectType(id.ObjType()), Instance: id.Instance(),
			EventState: r.state, AckedTransitions: r.acked, EventTimeStamps: r.stamps,
			NotifyType: r.notifyType, EventEnable: r.enable,
		}
		r.mu.Unlock()
		if nc != nil {
			for tr := range s.EventPriorities {
				s.EventPriorities[tr], _, _ = nc.route(time.Time{}, bacnet.EventTransition(tr))
			}
		}
		out = append(out, s)
	}
	return out
}

// EncodeTimeStamp encodes t as a BACnetTimeStamp, the dateTime [2]
// alternative; a zero t gives an unspecified date and time.
func EncodeTimeStamp(t time.Time) []byte {
	if t.IsZero() {
		return []byte{0x2E, 0xA4, 0xFF, 0xFF, 0xFF, 0xFF, 0xB4, 0xFF, 0xFF, 0xFF, 0xFF, 0x2F}
	}
	dt := encoding.NewBACnetDateTime(t.Local())
	b, _ := dt.MarshalPrimitive() // never fails
	return constructed(2, b)
}

// eventTimeStampsProperty is Event_Time_Stamps, a BACnetARRAY[3] of
// BACnetTimeStamp.
type eventTimeStampsProperty struct {
	r *eventReporter
}

func (p *eventTimeStampsProperty) stamps() [3]time.Time {
	p.r.mu.Lock()
	defer p.r.mu.Unlock()
	return p.r.stamps
}

func (p *eventTimeStampsProperty) GetValue() any      { return p.stamps() }
func (p *eventTimeStampsProperty) SetValue(any) error { return fmt.Errorf("read-only") }
func (p *eventTimeStampsProperty) IsWritable() bool   { return false }
func (p *eventTimeStampsProperty) UnmarshalValue([]byte) error {
	return NewAccessError(bacnet.PropertyError, bacnet.WriteAccessDenied, nil)
}

func (p *eventTimeStampsProperty) MarshalValue() ([]byte, error) {
	out := make([]byte, 0, 3*12)
	for _, t := range p.stamps() {
		out = append(out, EncodeTimeStamp(t)...)
	}
	return out, nil
}

func (p *eventTimeStampsProperty) GetAt(position uint) (encoding.Marshalable, error) {
	if position == 0 {
		return newUnsigned(3), nil
	}
	if position > 3 {
		return nil, NewAccessError(bacnet.PropertyError, bacnet.InvalidArrayIndex, nil)
	}
	return rawValue(EncodeTimeStamp(p.stamps()[position-1])), nil
}

func (p *eventTimeStampsProperty) SetAt(uint, encoding.Marshalable) error {
	return NewAccessError(bacnet.PropertyError, bacnet.WriteAccessDenied, nil)
}

// rawValue is an encoded value, of a constructed type, returned as an array
// element.
type rawValue []byte

func (v rawValue) MarshalPrimitive() ([]byte, error) { return v, nil }
func (v rawValue) Unmarshal([]byte) ([]byte, error)  { return nil, errors.New("read-only") }

// --- OUT_OF_RANGE ---

// outOfRange is the OUT_OF_RANGE algorithm (ASHRAE 135, 13.3.6). Its fields
// are guarded by the reporter's lock.
type outOfRange struct {
	high, low, deadband   float32
	highEnable, lowEnable bool
}

func (a *outOfRange) eventType() bacnet.EventTypeValue { return bacnet.EventTypeOutOfRange }

func (a *outOfRange) target(o *ObjectBase, state bacnet.BACnetEventState) (bacnet.BACnetEventState, any) {
	pv, ok := presentNumber(o)
	if !ok {
		return state, nil
	}
	v := float32(pv)
	switch {
	case a.highEnable && v > a.high:
		return bacnet.EventStateHighLimit, nil
	case a.lowEnable && v < a.low:
		return bacnet.EventStateLowLimit, nil
	case state == bacnet.EventStateHighLimit && a.highEnable && v > a.high-a.deadband:
		return bacnet.EventStateHighLimit, nil
	case state == bacnet.EventStateLowLimit && a.lowEnable && v < a.low+a.deadband:
		return bacnet.EventStateLowLimit, nil
	}
	return bacnet.EventStateNormal, nil
}

// values returns the out-of-range event-values: exceeding-value [0],
// status-flags [1], deadband [2], exceeded-limit [3].
func (a *outOfRange) values(o *ObjectBase, to bacnet.BACnetEventState, flags []byte) []byte {
	v, _ := presentNumber(o)
	limit := a.high
	if to == bacnet.EventStateLowLimit {
		limit = a.low
	}
	tagged := func(tag uint, f float32) []byte {
		b, _ := newReal(f).MarshalTagged(tag)
		return b
	}
	inner := tagged(0, float32(v))
	inner = append(inner, flags...)
	inner = append(inner, tagged(2, a.deadband)...)
	inner = append(inner, tagged(3, limit)...)
	return constructed(uint8(bacnet.EventTypeOutOfRange), inner)
}

func (a *outOfRange) addProperties(r *eventReporter, p map[bacnet.PropertyIdentifier]Property) {
	realParam := func(field *float32, check func(float32) error) *RealFuncProperty {
		return NewRealFuncProperty(locked(&r.mu, func() float32 { return *field }),
			func(v float32) error {
				return r.set(func() error {
					if math.IsNaN(float64(v)) {
						return NewAccessError(bacnet.PropertyError, bacnet.ValueOutOfRange, nil)
					}
					if check != nil {
						if err := check(v); err != nil {
							return err
						}
					}
					*field = v
					return nil
				})
			})
	}
	p[bacnet.HighLimit] = realParam(&a.high, nil)
	p[bacnet.LowLimit] = realParam(&a.low, nil)
	p[bacnet.Deadband] = realParam(&a.deadband, func(v float32) error {
		if v < 0 {
			return NewAccessError(bacnet.PropertyError, bacnet.ValueOutOfRange, nil)
		}
		return nil
	})
	p[bacnet.LimitEnable] = NewBitStringFuncProperty(2,
		locked(&r.mu, func() []bool { return []bool{a.lowEnable, a.highEnable} }),
		func(v []bool) error {
			return r.set(func() error { a.lowEnable, a.highEnable = v[0], v[1]; return nil })
		})
}

// presentNumber returns the Present_Value of o as a number.
func presentNumber(o *ObjectBase) (float64, bool) {
	p := o.GetProperty(bacnet.PresentValue)
	if p == nil {
		return 0, false
	}
	b, err := p.MarshalValue()
	if err != nil {
		return 0, false
	}
	return number(b)
}

// --- CHANGE_OF_STATE ---

// changeOfState is the CHANGE_OF_STATE algorithm (ASHRAE 135, 13.3.2), for
// a binary object (one alarm value) or a multi-state one. alarm is guarded
// by the reporter's lock.
type changeOfState struct {
	alarm      []uint32
	multiState bool
}

func (a *changeOfState) eventType() bacnet.EventTypeValue { return bacnet.EventTypeChangeOfState }

func (a *changeOfState) target(o *ObjectBase, state bacnet.BACnetEventState) (bacnet.BACnetEventState, any) {
	v, ok := presentNumber(o)
	if !ok {
		return state, nil
	}
	if slices.Contains(a.alarm, uint32(v)) {
		return bacnet.EventStateOffnormal, uint32(v)
	}
	return bacnet.EventStateNormal, nil
}

// values returns the change-of-state event-values: new-state [0], a
// BACnetPropertyStates (binary-value [1] or unsigned-value [11]), and
// status-flags [1].
func (a *changeOfState) values(o *ObjectBase, _ bacnet.BACnetEventState, flags []byte) []byte {
	v, _ := presentNumber(o)
	var state []byte
	if a.multiState {
		u := &encoding.Unsigned{}
		u.SetValue(uint64(v))
		state, _ = u.MarshalTagged(11)
	} else {
		state, _ = encoding.NewEnumerated(uint32(v)).MarshalTagged(1)
	}
	inner := append(constructed(0, state), flags...)
	return constructed(uint8(bacnet.EventTypeChangeOfState), inner)
}

func (a *changeOfState) addProperties(r *eventReporter, p map[bacnet.PropertyIdentifier]Property) {
	if !a.multiState {
		p[bacnet.AlarmValue] = NewEnumeratedFuncProperty(locked(&r.mu, func() uint32 { return a.alarm[0] }),
			func(v uint32) error {
				return r.set(func() error {
					if v > 1 {
						return NewAccessError(bacnet.PropertyError, bacnet.ValueOutOfRange, nil)
					}
					a.alarm = []uint32{v}
					return nil
				})
			})
		return
	}
	p[bacnet.AlarmValues] = &alarmValuesProperty{r: r, a: a}
}

// alarmValuesProperty is the Alarm_Values of a multi-state object, a
// BACnetLIST of Unsigned.
type alarmValuesProperty struct {
	r *eventReporter
	a *changeOfState
}

func (p *alarmValuesProperty) list() []uint32 {
	p.r.mu.Lock()
	defer p.r.mu.Unlock()
	return slices.Clone(p.a.alarm)
}

func (p *alarmValuesProperty) GetValue() any    { return p.list() }
func (p *alarmValuesProperty) IsWritable() bool { return true }

func (p *alarmValuesProperty) SetValue(v any) error {
	list, ok := v.([]uint32)
	if !ok {
		return fmt.Errorf("wrong property value type %T", v)
	}
	return p.r.set(func() error { p.a.alarm = slices.Clone(list); return nil })
}

func (p *alarmValuesProperty) MarshalValue() ([]byte, error) {
	var out []byte
	for _, v := range p.list() {
		b, _ := newUnsigned(uint(v)).MarshalPrimitive()
		out = append(out, b...)
	}
	return out, nil
}

func (p *alarmValuesProperty) UnmarshalValue(data []byte) error {
	var list []uint32
	for len(data) > 0 {
		var u encoding.Unsigned
		var err error
		if data, err = u.Unmarshal(data); err != nil || u.Value() == 0 || u.Value() > math.MaxUint32 {
			return NewAccessError(bacnet.PropertyError, bacnet.InvalidDataType, err)
		}
		list = append(list, uint32(u.Value())) //nolint:gosec // checked above
	}
	return p.SetValue(list)
}

// --- COMMAND_FAILURE ---

// commandFailure is the COMMAND_FAILURE algorithm (ASHRAE 135, 13.3.4), for
// a Binary or Multi-state Output: OFFNORMAL while Feedback_Value differs
// from Present_Value.
type commandFailure struct{}

func (commandFailure) eventType() bacnet.EventTypeValue { return bacnet.EventTypeCommandFailure }

func (commandFailure) target(o *ObjectBase, state bacnet.BACnetEventState) (bacnet.BACnetEventState, any) {
	pv, fb, ok := commandAndFeedback(o)
	switch {
	case !ok:
		return state, nil
	case bytes.Equal(pv, fb):
		return bacnet.EventStateNormal, nil
	}
	return bacnet.EventStateOffnormal, nil
}

// values returns the command-failure event-values: command-value [0],
// status-flags [1], feedback-value [2].
func (commandFailure) values(o *ObjectBase, _ bacnet.BACnetEventState, flags []byte) []byte {
	pv, fb, _ := commandAndFeedback(o)
	inner := append(constructed(0, pv), flags...)
	inner = append(inner, constructed(2, fb)...)
	return constructed(uint8(bacnet.EventTypeCommandFailure), inner)
}

func (commandFailure) addProperties(*eventReporter, map[bacnet.PropertyIdentifier]Property) {}

// commandAndFeedback returns the encoded Present_Value and Feedback_Value of
// o.
func commandAndFeedback(o *ObjectBase) (pv, fb []byte, ok bool) {
	p, f := o.GetProperty(bacnet.PresentValue), o.GetProperty(bacnet.FeedbackValue)
	if p == nil || f == nil {
		return nil, nil, false
	}
	pv, err1 := p.MarshalValue()
	fb, err2 := f.MarshalValue()
	return pv, fb, err1 == nil && err2 == nil
}

// initFeedback gives an output without Feedback_Value one equal to its
// Present_Value.
func initFeedback(obj Object) error {
	if obj.GetProperty(bacnet.FeedbackValue) != nil {
		return nil
	}
	switch o := obj.(type) {
	case *BinaryOutputObject:
		return o.SetFeedbackValue(o.GetPresentValue())
	case *MultiStateOutputObject:
		return o.SetFeedbackValue(o.GetPresentValue())
	}
	return fmt.Errorf("intrinsic reporting: %T has no Feedback_Value", obj)
}
