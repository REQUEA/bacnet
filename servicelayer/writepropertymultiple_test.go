package servicelayer

import (
	"bytes"
	"testing"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
	"github.com/REQUEA/bacnet/objectmodel"
)

// --- WritePropertyMultipleRequest marshal/unmarshal roundtrip ---

func TestWPMRequestMarshalUnmarshal(t *testing.T) {
	// Build a request with two objects and two properties each.
	nameCS := encoding.NewCharacterString("NewName")
	nameBytes, _ := nameCS.MarshalPrimitive()

	var pv1 WritePropertyValue
	pv1.PropertyIdentifier.SetValue(uint32(bacnet.ObjectName))
	pv1.Value = encoding.NewAbstract(nameBytes)

	var pv2 WritePropertyValue
	pv2.PropertyIdentifier.SetValue(uint32(bacnet.Description))
	pv2.Value = encoding.NewAbstract(nameBytes)

	var spec WriteAccessSpec
	spec.ObjectIdentifier.SetFromValues(uint16(bacnet.BacnetDevice), 1000)
	spec.ListOfProperties = []WritePropertyValue{pv1, pv2}

	req := WritePropertyMultipleRequest{WriteAccessSpecs: []WriteAccessSpec{spec}}
	data, err := req.Marshal()
	if err != nil {
		t.Fatalf("Marshal failed: %v", err)
	}

	var req2 WritePropertyMultipleRequest
	remaining, err := req2.Unmarshal(data)
	if err != nil {
		t.Fatalf("Unmarshal failed: %v", err)
	}
	if len(remaining) != 0 {
		t.Errorf("unexpected remaining bytes: %v", remaining)
	}
	if len(req2.WriteAccessSpecs) != 1 {
		t.Fatalf("expected 1 spec, got %d", len(req2.WriteAccessSpecs))
	}
	if len(req2.WriteAccessSpecs[0].ListOfProperties) != 2 {
		t.Fatalf("expected 2 properties, got %d", len(req2.WriteAccessSpecs[0].ListOfProperties))
	}
	if bacnet.PropertyIdentifier(req2.WriteAccessSpecs[0].ListOfProperties[0].PropertyIdentifier.Value()) != bacnet.ObjectName {
		t.Errorf("expected ObjectName, got %v", req2.WriteAccessSpecs[0].ListOfProperties[0].PropertyIdentifier.Value())
	}
}

// --- Server handler tests ---

func TestWPMServer_Success(t *testing.T) {
	client, server, serverAddr := makeLoopbackPair(t)
	ctx, cancel := reqCtx(t)
	defer cancel()

	nameCS := encoding.NewCharacterString("WPMUpdate")
	nameBytes, _ := nameCS.MarshalPrimitive()
	vendorCS := encoding.NewCharacterString("WPMVendor")
	vendorBytes, _ := vendorCS.MarshalPrimitive()

	var spec WriteAccessSpec
	spec.ObjectIdentifier.SetFromValues(uint16(bacnet.BacnetDevice), 1000)

	var pv1 WritePropertyValue
	pv1.PropertyIdentifier.SetValue(uint32(bacnet.ObjectName))
	pv1.Value = encoding.NewAbstract(nameBytes)

	var pv2 WritePropertyValue
	pv2.PropertyIdentifier.SetValue(uint32(bacnet.VendorName))
	pv2.Value = encoding.NewAbstract(vendorBytes)

	spec.ListOfProperties = []WritePropertyValue{pv1, pv2}

	err := client.WritePropertyMultiple(ctx, serverAddr, []WriteAccessSpec{spec})
	if err != nil {
		t.Fatalf("WritePropertyMultiple failed: %v", err)
	}

	// Verify both properties were written on the server.
	devObj := server.Device().DeviceObject()

	nameProp := devObj.GetProperty(bacnet.ObjectName)
	nameVal, ok := nameProp.GetValue().(*encoding.CharacterString)
	if !ok || nameVal.Value() != "WPMUpdate" {
		t.Errorf("expected ObjectName 'WPMUpdate', got %v", nameProp.GetValue())
	}

	vnameProp := devObj.GetProperty(bacnet.VendorName)
	vnameVal, ok2 := vnameProp.GetValue().(*encoding.CharacterString)
	if !ok2 || vnameVal.Value() != "WPMVendor" {
		t.Errorf("expected VendorName 'WPMVendor', got %v", vnameProp.GetValue())
	}
}

