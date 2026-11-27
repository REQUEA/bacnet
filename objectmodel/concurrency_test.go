package objectmodel

import (
	"fmt"
	"sync"
	"testing"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
)

// Application code updates values while service handlers read and write them
// from transaction goroutines. Run with -race.
func TestPropertyConcurrentAccess(t *testing.T) {
	ai := NewAnalogInputObject(1, "Temp", bacnet.NoUnits)
	ai.SetOutOfService(true) // clients write Present_Value only out of service
	pv := ai.GetProperty(bacnet.PresentValue)
	written, _ := NewRealProperty(false, 42).MarshalValue()

	var wg sync.WaitGroup
	for range 3 {
		wg.Add(3)
		go func() { // application updates
			defer wg.Done()
			for i := range 200 {
				ai.SetPresentValue(float32(i))
				_ = ai.GetPresentValue()
			}
		}()
		go func() { // ReadProperty
			defer wg.Done()
			for range 200 {
				if _, err := pv.MarshalValue(); err != nil {
					t.Error(err)
					return
				}
			}
		}()
		go func() { // WriteProperty
			defer wg.Done()
			for range 200 {
				if err := pv.UnmarshalValue(written); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
}

// Objects are added while service handlers look objects up and read
// Object_List. Run with -race.
func TestDatabaseConcurrentAddObject(t *testing.T) {
	dev := NewDevice(NewDeviceObject(
		bacnet.BACnetObjectIdentifier(uint32(bacnet.BacnetDevice)<<22|1),
		"Dev", bacnet.DeviceStatusOperational, "V", 1, "M", "1", "1",
		nil, nil, 1476, bacnet.SegmentationSupportNone, 3000, 3, 0, 1,
	))
	db := NewObjectDatabase(&RemoteDeviceCache{})
	if err := db.AddDevice(dev); err != nil {
		t.Fatal(err)
	}
	const writers, perWriter = 4, 50

	var wg sync.WaitGroup
	for w := range writers {
		wg.Add(2)
		go func() { // application adds objects
			defer wg.Done()
			for i := range perWriter {
				instance := uint32(w*perWriter + i)
				if err := db.AddObject(dev, NewAnalogValueObject(instance, fmt.Sprintf("AV %d", instance), bacnet.NoUnits)); err != nil {
					t.Error(err)
					return
				}
			}
		}()
		go func() { // service handlers
			defer wg.Done()
			objectList := dev.DeviceObject().GetProperty(bacnet.ObjectList)
			for i := range perWriter {
				_ = db.GetObject(bacnet.AnalogValue, uint32(i))
				_ = dev.GetObject(bacnet.AnalogValue, uint32(i))
				_ = db.FindDeviceByObjectID(bacnet.BacnetDevice, 1)
				_ = db.GetDevices()
				if _, err := objectList.MarshalValue(); err != nil {
					t.Error(err)
					return
				}
				if _, err := objectList.(ArrayProperty).GetAt(0); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()

	count, _ := dev.DeviceObject().GetProperty(bacnet.ObjectList).(ArrayProperty).GetAt(0)
	if n := count.(*encoding.Unsigned).Value(); n != writers*perWriter+1 {
		t.Errorf("Object_List has %d entries, want %d", n, writers*perWriter+1)
	}
}

// The application appends to a log while ReadRange requests read it. Run
// with -race.
func TestRangeListConcurrentAppend(t *testing.T) {
	log := NewRangeListObject(uint16(bacnet.Trendlog), 1, "Log")
	lp := log.GetProperty(bacnet.LogBuffer).(*RangeListProperty)
	item := []byte{0x21, 0x01}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { // application
		defer wg.Done()
		for range 500 {
			log.AppendItem(item)
		}
	}()
	go func() { // ReadRange
		defer wg.Done()
		for range 500 {
			r, err := lp.ReadByPosition(1, 10)
			if err != nil {
				t.Error(err)
				return
			}
			_ = append(r.Items, []byte{0}) // must not write into the list
			_ = lp.GetValue()
		}
	}()
	wg.Wait()

	r, _ := lp.ReadByPosition(1, 1000)
	if len(r.Items) != 500 {
		t.Errorf("%d items, want 500", len(r.Items))
	}
}
