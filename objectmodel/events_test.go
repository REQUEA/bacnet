package objectmodel

import (
	"bytes"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/REQUEA/bacnet"
)

// eventFixture is a device with a Notification Class (instance 5: priorities
// 10, 20, 30, to-offnormal to be acknowledged, one recipient) whose event
// notifications go to a channel.
type eventFixture struct {
	db     *ObjectDatabase
	dev    *Device
	nc     *NotificationClassObject
	events chan *EventNotification
}

func newEventFixture(t *testing.T) *eventFixture {
	t.Helper()
	dev := NewDevice(NewDeviceObject(
		bacnet.BACnetObjectIdentifier(uint32(bacnet.BacnetDevice)<<22|1),
		"Dev", bacnet.DeviceStatusOperational, "V", 1, "M", "1", "1",
		nil, nil, 1476, bacnet.SegmentationSupportNone, 3000, 3, 0, 1,
	))
	db := NewObjectDatabase(&RemoteDeviceCache{})
	if err := db.AddDevice(dev); err != nil {
		t.Fatal(err)
	}
	f := &eventFixture{db: db, dev: dev, events: make(chan *EventNotification, 16)}
	db.SetEventSink(func(_ Object, n *EventNotification) {
		if n != nil {
			f.events <- n
		}
	})
	f.nc = NewNotificationClass(5, "Alarms", [3]uint8{10, 20, 30}, [3]bool{true, false, false})
	recipient := uint32(9)
	d := AllWeek()
	d.Device = &recipient
	if err := f.nc.AddRecipient(d); err != nil {
		t.Fatal(err)
	}
	f.add(t, f.nc)
	return f
}

func (f *eventFixture) add(t *testing.T, obj Object) {
	t.Helper()
	if err := f.db.AddObject(f.dev, obj); err != nil {
		t.Fatal(err)
	}
}

// next returns the next notification, failing after a second.
func (f *eventFixture) next(t *testing.T) *EventNotification {
	t.Helper()
	select {
	case n := <-f.events:
		return n
	case <-time.After(time.Second):
		t.Fatal("no event notification")
		return nil
	}
}

func (f *eventFixture) none(t *testing.T) {
	t.Helper()
	select {
	case n := <-f.events:
		t.Fatalf("unexpected notification %+v", n)
	case <-time.After(50 * time.Millisecond):
	}
}

func setAnalog(ai *AnalogInputObject, v float32) {
	ai.SetPresentValue(v)
	ai.PropertyChanged(bacnet.PresentValue)
}

func eventState(t *testing.T, obj Object) bacnet.BACnetEventState {
	t.Helper()
	b, err := obj.GetProperty(bacnet.EventState).MarshalValue()
	if err != nil || len(b) != 2 {
		t.Fatalf("Event_State = % x, %v", b, err)
	}
	return bacnet.BACnetEventState(b[1])
}

func analogConfig() EventConfig {
	return EventConfig{
		NotificationClass: 5, EventEnable: [3]bool{true, true, true}, NotifyType: bacnet.NotifyAlarm,
		HighLimit: 30, LowLimit: 10, Deadband: 2, HighLimitEnable: true, LowLimitEnable: true,
	}
}

