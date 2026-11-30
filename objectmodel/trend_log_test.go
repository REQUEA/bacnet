package objectmodel

import (
	"bytes"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/REQUEA/bacnet"
)

// 2026-11-27 (a Friday) 10:30:15.25, and its BACnetDateTime timestamp [0].
var (
	logT0        = time.Date(2026, 11, 27, 10, 30, 15, 250_000_000, time.Local)
	logTimestamp = []byte{0x0E, 0xA4, 0x7E, 0x0B, 0x1B, 0x05, 0xB4, 0x0A, 0x1E, 0x0F, 0x19, 0x0F}
)

func newTestLog(t *testing.T, cfg TrendLogConfig) *TrendLog {
	t.Helper()
	l, err := NewTrendLog(1, "Log", cfg)
	if err != nil {
		t.Fatal(err)
	}
	l.now = func() time.Time { return logT0 }
	return l
}

// records returns the records of the log, oldest first.
func records(l *TrendLog) [][]byte {
	snapshot := l.buffer.snapshot()
	out := make([][]byte, 0, len(snapshot))
	for _, r := range snapshot {
		out = append(out, r.data)
	}
	return out
}

// datum returns the log-datum [1] of a record timestamped logT0, without
// its opening and closing tags, and what follows it.
func datum(t *testing.T, record []byte) (d, rest []byte) {
	t.Helper()
	if !bytes.HasPrefix(record, logTimestamp) || len(record) < len(logTimestamp)+2 || record[len(logTimestamp)] != 0x1E {
		t.Fatalf("record % x: not timestamped logT0 with a log-datum", record)
	}
	body := record[len(logTimestamp)+1:]
	end := bytes.LastIndexByte(body, 0x1F)
	return body[:end], body[end+1:]
}

func TestTrendLogRecordEncoding(t *testing.T) {
	l := newTestLog(t, TrendLogConfig{BufferSize: 10, Enable: true})
	for _, d := range []LogDatum{
		RealDatum(20).WithStatusFlags(false, true, false, false),
		BooleanDatum(true),
		EnumeratedDatum(1),
		UnsignedDatum(300),
		IntegerDatum(-2),
		NullDatum(),
		FailureDatum(bacnet.PropertyError, bacnet.UnknownProperty),
	} {
		if err := l.Append(logT0, d); err != nil {
			t.Fatal(err)
		}
	}
	want := [][]byte{
		append(slices.Clone(logTimestamp), 0x1E, 0x2C, 0x41, 0xA0, 0, 0, 0x1F, 0x2A, 0x04, 0x40),
		append(slices.Clone(logTimestamp), 0x1E, 0x19, 0x01, 0x1F),
		append(slices.Clone(logTimestamp), 0x1E, 0x39, 0x01, 0x1F),
		append(slices.Clone(logTimestamp), 0x1E, 0x4A, 0x01, 0x2C, 0x1F),
		append(slices.Clone(logTimestamp), 0x1E, 0x59, 0xFE, 0x1F),
		append(slices.Clone(logTimestamp), 0x1E, 0x78, 0x1F),
		append(slices.Clone(logTimestamp), 0x1E, 0x8E, 0x91, 0x02, 0x91, 0x20, 0x8F, 0x1F),
	}
	got := records(l)
	if len(got) != len(want) {
		t.Fatalf("%d records, want %d", len(got), len(want))
	}
	for i := range want {
		if !bytes.Equal(got[i], want[i]) {
			t.Errorf("record %d = % x, want % x", i+1, got[i], want[i])
		}
	}
}

func TestTrendLogEnable(t *testing.T) {
	l := newTestLog(t, TrendLogConfig{BufferSize: 10})
	if err := l.Append(logT0, RealDatum(1)); !errors.Is(err, ErrLogDisabled) {
		t.Fatalf("Append while disabled: %v", err)
	}
	// Writing Enable adds a log-status record: log-disabled clear, then set.
	if err := l.GetProperty(bacnet.Enable).UnmarshalValue([]byte{0x11}); err != nil {
		t.Fatal(err)
	}
	if err := l.SetEnable(false); err != nil {
		t.Fatal(err)
	}
	got := records(l)
	if len(got) != 2 {
		t.Fatalf("%d records, want 2", len(got))
	}
	for i, status := range []byte{0x00, 0x80} {
		if d, _ := datum(t, got[i]); !bytes.Equal(d, []byte{0x0A, 0x05, status}) {
			t.Errorf("status record %d: log-datum % x, want 0a 05 %02x", i+1, d, status)
		}
	}
}

