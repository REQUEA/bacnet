package encoding

import (
	"bytes"
	"errors"
	"reflect"
	"testing"
)

type marshalFunc func() ([]byte, error)

func checkMarshal(t *testing.T, name string, f marshalFunc, want []byte) {
	t.Helper()
	got, err := f()
	if err != nil {
		t.Errorf("%s: unexpected error %v", name, err)
		return
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s = % x, want % x", name, got, want)
	}
}

func TestMarshalReal(t *testing.T) {
	r := &Real{}
	r.SetValue(20)
	checkMarshal(t, "primitive", r.MarshalPrimitive, []byte{0x44, 0x41, 0xA0, 0x00, 0x00})
	checkMarshal(t, "context 3", func() ([]byte, error) { return r.MarshalTagged(3) }, []byte{0x3C, 0x41, 0xA0, 0x00, 0x00})
	checkMarshal(t, "context 20", func() ([]byte, error) { return r.MarshalTagged(20) }, []byte{0xFC, 0x14, 0x41, 0xA0, 0x00, 0x00})
	if _, err := r.MarshalTagged(255); err == nil {
		t.Error("tag 255 accepted")
	}

	var back Real
	if _, err := back.Unmarshal([]byte{0x44, 0x41, 0xA0, 0x00, 0x00}); err != nil || back.Value() != 20 {
		t.Errorf("round trip: %v, %v", back.Value(), err)
	}
}

func TestDouble(t *testing.T) {
	d := &Double{}
	d.SetValue(1)
	value := []byte{0x3F, 0xF0, 0, 0, 0, 0, 0, 0}
	primitive := append([]byte{0x55, 0x08}, value...)
	checkMarshal(t, "primitive", d.MarshalPrimitive, primitive)
	checkMarshal(t, "context 2", func() ([]byte, error) { return d.MarshalTagged(2) }, append([]byte{0x2D, 0x08}, value...))
	checkMarshal(t, "context 20", func() ([]byte, error) { return d.MarshalTagged(20) }, append([]byte{0xFD, 0x14, 0x08}, value...))
	if _, err := d.MarshalTagged(255); err == nil {
		t.Error("tag 255 accepted")
	}

	for _, tc := range []struct {
		name string
		buf  []byte
	}{
		{"application", primitive},
		{"context 2", append([]byte{0x2D, 0x08}, value...)},
		{"context 20", append([]byte{0xFD, 0x14, 0x08}, value...)},
	} {
		var back Double
		rest, err := back.Unmarshal(append(tc.buf, 0xAA))
		if err != nil || back.Value() != 1 || !bytes.Equal(rest, []byte{0xAA}) {
			t.Errorf("%s: value %v, rest % x, err %v", tc.name, back.Value(), rest, err)
		}
	}

	v, err := DecodeApplicationValue(primitive)
	if err != nil || v != float64(1) {
		t.Errorf("DecodeApplicationValue = %v, %v", v, err)
	}

	for _, tc := range []struct {
		name string
		buf  []byte
	}{
		{"wrong application tag", append([]byte{0x45, 0x08}, value...)},
		{"length 4", []byte{0x55, 0x04, 0, 0, 0, 0}},
		{"truncated", []byte{0x55, 0x08, 0x3F, 0xF0}},
		{"empty", nil},
	} {
		var back Double
		if _, err := back.Unmarshal(tc.buf); err == nil {
			t.Errorf("%s: accepted", tc.name)
		}
	}
}

func TestMarshalDate(t *testing.T) {
	d := &Date{value: 0x7C0B1701} // 2024-11-23, Friday
	checkMarshal(t, "primitive", d.MarshalPrimitive, []byte{0xA4, 0x7C, 0x0B, 0x17, 0x01})
}