func TestWPMServer_UnknownObject(t *testing.T) {
	client, _, serverAddr := makeLoopbackPair(t)
	ctx, cancel := reqCtx(t)
	defer cancel()

	nameCS := encoding.NewCharacterString("Test")
	nameBytes, _ := nameCS.MarshalPrimitive()

	var spec WriteAccessSpec
	spec.ObjectIdentifier.SetFromValues(uint16(bacnet.BacnetDevice), 9999) // unknown instance

	var pv WritePropertyValue
	pv.PropertyIdentifier.SetValue(uint32(bacnet.ObjectName))
	pv.Value = encoding.NewAbstract(nameBytes)
	spec.ListOfProperties = []WritePropertyValue{pv}

	err := client.WritePropertyMultiple(ctx, serverAddr, []WriteAccessSpec{spec})
	if err == nil {
		t.Fatal("expected error for unknown object, got nil")
	}
}

func TestWPMServer_ReadOnlyProperty(t *testing.T) {
	client, server, serverAddr := makeLoopbackPair(t)
	ctx, cancel := reqCtx(t)
	defer cancel()

	devObj := server.Device().DeviceObject()

	nameCS := encoding.NewCharacterString("ShouldNotUpdate")
	nameBytes, _ := nameCS.MarshalPrimitive()
	vendorIDBytes := []byte{0x21, 0x63} // VendorIdentifier (read-only)

	var spec WriteAccessSpec
	spec.ObjectIdentifier.SetFromValues(uint16(bacnet.BacnetDevice), 1000)

	var pv1 WritePropertyValue
	pv1.PropertyIdentifier.SetValue(uint32(bacnet.ObjectName))
	pv1.Value = encoding.NewAbstract(nameBytes)

	var pv2 WritePropertyValue
	pv2.PropertyIdentifier.SetValue(uint32(bacnet.VendorIdentifier))
	pv2.Value = encoding.NewAbstract(vendorIDBytes)

	spec.ListOfProperties = []WritePropertyValue{pv1, pv2}

	err := client.WritePropertyMultiple(ctx, serverAddr, []WriteAccessSpec{spec})
	if err == nil {
		t.Fatal("expected error writing read-only property, got nil")
	}

	// The writes before the failed one are kept (ASHRAE 135, 15.10).
	currentName := devObj.GetProperty(bacnet.ObjectName).GetValue().(*encoding.CharacterString).Value()
	if currentName != "ShouldNotUpdate" {
		t.Errorf("ObjectName = %q: the write before the failed one was undone", currentName)
	}
}

func wpmValue(propID bacnet.PropertyIdentifier, value []byte) WritePropertyValue {
	var pv WritePropertyValue
	pv.PropertyIdentifier.SetValue(uint32(propID))
	pv.Value = encoding.NewAbstract(value)
	return pv
}

