package gateway

import (
	"bytes"
	"slices"
	"testing"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/objectmodel"
)

// A gateway that maps non-BACnet data into its own device organizes it with
// Structured Views (ASHRAE 135 H.2.3.1, 12.29).
func TestGatewayStructuredView(t *testing.T) {
	f := newFixture(t)
	rd, err := f.gw.SetRouterDevice(newDevice(100, "Router"))
	if err != nil {
		t.Fatal(err)
	}
	temp := objectmodel.NewAnalogInputObject(1, "Boiler temperature", bacnet.DegreesCelsius)
	pressure := objectmodel.NewAnalogInputObject(2, "Boiler pressure", bacnet.NoUnits)
	for _, o := range []objectmodel.Object{temp, pressure} {
		if err := rd.AddObject(o); err != nil {
			t.Fatal(err)
		}
	}
	remote := bacnet.BACnetObjectIdentifier(uint32(bacnet.BacnetDevice)<<22 | 7)
	remotePV := bacnet.BACnetObjectIdentifier(uint32(bacnet.AnalogValue)<<22 | 3)
	boiler, err := objectmodel.NewStructuredViewObject(1, "Boiler", bacnet.NodeTypeEquipment,
		objectmodel.SubordinateOf(temp, "flow temperature"),
		objectmodel.SubordinateOf(pressure, "pressure"),
		objectmodel.Subordinate{Device: remote, Object: remotePV, Annotation: "setpoint", NodeType: bacnet.NodeTypePoint},
	)
	if err != nil {
		t.Fatal(err)
	}
	boiler.SetNodeSubtype("Gas boiler")
	if err := rd.AddObject(boiler); err != nil {
		t.Fatal(err)
	}
	mustStart(t, f.gw)
	addr := f.waitRemote(t, 100).Address()

	read := func(prop bacnet.PropertyIdentifier, index *uint) any {
		t.Helper()
		v, err := f.client.ReadProperty(t.Context(), addr, uint16(bacnet.StructuredView), 1, prop, index)
		if err != nil {
			t.Fatalf("%v: %v", prop, err)
		}
		return v
	}
	idx := func(i uint) *uint { return &i }

	if v := read(bacnet.NodeType, nil); v != uint32(bacnet.NodeTypeEquipment) {
		t.Errorf("Node_Type = %v", v)
	}
	if v := read(bacnet.NodeSubtype, nil); v != "Gas boiler" {
		t.Errorf("Node_Subtype = %v", v)
	}
	// BACnetDeviceObjectReference: device-identifier [0] only for another
	// device, object-identifier [1].
	ai1 := []byte{0x1C, 0x00, 0x00, 0x00, 0x01}
	ai2 := []byte{0x1C, 0x00, 0x00, 0x00, 0x02}
	ref3 := []byte{0x0C, 0x02, 0x00, 0x00, 0x07, 0x1C, 0x00, 0x80, 0x00, 0x03}
	if v, _ := read(bacnet.SubordinateList, nil).([]byte); !bytes.Equal(v, slices.Concat(ai1, ai2, ref3)) {
		t.Errorf("Subordinate_List = % x", v)
	}
	if v := read(bacnet.SubordinateList, idx(0)); v != uint64(3) {
		t.Errorf("Subordinate_List size = %v", v)
	}
	if v, _ := read(bacnet.SubordinateList, idx(3)).([]byte); !bytes.Equal(v, ref3) {
		t.Errorf("Subordinate_List[3] = % x", v)
	}
	if v := read(bacnet.SubordinateAnnotations, idx(2)); v != "pressure" {
		t.Errorf("Subordinate_Annotations[2] = %v", v)
	}
	if v := read(bacnet.SubordinateNodeTypes, nil); !slices.Equal(v.([]any),
		[]any{uint32(bacnet.NodeTypeUnknown), uint32(bacnet.NodeTypeUnknown), uint32(bacnet.NodeTypePoint)}) {
		t.Errorf("Subordinate_Node_Types = %v", v)
	}
	list, _ := read(bacnet.PropertyList, nil).([]any)
	for _, want := range []bacnet.PropertyIdentifier{
		bacnet.NodeType, bacnet.NodeSubtype, bacnet.SubordinateList, bacnet.SubordinateAnnotations, bacnet.SubordinateNodeTypes,
	} {
		if !slices.Contains(list, any(uint32(want))) {
			t.Errorf("Property_List %v lacks %v", list, want)
		}
	}
	types, err := f.client.ReadProperty(t.Context(), addr, uint16(bacnet.BacnetDevice), 100, bacnet.ProtocolObjectTypesSupported, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Tagged BIT STRING with an extended length: tag, length, unused bits,
	// then the bits, MSB first.
	bits, _ := types.([]byte)
	const sv = uint(bacnet.ObjectTypesSupportedStructuredView)
	if len(bits) < 3+int(sv/8)+1 || bits[3+sv/8]&(0x80>>(sv%8)) == 0 {
		t.Errorf("Protocol_Object_Types_Supported % x lacks Structured View", bits)
	}

	// Clients cannot change the hierarchy.
	if err := f.client.WriteProperty(t.Context(), addr, uint16(bacnet.StructuredView), 1, bacnet.SubordinateList, idx(1), ai2, nil); err == nil {
		t.Error("Subordinate_List written by a client")
	}

	// The application can.
	if err := boiler.SetSubordinates(objectmodel.SubordinateOf(temp, "")); err != nil {
		t.Fatal(err)
	}
	if v := read(bacnet.SubordinateAnnotations, idx(0)); v != uint64(1) {
		t.Errorf("Subordinate_Annotations size %v after SetSubordinates, want 1", v)
	}
	if err := boiler.SetSubordinates(objectmodel.Subordinate{Device: remotePV, Object: remotePV}); err == nil {
		t.Error("subordinate with a Device that is not a device accepted")
	}
}