func TestOutOfRange(t *testing.T) {
	f := newEventFixture(t)
	ai := NewAnalogInputObject(1, "Temperature", bacnet.DegreesCelsius)
	ai.SetPresentValue(20) // within the limits
	if err := EnableIntrinsicReporting(ai, analogConfig()); err != nil {
		t.Fatal(err)
	}
	f.add(t, ai)
	setAnalog(ai, 25)
	f.none(t)
	if b, _ := ai.GetProperty(bacnet.EventTimeStamps).MarshalValue(); !bytes.Equal(b[:2], []byte{0x2E, 0xA4}) || b[2] != 0xFF {
		t.Errorf("Event_Time_Stamps = % x before any transition", b)
	}

	setAnalog(ai, 31)
	n := f.next(t)
	if n.FromState != bacnet.EventStateNormal || n.ToState != bacnet.EventStateHighLimit ||
		n.EventType != bacnet.EventTypeOutOfRange || !n.AckRequired || n.Priority != 10 ||
		n.NotificationClass != 5 || n.ObjectType != bacnet.AnalogInput || n.Instance != 1 || len(n.Recipients) != 1 {
		t.Errorf("notification %+v", n)
	}
	want := []byte{
		0x5E,
		0x0C, 0x41, 0xF8, 0, 0, // exceeding value 31
		0x1A, 0x04, 0x80, // status flags: in alarm
		0x2C, 0x40, 0x00, 0, 0, // deadband 2
		0x3C, 0x41, 0xF0, 0, 0, // exceeded limit 30
		0x5F,
	}
	if !bytes.Equal(n.Values, want) {
		t.Errorf("event values % x, want % x", n.Values, want)
	}
	if s := eventState(t, ai); s != bacnet.EventStateHighLimit {
		t.Errorf("Event_State %v", s)
	}
	if !ai.StatusFlag(bacnet.StatusFlagInAlarm) {
		t.Error("IN_ALARM not set")
	}
	if b, _ := ai.GetProperty(bacnet.AckedTransitions).MarshalValue(); !bytes.Equal(b, []byte{0x82, 0x05, 0x60}) {
		t.Errorf("Acked_Transitions = % x, want to-offnormal not acknowledged", b)
	}

	setAnalog(ai, 29) // within the deadband
	f.none(t)
	setAnalog(ai, 27)
	n = f.next(t)
	if n.ToState != bacnet.EventStateNormal || n.AckRequired || n.Priority != 30 {
		t.Errorf("return to normal %+v", n)
	}
	if ai.StatusFlag(bacnet.StatusFlagInAlarm) {
		t.Error("IN_ALARM still set")
	}
	setAnalog(ai, 5)
	if n = f.next(t); n.ToState != bacnet.EventStateLowLimit {
		t.Errorf("low limit %+v", n)
	}
	if !bytes.Equal(n.Values[len(n.Values)-6:], []byte{0x3C, 0x41, 0x20, 0, 0, 0x5F}) {
		t.Errorf("exceeded limit of % x, want 10", n.Values)
	}

	// Acknowledgment of the low limit.
	summaries := f.dev.EventSummaries()
	if len(summaries) != 1 || summaries[0].EventState != bacnet.EventStateLowLimit ||
		summaries[0].AckedTransitions != [3]bool{false, true, true} || summaries[0].EventPriorities != [3]uint8{10, 20, 30} {
		t.Fatalf("summaries %+v", summaries)
	}
	stamp := summaries[0].EventTimeStamps[bacnet.TransitionToOffnormal]
	same := func(t time.Time) bool { return t.Equal(stamp) }
	var ae *AccessError
	if _, err := Acknowledge(ai, bacnet.EventStateLowLimit, func(time.Time) bool { return false }, time.Now()); !errors.As(err, &ae) || ae.Code != bacnet.InvalidTimeStamp {
		t.Errorf("wrong time stamp: %v", err)
	}
	if _, err := Acknowledge(ai, bacnet.EventStateHighLimit, same, time.Now()); !errors.As(err, &ae) || ae.Code != bacnet.InvalidEventState {
		t.Errorf("wrong state: %v", err)
	}
	// OFFNORMAL acknowledges any off-normal state; the notification has the
	// transition's To State and the time of the acknowledgment.
	at := stamp.Add(time.Minute)
	ack, err := Acknowledge(ai, bacnet.EventStateOffnormal, same, at)
	if err != nil || ack == nil || ack.NotifyType != bacnet.NotifyAckNotification || ack.ToState != bacnet.EventStateLowLimit ||
		ack.EventType != bacnet.EventTypeOutOfRange || !ack.TimeStamp.Equal(at) || len(ack.Recipients) != 1 {
		t.Fatalf("ack notification %+v, %v", ack, err)
	}
	if again, err := Acknowledge(ai, bacnet.EventStateLowLimit, same, at.Add(time.Second)); err != nil || again == nil ||
		again.ToState != bacnet.EventStateLowLimit || !again.TimeStamp.Equal(at.Add(time.Second)) {
		t.Errorf("acknowledged twice: %+v, %v", again, err)
	}
	if s := f.dev.EventSummaries(); len(s) != 1 || s[0].AckedTransitions != [3]bool{true, true, true} {
		t.Errorf("summaries after the acknowledgment %+v", s)
	}
	setAnalog(ai, 20)
	f.next(t)
	if s := f.dev.EventSummaries(); len(s) != 0 {
		t.Errorf("summaries when normal and acknowledged %+v", s)
	}

	// Limits are writable, and evaluated again.
	if err := ai.GetProperty(bacnet.HighLimit).UnmarshalValue([]byte{0x44, 0x41, 0x80, 0, 0}); err != nil { // 16
		t.Fatal(err)
	}
	if n = f.next(t); n.ToState != bacnet.EventStateHighLimit {
		t.Errorf("after lowering High_Limit: %+v", n)
	}
	if err := ai.GetProperty(bacnet.Deadband).UnmarshalValue([]byte{0x44, 0xBF, 0x80, 0, 0}); !errors.As(err, &ae) || ae.Code != bacnet.ValueOutOfRange {
		t.Errorf("negative deadband written: %v", err)
	}
}

