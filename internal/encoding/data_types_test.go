package encoding

import (
	"bytes"
	"reflect"
	"slices"
	"testing"
)

func TestParseVarLenNotExtendedBelow5(t *testing.T) {
	buf := []byte{
		byte(5)<<tagNumberShift | 3,
		1,
		2,
		3,
		4,
		5,
	}
	result, remaining, err := parseVarLen(5, buf)
	if err != nil {
		t.Fatal("did not expect an error")
	}
	expectedRemaining := []byte{4, 5}
	if !reflect.DeepEqual(expectedRemaining, remaining) {
		t.Errorf("expected remaining %v, %v", expectedRemaining, remaining)
	}
	expected := []byte{1, 2, 3}
	if !reflect.DeepEqual(expected, result) {
		t.Errorf("expected result %v, got %v", expected, result)
	}
}

func TestParseVarLenNotExtendedBelow254(t *testing.T) {
	header := []byte{
		byte(5)<<tagNumberShift | 5,
		42, // data is 42 bytes long
	}
	expected := make([]byte, 42)
	for i := range 42 {
		expected[i] = byte(i)
	}

	expectedRemaining := []byte{4, 5}
	buf := slices.Concat(header, expected, expectedRemaining)

	result, remaining, err := parseVarLen(5, buf)
	if err != nil {
		t.Fatal("did not expect an error")
	}
	if !reflect.DeepEqual(expectedRemaining, remaining) {
		t.Errorf("expected remaining %v, %v", expectedRemaining, remaining)
	}
	if !reflect.DeepEqual(expected, result) {
		t.Errorf("expected result %v, got %v", expected, result)
	}
}

func TestParseVarLenNotExtendedBelow65536(t *testing.T) {
	dataLen := 4087
	header := []byte{
		byte(5)<<tagNumberShift | 5,
		254, // length is coded on two bytes
		uint8((dataLen & 0xff00) >> 8),
		uint8(dataLen & 0xff),
	}
	expected := make([]byte, dataLen)
	for i := range dataLen {
		expected[i] = byte(i)
	}

	expectedRemaining := []byte{4, 5}
	buf := slices.Concat(header, expected, expectedRemaining)

	result, remaining, err := parseVarLen(5, buf)
	if err != nil {
		t.Fatal("did not expect an error")
	}
	if !reflect.DeepEqual(expectedRemaining, remaining) {
		t.Errorf("expected remaining %v, %v", expectedRemaining, remaining)
	}
	if !reflect.DeepEqual(expected, result) {
		t.Errorf("expected result %v, got %v", expected, result)
	}
}

func TestParseVarLenNotExtended65536AndAbove(t *testing.T) {
	dataLen := 1284325
	header := []byte{
		byte(5)<<tagNumberShift | 5,
		255, // length is coded on four bytes
		uint8((dataLen & 0xff000000) >> 24),
		uint8((dataLen & 0x00ff0000) >> 16),
		uint8((dataLen & 0x0000ff00) >> 8),
		uint8(dataLen & 0x000000ff),
	}
	expected := make([]byte, dataLen)
	for i := range dataLen {
		expected[i] = byte(i)
	}

	expectedRemaining := []byte{4, 5}
	buf := slices.Concat(header, expected, expectedRemaining)

	result, remaining, err := parseVarLen(5, buf)
	if err != nil {
		t.Fatal("did not expect an error")
	}
	if !reflect.DeepEqual(expectedRemaining, remaining) {
		t.Errorf("expected remaining %v, %v", expectedRemaining, remaining)
	}
	if !reflect.DeepEqual(expected, result) {
		t.Errorf("expected result %v, got %v", expected, result)
	}
}

func TestParseVarLenExtendedBelow5(t *testing.T) {
	buf := []byte{
		0xf3,
		0x66, // extended tag
		1,
		2,
		3,
		4,
		5,
	}
	result, remaining, err := parseVarLen(15, buf)
	if err != nil {
		t.Fatal("did not expect an error")
	}
	expectedRemaining := []byte{4, 5}
	if !reflect.DeepEqual(expectedRemaining, remaining) {
		t.Errorf("expected remaining %v, %v", expectedRemaining, remaining)
	}
	expected := []byte{1, 2, 3}
	if !reflect.DeepEqual(expected, result) {
		t.Errorf("expected result %v, got %v", expected, result)
	}
}

