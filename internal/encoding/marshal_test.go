package encoding

import (
	"bytes"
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

func TestMarshalDoubleKeepsExistingBytes(t *testing.T) {
	// Pins the current output so the lint rewrite is shown not to change it.
	// The header itself is wrong (should be 0x55 0x08); see Double.
	d := &Double{}
	d.SetValue(1)
	checkMarshal(t, "primitive", d.MarshalPrimitive, []byte{0x58, 0x3F, 0xF0, 0, 0, 0, 0, 0, 0})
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

func TestMarshalUnsigned(t *testing.T) {
	u8 := &Unsigned8{}
	u8.SetValue(7)
	checkMarshal(t, "Unsigned8", u8.MarshalPrimitive, []byte{0x21, 0x07})
	if _, err := u8.MarshalTagged(300); err == nil {
		t.Error("Unsigned8: tag 300 accepted")
	}

	u := &UnsignedBase[uint32]{}
	u.SetValue(0x1234)
	checkMarshal(t, "Unsigned", u.MarshalPrimitive, []byte{0x22, 0x12, 0x34})
	checkMarshal(t, "Unsigned context 30", func() ([]byte, error) { return u.MarshalTagged(30) }, []byte{0xF2, 0x1E, 0x12, 0x34})
	if _, err := u.MarshalTagged(255); err == nil {
		t.Error("Unsigned: tag 255 accepted")
	}
}

func TestMarshalBooleanTagged(t *testing.T) {
	b := &Boolean{}
	b.SetValue(true)
	checkMarshal(t, "context 2", func() ([]byte, error) { return b.MarshalTagged(2) }, []byte{0x29})
	checkMarshal(t, "context 20", func() ([]byte, error) { return b.MarshalTagged(20) }, []byte{0xF9, 0x14})
	if _, err := b.MarshalTagged(255); err == nil {
		t.Error("tag 255 accepted")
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