func TestTrendLogRecordCount(t *testing.T) {
	l := newTestLog(t, TrendLogConfig{BufferSize: 2, Enable: true})
	for i := range 3 {
		if err := l.Append(logT0, UnsignedDatum(uint64(i))); err != nil {
			t.Fatal(err)
		}
	}
	// Without Stop_When_Full, the oldest record is dropped.
	wantUnsigned(t, l, bacnet.RecordCount, 2)
	wantUnsigned(t, l, bacnet.TotalRecordCount, 3)

	rc := l.GetProperty(bacnet.RecordCount)
	var ae *AccessError
	if err := rc.UnmarshalValue([]byte{0x21, 0x01}); !errors.As(err, &ae) || ae.Class != bacnet.PropertyError || ae.Code != bacnet.ValueOutOfRange {
		t.Errorf("Record_Count 1 written: %v", err)
	}
	// Writing 0 empties the buffer, but for a buffer-purged record.
	if err := rc.UnmarshalValue([]byte{0x21, 0x00}); err != nil {
		t.Fatal(err)
	}
	wantUnsigned(t, l, bacnet.RecordCount, 1)
	wantUnsigned(t, l, bacnet.TotalRecordCount, 4)
	if d, _ := datum(t, records(l)[0]); !bytes.Equal(d, []byte{0x0A, 0x05, 0x40}) {
		t.Errorf("log-datum % x, want buffer-purged", d)
	}
}

func wantUnsigned(t *testing.T, l *TrendLog, id bacnet.PropertyIdentifier, want uint64) {
	t.Helper()
	b, err := l.GetProperty(id).MarshalValue()
	if err != nil {
		t.Fatal(err)
	}
	v, ok := number(b)
	if !ok || uint64(v) != want {
		t.Errorf("%v = % x, want %d", id, b, want)
	}
}

func TestTrendLogStopWhenFull(t *testing.T) {
	l := newTestLog(t, TrendLogConfig{BufferSize: 3, StopWhenFull: true, Enable: true})
	for i := range 2 {
		if err := l.Append(logT0, UnsignedDatum(uint64(i))); err != nil {
			t.Fatal(err)
		}
	}
	// The second record leaves one, for the log-status record telling the
	// log is disabled.
	if l.Enabled() {
		t.Fatal("still enabled when full")
	}
	got := records(l)
	if len(got) != 3 {
		t.Fatalf("%d records, want 3", len(got))
	}
	if d, _ := datum(t, got[2]); !bytes.Equal(d, []byte{0x0A, 0x05, 0x80}) {
		t.Errorf("last record: log-datum % x, want log-disabled", d)
	}
	if err := l.Append(logT0, UnsignedDatum(9)); !errors.Is(err, ErrLogDisabled) {
		t.Errorf("Append when full: %v", err)
	}
	var ae *AccessError
	if err := l.SetEnable(true); !errors.As(err, &ae) || ae.Code != bacnet.LogBufferFull {
		t.Errorf("enabled when full: %v", err)
	}
	if err := l.GetProperty(bacnet.RecordCount).UnmarshalValue([]byte{0x21, 0x00}); err != nil {
		t.Fatal(err)
	}
	if err := l.SetEnable(true); err != nil {
		t.Errorf("enable after emptying: %v", err)
	}
}

func TestTrendLogCOV(t *testing.T) {
	ai := NewAnalogInputObject(1, "Temperature", bacnet.DegreesCelsius)
	if err := ai.GetProperty(bacnet.CovIncrement).UnmarshalValue([]byte{0x44, 0x3F, 0x80, 0, 0}); err != nil { // 1.0
		t.Fatal(err)
	}
	l := newTestLog(t, TrendLogConfig{
		BufferSize: 10, LoggingType: bacnet.LoggingCOV, Object: ai, Property: bacnet.PresentValue, Enable: true,
	})
	if err := l.SetEnable(false); err != nil { // drop the status records
		t.Fatal(err)
	}
	if err := l.SetEnable(true); err != nil {
		t.Fatal(err)
	}
	l.buffer.purge()

	for _, v := range []float32{20, 20.5, 21.2, 21.4} {
		ai.SetPresentValue(v)
		ai.PropertyChanged(bacnet.PresentValue)
	}
	ai.SetStatusFlag(bacnet.StatusFlagFault, true)
	ai.PropertyChanged(bacnet.StatusFlags)
	ai.PropertyChanged(bacnet.Units) // not monitored

	want := [][]byte{
		{0x2C, 0x41, 0xA0, 0x00, 0x00}, // 20
		{0x2C, 0x41, 0xA9, 0x99, 0x9A}, // 21.2
		{0x2C, 0x41, 0xAB, 0x33, 0x33}, // 21.4, with FAULT
	}
	wantFlags := []byte{0x00, 0x00, 0x40}
	got := records(l)
	if len(got) != len(want) {
		t.Fatalf("%d records, want %d", len(got), len(want))
	}
	for i := range want {
		d, rest := datum(t, got[i])
		if !bytes.Equal(d, want[i]) || !bytes.Equal(rest, []byte{0x2A, 0x04, wantFlags[i]}) {
			t.Errorf("record %d: log-datum % x, then % x", i+1, d, rest)
		}
	}
}

