package servicelayer

import (
	"bytes"
	"slices"
	"testing"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
	"github.com/REQUEA/bacnet/objectmodel"
)

// buildUnsignedBytes encodes a uint64 as a BACnet application-tagged Unsigned.
func buildUnsignedBytes(v uint64) []byte {
	u := &encoding.Unsigned{}
	u.SetValue(v)
	b, _ := u.MarshalPrimitive()
	return b
}

// --- ReadRangeAck marshal/unmarshal roundtrip ---

func TestReadRangeAckMarshalUnmarshal(t *testing.T) {
	var ack ReadRangeAck
	ack.ObjectIdentifier.SetFromValues(uint16(bacnet.AnalogInput), 42)
	ack.PropertyIdentifier.SetValue(uint32(bacnet.LogBuffer))
	ack.FirstItem = true
	ack.LastItem = true
	ack.ItemCount = 2
	ack.ItemData = append(buildUnsignedBytes(100), buildUnsignedBytes(200)...)

	data, err := ack.Marshal()
	if err != nil {
		t.Fatalf("Marshal failed: %v", err)
	}

	got, err := UnmarshalReadRangeAck(data)
	if err != nil {
		t.Fatalf("UnmarshalReadRangeAck failed: %v", err)
	}
	if got.ObjectIdentifier.Instance() != 42 {
		t.Errorf("expected instance 42, got %d", got.ObjectIdentifier.Instance())
	}
	if got.ItemCount != 2 {
		t.Errorf("expected ItemCount=2, got %d", got.ItemCount)
	}
	if !got.FirstItem || !got.LastItem {
		t.Errorf("expected FirstItem=true LastItem=true, got %v %v", got.FirstItem, got.LastItem)
	}
	if got.MoreItems {
		t.Errorf("expected MoreItems=false, got true")
	}
	if len(got.ItemData) != len(ack.ItemData) {
		t.Errorf("ItemData length mismatch: got %d, want %d", len(got.ItemData), len(ack.ItemData))
	}
}

func TestReadRangeAckWithFirstSequenceNumber(t *testing.T) {
	var ack ReadRangeAck
	ack.ObjectIdentifier.SetFromValues(uint16(bacnet.AnalogInput), 5)
	ack.PropertyIdentifier.SetValue(uint32(bacnet.LogBuffer))
	ack.FirstItem = false
	ack.LastItem = false
	ack.MoreItems = true
	ack.ItemCount = 1
	ack.ItemData = buildUnsignedBytes(42)
	fsn := &encoding.Unsigned{}
	fsn.SetValue(100)
	ack.FirstSequenceNumber.Set(fsn)

	data, err := ack.Marshal()
	if err != nil {
		t.Fatalf("Marshal failed: %v", err)
	}
	got, err := UnmarshalReadRangeAck(data)
	if err != nil {
		t.Fatalf("UnmarshalReadRangeAck failed: %v", err)
	}
	if !got.MoreItems {
		t.Errorf("expected MoreItems=true")
	}
	if !got.FirstSequenceNumber.Present() {
		t.Errorf("expected FirstSequenceNumber to be present")
	} else if got.FirstSequenceNumber.Get().Value() != 100 {
		t.Errorf("expected FirstSequenceNumber=100, got %d", got.FirstSequenceNumber.Get().Value())
	}
}

// --- Server handler tests ---

func TestReadRange_NotRangeProperty(t *testing.T) {
	client, server, serverAddr := makeLoopbackPair(t)
	ctx, cancel := reqCtx(t)
	defer cancel()

	// Add an AnalogInputObject: PresentValue does not implement RangeProperty.
	ai := objectmodel.NewAnalogInputObject(42, "AI42", bacnet.NoUnits)
	if err := server.AddObject(server.Device(), ai); err != nil {
		t.Fatal(err)
	}

	_, err := client.ReadRange(ctx, serverAddr, ReadRangeSpec{
		ObjType:  uint16(bacnet.AnalogInput),
		Instance: 42,
		PropID:   bacnet.PresentValue,
	})
	if err == nil {
		t.Fatal("expected error when property does not implement RangeProperty, got nil")
	}
}

