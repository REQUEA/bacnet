package objectmodel

import (
	"bytes"
	"testing"
	"time"

	"github.com/REQUEA/bacnet"
)

// Local_Date and Local_Time give the host's clock.
func TestDeviceClock(t *testing.T) {
	dev := newTestDeviceWithID(1)
	before := time.Now()
	date, err := dev.DeviceObject().GetProperty(bacnet.LocalDate).MarshalValue()
	if err != nil {
		t.Fatal(err)
	}
	tod, err := dev.DeviceObject().GetProperty(bacnet.LocalTime).MarshalValue()
	if err != nil {
		t.Fatal(err)
	}
	after := time.Now()
	if len(date) != 5 || date[0] != 0xA4 || int(date[1])+1900 != before.Year() ||
		int(date[2]) != int(before.Month()) || int(date[3]) != before.Day() {
		t.Errorf("Local_Date % x at %v", date, before)
	}
	if len(tod) != 5 || tod[0] != 0xB4 || (int(tod[1]) != before.Hour() && int(tod[1]) != after.Hour()) {
		t.Errorf("Local_Time % x at %v", tod, before)
	}
	if dev.DeviceObject().GetProperty(bacnet.LocalTime).IsWritable() {
		t.Error("Local_Time writable")
	}
}

func TestDeviceUUID(t *testing.T) {
	dev := newTestDeviceWithID(1)
	if dev.DeviceObject().GetProperty(bacnet.DeviceUUID) != nil {
		t.Fatal("Device_UUID without a BACnet/SC port")
	}
	uuid := [16]byte{0x12, 0x34, 0x56, 0x78, 0x9A, 0xBC, 0x4D, 0xEF, 0x80, 1, 2, 3, 4, 5, 6, 7}
	dev.DeviceObject().SetDeviceUUID(uuid)
	b, err := dev.DeviceObject().GetProperty(bacnet.DeviceUUID).MarshalValue()
	if err != nil || !bytes.Equal(b, append([]byte{0x65, 0x10}, uuid[:]...)) {
		t.Errorf("Device_UUID % x, %v", b, err)
	}
}

// Active_COV_Subscriptions lists the subscriptions to the device's objects.
func TestActiveCOVSubscriptions(t *testing.T) {
	db := NewObjectDatabase(&RemoteDeviceCache{})
	dev := newTestDeviceWithID(1)
	if err := db.AddDevice(dev); err != nil {
		t.Fatal(err)
	}
	if dev.DeviceObject().GetProperty(bacnet.ActiveCovSubscriptions) != nil {
		t.Fatal("Active_COV_Subscriptions without COV services")
	}
	mac := bacnet.AbstractMAC{10, 0, 0, 1, 0xBA, 0xC0}
	incr := float32(0.5)
	index := uint(2)
	var got *Device
	db.SetCOVSubscriptions(func(d *Device) []COVSubscription {
		got = d
		return []COVSubscription{
			{Subscriber: bacnet.BACnetAddress{Network: 0, Mac: &mac}, ProcessID: 7, ObjectType: bacnet.AnalogInput, Instance: 1,
				Property: bacnet.PresentValue, Confirmed: true, TimeRemaining: 300, COVIncrement: &incr},
			{Subscriber: bacnet.BACnetAddress{Network: 5, Mac: &mac}, ProcessID: 8, ObjectType: bacnet.BinaryValue, Instance: 3,
				Property: bacnet.PriorityArray, ArrayIndex: &index},
		}
	})
	b, err := dev.DeviceObject().GetProperty(bacnet.ActiveCovSubscriptions).MarshalValue()
	if err != nil {
		t.Fatal(err)
	}
	want := []byte{
		// recipient: address (network 0, MAC), process identifier 7
		0x0E, 0x0E, 0x1E, 0x21, 0x00, 0x65, 0x06, 10, 0, 0, 1, 0xBA, 0xC0, 0x1F, 0x0F, 0x19, 0x07, 0x0F,
		// Analog Input 1, Present_Value
		0x1E, 0x0C, 0x00, 0x00, 0x00, 0x01, 0x19, 0x55, 0x1F,
		0x29, 0x01, // confirmed
		0x3A, 0x01, 0x2C, // 300 s remaining
		0x4C, 0x3F, 0x00, 0x00, 0x00, // COV increment 0.5
		// network 5, process identifier 8
		0x0E, 0x0E, 0x1E, 0x21, 0x05, 0x65, 0x06, 10, 0, 0, 1, 0xBA, 0xC0, 0x1F, 0x0F, 0x19, 0x08, 0x0F,
		// Binary Value 3, Priority_Array [2]
		0x1E, 0x0C, 0x01, 0x40, 0x00, 0x03, 0x19, 0x57, 0x29, 0x02, 0x1F,
		0x29, 0x00, // unconfirmed
		0x39, 0x00, // no lifetime
	}
	if !bytes.Equal(b, want) {
		t.Errorf("Active_COV_Subscriptions\n got % x\nwant % x", b, want)
	}
	if got != dev {
		t.Error("subscriptions asked for another device")
	}

	// A device added afterwards gets the property too.
	later := newTestDeviceWithID(2)
	if err := db.AddDevice(later); err != nil {
		t.Fatal(err)
	}
	if later.DeviceObject().GetProperty(bacnet.ActiveCovSubscriptions) == nil {
		t.Error("no Active_COV_Subscriptions on a device added later")
	}
}