func TestTrendLogPolled(t *testing.T) {
	ai := NewAnalogInputObject(1, "Temperature", bacnet.DegreesCelsius)
	l := newTestLog(t, TrendLogConfig{
		BufferSize: 100, LoggingType: bacnet.LoggingPolled, LogInterval: 10 * time.Millisecond,
		Object: ai, Property: bacnet.PresentValue, Enable: true,
	})
	wantUnsigned(t, l, bacnet.LogInterval, 1)
	l.Start()
	l.Start() // once
	deadline := time.Now().Add(2 * time.Second)
	for l.buffer.count() < 3 {
		if time.Now().After(deadline) {
			t.Fatalf("%d records after 2 s", l.buffer.count())
		}
		time.Sleep(5 * time.Millisecond)
	}
	l.Stop()
	time.Sleep(30 * time.Millisecond)
	n := l.buffer.count()
	time.Sleep(50 * time.Millisecond)
	if l.buffer.count() != n {
		t.Error("records acquired after Stop")
	}

	// Log_Interval 0 makes it a COV log (12.25.9), which logs changes.
	li := l.GetProperty(bacnet.LogInterval)
	if err := li.UnmarshalValue([]byte{0x21, 0x00}); err != nil {
		t.Fatal(err)
	}
	wantUnsigned(t, l, bacnet.LoggingType, uint64(bacnet.LoggingCOV))
	wantUnsigned(t, l, bacnet.LogInterval, 0)
	n = l.buffer.count()
	ai.SetPresentValue(30)
	ai.PropertyChanged(bacnet.PresentValue)
	if l.buffer.count() != n+1 {
		t.Errorf("%d records after a change as a COV log, want %d", l.buffer.count(), n+1)
	}

	// A non-zero Log_Interval makes it a polled log again, which polls by
	// itself.
	if err := li.UnmarshalValue([]byte{0x21, 0x01}); err != nil {
		t.Fatal(err)
	}
	defer l.Stop()
	wantUnsigned(t, l, bacnet.LoggingType, uint64(bacnet.LoggingPolled))
	wantUnsigned(t, l, bacnet.LogInterval, 1)
	n = l.buffer.count()
	deadline = time.Now().Add(2 * time.Second)
	for l.buffer.count() < n+3 {
		if time.Now().After(deadline) {
			t.Fatalf("%d records 2 s after switching back to polled, want %d", l.buffer.count(), n+3)
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Without a monitored property, a polled log cannot become a COV one.
	app := newTestLog(t, TrendLogConfig{BufferSize: 10, LoggingType: bacnet.LoggingPolled, LogInterval: time.Second})
	var ae *AccessError
	if err := app.GetProperty(bacnet.LogInterval).UnmarshalValue([]byte{0x21, 0x00}); !errors.As(err, &ae) || ae.Code != bacnet.ValueOutOfRange {
		t.Errorf("Log_Interval 0 written without a monitored property: %v", err)
	}
}

func TestTrendLogTriggered(t *testing.T) {
	bv := NewBinaryValueObject(1, "Alarm")
	l := newTestLog(t, TrendLogConfig{
		BufferSize: 10, LoggingType: bacnet.LoggingTriggered, Object: bv, Property: bacnet.PresentValue,
	})
	trigger := l.GetProperty(bacnet.Trigger)
	if err := trigger.UnmarshalValue([]byte{0x11}); err != nil { // disabled: nothing logged
		t.Fatal(err)
	}
	if err := l.SetEnable(true); err != nil {
		t.Fatal(err)
	}
	if err := trigger.UnmarshalValue([]byte{0x11}); err != nil {
		t.Fatal(err)
	}
	if b, _ := trigger.MarshalValue(); !bytes.Equal(b, []byte{0x10}) {
		t.Errorf("Trigger = % x after the acquisition, want FALSE", b)
	}
	got := records(l)
	if len(got) != 2 { // enabled, then the value
		t.Fatalf("%d records, want 2", len(got))
	}
	if d, _ := datum(t, got[1]); !bytes.Equal(d, []byte{0x39, 0x00}) {
		t.Errorf("log-datum % x, want enumerated 0 (inactive)", d)
	}

	app := newTestLog(t, TrendLogConfig{BufferSize: 10, LoggingType: bacnet.LoggingTriggered, Enable: true})
	var ae *AccessError
	if err := app.GetProperty(bacnet.Trigger).UnmarshalValue([]byte{0x11}); !errors.As(err, &ae) ||
		ae.Class != bacnet.PropertyError || ae.Code != bacnet.NotConfiguredForTriggeredLogging {
		t.Errorf("Trigger without a monitored property: %v", err)
	}
}

func TestTrendLogProperties(t *testing.T) {
	ai := NewAnalogInputObject(1, "Temperature", bacnet.DegreesCelsius)
	l := newTestLog(t, TrendLogConfig{
		BufferSize: 10, LoggingType: bacnet.LoggingPolled, LogInterval: time.Minute,
		Object: ai, Property: bacnet.PresentValue,
	})
	for _, id := range []bacnet.PropertyIdentifier{
		bacnet.Enable, bacnet.StopWhenFull, bacnet.BufferSize, bacnet.LogBuffer, bacnet.RecordCount,
		bacnet.TotalRecordCount, bacnet.LoggingType, bacnet.LogInterval, bacnet.LogDeviceObjectProperty,
		bacnet.StatusFlags, bacnet.EventState, bacnet.Reliability, bacnet.StartTime, bacnet.StopTime,
	} {
		if !slices.Contains(l.AllPropertyIdentifiers(), id) {
			t.Errorf("no %v", id)
		}
	}
	if l.GetProperty(bacnet.Trigger) != nil {
		t.Error("Trigger on a polled log")
	}
	ref, err := l.GetProperty(bacnet.LogDeviceObjectProperty).MarshalValue()
	if want := []byte{0x0C, 0x00, 0x00, 0x00, 0x01, 0x19, 0x55}; err != nil || !bytes.Equal(ref, want) {
		t.Errorf("Log_DeviceObjectProperty = % x, %v; want % x", ref, err, want)
	}
	wantUnsigned(t, l, bacnet.LogInterval, 6000)

	for _, cfg := range []TrendLogConfig{
		{},
		{BufferSize: 1, LoggingType: 3},
		{BufferSize: 1, Object: ai, Property: bacnet.PresentValue}, // polled without interval
		{BufferSize: 1, LoggingType: bacnet.LoggingCOV, Object: ai, Property: bacnet.PriorityArray},
	} {
		if _, err := NewTrendLog(2, "Bad", cfg); err == nil {
			t.Errorf("%+v accepted", cfg)
		}
	}
}

// Writing Stop_When_Full TRUE on a full log drops the oldest record and
// disables the log, which is recorded (12.25.12).
func TestTrendLogStopWhenFullWritten(t *testing.T) {
	l := newTestLog(t, TrendLogConfig{BufferSize: 3, Enable: true})
	for i := range 5 {
		if err := l.Append(logT0, UnsignedDatum(uint64(i))); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.GetProperty(bacnet.StopWhenFull).UnmarshalValue([]byte{0x11}); err != nil {
		t.Fatal(err)
	}
	if l.Enabled() {
		t.Error("still enabled")
	}
	got := records(l)
	if len(got) != 3 {
		t.Fatalf("%d records, want 3", len(got))
	}
	for i, want := range [][]byte{{0x49, 0x03}, {0x49, 0x04}, {0x0A, 0x05, 0x80}} { // 2 dropped
		if d, _ := datum(t, got[i]); !bytes.Equal(d, want) {
			t.Errorf("record %d: log-datum % x, want % x", i+1, d, want)
		}
	}
	var ae *AccessError
	if err := l.SetEnable(true); !errors.As(err, &ae) || ae.Code != bacnet.LogBufferFull {
		t.Errorf("enabled when full: %v", err)
	}
}

// statusRecord reports whether record is a log-status record with the
// log-disabled flag disabled.
func statusRecord(record []byte, disabled bool) bool {
	status := byte(0x00)
	if disabled {
		status = 0x80
	}
	return bytes.HasSuffix(record, []byte{0x1E, 0x0A, 0x05, status, 0x1F})
}

// A log acquires records only between Start_Time and Stop_Time, and records
// when logging starts and stops.
func TestTrendLogTimeWindow(t *testing.T) {
	start := time.Now().Add(150 * time.Millisecond)
	l, err := NewTrendLog(1, "Log", TrendLogConfig{
		BufferSize: 10, Enable: true, StartTime: start, StopTime: start.Add(150 * time.Millisecond),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Append(time.Now(), UnsignedDatum(1)); !errors.Is(err, ErrLogDisabled) {
		t.Fatalf("Append before Start_Time: %v", err)
	}
	waitRecords := func(n int) [][]byte {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for {
			l.mu.Lock()
			got := records(l)
			l.mu.Unlock()
			if len(got) >= n {
				return got
			}
			if time.Now().After(deadline) {
				t.Fatalf("%d records, want %d", len(got), n)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	if got := waitRecords(1); !statusRecord(got[0], false) {
		t.Errorf("at Start_Time: % x, want a log-status record, logging", got[0])
	}
	if err := l.Append(time.Now(), UnsignedDatum(2)); err != nil {
		t.Errorf("Append between Start_Time and Stop_Time: %v", err)
	}
	if got := waitRecords(3); !statusRecord(got[2], true) {
		t.Errorf("at Stop_Time: % x, want a log-status record, log-disabled", got[2])
	}
	if err := l.Append(time.Now(), UnsignedDatum(3)); !errors.Is(err, ErrLogDisabled) {
		t.Errorf("Append after Stop_Time: %v", err)
	}
	if !l.Enabled() {
		t.Error("Enable changed by Stop_Time")
	}
}

func TestTrendLogStartStopTimeProperties(t *testing.T) {
	l := newTestLog(t, TrendLogConfig{BufferSize: 10, Enable: true})
	st := l.GetProperty(bacnet.StartTime)
	if b, err := st.MarshalValue(); err != nil || !bytes.Equal(b, unspecifiedDateTime) {
		t.Errorf("Start_Time = % x, %v; want unspecified", b, err)
	}
	t0 := logTimestamp[1 : len(logTimestamp)-1] // logT0, application-tagged
	if err := st.UnmarshalValue(t0); err != nil {
		t.Fatal(err)
	}
	if b, _ := st.MarshalValue(); !bytes.Equal(b, t0) {
		t.Errorf("Start_Time = % x, want % x", b, t0)
	}
	partial := slices.Clone(t0)
	partial[1] = 0xFF // year unspecified
	var ae *AccessError
	if err := st.UnmarshalValue(partial); !errors.As(err, &ae) || ae.Code != bacnet.ValueOutOfRange {
		t.Errorf("partly unspecified: %v", err)
	}
	if err := st.UnmarshalValue([]byte{0x21, 0x01}); !errors.As(err, &ae) || ae.Code != bacnet.InvalidDataType {
		t.Errorf("unsigned written: %v", err)
	}

	// Stop_Time before Start_Time disables logging, which is recorded.
	before := []byte{0xA4, 0x7E, 0x0B, 0x1A, 0x04, 0xB4, 0x0A, 0x1E, 0x0F, 0x19} // the day before logT0
	if err := l.GetProperty(bacnet.StopTime).UnmarshalValue(before); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(logT0, UnsignedDatum(1)); !errors.Is(err, ErrLogDisabled) {
		t.Errorf("Append with Stop_Time before Start_Time: %v", err)
	}
	if got := records(l); len(got) != 1 || !statusRecord(got[0], true) {
		t.Errorf("records % x, want one log-status record, log-disabled", got)
	}
	if err := st.UnmarshalValue(unspecifiedDateTime); err != nil {
		t.Fatal(err)
	}
	if err := l.GetProperty(bacnet.StopTime).UnmarshalValue(unspecifiedDateTime); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(logT0, UnsignedDatum(1)); err != nil {
		t.Errorf("Append with Start_Time and Stop_Time unspecified: %v", err)
	}
}
