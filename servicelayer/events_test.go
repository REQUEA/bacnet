package servicelayer

import (
	"errors"
	"testing"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/objectmodel"
)

// The server device reports an alarm of an Analog Input to the client, which
// reads it with GetEventInformation and acknowledges it.
func TestEventsThroughServices(t *testing.T) {
	client, server, serverAddr := makeLoopbackPair(t)
	server.RegisterEventServices()
	received := make(chan EventNotificationRequest, 8)
	client.SetEventNotificationCallback(func(n EventNotificationRequest) { received <- n })
	next := func() EventNotificationRequest {
		t.Helper()
		select {
		case n := <-received:
			return n
		case <-time.After(2 * time.Second):
			t.Fatal("no event notification")
			return EventNotificationRequest{}
		}
	}

	nc := objectmodel.NewNotificationClass(5, "Alarms", [3]uint8{10, 20, 30}, [3]bool{true, true, false})
	d := objectmodel.AllWeek()
	d.Address = &bacnet.BACnetAddress{Network: 0, Mac: &testMAC{addr: []byte{10, 0, 0, 1, 0xBA, 0xC0}}} // the client
	d.ProcessID, d.Confirmed = 7, true
	if err := nc.AddRecipient(d); err != nil {
		t.Fatal(err)
	}
	if err := server.AddObject(server.Device(), nc); err != nil {
		t.Fatal(err)
	}
	ai := objectmodel.NewAnalogInputObject(1, "Temperature", bacnet.DegreesCelsius)
	ai.SetPresentValue(20)
	if err := objectmodel.EnableIntrinsicReporting(ai, objectmodel.EventConfig{
		NotificationClass: 5, EventEnable: [3]bool{true, true, true},
		HighLimit: 30, LowLimit: 10, Deadband: 1, HighLimitEnable: true, LowLimitEnable: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := server.AddObject(server.Device(), ai); err != nil {
		t.Fatal(err)
	}

	ai.SetPresentValue(35)
	server.CheckAndNotifyCOV(ai, bacnet.PresentValue)
	n := next()
	stamp, ok := n.TimeStamp.Time()
	if !n.Confirmed || n.ProcessID != 7 || n.InitiatingDevice != 1000 || n.ObjectType != bacnet.AnalogInput ||
		n.Instance != 1 || n.NotificationClass != 5 || n.Priority != 10 || n.EventType != bacnet.EventTypeOutOfRange ||
		n.NotifyType != bacnet.NotifyAlarm || !n.AckRequired || n.FromState != bacnet.EventStateNormal ||
		n.ToState != bacnet.EventStateHighLimit || len(n.EventValues) == 0 || !ok || time.Since(stamp) > time.Minute {
		t.Fatalf("notification %+v", n)
	}

	ctx, cancel := reqCtx(t)
	defer cancel()
	summaries, more, err := client.GetEventInformation(ctx, serverAddr, nil)
	if err != nil || more || len(summaries) != 1 {
		t.Fatalf("GetEventInformation = %+v, %v, %v", summaries, more, err)
	}
	s := summaries[0]
	if s.ObjectType != bacnet.AnalogInput || s.Instance != 1 || s.EventState != bacnet.EventStateHighLimit ||
		s.AckedTransitions != [3]bool{false, true, true} || s.EventPriorities != [3]uint32{10, 20, 30} ||
		s.EventEnable != [3]bool{true, true, true} || s.NotifyType != bacnet.NotifyAlarm {
		t.Errorf("summary %+v", s)
	}
	if string(s.EventTimeStamps[0]) != string(n.TimeStamp) {
		t.Errorf("time stamp % x, notified % x", s.EventTimeStamps[0], n.TimeStamp)
	}

	// A wrong time stamp, then the right one.
	err = client.AcknowledgeAlarm(ctx, serverAddr, 1, bacnet.AnalogInput, 1, bacnet.EventStateHighLimit,
		NewTimeStamp(stamp.Add(-time.Hour)), "operator")
	var e *ErrorResponse
	if !errors.As(err, &e) || e.Code != bacnet.InvalidTimeStamp {
		t.Errorf("acknowledgment with a wrong time stamp: %v", err)
	}
	if err := client.AcknowledgeAlarm(ctx, serverAddr, 1, bacnet.AnalogInput, 1, bacnet.EventStateHighLimit,
		n.TimeStamp, "operator"); err != nil {
		t.Fatal(err)
	}
	ack := next()
	if ack.NotifyType != bacnet.NotifyAckNotification || ack.ToState != bacnet.EventStateHighLimit ||
		ack.EventType != bacnet.EventTypeOutOfRange || len(ack.EventValues) != 0 {
		t.Errorf("ack notification %+v", ack)
	}
	if at, ok := ack.TimeStamp.Time(); !ok || at.Before(stamp) || time.Since(at) > time.Minute {
		t.Errorf("ack notification time stamp % x, transition at %v", ack.TimeStamp, stamp)
	}
	// Acknowledged again, with OFFNORMAL: notified again, with the To State
	// of the transition.
	if err := client.AcknowledgeAlarm(ctx, serverAddr, 1, bacnet.AnalogInput, 1, bacnet.EventStateOffnormal,
		n.TimeStamp, "operator"); err != nil {
		t.Fatal(err)
	}
	if ack = next(); ack.NotifyType != bacnet.NotifyAckNotification || ack.ToState != bacnet.EventStateHighLimit {
		t.Errorf("second ack notification %+v", ack)
	}

	ai.SetPresentValue(20)
	server.CheckAndNotifyCOV(ai, bacnet.PresentValue)
	if n = next(); n.ToState != bacnet.EventStateNormal || n.AckRequired {
		t.Errorf("return to normal %+v", n)
	}
	if summaries, _, err = client.GetEventInformation(ctx, serverAddr, nil); err != nil || len(summaries) != 0 {
		t.Errorf("GetEventInformation when normal and acknowledged = %+v, %v", summaries, err)
	}
	if err := client.AcknowledgeAlarm(ctx, serverAddr, 1, bacnet.AnalogInput, 9, bacnet.EventStateHighLimit,
		n.TimeStamp, "operator"); !errors.As(err, &e) || e.Code != bacnet.UnknownObject {
		t.Errorf("acknowledgment of an unknown object: %v", err)
	}
}

// GetEventInformation lists at most maxEventSummaries objects, then the
// following ones when asked after the last.
func TestGetEventInformationMoreEvents(t *testing.T) {
	client, server, serverAddr := makeLoopbackPair(t)
	server.RegisterEventServices()
	const count = maxEventSummaries + 3
	for i := range count {
		bv := objectmodel.NewBinaryValueObject(uint32(i+1), "Door "+string(rune('A'+i)))
		if err := bv.GetProperty(bacnet.PresentValue).UnmarshalValue([]byte{0x91, 0x01}); err != nil {
			t.Fatal(err)
		}
		if err := objectmodel.EnableIntrinsicReporting(bv, objectmodel.EventConfig{AlarmValues: []uint32{1}}); err != nil {
			t.Fatal(err)
		}
		if err := server.AddObject(server.Device(), bv); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := reqCtx(t)
	defer cancel()
	first, more, err := client.GetEventInformation(ctx, serverAddr, nil)
	if err != nil || !more || len(first) != maxEventSummaries {
		t.Fatalf("first part: %d, more %v, %v", len(first), more, err)
	}
	last := first[len(first)-1]
	after := bacnet.BACnetObjectIdentifier(uint32(last.ObjectType)<<22 | last.Instance)
	rest, more, err := client.GetEventInformation(ctx, serverAddr, &after)
	if err != nil || more || len(rest) != 3 || rest[0].Instance != maxEventSummaries+1 {
		t.Fatalf("second part: %+v, more %v, %v", rest, more, err)
	}
	if rest[0].EventState != bacnet.EventStateOffnormal {
		t.Errorf("state %v", rest[0].EventState)
	}
}