func TestReadRange_ByPosition(t *testing.T) {
	client, server, serverAddr := makeLoopbackPair(t)
	ctx, cancel := reqCtx(t)
	defer cancel()

	// Create a RangeListObject with 3 items.
	obj := objectmodel.NewRangeListObject(uint16(bacnet.Trendlog), 55, "Log1")
	obj.AppendItem(buildUnsignedBytes(10))
	obj.AppendItem(buildUnsignedBytes(20))
	obj.AppendItem(buildUnsignedBytes(30))
	if err := server.AddObject(server.Device(), obj); err != nil {
		t.Fatal(err)
	}

	ack, err := client.ReadRange(ctx, serverAddr, ReadRangeSpec{
		ObjType:    uint16(bacnet.Trendlog),
		Instance:   55,
		PropID:     bacnet.LogBuffer,
		ByPosition: &ReadRangeByPosition{ReferenceIndex: 1, Count: 10},
	})
	if err != nil {
		t.Fatalf("ReadRange failed: %v", err)
	}
	if ack.ItemCount != 3 {
		t.Errorf("expected ItemCount=3, got %d", ack.ItemCount)
	}
	if !ack.FirstItem {
		t.Error("expected FirstItem=true")
	}
	if !ack.LastItem {
		t.Error("expected LastItem=true")
	}
	if ack.MoreItems {
		t.Error("expected MoreItems=false")
	}
	if len(ack.ItemData) == 0 {
		t.Error("expected non-empty ItemData")
	}
}

func TestReadRange_ByPosition_Partial(t *testing.T) {
	client, server, serverAddr := makeLoopbackPair(t)
	ctx, cancel := reqCtx(t)
	defer cancel()

	obj := objectmodel.NewRangeListObject(uint16(bacnet.Trendlog), 56, "Log2")
	obj.AppendItem(buildUnsignedBytes(1))
	obj.AppendItem(buildUnsignedBytes(2))
	obj.AppendItem(buildUnsignedBytes(3))
	obj.AppendItem(buildUnsignedBytes(4))
	obj.AppendItem(buildUnsignedBytes(5))
	if err := server.AddObject(server.Device(), obj); err != nil {
		t.Fatal(err)
	}

	// Read only 2 items starting at position 2.
	ack, err := client.ReadRange(ctx, serverAddr, ReadRangeSpec{
		ObjType:    uint16(bacnet.Trendlog),
		Instance:   56,
		PropID:     bacnet.LogBuffer,
		ByPosition: &ReadRangeByPosition{ReferenceIndex: 2, Count: 2},
	})
	if err != nil {
		t.Fatalf("ReadRange failed: %v", err)
	}
	if ack.ItemCount != 2 {
		t.Errorf("expected ItemCount=2, got %d", ack.ItemCount)
	}
	if ack.FirstItem {
		t.Error("expected FirstItem=false (not starting at first item)")
	}
	if ack.LastItem {
		t.Error("expected LastItem=false (more items remain)")
	}
}

func TestReadRange_UnknownObject(t *testing.T) {
	client, _, serverAddr := makeLoopbackPair(t)
	ctx, cancel := reqCtx(t)
	defer cancel()

	_, err := client.ReadRange(ctx, serverAddr, ReadRangeSpec{
		ObjType:  uint16(bacnet.Trendlog),
		Instance: 9999,
		PropID:   bacnet.LogBuffer,
	})
	if err == nil {
		t.Fatal("expected error for unknown object, got nil")
	}
}

