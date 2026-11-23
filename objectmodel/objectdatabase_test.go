package objectmodel

import (
	"testing"

	"github.com/REQUEA/bacnet"
)

func TestObjectDatabase_AddDevice_Duplicate(t *testing.T) {
	cache := &RemoteDeviceCache{}
	db := NewObjectDatabase(cache)

	devObj := NewDeviceObject(
		bacnet.BACnetObjectIdentifier(uint32(bacnet.BacnetDevice)<<22|100),
		"TestDevice", bacnet.DeviceStatusOperational,
		"Vendor", 1, "Model", "1.0", "1.0",
		nil, nil, 1476, bacnet.SegmentationSupportNone,
		3000, 3, 1, 1,
	)
	dev := NewDevice(devObj)

	if err := db.AddDevice(dev); err != nil {
		t.Fatalf("first AddDevice failed: %v", err)
	}

	// Adding the same device again (same instance) must fail.
	dev2 := NewDevice(devObj)
	if err := db.AddDevice(dev2); err == nil {
		t.Fatal("expected error when adding duplicate device, got nil")
	}

	// Only one device should be registered.
	if got := len(db.GetDevices()); got != 1 {
		t.Errorf("expected 1 device, got %d", got)
	}
}

func TestObjectDatabase_AddObject_Duplicate(t *testing.T) {
	cache := &RemoteDeviceCache{}
	db := NewObjectDatabase(cache)

	devObj := NewDeviceObject(
		bacnet.BACnetObjectIdentifier(uint32(bacnet.BacnetDevice)<<22|200),
		"TestDevice2", bacnet.DeviceStatusOperational,
		"Vendor", 1, "Model", "1.0", "1.0",
		nil, nil, 1476, bacnet.SegmentationSupportNone,
		3000, 3, 1, 1,
	)
	dev := NewDevice(devObj)
	if err := db.AddDevice(dev); err != nil {
		t.Fatalf("AddDevice: %v", err)
	}

	// Add object A — should succeed.
	ai1 := NewAnalogInputObject(1, "AI1", bacnet.NoUnits)
	if err := db.AddObject(dev, ai1); err != nil {
		t.Fatalf("first AddObject failed: %v", err)
	}

	// Add object B with same (type, instance) — must fail.
	ai2 := NewAnalogInputObject(1, "AI1-dup", bacnet.NoUnits)
	if err := db.AddObject(dev, ai2); err == nil {
		t.Fatal("expected error when adding duplicate object, got nil")
	}

	// Object count must be unchanged (1 non-device object + the device itself in ObjectList).
	obj := dev.GetObject(bacnet.AnalogInput, 1)
	if obj == nil {
		t.Fatal("original object should still be present")
	}
	if obj.GetOwner() != dev {
		t.Error("owner should be dev")
	}
}

func TestObjectDatabase_AddObject_CrossDeviceConflict(t *testing.T) {
	cache := &RemoteDeviceCache{}
	db := NewObjectDatabase(cache)

	makeDevice := func(instance uint32) *Device {
		devObj := NewDeviceObject(
			bacnet.BACnetObjectIdentifier(uint32(bacnet.BacnetDevice)<<22|instance),
			"Dev", bacnet.DeviceStatusOperational,
			"Vendor", 1, "Model", "1.0", "1.0",
			nil, nil, 1476, bacnet.SegmentationSupportNone,
			3000, 3, 1, 1,
		)
		dev := NewDevice(devObj)
		if err := db.AddDevice(dev); err != nil {
			t.Fatalf("AddDevice(%d): %v", instance, err)
		}
		return dev
	}

	dev1 := makeDevice(300)
	dev2 := makeDevice(301)

	// Register AnalogValue:1 on device1 — must succeed.
	av1 := NewAnalogValueObject(1, "AV1", bacnet.NoUnits)
	if err := db.AddObject(dev1, av1); err != nil {
		t.Fatalf("first AddObject failed: %v", err)
	}

	// Register AnalogValue:1 on device2 — must fail (same key in global index).
	av2 := NewAnalogValueObject(1, "AV1-dev2", bacnet.NoUnits)
	if err := db.AddObject(dev2, av2); err == nil {
		t.Fatal("expected error when adding same key to different device, got nil")
	}

	// dev2 must have no non-device objects.
	if got := dev2.GetObject(bacnet.AnalogValue, 1); got != nil {
		t.Error("object should not have been registered on dev2")
	}
}

func newTestDeviceWithID(instance uint32) *Device {
	return NewDevice(NewDeviceObject(
		bacnet.BACnetObjectIdentifier(uint32(bacnet.BacnetDevice)<<22|instance),
		"Dev", bacnet.DeviceStatusOperational, "Vendor", 1, "Model", "1.0", "1.0",
		nil, nil, 1476, bacnet.SegmentationSupportNone, 3000, 3, 0, 1,
	))
}

// A device that already holds objects brings them into the database it joins.
func TestObjectDatabase_AddDevice_WithObjects(t *testing.T) {
	dev := newTestDeviceWithID(1)
	first := NewObjectDatabase(&RemoteDeviceCache{})
	if err := first.AddDevice(dev); err != nil {
		t.Fatal(err)
	}
	ai := NewAnalogInputObject(1, "Temp", bacnet.DegreesCelsius)
	if err := first.AddObject(dev, ai); err != nil {
		t.Fatal(err)
	}

	second := NewObjectDatabase(&RemoteDeviceCache{})
	if err := second.AddDevice(dev); err != nil {
		t.Fatal(err)
	}
	if second.GetObject(bacnet.AnalogInput, 1) != ai {
		t.Error("object of the device not found in the database it joined")
	}
	if second.FindDeviceByObjectID(bacnet.AnalogInput, 1) != dev {
		t.Error("owner of the object not found")
	}

	// A database where AI,1 is already taken rejects the device as a whole.
	third := NewObjectDatabase(&RemoteDeviceCache{})
	other := newTestDeviceWithID(2)
	if err := third.AddDevice(other); err != nil {
		t.Fatal(err)
	}
	if err := third.AddObject(other, NewAnalogInputObject(1, "Other", bacnet.NoUnits)); err != nil {
		t.Fatal(err)
	}
	if err := third.AddDevice(dev); err == nil {
		t.Fatal("device whose object conflicts was added")
	}
	if len(third.GetDevices()) != 1 || third.GetObject(bacnet.BacnetDevice, 1) != nil {
		t.Error("rejected device partly registered")
	}
	if ai.GetOwner() != dev {
		t.Error("owner of the object changed by a rejected AddDevice")
	}
}
