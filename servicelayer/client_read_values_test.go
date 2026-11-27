package servicelayer

import (
	"reflect"
	"testing"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/objectmodel"
)

// A property holding several values, or none, is decoded whole.
func TestClientReadPropertyValues(t *testing.T) {
	client, server, serverAddr := makeLoopbackPair(t)
	ao := objectmodel.NewAnalogOutputObject(1, "AO", bacnet.NoUnits, 0)
	if err := server.AddObject(server.Device(), ao); err != nil {
		t.Fatal(err)
	}
	read := func(prop bacnet.PropertyIdentifier) any {
		t.Helper()
		ctx, cancel := reqCtx(t)
		defer cancel()
		v, err := client.ReadProperty(ctx, serverAddr, uint16(bacnet.AnalogOutput), 1, prop, nil)
		if err != nil {
			t.Fatalf("ReadProperty(%v): %v", prop, err)
		}
		return v
	}
	readValues := func(objType bacnet.ObjectType, instance uint32, prop bacnet.PropertyIdentifier) ([]any, error) {
		t.Helper()
		ctx, cancel := reqCtx(t)
		defer cancel()
		return client.ReadPropertyValues(ctx, serverAddr, uint16(objType), instance, prop, nil)
	}

	// Priority_Array: 16 NULLs.
	pa, ok := read(bacnet.PriorityArray).([]any)
	if !ok || len(pa) != 16 {
		t.Fatalf("Priority_Array = %#v, want 16 values", read(bacnet.PriorityArray))
	}
	for i, v := range pa {
		if v != nil {
			t.Errorf("Priority_Array[%d] = %#v, want nil", i+1, v)
		}
	}

	// A single value is returned alone by ReadProperty, in a slice by
	// ReadPropertyValues.
	if v := read(bacnet.PresentValue); v != float32(0) {
		t.Errorf("Present_Value = %#v", v)
	}
	if v, err := readValues(bacnet.AnalogOutput, 1, bacnet.PresentValue); err != nil || !reflect.DeepEqual(v, []any{float32(0)}) {
		t.Errorf("ReadPropertyValues(Present_Value) = %#v, %v", v, err)
	}

	// Object_List: the device and the AO.
	ol, err := readValues(bacnet.BacnetDevice, 1000, bacnet.ObjectList)
	want := []any{uint32(bacnet.BacnetDevice)<<22 | 1000, uint32(bacnet.AnalogOutput)<<22 | 1}
	if err != nil || !reflect.DeepEqual(ol, want) {
		t.Errorf("Object_List = %#v, %v; want %#v", ol, err, want)
	}

	// Device_Address_Binding: an empty list.
	ctx, cancel := reqCtx(t)
	defer cancel()
	dab, err := client.ReadProperty(ctx, serverAddr, uint16(bacnet.BacnetDevice), 1000, bacnet.DeviceAddressBinding, nil)
	if err != nil || !reflect.DeepEqual(dab, []any{}) {
		t.Errorf("Device_Address_Binding = %#v, %v; want an empty list", dab, err)
	}
}