func TestEventFault(t *testing.T) {
	f := newEventFixture(t)
	ai := NewAnalogInputObject(1, "Temperature", bacnet.DegreesCelsius)
	ai.SetPresentValue(20) // within the limits
	if err := EnableIntrinsicReporting(ai, analogConfig()); err != nil {
		t.Fatal(err)
	}
	f.add(t, ai)
	ai.SetPresentValue(40)
	ai.SetReliability(bacnet.ReliabilityCommunicationFailure)
	n := f.next(t)
	if n.ToState != bacnet.EventStateFault || n.EventType != bacnet.EventTypeChangeOfReliability || n.Priority != 20 {
		t.Fatalf("fault %+v", n)
	}
	want := []byte{
		0xFE, 0x13, // [19]
		0x09, 0x0C, // reliability: communication failure
		0x1A, 0x04, 0xC0, // in alarm, fault
		0x2E, 0x09, 0x55, 0x2E, 0x44, 0x42, 0x20, 0, 0, 0x2F, 0x2F, // Present_Value 40
		0xFF, 0x13,
	}
	if !bytes.Equal(n.Values, want) {
		t.Errorf("event values % x, want % x", n.Values, want)
	}
	// Back to normal, then high limit: Present_Value is 40.
	ai.SetReliability(bacnet.ReliabilityNoFaultDetected)
	if n = f.next(t); n.FromState != bacnet.EventStateFault || n.ToState != bacnet.EventStateNormal ||
		n.EventType != bacnet.EventTypeChangeOfReliability {
		t.Errorf("end of fault %+v", n)
	}
	if n = f.next(t); n.ToState != bacnet.EventStateHighLimit || n.EventType != bacnet.EventTypeOutOfRange {
		t.Errorf("after the fault %+v", n)
	}
}

func TestEventTimeDelay(t *testing.T) {
	f := newEventFixture(t)
	ai := NewAnalogInputObject(1, "Temperature", bacnet.DegreesCelsius)
	ai.SetPresentValue(20) // within the limits
	cfg := analogConfig()
	cfg.TimeDelay = 5
	if err := EnableIntrinsicReporting(ai, cfg); err != nil {
		t.Fatal(err)
	}
	ai.reporter().unit = 20 * time.Millisecond
	f.add(t, ai)

	// Back in range before the delay: no transition.
	setAnalog(ai, 35)
	time.Sleep(40 * time.Millisecond)
	setAnalog(ai, 20)
	f.none(t)
	time.Sleep(100 * time.Millisecond)
	f.none(t)

	start := time.Now()
	setAnalog(ai, 35)
	n := f.next(t)
	if n.ToState != bacnet.EventStateHighLimit || time.Since(start) < 100*time.Millisecond {
		t.Errorf("%v after %v", n.ToState, time.Since(start))
	}
}