func TestWPMErrorNamesFirstFailedWrite(t *testing.T) {
	sh, mock, _ := setupFieldObject(t) // AV,1 with a function-backed Present_Value
	var av, dev WriteAccessSpec
	av.ObjectIdentifier.SetFromValues(uint16(bacnet.AnalogValue), 1)
	av.ListOfProperties = []WritePropertyValue{wpmValue(bacnet.PresentValue, realBytes(22))}
	dev.ObjectIdentifier.SetFromValues(uint16(bacnet.BacnetDevice), 1000)
	dev.ListOfProperties = []WritePropertyValue{
		wpmValue(bacnet.VendorIdentifier, []byte{0x21, 0x63}), // read-only: fails
		wpmValue(bacnet.Description, realBytes(1)),            // not attempted
	}
	req := WritePropertyMultipleRequest{WriteAccessSpecs: []WriteAccessSpec{av, dev}}
	injectAndWait(sh, buildConfirmedServiceAPDU(1, bacnet.ConfirmedServiceChoiceWritePropertyMultiple, marshalRequest(t, &req)))

	pdu := lastPDU(t, mock)
	want := []byte{
		0x0e, 0x91, byte(bacnet.PropertyError), 0x91, byte(bacnet.WriteAccessDenied), 0x0f,
		0x1e, 0x0c, 0x02, 0x00, 0x03, 0xe8, 0x19, byte(bacnet.VendorIdentifier), 0x1f,
	}
	if pdu[0]&0xF0 != pduError || !bytes.Equal(pdu[3:], want) {
		t.Errorf("error PDU % x, want WritePropertyMultiple-Error % x", pdu, want)
	}
	if v, _ := sh.db.GetObject(bacnet.AnalogValue, 1).GetProperty(bacnet.PresentValue).MarshalValue(); !bytes.Equal(v, realBytes(22)) {
		t.Errorf("Present_Value % x: the write before the failure was not made", v)
	}
}

func TestWriteArrayElement(t *testing.T) {
	sh, mock := makeTestSetup()
	obj := objectmodel.NewObjectBase(bacnet.MultiStateValue, 1, "Mode")
	text := objectmodel.NewBACnetArrayProperty[*encoding.CharacterString](false)
	_ = text.SetValue(stateTexts("Off", "On"))
	_ = obj.SetProperty(bacnet.StateText, text)
	if err := sh.AddObject(sh.Device(), obj); err != nil {
		t.Fatal(err)
	}
	write := func(propID bacnet.PropertyIdentifier, index uint64, value []byte) {
		t.Helper()
		req := WritePropertyRequest{propertyValue: encoding.NewAbstract(value)}
		req.objectIdentifier.SetFromValues(uint16(bacnet.MultiStateValue), 1)
		req.propertyIdentifier.SetValue(uint32(propID))
		i := &encoding.Unsigned{}
		i.SetValue(index)
		req.propertyArrayIndex.Set(i)
		injectAndWait(sh, buildConfirmedServiceAPDU(1, bacnet.ConfirmedServiceChoiceWriteProperty, marshalRequest(t, &req)))
	}
	auto, _ := encoding.NewCharacterString("Auto").MarshalPrimitive()

	write(bacnet.StateText, 2, auto)
	expectSimpleAck(t, mock)
	if e, _ := text.GetAt(2); e.(*encoding.CharacterString).Value() != "Auto" {
		t.Errorf("State_Text[2] = %v", e)
	}
	if e, _ := text.GetAt(1); e.(*encoding.CharacterString).Value() != "Off" {
		t.Errorf("State_Text[1] = %v: another element changed", e)
	}
	write(bacnet.StateText, 3, auto)
	expectError(t, mock, bacnet.PropertyError, bacnet.InvalidArrayIndex)
	write(bacnet.StateText, 0, []byte{0x21, 0x05})
	expectError(t, mock, bacnet.PropertyError, bacnet.WriteAccessDenied)
	write(bacnet.StateText, 1, realBytes(1))
	expectError(t, mock, bacnet.PropertyError, bacnet.InvalidDataType)
	write(bacnet.ObjectName, 1, auto)
	expectError(t, mock, bacnet.PropertyError, bacnet.PropertyIsNotAnArray)
}

func stateTexts(s ...string) *encoding.BACnetArray[*encoding.CharacterString] {
	a := encoding.NewBACnetArray[*encoding.CharacterString]()
	for _, v := range s {
		a.Append(encoding.NewCharacterString(v))
	}
	return a
}