func TestParseVarLenExtendedBelow254(t *testing.T) {
	dataLen := 42
	header := []byte{
		0xf5,
		0x66, // extended tag
		byte(dataLen & 0xff),
	}
	expected := make([]byte, 42)
	for i := range 42 {
		expected[i] = byte(i)
	}

	expectedRemaining := []byte{4, 5}
	buf := slices.Concat(header, expected, expectedRemaining)

	result, remaining, err := parseVarLen(15, buf)
	if err != nil {
		t.Fatal("did not expect an error")
	}
	if !reflect.DeepEqual(expectedRemaining, remaining) {
		t.Errorf("expected remaining %v, %v", expectedRemaining, remaining)
	}
	if !reflect.DeepEqual(expected, result) {
		t.Errorf("expected result %v, got %v", expected, result)
	}
}

func TestParseVarLenExtendedBelow65536(t *testing.T) {
	dataLen := 4087
	header := []byte{
		0xf5,
		0x66, // extended tag
		254,  // length is coded on two bytes
		uint8((dataLen & 0xff00) >> 8),
		uint8(dataLen & 0xff),
	}
	expected := make([]byte, dataLen)
	for i := range dataLen {
		expected[i] = byte(i)
	}

	expectedRemaining := []byte{4, 5}
	buf := slices.Concat(header, expected, expectedRemaining)

	result, remaining, err := parseVarLen(15, buf)
	if err != nil {
		t.Fatal("did not expect an error")
	}
	if !reflect.DeepEqual(expectedRemaining, remaining) {
		t.Errorf("expected remaining %v, %v", expectedRemaining, remaining)
	}
	if !reflect.DeepEqual(expected, result) {
		t.Errorf("expected result %v, got %v", expected, result)
	}
}

func TestParseVarLenExtended65536AndAbove(t *testing.T) {
	dataLen := 1284325
	header := []byte{
		0xf5,
		0x66, // extended tag
		255,  // length is coded on four bytes
		uint8((dataLen & 0xff000000) >> 24),
		uint8((dataLen & 0x00ff0000) >> 16),
		uint8((dataLen & 0x0000ff00) >> 8),
		uint8(dataLen & 0x000000ff),
	}
	expected := make([]byte, dataLen)
	for i := range dataLen {
		expected[i] = byte(i)
	}

	expectedRemaining := []byte{4, 5}
	buf := slices.Concat(header, expected, expectedRemaining)

	result, remaining, err := parseVarLen(15, buf)
	if err != nil {
		t.Fatal("did not expect an error")
	}
	if !reflect.DeepEqual(expectedRemaining, remaining) {
		t.Errorf("expected remaining %v, %v", expectedRemaining, remaining)
	}
	if !reflect.DeepEqual(expected, result) {
		t.Errorf("expected result %v, got %v", expected, result)
	}
}

func TestUnsigned16MarshalPrimitive(t *testing.T) {
	u := Unsigned16{value: 0x1234}

	// tag: application (0b0), number: 2 (unsigned int), len: 2
	expected := []byte{0x22, 0x12, 0x34}

	result, err := u.MarshalPrimitive()
	if err != nil {
		t.Fatalf("did not expect error: %v", err)
	}
	if !reflect.DeepEqual(expected, result) {
		t.Errorf("expected %v, got %v", expected, result)
	}

	u = Unsigned16{value: 0x0042}

	// leading zero byte is stripped, len: 1
	expected = []byte{0x21, 0x42}

	result, err = u.MarshalPrimitive()
	if err != nil {
		t.Fatalf("did not expect error: %v", err)
	}
	if !reflect.DeepEqual(expected, result) {
		t.Errorf("expected %v, got %v", expected, result)
	}

	u = Unsigned16{value: 0x0000}

	// zero value: must still encode as 1 byte per BACnet standard
	expected = []byte{0x21, 0x00}

	result, err = u.MarshalPrimitive()
	if err != nil {
		t.Fatalf("did not expect error: %v", err)
	}
	if !reflect.DeepEqual(expected, result) {
		t.Errorf("expected %v, got %v", expected, result)
	}
}

