package servicelayer

import (
	"bytes"
	"testing"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/objectmodel"
)

// A Trend Log logging the changes of a setpoint: a client writes the
// setpoint, then reads the records with ReadRange and empties the log.
func TestTrendLogThroughServices(t *testing.T) {
	client, server, serverAddr := makeLoopbackPair(t)
	sp := objectmodel.NewAnalogValueObject(1, "Setpoint", bacnet.DegreesCelsius)
	if err := server.AddObject(server.Device(), sp); err != nil {
		t.Fatal(err)
	}
	log, err := objectmodel.NewTrendLog(1, "Setpoint log", objectmodel.TrendLogConfig{
		BufferSize: 50, LoggingType: bacnet.LoggingCOV, Object: sp, Property: bacnet.PresentValue, Enable: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := server.AddObject(server.Device(), log); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := reqCtx(t)
	defer cancel()
	for _, v := range [][]byte{{0x44, 0x41, 0xA0, 0, 0}, {0x44, 0x41, 0xA8, 0, 0}} { // 20, 21
		if err := client.WriteProperty(ctx, serverAddr, uint16(bacnet.AnalogValue), 1, bacnet.PresentValue, nil, v, nil); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := client.ReadProperty(ctx, serverAddr, uint16(bacnet.Trendlog), 1, bacnet.RecordCount, nil); err != nil || n != uint64(2) {
		t.Fatalf("Record_Count = %v, %v; want 2", n, err)
	}
	ack, err := client.ReadRange(ctx, serverAddr, ReadRangeSpec{
		ObjType: uint16(bacnet.Trendlog), Instance: 1, PropID: bacnet.LogBuffer,
		ByPosition: &ReadRangeByPosition{ReferenceIndex: 1, Count: 10},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Two BACnetLogRecords, each with the REAL value written.
	for _, real := range [][]byte{{0x1E, 0x2C, 0x41, 0xA0, 0, 0, 0x1F}, {0x1E, 0x2C, 0x41, 0xA8, 0, 0, 0x1F}} {
		if !bytes.Contains(ack.ItemData, real) {
			t.Errorf("records % x lack % x", ack.ItemData, real)
		}
	}
	if ack.ItemCount != 2 || !ack.FirstItem || !ack.LastItem {
		t.Errorf("ack %+v", ack)
	}

	if err := client.WriteProperty(ctx, serverAddr, uint16(bacnet.Trendlog), 1, bacnet.RecordCount, nil, []byte{0x21, 0x00}, nil); err != nil {
		t.Fatal(err)
	}
	if n, err := client.ReadProperty(ctx, serverAddr, uint16(bacnet.Trendlog), 1, bacnet.TotalRecordCount, nil); err != nil || n != uint64(3) {
		t.Errorf("Total_Record_Count = %v, %v; want 3 (two values, buffer purged)", n, err)
	}
	// Tag, length and unused bits, then the bits.
	types, err := client.ReadProperty(ctx, serverAddr, uint16(bacnet.BacnetDevice), 1000, bacnet.ProtocolObjectTypesSupported, nil)
	if b, ok := types.([]byte); err != nil || !ok || len(b) < 6 || b[3+bacnet.ObjectTypesSupportedTrendLog/8]&(0x80>>(bacnet.ObjectTypesSupportedTrendLog%8)) == 0 {
		t.Errorf("Protocol_Object_Types_Supported = % x, %v: no Trend Log", types, err)
	}
}
