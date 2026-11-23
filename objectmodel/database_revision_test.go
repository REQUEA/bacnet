package objectmodel_test

import (
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
	"github.com/REQUEA/bacnet/objectmodel"
)

func TestDatabaseRevision(t *testing.T) {
	db, dev := newTestDevice(t)

	// Setup before tracking is enabled is the initial database.
	ai := objectmodel.NewAnalogInputObject(1, "Temp", bacnet.DegreesCelsius)
	if err := db.AddObject(dev, ai); err != nil {
		t.Fatal(err)
	}
	if err := ai.GetProperty(bacnet.ObjectName).SetValue(encoding.NewCharacterString("Temp 1")); err != nil {
		t.Fatal(err)
	}
	if r := dev.DatabaseRevision(); r != 0 {
		t.Fatalf("revision %d before tracking", r)
	}

	var mu sync.Mutex
	var saved []uint64
	dev.SetDatabaseRevisionHandler(func(r uint64) {
		_ = db.GetObject(bacnet.AnalogInput, 1) // the handler may use the database
		mu.Lock()
		saved = append(saved, r)
		mu.Unlock()
	})
	dev.EnableDatabaseRevisionTracking()

	step := func(want uint64, what string) {
		t.Helper()
		if r := dev.DatabaseRevision(); r != want {
			t.Errorf("after %s: revision %d, want %d", what, r, want)
		}
	}
	av := objectmodel.NewAnalogValueObject(1, "Setpoint", bacnet.DegreesCelsius)
	if err := db.AddObject(dev, av); err != nil {
		t.Fatal(err)
	}
	step(1, "adding an object")
	if err := db.AddObject(dev, av); err == nil {
		t.Fatal("duplicate added")
	}
	step(1, "a rejected addition")
	if err := db.RemoveObject(bacnet.AnalogValue, 1); err != nil {
		t.Fatal(err)
	}
	step(2, "removing an object")

	name := ai.GetProperty(bacnet.ObjectName)
	_ = name.SetValue(encoding.NewCharacterString("Temp 1"))
	step(2, "writing the same name")
	_ = name.SetValue(encoding.NewCharacterString("Supply"))
	step(3, "renaming")
	b, _ := encoding.NewCharacterString("Return").MarshalPrimitive()
	if err := name.UnmarshalValue(b); err != nil { // the WriteProperty path
		t.Fatal(err)
	}
	step(4, "a client writing the name")
	_ = dev.DeviceObject().GetProperty(bacnet.ObjectName).SetValue(encoding.NewCharacterString("Dev 2"))
	step(5, "renaming the device")

	if err := ai.SetProperty(bacnet.ObjectName, objectmodel.NewCharacterStringProperty(false, "Outdoor")); err != nil {
		t.Fatal(err)
	}
	step(6, "replacing Object_Name")
	_ = ai.GetProperty(bacnet.ObjectName).SetValue(encoding.NewCharacterString("Outdoor 2"))
	step(7, "renaming through the replaced Object_Name")
	_ = ai.SetProperty(bacnet.ObjectName, objectmodel.NewCharacterStringFuncProperty(
		func() (string, error) { return "Outdoor 2", nil }, nil))
	step(7, "replacing Object_Name with the same name")
	_ = ai.SetProperty(bacnet.Description, objectmodel.NewCharacterStringProperty(false, "d"))
	step(7, "adding another property")

	got, _ := dev.DeviceObject().GetProperty(bacnet.DatabaseRevision).MarshalValue()
	if !slices.Equal(got, []byte{0x21, 7}) {
		t.Errorf("Database_Revision encodes as % x, want 21 07", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(saved, []uint64{1, 2, 3, 4, 5, 6, 7}) {
		t.Errorf("handler called with %v", saved)
	}
}

func TestDatabaseRevisionConcurrent(t *testing.T) {
	db, dev := newTestDevice(t)
	dev.EnableDatabaseRevisionTracking()
	const n = 50
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = db.AddObject(dev, objectmodel.NewAnalogValueObject(uint32(i), fmt.Sprintf("v%d", i), bacnet.NoUnits))
		}()
	}
	wg.Wait()
	if r := dev.DatabaseRevision(); r != n {
		t.Errorf("revision %d after %d concurrent additions", r, n)
	}
}
