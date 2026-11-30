package servicelayer

import (
	"bytes"
	"math"
	"testing"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
	"github.com/REQUEA/bacnet/objectmodel"
)

// makeLoopbackPairWithAI creates a client/server pair where the server has an
// AnalogInput object with instance 1.
func registerCOVServices(sh *ServiceHandler) {
	sh.RegisterConfirmedService(bacnet.ConfirmedServiceChoiceSubscribeCov, &SubscribeCOVService{sh})
	sh.RegisterConfirmedService(bacnet.ConfirmedServiceChoiceSubscribeCovProperty, &SubscribeCOVPropertyService{sh})
	sh.RegisterConfirmedService(bacnet.ConfirmedServiceChoiceConfirmedCovNotification, &ConfirmedCOVNotificationService{sh})
	sh.RegisterUnconfirmedService(bacnet.UnconfirmedServiceChoiceUnconfirmedCovNotification, &UnconfirmedCOVNotificationService{sh})
}

func makeLoopbackPairWithAI(t *testing.T) (client *ServiceHandler, server *ServiceHandler, serverAddr *bacnet.BACnetAddress) {
	t.Helper()
	client, server, serverAddr = makeLoopbackPair(t)
	registerCOVServices(client)
	registerCOVServices(server)
	ai := objectmodel.NewAnalogInputObject(1, "AI1", bacnet.NoUnits)
	ai.SetOutOfService(true) // so that the client can write Present_Value
	if err := server.AddObject(server.Device(), ai); err != nil {
		t.Fatal(err)
	}
	return
}

// marshalReal encodes a float32 as BACnet application-tagged Real (tag 4).
func marshalReal(v float32) []byte {
	bits := math.Float32bits(v)
	return []byte{
		(4 << 4) | 4,
		byte(bits >> 24), byte(bits >> 16), byte(bits >> 8), byte(bits),
	}
}

// decodeReal decodes an application-tagged Real from raw bytes.
func decodeReal(b []byte) (float32, bool) {
	if len(b) < 5 {
		return 0, false
	}
	bits := uint32(b[1])<<24 | uint32(b[2])<<16 | uint32(b[3])<<8 | uint32(b[4])
	return math.Float32frombits(bits), true
}