func TestChangeOfState(t *testing.T) {
	f := newEventFixture(t)
	bv := NewBinaryValueObject(1, "Door")
	if err := EnableIntrinsicReporting(bv, EventConfig{
		NotificationClass: 5, EventEnable: [3]bool{true, true, true}, AlarmValues: []uint32{1},
	}); err != nil {
		t.Fatal(err)
	}
	f.add(t, bv)
	if err := bv.GetProperty(bacnet.PresentValue).UnmarshalValue([]byte{0x91, 0x01}); err != nil {
		t.Fatal(err)
	}
	bv.PropertyChanged(bacnet.PresentValue)
	n := f.next(t)
	want := []byte{0x1E, 0x0E, 0x19, 0x01, 0x0F, 0x1A, 0x04, 0x80, 0x1F}
	if n.ToState != bacnet.EventStateOffnormal || n.EventType != bacnet.EventTypeChangeOfState || !bytes.Equal(n.Values, want) {
		t.Errorf("binary %+v, values % x, want % x", n, n.Values, want)
	}

	msv := NewMultiStateValueObject(1, "Mode", []string{"Stopped", "Slow", "Fast", "Fault"})
	if err := EnableIntrinsicReporting(msv, EventConfig{
		NotificationClass: 5, EventEnable: [3]bool{true, true, true}, AlarmValues: []uint32{3, 4},
	}); err != nil {
		t.Fatal(err)
	}
	f.add(t, msv)
	for _, v := range []byte{3, 4} { // offnormal, then offnormal with another value
		if err := msv.GetProperty(bacnet.PresentValue).UnmarshalValue([]byte{0x21, v}); err != nil {
			t.Fatal(err)
		}
		msv.PropertyChanged(bacnet.PresentValue)
		n = f.next(t)
		if n.ToState != bacnet.EventStateOffnormal || !bytes.Equal(n.Values[:5], []byte{0x1E, 0x0E, 0xB9, v, 0x0F}) {
			t.Errorf("multi-state %d: %+v, values % x", v, n, n.Values)
		}
	}
	if b, _ := msv.GetProperty(bacnet.AlarmValues).MarshalValue(); !bytes.Equal(b, []byte{0x21, 0x03, 0x21, 0x04}) {
		t.Errorf("Alarm_Values = % x", b)
	}
	if err := msv.GetProperty(bacnet.AlarmValues).UnmarshalValue([]byte{0x21, 0x02}); err != nil {
		t.Fatal(err)
	}
	if n = f.next(t); n.ToState != bacnet.EventStateNormal {
		t.Errorf("after Alarm_Values written: %+v", n)
	}
}

func TestEventDetectionAndEnable(t *testing.T) {
	f := newEventFixture(t)
	ai := NewAnalogInputObject(1, "Temperature", bacnet.DegreesCelsius)
	ai.SetPresentValue(20) // within the limits
	cfg := analogConfig()
	cfg.EventEnable = [3]bool{true, false, false}
	if err := EnableIntrinsicReporting(ai, cfg); err != nil {
		t.Fatal(err)
	}
	f.add(t, ai)
	if err := ai.GetProperty(bacnet.EventDetectionEnable).UnmarshalValue([]byte{0x10}); err != nil {
		t.Fatal(err)
	}
	setAnalog(ai, 50)
	f.none(t)
	if s := eventState(t, ai); s != bacnet.EventStateNormal {
		t.Errorf("Event_State %v with detection disabled", s)
	}
	if err := ai.GetProperty(bacnet.EventDetectionEnable).UnmarshalValue([]byte{0x11}); err != nil {
		t.Fatal(err)
	}
	f.next(t)
	setAnalog(ai, 20) // to-normal: not enabled
	f.none(t)
	if s := eventState(t, ai); s != bacnet.EventStateNormal {
		t.Errorf("Event_State %v", s)
	}
}