func TestMarshalObjectIdentifier(t *testing.T) {
	var oid BACnetObjectIdentifier
	oid.SetFromValues(8, 1234) // device,1234 → 0x020004D2
	checkMarshal(t, "primitive", oid.MarshalPrimitive, []byte{0xC4, 0x02, 0x00, 0x04, 0xD2})
	checkMarshal(t, "context 0", func() ([]byte, error) { return oid.MarshalTagged(0) }, []byte{0x0C, 0x02, 0x00, 0x04, 0xD2})
	checkMarshal(t, "context 17", func() ([]byte, error) { return oid.MarshalTagged(17) }, []byte{0xFC, 0x11, 0x02, 0x00, 0x04, 0xD2})
}

func TestMarshalSignedIntegers(t *testing.T) {
	for _, tc := range []struct {
		v    int16
		want []byte
	}{
		{5, []byte{0x31, 0x05}},
		{-2, []byte{0x31, 0xFE}},
		{-300, []byte{0x32, 0xFE, 0xD4}},
		{300, []byte{0x32, 0x01, 0x2C}},
	} {
		i := &Integer16{}
		i.SetValue(tc.v)
		checkMarshal(t, "Integer16", i.MarshalPrimitive, tc.want)
	}
	i := &Integer{}
	i.SetValue(-2)
	checkMarshal(t, "Integer", i.MarshalPrimitive, []byte{0x31, 0xFE})
}

func TestUnsigned32(t *testing.T) {
	u := &Unsigned32{}
	u.SetValue(0x12345678)
	if u.Value() != 0x12345678 {
		t.Fatalf("Value() = %#x: Unsigned32 cannot hold 32 bits", u.Value())
	}
	b, err := u.MarshalPrimitive()
	if err != nil || !bytes.Equal(b, []byte{0x24, 0x12, 0x34, 0x56, 0x78}) {
		t.Fatalf("MarshalPrimitive = % x, %v", b, err)
	}
	var back Unsigned32
	if _, err := back.Unmarshal(b); err != nil || back.Value() != 0x12345678 {
		t.Errorf("round trip: %#x, %v", back.Value(), err)
	}
}

func TestMarshalUnsigned(t *testing.T) {
	u8 := &Unsigned8{}
	u8.SetValue(7)
	checkMarshal(t, "Unsigned8", u8.MarshalPrimitive, []byte{0x21, 0x07})
	checkMarshal(t, "Unsigned8 context 4", func() ([]byte, error) { return u8.MarshalTagged(4) }, []byte{0x49, 0x07})
	if _, err := u8.MarshalTagged(300); err == nil {
		t.Error("Unsigned8: tag 300 accepted")
	}

	u := &UnsignedBase[uint32]{}
	u.SetValue(0x1234)
	checkMarshal(t, "Unsigned", u.MarshalPrimitive, []byte{0x22, 0x12, 0x34})
	checkMarshal(t, "Unsigned context 0", func() ([]byte, error) { return u.MarshalTagged(0) }, []byte{0x0A, 0x12, 0x34})
	checkMarshal(t, "Unsigned context 30", func() ([]byte, error) { return u.MarshalTagged(30) }, []byte{0xFA, 0x1E, 0x12, 0x34})
	e := NewEnumerated(3)
	checkMarshal(t, "Enumerated", e.MarshalPrimitive, []byte{0x91, 0x03})
	checkMarshal(t, "Enumerated context 1", func() ([]byte, error) { return e.MarshalTagged(1) }, []byte{0x19, 0x03})
	if _, err := u.MarshalTagged(255); err == nil {
		t.Error("Unsigned: tag 255 accepted")
	}
}

func TestMarshalBooleanTagged(t *testing.T) {
	b := &Boolean{}
	b.SetValue(true)
	checkMarshal(t, "context 2", func() ([]byte, error) { return b.MarshalTagged(2) }, []byte{0x29, 0x01})
	checkMarshal(t, "context 20", func() ([]byte, error) { return b.MarshalTagged(20) }, []byte{0xF9, 0x14, 0x01})
	b.SetValue(false)
	checkMarshal(t, "context 2 false", func() ([]byte, error) { return b.MarshalTagged(2) }, []byte{0x29, 0x00})
	if _, err := b.MarshalTagged(255); err == nil {
		t.Error("tag 255 accepted")
	}
}