func TestUnsignedMarshalPrimitive(t *testing.T) {
	u := Unsigned{
		value: uint64(0x1122334455667788),
	}

	// tag: 0b0010
	// class: 0b0
	// len: 0b101 + next byte: 0x8
	expected := []byte{
		0x25,
		0x8,
		0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88,
	}

	result, err := u.MarshalPrimitive()
	if err != nil {
		t.Fatalf("did not expect error: %v", err)
	}

	if !reflect.DeepEqual(expected, result) {
		t.Errorf("expected %v, got %v", expected, result)
	}

	u = Unsigned{
		value: uint64(0x22334455667788),
	}
	// tag: 0b0010
	// class: 0b0
	// len: 0b101 + next byte: 0x7
	expected = []byte{
		0x25,
		0x7,
		0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88,
	}

	result, err = u.MarshalPrimitive()
	if err != nil {
		t.Fatalf("did not expect error: %v", err)
	}

	if !reflect.DeepEqual(expected, result) {
		t.Errorf("expected %v, got %v", expected, result)
	}

	u = Unsigned{
		value: uint64(0x4455667788),
	}
	// tag: 0b0010
	// class: 0b0
	// len: 0b101 + next byte: 0x5
	expected = []byte{
		0x25,
		0x5,
		0x44, 0x55, 0x66, 0x77, 0x88,
	}

	result, err = u.MarshalPrimitive()
	if err != nil {
		t.Fatalf("did not expect error: %v", err)
	}

	if !reflect.DeepEqual(expected, result) {
		t.Errorf("expected %v, got %v", expected, result)
	}

	u = Unsigned{
		value: uint64(0x55667788),
	}
	// tag: 0b0010
	// class: 0b0
	// len: 0b100
	expected = []byte{
		0x24,
		0x55, 0x66, 0x77, 0x88,
	}

	result, err = u.MarshalPrimitive()
	if err != nil {
		t.Fatalf("did not expect error: %v", err)
	}

	if !reflect.DeepEqual(expected, result) {
		t.Errorf("expected %v, got %v", expected, result)
	}
}

func TestBitStringSetBit(t *testing.T) {
	tests := []struct {
		name string
		bs   *BitString
		bits []uint
		want []byte
	}{
		{"empty", NewBitString(), nil, []byte{0x81, 0x00}},
		{"fixed length, none set", NewBitStringLen(4), nil, []byte{0x82, 0x04, 0x00}},
		{"fixed length, bit 1", NewBitStringLen(4), []uint{1}, []byte{0x82, 0x04, 0x40}},
		{"grows to bit 0", NewBitString(), []uint{0}, []byte{0x82, 0x07, 0x80}},
		// Bit 5 set after bit 12 goes in the first octet, not the last one.
		{"two octets, any order", NewBitString(), []uint{12, 5}, []byte{0x83, 0x03, 0x04, 0x08}},
		{"grows within the last octet", NewBitStringLen(3), []uint{5}, []byte{0x82, 0x02, 0x04}},
		{"beyond fixed length", NewBitStringLen(4), []uint{9}, []byte{0x83, 0x06, 0x00, 0x40}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, n := range tt.bits {
				tt.bs.SetBit(n)
			}
			got, _ := tt.bs.MarshalPrimitive()
			if !slices.Equal(got, tt.want) {
				t.Errorf("got % x, want % x", got, tt.want)
			}
			for _, n := range tt.bits {
				if !tt.bs.GetBit(n) {
					t.Errorf("bit %d not set", n)
				}
			}
		})
	}
}

func TestOctetString(t *testing.T) {
	for _, c := range []struct {
		value []byte
		want  []byte
	}{
		{nil, []byte{0x60}},
		{[]byte{1, 2, 3}, []byte{0x63, 1, 2, 3}},
		{[]byte{1, 2, 3, 4, 5, 6}, []byte{0x65, 0x06, 1, 2, 3, 4, 5, 6}},
	} {
		got, _ := NewOctetString(c.value).MarshalPrimitive()
		if !bytes.Equal(got, c.want) {
			t.Errorf("MarshalPrimitive(% x) = % x, want % x", c.value, got, c.want)
		}
		var o OctetString
		rest, err := o.Unmarshal(append(got, 0xAA))
		if err != nil || !bytes.Equal(o.Value(), c.value) || !bytes.Equal(rest, []byte{0xAA}) {
			t.Errorf("Unmarshal(% x) = % x, rest % x, %v", got, o.Value(), rest, err)
		}
	}
	if tagged, _ := NewOctetString([]byte{9}).MarshalTagged(2); !bytes.Equal(tagged, []byte{0x29, 9}) {
		t.Errorf("MarshalTagged = % x", tagged)
	}
	var o OctetString
	if _, err := o.Unmarshal([]byte{0x21, 0x05}); err == nil {
		t.Error("unsigned accepted as an octet string")
	}
}

func TestBACnetArrayFiltered(t *testing.T) {
	a := NewBACnetArray[*Enumerated]()
	for _, v := range []uint32{1, 2, 3} {
		a.Append(NewEnumerated(v))
	}
	f := a.Filtered(func(e *Enumerated) bool { return e.Value() != 2 })
	if f.Len() != 2 || a.Len() != 3 {
		t.Fatalf("filtered len %d, original len %d", f.Len(), a.Len())
	}
	if e, _ := f.Get(2); e.Value() != 3 {
		t.Errorf("second element = %d, want 3", e.Value())
	}
}