func TestEventProperties(t *testing.T) {
	ai := NewAnalogInputObject(1, "Temperature", bacnet.DegreesCelsius)
	ai.SetPresentValue(20) // within the limits
	if err := EnableIntrinsicReporting(ai, analogConfig()); err != nil {
		t.Fatal(err)
	}
	for _, id := range []bacnet.PropertyIdentifier{
		bacnet.EventState, bacnet.EventDetectionEnable, bacnet.NotificationClassProp, bacnet.EventEnable,
		bacnet.AckedTransitions, bacnet.NotifyType, bacnet.TimeDelay, bacnet.EventTimeStamps,
		bacnet.HighLimit, bacnet.LowLimit, bacnet.Deadband, bacnet.LimitEnable,
	} {
		if !slices.Contains(ai.AllPropertyIdentifiers(), id) {
			t.Errorf("no %v", id)
		}
	}
	unspecified := []byte{0x2E, 0xA4, 0xFF, 0xFF, 0xFF, 0xFF, 0xB4, 0xFF, 0xFF, 0xFF, 0xFF, 0x2F}
	ts := ai.GetProperty(bacnet.EventTimeStamps)
	if b, _ := ts.MarshalValue(); !bytes.Equal(b, slices.Concat(unspecified, unspecified, unspecified)) {
		t.Errorf("Event_Time_Stamps = % x", b)
	}
	if e, err := ts.(ArrayProperty).GetAt(2); err != nil {
		t.Error(err)
	} else if b, _ := e.MarshalPrimitive(); !bytes.Equal(b, unspecified) {
		t.Errorf("Event_Time_Stamps[2] = % x", b)
	}
	if b, _ := ai.GetProperty(bacnet.LimitEnable).MarshalValue(); !bytes.Equal(b, []byte{0x82, 0x06, 0xC0}) {
		t.Errorf("Limit_Enable = % x", b)
	}
	if err := EnableIntrinsicReporting(ai, analogConfig()); err == nil {
		t.Error("enabled twice")
	}
	for _, c := range []struct {
		obj Object
		cfg EventConfig
	}{
		{NewCharacterStringValueObject(1, "S", ""), EventConfig{}},
		{NewBinaryValueObject(2, "B"), EventConfig{AlarmValues: []uint32{2}}},
		{NewMultiStateValueObject(2, "M", []string{"a"}), EventConfig{}},
		{NewAnalogValueObject(2, "A", bacnet.NoUnits), EventConfig{Deadband: -1}},
	} {
		if err := EnableIntrinsicReporting(c.obj, c.cfg); err == nil {
			t.Errorf("%T %+v accepted", c.obj, c.cfg)
		}
	}
}

func TestNotificationClassRecipients(t *testing.T) {
	nc := NewNotificationClass(1, "NC", [3]uint8{1, 2, 3}, [3]bool{})
	weekday := AllWeek()
	weekday.ValidDays = [7]bool{true, true, true, true, true, false, false}
	weekday.FromTime, weekday.ToTime = TimeOfDay{8, 0, 0, 0}, TimeOfDay{18, 0, 0, 0}
	weekday.Transitions = [3]bool{true, false, false}
	device := uint32(77)
	weekday.Device = &device
	mac := bacnet.AbstractMAC{10, 0, 0, 5, 0xBA, 0xC0}
	always := AllWeek()
	always.Address = &bacnet.BACnetAddress{Network: 12, Mac: &mac}
	always.ProcessID, always.Confirmed = 4, true
	for _, d := range []Destination{weekday, always} {
		if err := nc.AddRecipient(d); err != nil {
			t.Fatal(err)
		}
	}
	if err := nc.AddRecipient(AllWeek()); err == nil {
		t.Error("destination without recipient accepted")
	}

	friday := time.Date(2026, 11, 27, 9, 0, 0, 0, time.Local)
	for _, c := range []struct {
		at   time.Time
		tr   bacnet.EventTransition
		want int
	}{
		{friday, bacnet.TransitionToOffnormal, 2},
		{friday, bacnet.TransitionToNormal, 1},
		{friday.Add(10 * time.Hour), bacnet.TransitionToOffnormal, 1},
		{friday.Add(24 * time.Hour), bacnet.TransitionToOffnormal, 1}, // Saturday
	} {
		if _, _, to := nc.route(c.at, c.tr); len(to) != c.want {
			t.Errorf("%v transition %d: %d recipients, want %d", c.at, c.tr, len(to), c.want)
		}
	}

	// Recipient_List as encoded, and written back.
	rl := nc.GetProperty(bacnet.RecipientList)
	b, err := rl.MarshalValue()
	if err != nil {
		t.Fatal(err)
	}
	wantFirst := []byte{
		0x82, 0x01, 0xF8, // Monday to Friday
		0xB4, 8, 0, 0, 0, 0xB4, 18, 0, 0, 0,
		0x0C, 0x02, 0x00, 0x00, 0x4D, // device 77
		0x21, 0x00, 0x10, // process 0, unconfirmed
		0x82, 0x05, 0x80, // to-offnormal
	}
	if !bytes.HasPrefix(b, wantFirst) {
		t.Errorf("Recipient_List = % x, want it to start with % x", b, wantFirst)
	}
	if !bytes.Contains(b, []byte{0x1E, 0x21, 0x0C, 0x65, 0x06, 10, 0, 0, 5, 0xBA, 0xC0, 0x1F, 0x21, 0x04, 0x11}) {
		t.Errorf("Recipient_List = % x: address recipient", b)
	}
	other := NewNotificationClass(2, "Copy", [3]uint8{}, [3]bool{})
	if err := other.GetProperty(bacnet.RecipientList).UnmarshalValue(b); err != nil {
		t.Fatal(err)
	}
	if back, _ := other.GetProperty(bacnet.RecipientList).MarshalValue(); !bytes.Equal(back, b) {
		t.Errorf("written back as % x", back)
	}
	if err := other.GetProperty(bacnet.RecipientList).UnmarshalValue(b[:10]); err == nil {
		t.Error("truncated list accepted")
	}
}