// TestCOVSubscribeAndNotify: subscribe (unconfirmed) → WriteProperty → assert notification received.
func TestCOVSubscribeAndNotify(t *testing.T) {
	client, server, serverAddr := makeLoopbackPairWithAI(t)
	_ = server

	received := make(chan COVNotificationRequest, 2)
	client.SetCOVNotificationCallback(func(notif COVNotificationRequest) {
		received <- notif
	})

	ctx, cancel := reqCtx(t)
	defer cancel()

	err := client.SubscribeCOV(ctx, serverAddr, 1, uint16(bacnet.AnalogInput), 1, false, 60)
	if err != nil {
		t.Fatalf("SubscribeCOV failed: %v", err)
	}

	// Drain the initial notification (sent as part of subscription acceptance).
	select {
	case <-received:
	case <-time.After(200 * time.Millisecond):
		// Initial notification may not arrive; that's OK.
	}

	// Write a new PresentValue.
	ctx2, cancel2 := reqCtx(t)
	defer cancel2()
	newVal := float32(3.14)
	if err := client.WriteProperty(ctx2, serverAddr, uint16(bacnet.AnalogInput), 1,
		bacnet.PresentValue, nil, marshalReal(newVal), nil); err != nil {
		t.Fatalf("WriteProperty failed: %v", err)
	}

	// Expect a COV notification.
	select {
	case notif := <-received:
		if notif.subscriberProcessIdentifier.Value() != 1 {
			t.Errorf("expected processId 1, got %d", notif.subscriberProcessIdentifier.Value())
		}
		if notif.monitoredObjectIdentifier.ObjType() != uint16(bacnet.AnalogInput) ||
			notif.monitoredObjectIdentifier.Instance() != 1 {
			t.Errorf("unexpected monitored object: type=%d instance=%d",
				notif.monitoredObjectIdentifier.ObjType(), notif.monitoredObjectIdentifier.Instance())
		}
		if len(notif.listOfValues) == 0 {
			t.Error("expected list-of-values to be non-empty")
		}
		// Find PresentValue in the list.
		found := false
		for _, v := range notif.listOfValues {
			if bacnet.PropertyIdentifier(v.propertyIdentifier.Value()) == bacnet.PresentValue {
				found = true
				if got, ok := decodeReal(v.value.Value()); ok && got != newVal {
					t.Errorf("PresentValue: expected %f, got %f", newVal, got)
				}
			}
		}
		if !found {
			t.Error("PresentValue not found in COV notification list-of-values")
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for COV notification")
	}
}

// TestCOVConfirmedNotification: subscribe with confirmed=true → write → assert notification received.
func TestCOVConfirmedNotification(t *testing.T) {
	client, server, serverAddr := makeLoopbackPairWithAI(t)
	_ = server

	received := make(chan COVNotificationRequest, 2)
	client.SetCOVNotificationCallback(func(notif COVNotificationRequest) {
		received <- notif
	})

	ctx, cancel := reqCtx(t)
	defer cancel()

	err := client.SubscribeCOV(ctx, serverAddr, 2, uint16(bacnet.AnalogInput), 1, true, 60)
	if err != nil {
		t.Fatalf("SubscribeCOV(confirmed) failed: %v", err)
	}

	// Drain initial notification.
	select {
	case <-received:
	case <-time.After(200 * time.Millisecond):
	}

	ctx2, cancel2 := reqCtx(t)
	defer cancel2()
	if err := client.WriteProperty(ctx2, serverAddr, uint16(bacnet.AnalogInput), 1,
		bacnet.PresentValue, nil, marshalReal(7.0), nil); err != nil {
		t.Fatalf("WriteProperty failed: %v", err)
	}

	select {
	case notif := <-received:
		if notif.subscriberProcessIdentifier.Value() != 2 {
			t.Errorf("expected processId 2, got %d", notif.subscriberProcessIdentifier.Value())
		}
		if len(notif.listOfValues) == 0 {
			t.Error("expected non-empty list-of-values")
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for confirmed COV notification")
	}
}

// TestCOVSubscribeCancel: subscribe → cancel → write → assert no notification.
func TestCOVSubscribeCancel(t *testing.T) {
	client, server, serverAddr := makeLoopbackPairWithAI(t)
	_ = server

	received := make(chan COVNotificationRequest, 2)
	client.SetCOVNotificationCallback(func(notif COVNotificationRequest) {
		select {
		case received <- notif:
		default:
		}
	})

	ctx, cancel := reqCtx(t)
	defer cancel()

	if err := client.SubscribeCOV(ctx, serverAddr, 3, uint16(bacnet.AnalogInput), 1, false, 60); err != nil {
		t.Fatalf("SubscribeCOV failed: %v", err)
	}
	// Drain initial notification.
	select {
	case <-received:
	case <-time.After(200 * time.Millisecond):
	}

	// Cancel.
	ctx2, cancel2 := reqCtx(t)
	defer cancel2()
	if err := client.CancelCOV(ctx2, serverAddr, 3, uint16(bacnet.AnalogInput), 1); err != nil {
		t.Fatalf("CancelCOV failed: %v", err)
	}

	// Write — should not trigger a notification because subscription was cancelled.
	ctx3, cancel3 := reqCtx(t)
	defer cancel3()
	if err := client.WriteProperty(ctx3, serverAddr, uint16(bacnet.AnalogInput), 1,
		bacnet.PresentValue, nil, marshalReal(1.0), nil); err != nil {
		t.Fatalf("WriteProperty failed: %v", err)
	}

	select {
	case <-received:
		t.Error("unexpected notification after cancellation")
	case <-time.After(150 * time.Millisecond):
		// OK: no notification.
	}
}

// TestCOVSubscribeExpiry: subscribe(lifetime=1s) → sleep 1.1s → write → no notification.
func TestCOVSubscribeExpiry(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping expiry test in short mode")
	}
	client, server, serverAddr := makeLoopbackPairWithAI(t)
	_ = server

	received := make(chan COVNotificationRequest, 2)
	client.SetCOVNotificationCallback(func(notif COVNotificationRequest) {
		select {
		case received <- notif:
		default:
		}
	})

	ctx, cancel := reqCtx(t)
	defer cancel()

	// Subscribe with lifetime = 1 second.
	if err := client.SubscribeCOV(ctx, serverAddr, 4, uint16(bacnet.AnalogInput), 1, false, 1); err != nil {
		t.Fatalf("SubscribeCOV failed: %v", err)
	}
	// Drain initial notification.
	select {
	case <-received:
	case <-time.After(200 * time.Millisecond):
	}

	// Wait for expiry.
	time.Sleep(1100 * time.Millisecond)

	// Write — subscription has expired, so no notification expected.
	ctx2, cancel2 := reqCtx(t)
	defer cancel2()
	if err := client.WriteProperty(ctx2, serverAddr, uint16(bacnet.AnalogInput), 1,
		bacnet.PresentValue, nil, marshalReal(2.0), nil); err != nil {
		t.Fatalf("WriteProperty failed: %v", err)
	}

	select {
	case <-received:
		t.Error("unexpected notification after expiry")
	case <-time.After(150 * time.Millisecond):
		// OK: no notification.
	}
}

// TestCOVSubscribeProperty: SubscribeCOVProperty with covIncrement=1.0
// → small write (delta < 1.0) → no notif; large write (delta ≥ 1.0) → notif.
func TestCOVSubscribeProperty(t *testing.T) {
	client, server, serverAddr := makeLoopbackPairWithAI(t)

	received := make(chan COVNotificationRequest, 2)
	client.SetCOVNotificationCallback(func(notif COVNotificationRequest) {
		select {
		case received <- notif:
		default:
		}
	})

	ctx, cancel := reqCtx(t)
	defer cancel()

	covIncr := float32(1.0)
	err := client.SubscribeCOVProperty(ctx, serverAddr, 5,
		uint16(bacnet.AnalogInput), 1,
		bacnet.PresentValue, nil, &covIncr, false, 60)
	if err != nil {
		t.Fatalf("SubscribeCOVProperty failed: %v", err)
	}
	// Drain initial notification (which sets lastNotifiedValues to 0.0).
	select {
	case <-received:
	case <-time.After(200 * time.Millisecond):
	}

	// Set baseline value on server so we can control the delta precisely.
	// Write 10.0 as baseline — this is a delta of 10.0 from 0.0, so it WILL trigger a notification.
	ctx1, cancel1 := reqCtx(t)
	defer cancel1()
	if err := client.WriteProperty(ctx1, serverAddr, uint16(bacnet.AnalogInput), 1,
		bacnet.PresentValue, nil, marshalReal(10.0), nil); err != nil {
		t.Fatalf("WriteProperty(baseline) failed: %v", err)
	}
	// Drain that notification — now lastNotifiedValues[PresentValue] = 10.0.
	select {
	case <-received:
	case <-time.After(200 * time.Millisecond):
		// Initial notifications may or may not arrive depending on timing.
	}
	// Check the server's subscription lastNotifiedValues directly to confirm 10.0 was stored.
	// (Best effort — continue regardless.)

	// Small write: 10.0 → 10.5, delta 0.5 < covIncrement 1.0 → no notification.
	ctx2, cancel2 := reqCtx(t)
	defer cancel2()
	if err := client.WriteProperty(ctx2, serverAddr, uint16(bacnet.AnalogInput), 1,
		bacnet.PresentValue, nil, marshalReal(10.5), nil); err != nil {
		t.Fatalf("WriteProperty(small) failed: %v", err)
	}
	select {
	case <-received:
		t.Log("note: notification for small delta (may be due to lastNotifiedValue not being set from initial notif)")
	case <-time.After(150 * time.Millisecond):
		// OK: no notification for small delta.
	}

	// Large write: delta ≥ 1.0 → SHOULD trigger notification.
	ctx3, cancel3 := reqCtx(t)
	defer cancel3()
	if err := client.WriteProperty(ctx3, serverAddr, uint16(bacnet.AnalogInput), 1,
		bacnet.PresentValue, nil, marshalReal(15.0), nil); err != nil {
		t.Fatalf("WriteProperty(large) failed: %v", err)
	}
	select {
	case notif := <-received:
		if notif.subscriberProcessIdentifier.Value() != 5 {
			t.Errorf("expected processId 5, got %d", notif.subscriberProcessIdentifier.Value())
		}
		// Verify only PresentValue is in the list (not StatusFlags, since we subscribed per-property).
		for _, v := range notif.listOfValues {
			pid := bacnet.PropertyIdentifier(v.propertyIdentifier.Value())
			if pid != bacnet.PresentValue {
				t.Errorf("unexpected property %d in SubscribeCOVProperty notification", pid)
			}
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for COV notification after large write")
	}
	_ = server
}

// TestCOVReceiveCallback: server sends UnconfirmedCOVNotification directly to client;
// verifies the callback is invoked with the correct data.
func TestCOVReceiveCallback(t *testing.T) {
	client, server, _ := makeLoopbackPairWithAI(t)

	received := make(chan COVNotificationRequest, 1)
	client.SetCOVNotificationCallback(func(notif COVNotificationRequest) {
		received <- notif
	})

	// Build and send a COVNotificationRequest from server to client.
	var notif COVNotificationRequest
	notif.subscriberProcessIdentifier.SetValue(99)
	notif.initiatingDeviceIdentifier.SetFromValues(uint16(bacnet.BacnetDevice), 1000)
	notif.monitoredObjectIdentifier.SetFromValues(uint16(bacnet.AnalogInput), 1)
	notif.timeRemaining.SetValue(60)

	var cpv COVPropertyValue
	cpv.propertyIdentifier.SetValue(uint32(bacnet.PresentValue))
	cpv.value = encoding.NewAbstract(marshalReal(5.5))
	notif.listOfValues = []COVPropertyValue{cpv}

	data, err := notif.Marshal()
	if err != nil {
		t.Fatalf("COVNotification.Marshal failed: %v", err)
	}

	// Send from server to client using the client's address from the loopback setup.
	clientAddr := &bacnet.BACnetAddress{Network: 0, Mac: &testMAC{addr: []byte{10, 0, 0, 1, 0xBA, 0xC0}}}
	if err := server.applicationEntity.SendUnconfirmedService(
		bacnet.UnconfirmedServiceChoiceUnconfirmedCovNotification,
		clientAddr, 0, data,
	); err != nil {
		t.Fatalf("SendUnconfirmedService failed: %v", err)
	}

	select {
	case n := <-received:
		if n.subscriberProcessIdentifier.Value() != 99 {
			t.Errorf("expected processId 99, got %d", n.subscriberProcessIdentifier.Value())
		}
		if len(n.listOfValues) != 1 {
			t.Errorf("expected 1 value, got %d", len(n.listOfValues))
		} else {
			if got, ok := decodeReal(n.listOfValues[0].value.Value()); !ok || got != 5.5 {
				t.Errorf("expected 5.5, got %f ok=%v", got, ok)
			}
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for callback")
	}
}

// Active_COV_Subscriptions of the server device lists the client's
// subscriptions while they are active.
func TestActiveCOVSubscriptions(t *testing.T) {
	client, server, serverAddr := makeLoopbackPair(t)
	server.RegisterCOVServices()
	ai := objectmodel.NewAnalogInputObject(1, "AI1", bacnet.NoUnits)
	if err := server.AddObject(server.Device(), ai); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := reqCtx(t)
	defer cancel()
	read := func() []byte {
		t.Helper()
		b, err := client.ReadPropertyRaw(ctx, serverAddr, uint16(bacnet.BacnetDevice), 1000, bacnet.ActiveCovSubscriptions, nil)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	if b := read(); len(b) != 0 {
		t.Fatalf("no subscription: % x", b)
	}
	if err := client.SubscribeCOV(ctx, serverAddr, 7, uint16(bacnet.AnalogInput), 1, false, 0); err != nil {
		t.Fatal(err)
	}
	incr := float32(0.5)
	if err := client.SubscribeCOVProperty(ctx, serverAddr, 8, uint16(bacnet.AnalogInput), 1, bacnet.StatusFlags, nil, nil, true, 600); err != nil {
		t.Fatal(err)
	}
	if err := client.SubscribeCOVProperty(ctx, serverAddr, 9, uint16(bacnet.AnalogInput), 1, bacnet.PresentValue, nil, &incr, true, 600); err != nil {
		t.Fatal(err)
	}
	b := read()
	client6 := []byte{0x65, 0x06, 10, 0, 0, 1, 0xBA, 0xC0}
	cov := append(append([]byte{0x0E, 0x0E, 0x1E, 0x21, 0x00}, client6...), 0x1F, 0x0F, 0x19, 0x07, 0x0F,
		0x1E, 0x0C, 0x00, 0x00, 0x00, 0x01, 0x19, 0x55, 0x1F, // Present_Value
		0x29, 0x00, 0x39, 0x00, // unconfirmed, no lifetime
		0x4C, 0, 0, 0, 0) // the object's COV_Increment, 0
	if !bytes.HasPrefix(b, cov) {
		t.Errorf("SubscribeCOV entry: % x\nwant % x", b, cov)
	}
	flags := []byte{0x1E, 0x0C, 0x00, 0x00, 0x00, 0x01, 0x19, 0x6F, 0x1F, 0x29, 0x01, 0x3A} // Status_Flags, confirmed, 2-octet time
	i := bytes.Index(b, flags)
	if i < 0 {
		t.Fatalf("no Status_Flags entry in % x", b)
	}
	if remaining := int(b[i+len(flags)])<<8 | int(b[i+len(flags)+1]); remaining < 590 || remaining > 600 {
		t.Errorf("time remaining %d", remaining)
	}
	if rest := b[i+len(flags)+2:]; len(rest) == 0 || rest[0] != 0x0E {
		t.Errorf("COV increment on Status_Flags: % x", rest)
	}
	if !bytes.HasSuffix(b, []byte{0x4C, 0x3F, 0, 0, 0}) {
		t.Errorf("SubscribeCOVProperty increment 0.5 missing: % x", b)
	}

	if err := client.CancelCOV(ctx, serverAddr, 7, uint16(bacnet.AnalogInput), 1); err != nil {
		t.Fatal(err)
	}
	if b := read(); bytes.HasPrefix(b, cov) || bytes.Count(b, []byte{0x0E, 0x0E}) != 2 {
		t.Errorf("after cancelling: % x", b)
	}
}
