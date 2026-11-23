package objectmodel_test

import (
	"errors"
	"testing"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
	"github.com/REQUEA/bacnet/objectmodel"
)

func TestObjectNamesUnique(t *testing.T) {
	db, dev := newTestDevice(t) // device object named "Dev"
	temp := objectmodel.NewAnalogInputObject(1, "Temp", bacnet.DegreesCelsius)
	if err := db.AddObject(dev, temp); err != nil {
		t.Fatal(err)
	}
	isDuplicate := func(t *testing.T, err error, what string) {
		t.Helper()
		if !errors.Is(err, objectmodel.ErrDuplicateName) {
			t.Errorf("%s: got %v, want ErrDuplicateName", what, err)
		}
		if class, code := objectmodel.ErrorClassAndCode(err, 0, 0); class != bacnet.PropertyError || code != bacnet.DuplicateName {
			t.Errorf("%s: error %v/%v, want PropertyError/DuplicateName", what, class, code)
		}
	}

	isDuplicate(t, db.AddObject(dev, objectmodel.NewAnalogValueObject(1, "Temp", bacnet.NoUnits)), "adding a second Temp")
	isDuplicate(t, db.AddObject(dev, objectmodel.NewAnalogValueObject(1, "Dev", bacnet.NoUnits)), "adding an object named like the device")
	if db.GetObject(bacnet.AnalogValue, 1) != nil || len(dev.Objects()) != 1 {
		t.Fatal("object with a duplicate name added")
	}

	sp := objectmodel.NewAnalogValueObject(1, "Setpoint", bacnet.NoUnits)
	if err := db.AddObject(dev, sp); err != nil {
		t.Fatal(err)
	}
	name := sp.GetProperty(bacnet.ObjectName)
	isDuplicate(t, name.SetValue(encoding.NewCharacterString("Temp")), "renaming to Temp")
	b, _ := encoding.NewCharacterString("Dev").MarshalPrimitive()
	isDuplicate(t, name.UnmarshalValue(b), "a client renaming to the device's name")
	isDuplicate(t, sp.SetProperty(bacnet.ObjectName, objectmodel.NewCharacterStringProperty(false, "Temp")), "replacing Object_Name")
	isDuplicate(t, dev.DeviceObject().GetProperty(bacnet.ObjectName).SetValue(encoding.NewCharacterString("Temp")),
		"renaming the device like an object")
	if got := name.GetValue().(*encoding.CharacterString).Value(); got != "Setpoint" {
		t.Errorf("name changed to %q by rejected renames", got)
	}

	// Keeping its own name, or taking a name freed by another object, is fine.
	if err := name.SetValue(encoding.NewCharacterString("Setpoint")); err != nil {
		t.Errorf("rewriting the same name: %v", err)
	}
	if err := temp.GetProperty(bacnet.ObjectName).SetValue(encoding.NewCharacterString("Supply")); err != nil {
		t.Fatal(err)
	}
	if err := name.SetValue(encoding.NewCharacterString("Temp")); err != nil {
		t.Errorf("taking a freed name: %v", err)
	}
	if err := db.RemoveObject(bacnet.AnalogInput, 1); err != nil {
		t.Fatal(err)
	}
	if err := db.AddObject(dev, objectmodel.NewAnalogInputObject(2, "Supply", bacnet.NoUnits)); err != nil {
		t.Errorf("reusing the name of a removed object: %v", err)
	}

	// Outside a device, an object can be named anything.
	loose := objectmodel.NewAnalogInputObject(9, "Temp", bacnet.NoUnits)
	if err := loose.GetProperty(bacnet.ObjectName).SetValue(encoding.NewCharacterString("Dev")); err != nil {
		t.Errorf("renaming an object outside a device: %v", err)
	}
}