// A Binary Output whose Feedback_Value differs from Present_Value is
// OFFNORMAL (COMMAND_FAILURE), and NORMAL again once they agree.
func TestCommandFailure(t *testing.T) {
	f := newEventFixture(t)
	bo := NewBinaryOutputObject(1, "Fan", bacnet.BinaryInactive)
	if err := EnableIntrinsicReporting(bo, EventConfig{NotificationClass: 5, EventEnable: [3]bool{true, true, true}}); err != nil {
		t.Fatal(err)
	}
	if b, err := bo.GetProperty(bacnet.FeedbackValue).MarshalValue(); err != nil || !bytes.Equal(b, []byte{0x91, 0x00}) {
		t.Fatalf("initial Feedback_Value % x, %v; want Present_Value", b, err)
	}
	f.add(t, bo)
	f.none(t)

	if err := bo.Command(bacnet.BinaryActive, 8); err != nil {
		t.Fatal(err)
	}
	bo.PropertyChanged(bacnet.PresentValue)
	n := f.next(t)
	want := []byte{
		0x3E,
		0x0E, 0x91, 0x01, 0x0F, // command-value: active
		0x1A, 0x04, 0x80, // in alarm
		0x2E, 0x91, 0x00, 0x2F, // feedback-value: inactive
		0x3F,
	}
	if n.ToState != bacnet.EventStateOffnormal || n.EventType != bacnet.EventTypeCommandFailure || !bytes.Equal(n.Values, want) {
		t.Errorf("command failure %+v, values % x, want % x", n, n.Values, want)
	}
	if err := bo.SetFeedbackValue(bacnet.BinaryActive); err != nil {
		t.Fatal(err)
	}
	if n = f.next(t); n.ToState != bacnet.EventStateNormal || n.EventType != bacnet.EventTypeCommandFailure {
		t.Errorf("feedback following the command %+v", n)
	}
	if err := bo.SetFeedbackValue(2); err == nil {
		t.Error("Feedback_Value 2 accepted")
	}

	// A fault reports Present_Value and Feedback_Value (Table 13-5).
	bo.SetReliability(bacnet.ReliabilityNoOutput)
	n = f.next(t)
	values := []byte{
		0x2E, 0x09, 0x55, 0x2E, 0x91, 0x01, 0x2F, // Present_Value active
		0x09, 0x28, 0x2E, 0x91, 0x01, 0x2F, // Feedback_Value active
		0x2F, 0xFF, 0x13,
	}
	if n.ToState != bacnet.EventStateFault || !bytes.HasSuffix(n.Values, values) {
		t.Errorf("fault %+v, values % x", n, n.Values)
	}
}