func TestUnmarshalBoolean(t *testing.T) {
	for _, c := range []struct {
		in   []byte
		want bool
		rest int
	}{
		{[]byte{0x10, 0xAA}, false, 1}, // application, false
		{[]byte{0x11}, true, 0},        // application, true
		{[]byte{0x29, 0x00, 0xAA}, false, 1},
		{[]byte{0x29, 0x01}, true, 0},
		{[]byte{0xF9, 0x14, 0x01}, true, 0}, // context 20
	} {
		var b Boolean
		rest, err := b.Unmarshal(c.in)
		if err != nil || b.Value() != c.want || len(rest) != c.rest {
			t.Errorf("% x: %v, %d left, %v; want %v, %d left", c.in, b.Value(), len(rest), err, c.want, c.rest)
		}
	}
	for _, in := range [][]byte{
		{0x12},       // application, LVT 2
		{0x28},       // context, length 0
		{0x29},       // context, no content octet
		{0x29, 0x02}, // context, value 2
		{0x2A, 0x00, 0x01},
	} {
		var b Boolean
		if _, err := b.Unmarshal(in); err == nil {
			t.Errorf("% x accepted", in)
		}
	}
}

func TestMarshalTagRangeChecked(t *testing.T) {
	cs := &CharacterString{}
	if _, err := cs.MarshalTagged(255); err == nil {
		t.Error("CharacterString: tag 255 accepted")
	}
	bs := &BitString{}
	if _, err := bs.MarshalTagged(255); err == nil {
		t.Error("BitString: tag 255 accepted")
	}
}

func TestMarshalEnumerated(t *testing.T) {
	if got := MarshalEnumerated(2); !bytes.Equal(got, []byte{0x91, 0x02}) {
		t.Errorf("MarshalEnumerated(2) = % x", got)
	}
	// Values above 255 take more than one octet.
	if got := MarshalEnumerated(0x1234); !bytes.Equal(got, []byte{0x92, 0x12, 0x34}) {
		t.Errorf("MarshalEnumerated(0x1234) = % x", got)
	}
}

func TestDecodeApplicationValues(t *testing.T) {
	for _, c := range []struct {
		name string
		in   []byte
		want []any
	}{
		{"no value", nil, []any{}},
		{"one", []byte{0x21, 0x07}, []any{uint64(7)}},
		{"booleans and nulls", []byte{0x11, 0x00, 0x10}, []any{true, nil, false}},
		{"mixed", []byte{0x44, 0x41, 0xA0, 0, 0, 0x91, 0x03, 0x31, 0xFE, 0x75, 0x03, 0x00, 'a', 'b'},
			[]any{float32(20), uint32(3), int64(-2), "ab"}},
		{"bit strings stay raw, one each", []byte{0x82, 0x04, 0xF0, 0x82, 0x04, 0x00},
			[]any{[]byte{0x82, 0x04, 0xF0}, []byte{0x82, 0x04, 0x00}}},
	} {
		got, err := DecodeApplicationValues(c.in)
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %#v, %v; want %#v", c.name, got, err, c.want)
		}
	}
	// A BACnetRouterEntry: context-tagged.
	if _, err := DecodeApplicationValues([]byte{0x09, 0x0A, 0x1C, 1, 2, 3, 4}); !errors.Is(err, ErrNotApplicationTagged) {
		t.Errorf("context-tagged: %v", err)
	}
	if _, err := DecodeApplicationValues([]byte{0x21, 0x07, 0x44, 0x41}); err == nil {
		t.Error("truncated second value accepted")
	}
}
