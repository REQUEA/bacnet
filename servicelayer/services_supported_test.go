package servicelayer

import (
	"bytes"
	"errors"
	"testing"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
	"github.com/REQUEA/bacnet/objectmodel"
)

func servicesSupported(t *testing.T, d *objectmodel.Device) *encoding.BitString {
	t.Helper()
	bs, ok := d.DeviceObject().GetProperty(bacnet.ProtocolServicesSupported).GetValue().(*encoding.BitString)
	if !ok {
		t.Fatal("Protocol_Services_Supported is not a bit string")
	}
	return bs
}

func wantServices(t *testing.T, d *objectmodel.Device, set bool, services ...bacnet.BACnetServicesSupported) {
	t.Helper()
	bs := servicesSupported(t, d)
	for _, s := range services {
		if bs.GetBit(uint(s)) != set {
			t.Errorf("Protocol_Services_Supported bit %v = %v, want %v", s, !set, set)
		}
	}
}

func TestServicesSupportedFollowRegistration(t *testing.T) {
	sh, _ := makeTestSetup()
	dev := sh.Device()
	wantServices(t, dev, true,
		bacnet.ServicesSupportedReadProperty,
		bacnet.ServicesSupportedWriteProperty,
		bacnet.ServicesSupportedReadPropertyMultiple,
		bacnet.ServicesSupportedWritePropertyMultiple,
		bacnet.ServicesSupportedReadRange,
		bacnet.ServicesSupportedWhoIs,
		bacnet.ServicesSupportedIAm,
		bacnet.ServicesSupportedWhoHas,
		bacnet.ServicesSupportedIHave,
		bacnet.ServicesSupportedDeviceCommunicationControl,
		bacnet.ServicesSupportedReinitializeDevice,
	)
	covServices := []bacnet.BACnetServicesSupported{
		bacnet.ServicesSupportedSubscribeCov,
		bacnet.ServicesSupportedSubscribeCovProperty,
		bacnet.ServicesSupportedConfirmedCovNotification,
		bacnet.ServicesSupportedUnconfirmedCovNotification,
	}
	wantServices(t, dev, false, covServices...)
	wantServices(t, dev, false, bacnet.ServicesSupportedTimeSynchronization)

	sh.RegisterCOVServices()
	wantServices(t, dev, true, covServices...)

	// A device added afterwards gets the bits; the ones it was created
	// with are kept.
	id := bacnet.BACnetObjectIdentifier(uint32(bacnet.BacnetDevice)<<22 | 1001)
	later := objectmodel.NewDevice(objectmodel.NewDeviceObject(
		id, "Later", bacnet.DeviceStatusOperational, "TestVendor", 99, "Model", "1.0", "1.0",
		[]bacnet.BACnetServicesSupported{bacnet.ServicesSupportedTimeSynchronization},
		nil, 480, bacnet.SegmentationSupportNone, 1000, 3, 0, 1,
	))
	sh.AddDevice(later)
	wantServices(t, later, true, covServices...)
	wantServices(t, later, true, bacnet.ServicesSupportedReadProperty, bacnet.ServicesSupportedTimeSynchronization)
}

func TestServiceChoiceBits(t *testing.T) {
	seen := map[bacnet.BACnetServicesSupported]string{}
	add := func(name string, s bacnet.BACnetServicesSupported) {
		if other, dup := seen[s]; dup {
			t.Errorf("%s and %s share bit %d", name, other, s)
		}
		seen[s] = name
	}
	for c := bacnet.BACnetConfirmedServiceChoice(0); c <= bacnet.ConfirmedServiceChoiceAuthRequest; c++ {
		if s, ok := c.ServicesSupported(); ok {
			add(c.String(), s)
		}
	}
	for c := bacnet.BACnetUnconfirmedServiceChoice(0); c <= bacnet.UnconfirmedServiceChoiceYouAre; c++ {
		s, ok := c.ServicesSupported()
		if !ok {
			t.Errorf("unconfirmed service %v has no bit", c)
			continue
		}
		add(c.String(), s)
	}
	// Every bit up to Auth-Request but those of the removed Authenticate
	// and Request-Key services.
	for bit := bacnet.BACnetServicesSupported(0); bit <= bacnet.ServicesSupportedAuthRequest; bit++ {
		_, ok := seen[bit]
		removed := bit == bacnet.ServicesSupportedAuthenticate || bit == bacnet.ServicesSupportedRequestKey
		if ok == removed {
			t.Errorf("bit %d (%v): mapped %v", bit, bit, ok)
		}
	}
}

func TestReadDuringCommunicationFailure(t *testing.T) {
	sh, mock, field := setupFieldObject(t)
	read := func(prop bacnet.PropertyIdentifier) []byte {
		t.Helper()
		before := len(mock.getSent())
		payload := buildReadPropertyBytes(uint16(bacnet.AnalogValue), 1, uint32(prop))
		injectAndWait(sh, buildConfirmedServiceAPDU(1, bacnet.ConfirmedServiceChoiceReadProperty, payload))
		sent := mock.getSent()
		if len(sent) != before+1 || sent[before][0]&0xF0 != 0x30 {
			t.Fatalf("reading %v: expected one ComplexAck, got % x", prop, sent[before:])
		}
		return sent[before]
	}

	read(bacnet.PresentValue) // the getter succeeds once: 21
	field.mu.Lock()
	field.value = 30
	field.readErr = errors.New("field bus down")
	field.mu.Unlock()

	if ack := read(bacnet.PresentValue); !bytes.Contains(ack, realBytes(21)) {
		t.Errorf("Present_Value % x, want the last value read, 21", ack)
	}
	if ack := read(bacnet.Reliability); !bytes.Contains(ack, encoding.MarshalEnumerated(uint32(bacnet.ReliabilityCommunicationFailure))) {
		t.Errorf("Reliability % x, want communication-failure", ack)
	}
	// Status_Flags: 4 bits, FAULT (bit 1) set: 0x82 0x04 0x40.
	if ack := read(bacnet.StatusFlags); !bytes.HasSuffix(ack, []byte{0x82, 0x04, 0x40, 0x3f}) {
		t.Errorf("Status_Flags % x, want FAULT set", ack)
	}
}