func TestCommandFailureMultiState(t *testing.T) {
	f := newEventFixture(t)
	mo := NewMultiStateOutputObject(1, "Speed", []string{"Stopped", "Slow", "Fast"}, 1)
	if err := EnableIntrinsicReporting(mo, EventConfig{NotificationClass: 5, EventEnable: [3]bool{true, true, true}}); err != nil {
		t.Fatal(err)
	}
	f.add(t, mo)
	if err := mo.SetFeedbackValue(3); err != nil {
		t.Fatal(err)
	}
	n := f.next(t)
	want := []byte{0x3E, 0x0E, 0x21, 0x01, 0x0F, 0x1A, 0x04, 0x80, 0x2E, 0x21, 0x03, 0x2F, 0x3F}
	if n.ToState != bacnet.EventStateOffnormal || !bytes.Equal(n.Values, want) {
		t.Errorf("multi-state command failure %+v, values % x, want % x", n, n.Values, want)
	}
	if err := mo.SetFeedbackValue(4); err == nil {
		t.Error("Feedback_Value 4 of 3 states accepted")
	}
	if err := mo.Command(3, 8); err != nil {
		t.Fatal(err)
	}
	mo.PropertyChanged(bacnet.PresentValue)
	if n = f.next(t); n.ToState != bacnet.EventStateNormal {
		t.Errorf("command following the feedback %+v", n)
	}
}

// A value already offnormal when the object joins the device, or before the
// database has an event sink, is notified once both are there.
func TestEventBeforeJoining(t *testing.T) {
	f := newEventFixture(t)
	ai := NewAnalogInputObject(1, "Temperature", bacnet.DegreesCelsius)
	ai.SetPresentValue(40) // above the high limit
	if err := EnableIntrinsicReporting(ai, analogConfig()); err != nil {
		t.Fatal(err)
	}
	if b, _ := ai.GetProperty(bacnet.EventState).MarshalValue(); !bytes.Equal(b, []byte{0x91, 0x00}) {
		t.Errorf("Event_State before joining a device = % x, want NORMAL", b)
	}
	f.add(t, ai)
	if n := f.next(t); n.ToState != bacnet.EventStateHighLimit || len(n.Recipients) != 1 || !n.AckRequired {
		t.Errorf("after joining %+v", n)
	}

	// A device whose database gets its sink after the object.
	dev := NewDevice(NewDeviceObject(
		bacnet.BACnetObjectIdentifier(uint32(bacnet.BacnetDevice)<<22|2),
		"Dev2", bacnet.DeviceStatusOperational, "V", 1, "M", "1", "1",
		nil, nil, 1476, bacnet.SegmentationSupportNone, 3000, 3, 0, 1,
	))
	db := NewObjectDatabase(&RemoteDeviceCache{})
	if err := db.AddDevice(dev); err != nil {
		t.Fatal(err)
	}
	nc := NewNotificationClass(5, "Alarms", [3]uint8{10, 20, 30}, [3]bool{true, false, false})
	bv := NewBinaryValueObject(1, "Door")
	if err := bv.SetPresentValue(bacnet.BinaryActive); err != nil {
		t.Fatal(err)
	}
	if err := EnableIntrinsicReporting(bv, EventConfig{
		NotificationClass: 5, EventEnable: [3]bool{true, true, true}, AlarmValues: []uint32{1},
	}); err != nil {
		t.Fatal(err)
	}
	for _, obj := range []Object{nc, bv} {
		if err := db.AddObject(dev, obj); err != nil {
			t.Fatal(err)
		}
	}
	events := make(chan *EventNotification, 4)
	db.SetEventSink(func(_ Object, n *EventNotification) {
		if n != nil {
			events <- n
		}
	})
	select {
	case n := <-events:
		if n.ToState != bacnet.EventStateOffnormal || !n.AckRequired {
			t.Errorf("after the sink was set %+v", n)
		}
	case <-time.After(time.Second):
		t.Fatal("no notification once the sink is set")
	}
}