func TestReadRange_ByTime(t *testing.T) {
	client, server, serverAddr := makeLoopbackPair(t)
	ctx, cancel := reqCtx(t)
	defer cancel()

	t0 := time.Date(2026, 11, 27, 10, 0, 0, 0, time.Local)
	obj := objectmodel.NewRangeListObject(uint16(bacnet.Trendlog), 57, "Log3")
	for i := range 4 {
		obj.AppendRecord(t0.Add(time.Duration(i)*time.Minute), buildUnsignedBytes(uint64(i)))
	}
	if err := server.AddObject(server.Device(), obj); err != nil {
		t.Fatal(err)
	}
	ack, err := client.ReadRange(ctx, serverAddr, ReadRangeSpec{
		ObjType:  uint16(bacnet.Trendlog),
		Instance: 57,
		PropID:   bacnet.LogBuffer,
		ByTime:   &ReadRangeByTime{ReferenceTime: t0.Add(30 * time.Second), Count: 2},
	})
	if err != nil {
		t.Fatalf("ReadRange failed: %v", err)
	}
	want := slices.Concat(buildUnsignedBytes(1), buildUnsignedBytes(2))
	if ack.ItemCount != 2 || !bytes.Equal(ack.ItemData, want) || ack.FirstItem || ack.LastItem ||
		!ack.FirstSequenceNumber.Present() || ack.FirstSequenceNumber.Get().Value() != 2 {
		t.Errorf("ack %+v, want the records numbered 2 and 3", ack)
	}
}

func TestReadRangeErrors(t *testing.T) {
	sh, mock := makeTestSetup()
	obj := objectmodel.NewRangeListObject(uint16(bacnet.Trendlog), 1, "Log")
	obj.AppendItem(buildUnsignedBytes(1))
	if err := sh.AddObject(sh.Device(), obj); err != nil {
		t.Fatal(err)
	}
	readRange := func(id uint, propID bacnet.PropertyIdentifier, edit func(*ReadRangeRequest)) []byte {
		var req ReadRangeRequest
		req.objectIdentifier.SetFromValues(uint16(bacnet.Trendlog), 1)
		req.propertyIdentifier.SetValue(uint32(propID))
		var p byPosition
		p.referenceIndex.SetValue(1)
		p.count.SetValue(1)
		req.rangeByPosition.Set(&p)
		if edit != nil {
			edit(&req)
		}
		injectAndWait(sh, buildConfirmedServiceAPDU(id, bacnet.ConfirmedServiceChoiceReadRange, marshalRequest(t, &req)))
		return lastPDU(t, mock)
	}

	readRange(1, bacnet.ObjectName, nil)
	expectError(t, mock, bacnet.ServicesError, bacnet.PropertyIsNotAList)
	readRange(2, bacnet.LogBuffer, func(r *ReadRangeRequest) {
		i := &encoding.Unsigned{}
		i.SetValue(1)
		r.propertyArrayIndex.Set(i)
	})
	expectError(t, mock, bacnet.PropertyError, bacnet.PropertyIsNotAnArray)
	pdu := readRange(3, bacnet.LogBuffer, func(r *ReadRangeRequest) { r.rangeByPosition.Get().count.SetValue(0) })
	if !bytes.Equal(pdu, []byte{0x60, 3, byte(bacnet.RejectReasonParameterOutOfRange)}) {
		t.Errorf("count 0: reply % x, want Reject parameter-out-of-range", pdu)
	}
	pdu = readRange(4, bacnet.LogBuffer, func(r *ReadRangeRequest) {
		var bt byTime
		bt.count.SetValue(1) // the zero date: year 1900, month 0
		r.rangeByPosition = encoding.Optional[*byPosition]{}
		r.rangeByTime.Set(&bt)
	})
	if !bytes.Equal(pdu, []byte{0x60, 4, byte(bacnet.RejectReasonParameterOutOfRange)}) {
		t.Errorf("unusable reference time: reply % x, want Reject parameter-out-of-range", pdu)
	}

	// The log buffer is read only with ReadRange.
	var rp ReadPropertyRequest
	rp.objectIdentifier.SetFromValues(uint16(bacnet.Trendlog), 1)
	rp.propertyIdentifier.SetValue(uint32(bacnet.LogBuffer))
	injectAndWait(sh, buildConfirmedServiceAPDU(5, bacnet.ConfirmedServiceChoiceReadProperty, marshalRequest(t, &rp)))
	expectError(t, mock, bacnet.PropertyError, bacnet.ReadAccessDenied)
}
