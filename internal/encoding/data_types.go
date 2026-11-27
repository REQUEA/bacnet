package encoding

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"time"
)

// errEmptyBuffer is returned when a value is decoded from no data.
var errEmptyBuffer = errors.New("empty buffer")

// maxTagNumber is the largest BACnet tag number (255 is reserved).
const maxTagNumber = 254

const (
	applicationTagNull            byte = 0x00
	applicationTagBoolean         byte = 0x01
	applicationTagUnsignedInt     byte = 0x02
	applicationTagSignedInt       byte = 0x03
	applicationTagReal            byte = 0x04
	applicationTagDouble          byte = 0x05
	applicationTagOctetString     byte = 0x06
	applicationTagCharacterString byte = 0x07
	applicationTagBitString       byte = 0x08
	applicationTagEnumerated      byte = 0x09
	applicationTagDate            byte = 0x0A
	applicationTagTime            byte = 0x0B
	applicationTagObjectID        byte = 0x0C
)

const (
	tagNumberMask  uint8 = 0xf0
	tagNumberShift       = 4
	classMask      uint8 = 0x08
	classShift           = 3
	lvtMask        uint8 = 0x07
)

type Unmarshalable interface {
	Unmarshal([]byte) ([]byte, error)
}

// Marshalable is implemented by types that can be both serialised and
// deserialised as BACnet application-tagged primitives.
type Marshalable interface {
	MarshalPrimitive() ([]byte, error)
	Unmarshal([]byte) ([]byte, error)
}

type Optional[T Unmarshalable] struct {
	present bool
	value   T
}

func (o *Optional[T]) Set(value T) {
	o.present = true
	o.value = value
}

func (o *Optional[T]) Present() bool {
	return o.present
}

func (o *Optional[T]) Get() T {
	return o.value
}

type Unsigned8 struct {
	value uint8
}

func (u *Unsigned8) Value() uint8 {
	return u.value
}

func (u *Unsigned8) SetValue(v uint8) {
	u.value = v
}

func (u *Unsigned8) Unmarshal(buf []byte) ([]byte, error) {
	if len(buf) == 0 {
		return buf, errEmptyBuffer
	}
	tag := (buf[0] & tagNumberMask) >> tagNumberShift
	data, remaining, err := parseVarLen(uint(tag), buf)
	if err != nil {
		return remaining, err
	}
	if len(data) > 1 {
		return remaining, fmt.Errorf("data too long for %T", u.value)
	}
	u.value = data[0]
	return remaining, nil
}

func (u *Unsigned8) MarshalPrimitive() ([]byte, error) {
	return append(createTagLen(applicationTagUnsignedInt, 1), u.value), nil
}

// MarshalTagged encodes the value with a BACnet context tag, setting the context class bit.
func (u *Unsigned8) MarshalTagged(tag uint) ([]byte, error) {
	if tag > maxTagNumber {
		return nil, fmt.Errorf("tag number %d out of range", tag)
	}
	result := append(createTagLen(byte(tag), 1), u.value)
	result[0] |= classMask
	return result, nil
}

type UnsignedBase[T uint16 | uint32 | uint64] struct {
	value T
}

func (u *UnsignedBase[T]) Value() T {
	return u.value
}

func (u *UnsignedBase[T]) SetValue(v T) {
	u.value = v
}

func (u *UnsignedBase[T]) Unmarshal(buf []byte) ([]byte, error) {
	if len(buf) == 0 {
		return buf, errEmptyBuffer
	}
	tag := (buf[0] & tagNumberMask) >> tagNumberShift
	data, remaining, err := parseVarLen(uint(tag), buf)
	if err != nil {
		return remaining, err
	}
	if len(data) > int(reflect.TypeOf(u.value).Size()) {
		return remaining, fmt.Errorf("data too long for %T", u.value)
	}
	u.value = 0
	for _, v := range data {
		u.value = (u.value << 8) | T(v)
	}
	return remaining, nil
}

func (u *UnsignedBase[T]) MarshalPrimitive() ([]byte, error) {
	return u.marshal(uint(applicationTagUnsignedInt))
}

// MarshalTagged encodes the value with a BACnet context tag, setting the context class bit.
func (u *UnsignedBase[T]) MarshalTagged(tag uint) ([]byte, error) {
	result, err := u.marshal(tag)
	if err != nil {
		return nil, err
	}
	result[0] |= classMask
	return result, nil
}

// marshal encodes the value with tag number tag, of application class.
func (u *UnsignedBase[T]) marshal(tag uint) ([]byte, error) {
	data := make([]byte, 0)
	typeOfValue := reflect.TypeOf(u.value)
	shift := typeOfValue.Bits() - 8
	for range typeOfValue.Size() {
		mask := T(0xff) << shift
		masked := u.value & mask
		value := masked >> shift
		if value != 0 {
			data = append(data, uint8(value))
		}
		shift -= 8
	}
	if len(data) == 0 {
		data = append(data, 0)
	}
	if tag > maxTagNumber {
		return nil, fmt.Errorf("tag number %d out of range", tag)
	}
	return append(createTagLen(byte(tag), uint(len(data))), data...), nil
}

func createTagLen(tag byte, length uint) []byte {
	result := make([]byte, 0)
	if length < 5 {
		if tag > 14 {
			// extended tag
			result = append(result, (0xf<<tagNumberShift)|(uint8(length)&lvtMask))
			result = append(result, tag)
		} else {
			result = append(result, (tag<<tagNumberShift)|(uint8(length)&lvtMask))
		}
		return result
	}
	if tag > 14 {
		// extended tag
		result = append(result, (0xf<<tagNumberShift)|0b101)
		result = append(result, tag)
	} else {
		result = append(result, (tag<<tagNumberShift)|0b101)
	}
	if length < 254 {
		result = append(result, byte(length))
	} else if length < 65536 {
		result = append(result, 254, byte((length&0xff00)>>8), byte(length&0xff))
	} else {
		result = append(result, 255,
			byte((length&0xff000000)>>24),
			byte((length&0xff0000)>>16),
			byte((length&0xff00)>>8),
			byte((length & 0xff)),
		)
	}
	return result
}

type Unsigned = UnsignedBase[uint64]

type Integer16 struct {
	value int16
}

func (i *Integer16) Unmarshal(buf []byte) ([]byte, error) {
	if len(buf) == 0 {
		return buf, errEmptyBuffer
	}
	tag := (buf[0] & tagNumberMask) >> tagNumberShift
	data, remaining, err := parseVarLen(uint(tag), buf)
	if err != nil {
		return remaining, err
	}
	if len(data) > 2 {
		return remaining, fmt.Errorf("data to long for Integer16")
	}
	i.value = 0
	for _, v := range data {
		i.value = (i.value << 8) | int16(v)
	}
	return remaining, nil
}

func (i *Integer16) Value() int16     { return i.value }
func (i *Integer16) SetValue(v int16) { i.value = v }

func (i *Integer16) MarshalPrimitive() ([]byte, error) {
	// Signed values are encoded in two's complement: the conversions to
	// unsigned types below are intended.
	if i.value >= -128 && i.value <= 127 {
		return []byte{(applicationTagSignedInt << tagNumberShift) | 1, byte(i.value)}, nil //nolint:gosec // two's complement
	}
	return binary.BigEndian.AppendUint16(
		[]byte{(applicationTagSignedInt << tagNumberShift) | 2},
		uint16(i.value), //nolint:gosec // two's complement
	), nil
}

// Integer represents a BACnet signed integer (application tag 3) for int32 values.
// Variable-length encoding: 1, 2, 3, or 4 bytes with sign-extension on unmarshal.
type Integer struct {
	value int32
}

func (i *Integer) Value() int32     { return i.value }
func (i *Integer) SetValue(v int32) { i.value = v }

func (i *Integer) Unmarshal(buf []byte) ([]byte, error) {
	if len(buf) == 0 {
		return buf, errEmptyBuffer
	}
	tag := (buf[0] & tagNumberMask) >> tagNumberShift
	data, remaining, err := parseVarLen(uint(tag), buf)
	if err != nil {
		return remaining, err
	}
	if len(data) == 0 || len(data) > 4 {
		return remaining, fmt.Errorf("invalid data length %d for Integer", len(data))
	}
	// Sign-extend from the most significant byte.
	if data[0]&0x80 != 0 {
		i.value = -1
	} else {
		i.value = 0
	}
	for _, v := range data {
		i.value = (i.value << 8) | int32(v)
	}
	return remaining, nil
}

func (i *Integer) MarshalPrimitive() ([]byte, error) {
	v := i.value
	switch {
	case v >= -128 && v <= 127:
		return []byte{(applicationTagSignedInt << tagNumberShift) | 1, byte(v)}, nil //nolint:gosec // two's complement
	case v >= -32768 && v <= 32767:
		return []byte{
			(applicationTagSignedInt << tagNumberShift) | 2,
			byte(uint32(v) >> 8), byte(v), //nolint:gosec
		}, nil
	case v >= -8388608 && v <= 8388607:
		return []byte{
			(applicationTagSignedInt << tagNumberShift) | 3,
			byte(uint32(v) >> 16), byte(uint32(v) >> 8), byte(v), //nolint:gosec
		}, nil
	default:
		return []byte{
			(applicationTagSignedInt << tagNumberShift) | 4,
			byte(uint32(v) >> 24), byte(uint32(v) >> 16), byte(uint32(v) >> 8), byte(v), //nolint:gosec
		}, nil
	}
}

type Unsigned16 = UnsignedBase[uint16]
type Unsigned32 = UnsignedBase[uint32]
type Unsigned64 = UnsignedBase[uint64]

// Real represents a BACnet REAL value (IEEE 754 float32, application tag 4).
type Real struct{ value float32 }

func (r *Real) Value() float32     { return r.value }
func (r *Real) SetValue(v float32) { r.value = v }

func (r *Real) MarshalPrimitive() ([]byte, error) {
	bits := math.Float32bits(r.value)
	return binary.BigEndian.AppendUint32([]byte{(applicationTagReal << tagNumberShift) | 4}, bits), nil
}

func (r *Real) MarshalTagged(tag uint) ([]byte, error) {
	if tag > maxTagNumber {
		return nil, fmt.Errorf("tag number %d out of range", tag)
	}
	bits := math.Float32bits(r.value)
	result := make([]byte, 0, 6)
	if tag < 15 {
		result = append(result, byte(tag<<4)|classMask|4)
	} else {
		result = append(result, byte(0xf<<4)|classMask|4, byte(tag))
	}
	return binary.BigEndian.AppendUint32(result, bits), nil
}

func (r *Real) Unmarshal(buf []byte) ([]byte, error) {
	if len(buf) < 5 {
		return buf, fmt.Errorf("buffer too short for Real")
	}
	tagByte := buf[0]
	tag := (tagByte & tagNumberMask) >> tagNumberShift
	if tagByte&classMask == 0 && tag != applicationTagReal {
		return buf, fmt.Errorf("expected real tag %d, got %d", applicationTagReal, tag)
	}
	length := tagByte & lvtMask
	if length != 4 {
		return buf, fmt.Errorf("expected length 4 for Real, got %d", length)
	}
	bits := uint32(buf[1])<<24 | uint32(buf[2])<<16 | uint32(buf[3])<<8 | uint32(buf[4])
	r.value = math.Float32frombits(bits)
	return buf[5:], nil
}

// Double represents a BACnet DOUBLE value (IEEE 754 float64, application tag 5).
type Double struct{ value float64 }

func (d *Double) Value() float64     { return d.value }
func (d *Double) SetValue(v float64) { d.value = v }

// doubleLength is the length of a Double value. It is above 4, so it is
// encoded as an extended length: L/V/T field 5 followed by a length octet.
const doubleLength = 8

func (d *Double) MarshalPrimitive() ([]byte, error) {
	header := createTagLen(applicationTagDouble, doubleLength) // 0x55 0x08
	return binary.BigEndian.AppendUint64(header, math.Float64bits(d.value)), nil
}

func (d *Double) MarshalTagged(tag uint) ([]byte, error) {
	if tag > maxTagNumber {
		return nil, fmt.Errorf("tag number %d out of range", tag)
	}
	header := createTagLen(byte(tag), doubleLength)
	header[0] |= classMask
	return binary.BigEndian.AppendUint64(header, math.Float64bits(d.value)), nil
}

func (d *Double) Unmarshal(buf []byte) ([]byte, error) {
	if len(buf) == 0 {
		return buf, fmt.Errorf("buffer too short for Double")
	}
	tagByte := buf[0]
	tag := (tagByte & tagNumberMask) >> tagNumberShift
	if tagByte&classMask == 0 && tag != applicationTagDouble {
		return buf, fmt.Errorf("expected double tag %d, got %d", applicationTagDouble, tag)
	}
	data, remaining, err := parseVarLen(uint(tag), buf)
	if err != nil {
		return buf, fmt.Errorf("Double: %w", err)
	}
	if len(data) != doubleLength {
		return buf, fmt.Errorf("expected length %d for Double, got %d", doubleLength, len(data))
	}
	d.value = math.Float64frombits(binary.BigEndian.Uint64(data))
	return remaining, nil
}

// Boolean represents a BACnet BOOLEAN value (application tag 1).
// The value is encoded inside the tag byte's LVT field (0=false, 1=true).
type Boolean struct{ value bool }

func (b *Boolean) Value() bool     { return b.value }
func (b *Boolean) SetValue(v bool) { b.value = v }

func (b *Boolean) lvt() byte {
	if b.value {
		return 1
	}
	return 0
}

func (b *Boolean) MarshalPrimitive() ([]byte, error) {
	return []byte{(applicationTagBoolean << tagNumberShift) | b.lvt()}, nil
}

// MarshalTagged encodes the value with a context tag. Unlike the
// application-tagged form, which holds the value in the tag's LVT, a
// context-tagged BOOLEAN has a length of 1 and one content octet, 0 or 1
// (ASHRAE 135, 20.2.3).
func (b *Boolean) MarshalTagged(tag uint) ([]byte, error) {
	if tag > maxTagNumber {
		return nil, fmt.Errorf("tag number %d out of range", tag)
	}
	if tag < 15 {
		return []byte{byte(tag)<<tagNumberShift | classMask | 1, b.lvt()}, nil
	}
	// extended tag number in the following octet
	return []byte{0xf<<tagNumberShift | classMask | 1, byte(tag), b.lvt()}, nil
}

// Unmarshal decodes an application-tagged BOOLEAN, whose value is the LVT,
// or a context-tagged one, whose value is its one content octet.
func (b *Boolean) Unmarshal(buf []byte) ([]byte, error) {
	if len(buf) < 1 {
		return buf, fmt.Errorf("buffer too short for Boolean")
	}
	tagByte := buf[0]
	tag := (tagByte & tagNumberMask) >> tagNumberShift
	lvt := tagByte & lvtMask
	if tagByte&classMask == 0 {
		if tag != applicationTagBoolean {
			return buf, fmt.Errorf("expected boolean tag %d, got %d", applicationTagBoolean, tag)
		}
		if lvt > 1 {
			return buf, fmt.Errorf("invalid LVT %d for Boolean", lvt)
		}
		b.value = lvt == 1
		return buf[1:], nil
	}
	i := 1
	if tag == 0xf {
		i++ // extended tag number
	}
	if lvt != 1 {
		return buf, fmt.Errorf("context-tagged Boolean of length %d, want 1", lvt)
	}
	if len(buf) < i+1 {
		return buf, fmt.Errorf("buffer too short for Boolean")
	}
	switch buf[i] {
	case 0:
		b.value = false
	case 1:
		b.value = true
	default:
		return buf, fmt.Errorf("invalid Boolean value %d", buf[i])
	}
	return buf[i+1:], nil
}

// Null is the BACnet NULL value. In a Priority_Array it marks a relinquished
// slot, and in a WriteProperty to a commandable property it relinquishes the
// command at the given priority.
type Null struct{}

func (n *Null) MarshalPrimitive() ([]byte, error) {
	return []byte{applicationTagNull << tagNumberShift}, nil
}

func (n *Null) Unmarshal(buf []byte) ([]byte, error) {
	if !IsNull(buf) {
		return buf, fmt.Errorf("expected an application-tagged NULL")
	}
	return buf[1:], nil
}

// IsNull reports whether buf starts with an application-tagged NULL.
func IsNull(buf []byte) bool {
	return len(buf) > 0 && buf[0] == applicationTagNull<<tagNumberShift
}

// ApplicationTag returns the application tag number of the value buf starts
// with, and false if it is empty or context-tagged.
func ApplicationTag(buf []byte) (byte, bool) {
	if len(buf) == 0 || buf[0]&classMask != 0 {
		return 0, false
	}
	return (buf[0] & tagNumberMask) >> tagNumberShift, true
}

type BACnetObjectIdentifier struct {
	objType  uint16
	instance uint32
}

func (u *BACnetObjectIdentifier) Unmarshal(buf []byte) ([]byte, error) {
	if len(buf) == 0 {
		return buf, errEmptyBuffer
	}
	tag := (buf[0] & tagNumberMask) >> tagNumberShift
	data, remaining, err := parseVarLen(uint(tag), buf)
	if err != nil {
		return remaining, err
	}
	if len(data) != 4 {
		return remaining, fmt.Errorf("wrong data size for object identifier")
	}
	u.objType = (uint16(data[0])<<8 | uint16(data[1])) >> 6
	u.instance = ((uint32(data[1]) << 16) & 0x3f0000) | ((uint32(data[2]) << 8) & 0xff00) | (uint32(data[3]) & 0xff)
	return remaining, nil
}

func (u *BACnetObjectIdentifier) ObjType() uint16  { return u.objType }
func (u *BACnetObjectIdentifier) Instance() uint32 { return u.instance }
func (u *BACnetObjectIdentifier) SetFromValues(objType uint16, instance uint32) {
	u.objType = objType
	u.instance = instance
}

func (u *BACnetObjectIdentifier) MarshalPrimitive() ([]byte, error) {
	value := uint32(u.objType)<<22 | (u.instance & 0x3fffff)
	header := []byte{(applicationTagObjectID << tagNumberShift) | 0b100} // tag + len(4)
	return binary.BigEndian.AppendUint32(header, value), nil
}

func (u *BACnetObjectIdentifier) MarshalTagged(tag uint8) ([]byte, error) {
	value := uint32(u.objType)<<22 | (u.instance & 0x3fffff)
	header := make([]byte, 0, 6)
	if tag < 15 {
		// context-class tag: (tagNum<<4) | classMask | len(4)
		header = append(header, (tag<<tagNumberShift)|classMask|4)
	} else {
		// extended context-class tag
		header = append(header, (0xf<<tagNumberShift)|classMask|4, tag)
	}
	return binary.BigEndian.AppendUint32(header, value), nil
}

type Enumerated struct {
	UnsignedBase[uint32]
}

// Unmarshal reads an Enumerated value from buf. For application-tagged data the tag
// number is validated (must be 9); context-tagged data is accepted without tag validation.
func (e *Enumerated) Unmarshal(buf []byte) ([]byte, error) {
	if len(buf) == 0 {
		return buf, fmt.Errorf("empty buffer")
	}
	if buf[0]&classMask == 0 {
		tag := (buf[0] & tagNumberMask) >> tagNumberShift
		if tag != applicationTagEnumerated {
			return buf, fmt.Errorf("expected enumerated tag %d, got %d", applicationTagEnumerated, tag)
		}
	}
	return e.UnsignedBase.Unmarshal(buf)
}

// MarshalPrimitive encodes the value with the BACnet Enumerated application tag (9).
func (e *Enumerated) MarshalPrimitive() ([]byte, error) {
	return e.marshal(uint(applicationTagEnumerated))
}

// MarshalTagged encodes the value with a BACnet context tag, setting the context class bit.
func (e *Enumerated) MarshalTagged(tag uint) ([]byte, error) {
	return e.UnsignedBase.MarshalTagged(tag)
}

type BACnetPropertyIdentifier = Enumerated
type BACnetSegmentation = Enumerated

// NewEnumerated creates an Enumerated with the given initial value.
func NewEnumerated(v uint32) *Enumerated {
	e := &Enumerated{}
	e.SetValue(v)
	return e
}

// MarshalEnumerated encodes v as an application-tagged Enumerated.
func MarshalEnumerated(v uint32) []byte {
	b, _ := NewEnumerated(v).MarshalPrimitive() // cannot fail: the tag number is fixed
	return b
}

// CharacterString represents a BACnet application-tagged character string (tag 7).
type CharacterString struct {
	value string
}

func NewCharacterString(s string) *CharacterString { return &CharacterString{value: s} }
func (cs *CharacterString) Value() string          { return cs.value }
func (cs *CharacterString) SetValue(s string)      { cs.value = s }

func (cs *CharacterString) MarshalPrimitive() ([]byte, error) {
	encoded := append([]byte{0x00}, []byte(cs.value)...) // 0x00 = UTF-8 encoding indicator
	result := createTagLen(applicationTagCharacterString, uint(len(encoded)))
	return append(result, encoded...), nil
}

func (cs *CharacterString) MarshalTagged(tag uint) ([]byte, error) {
	if tag > maxTagNumber {
		return nil, fmt.Errorf("tag number %d out of range", tag)
	}
	encoded := append([]byte{0x00}, []byte(cs.value)...)
	result := createTagLen(byte(tag), uint(len(encoded)))
	result[0] |= classMask
	return append(result, encoded...), nil
}

func (cs *CharacterString) Unmarshal(buf []byte) ([]byte, error) {
	if len(buf) == 0 {
		return buf, fmt.Errorf("empty buffer")
	}
	tag := (buf[0] & tagNumberMask) >> tagNumberShift
	if buf[0]&classMask == 0 && tag != applicationTagCharacterString {
		return buf, fmt.Errorf("expected charstring tag %d, got %d", applicationTagCharacterString, tag)
	}
	data, remaining, err := parseVarLen(uint(tag), buf)
	if err != nil {
		return remaining, err
	}
	if len(data) < 1 {
		return remaining, fmt.Errorf("charstring too short")
	}
	cs.value = string(data[1:]) // skip encoding indicator byte
	return remaining, nil
}

// OctetString represents a BACnet application-tagged octet string (tag 6).
type OctetString struct {
	value []byte
}

// NewOctetString returns an octet string holding a copy of b.
func NewOctetString(b []byte) *OctetString { return &OctetString{value: append([]byte{}, b...)} }

// Value returns the octets. The caller must not modify them.
func (o *OctetString) Value() []byte { return o.value }

func (o *OctetString) SetValue(b []byte) { o.value = append([]byte{}, b...) }

func (o *OctetString) MarshalPrimitive() ([]byte, error) {
	result := createTagLen(applicationTagOctetString, uint(len(o.value)))
	return append(result, o.value...), nil
}

func (o *OctetString) MarshalTagged(tag uint) ([]byte, error) {
	if tag > maxTagNumber {
		return nil, fmt.Errorf("tag number %d out of range", tag)
	}
	result := createTagLen(byte(tag), uint(len(o.value)))
	result[0] |= classMask
	return append(result, o.value...), nil
}

func (o *OctetString) Unmarshal(buf []byte) ([]byte, error) {
	if len(buf) == 0 {
		return buf, fmt.Errorf("empty buffer")
	}
	tag := (buf[0] & tagNumberMask) >> tagNumberShift
	if buf[0]&classMask == 0 && tag != applicationTagOctetString {
		return buf, fmt.Errorf("expected octet string tag %d, got %d", applicationTagOctetString, tag)
	}
	data, remaining, err := parseVarLen(uint(tag), buf)
	if err != nil {
		return remaining, err
	}
	o.value = append([]byte{}, data...)
	return remaining, nil
}

// BitString represents a BACnet application-tagged bit string (tag 8).
type BitString struct {
	unusedBits uint8
	octets     []byte
}

func NewBitString() *BitString { return &BitString{octets: make([]byte, 0)} }

// NewBitStringLen returns a bit string of length bits, all cleared. Use it for
// fixed-size bit strings such as Status_Flags, which must always be encoded
// with all their bits.
func NewBitStringLen(length uint) *BitString {
	octets := (length + 7) / 8
	return &BitString{octets: make([]byte, octets), unusedBits: uint8(octets*8 - length)} //nolint:gosec // < 8
}

// Len returns the number of bits.
func (bs *BitString) Len() uint { return uint(len(bs.octets))*8 - uint(bs.unusedBits) }

// SetBit sets bit n, extending the bit string to n+1 bits if needed.
func (bs *BitString) SetBit(n uint) *BitString {
	if n >= bs.Len() {
		octets := n/8 + 1
		if extra := int(octets) - len(bs.octets); extra > 0 {
			bs.octets = append(bs.octets, make([]byte, extra)...)
		}
		bs.unusedBits = uint8(octets*8 - (n + 1)) //nolint:gosec // < 8
	}
	bs.octets[n/8] |= 1 << (7 - n%8)
	return bs
}

func (bs *BitString) GetBit(n uint) bool {
	octetIndex := n / 8
	if octetIndex >= uint(len(bs.octets)) {
		return false
	}
	bitIndex := 7 - (n % 8)
	return bs.octets[octetIndex]&(1<<bitIndex) != 0
}

func (bs *BitString) UnusedBits() uint8 { return bs.unusedBits }
func (bs *BitString) Octets() []byte    { return bs.octets }

func (bs *BitString) MarshalPrimitive() ([]byte, error) {
	data := append([]byte{bs.unusedBits}, bs.octets...)
	result := createTagLen(applicationTagBitString, uint(len(data)))
	return append(result, data...), nil
}

func (bs *BitString) MarshalTagged(tag uint) ([]byte, error) {
	if tag > maxTagNumber {
		return nil, fmt.Errorf("tag number %d out of range", tag)
	}
	data := append([]byte{bs.unusedBits}, bs.octets...)
	result := createTagLen(byte(tag), uint(len(data)))
	result[0] |= classMask
	return append(result, data...), nil
}

func (bs *BitString) Unmarshal(buf []byte) ([]byte, error) {
	if len(buf) == 0 {
		return buf, fmt.Errorf("empty buffer")
	}
	tag := (buf[0] & tagNumberMask) >> tagNumberShift
	if buf[0]&classMask == 0 && tag != applicationTagBitString {
		return buf, fmt.Errorf("expected bitstring tag %d, got %d", applicationTagBitString, tag)
	}
	data, remaining, err := parseVarLen(uint(tag), buf)
	if err != nil {
		return remaining, err
	}
	if len(data) < 1 {
		return remaining, fmt.Errorf("bitstring too short")
	}
	bs.unusedBits = data[0]
	bs.octets = make([]byte, len(data)-1)
	copy(bs.octets, data[1:])
	return remaining, nil
}

// BACnetArray is an ordered, resizable array of Marshalable elements.
// BACnet array indices are 1-based; index 0 is used by the protocol to
// query the element count.
type BACnetArray[T Marshalable] struct {
	elements []T
}

func NewBACnetArray[T Marshalable]() *BACnetArray[T] {
	return &BACnetArray[T]{elements: make([]T, 0)}
}

func (a *BACnetArray[T]) Len() uint { return uint(len(a.elements)) }

// Get returns the element at the given 1-based index.
func (a *BACnetArray[T]) Get(index uint) (T, error) {
	if index == 0 || int(index) > len(a.elements) {
		var zero T
		return zero, fmt.Errorf("index %d out of bounds (len=%d)", index, len(a.elements))
	}
	return a.elements[index-1], nil
}

// Set replaces all elements.
func (a *BACnetArray[T]) Set(values ...T) {
	a.elements = make([]T, len(values))
	copy(a.elements, values)
}

// Appended returns a new array holding a's elements followed by v. a is not
// modified.
func (a *BACnetArray[T]) Appended(v T) *BACnetArray[T] {
	elements := make([]T, len(a.elements), len(a.elements)+1)
	copy(elements, a.elements)
	return &BACnetArray[T]{elements: append(elements, v)}
}

// Filtered returns a new array holding the elements of a for which keep
// returns true. a is not modified.
func (a *BACnetArray[T]) Filtered(keep func(T) bool) *BACnetArray[T] {
	elements := make([]T, 0, len(a.elements))
	for _, e := range a.elements {
		if keep(e) {
			elements = append(elements, e)
		}
	}
	return &BACnetArray[T]{elements: elements}
}

// Replaced returns a new array holding a's elements with the one at the
// 1-based index replaced by v. a is not modified.
func (a *BACnetArray[T]) Replaced(index uint, v T) (*BACnetArray[T], error) {
	if index == 0 || int(index) > len(a.elements) {
		return nil, fmt.Errorf("index %d out of bounds (len=%d)", index, len(a.elements))
	}
	elements := slices.Clone(a.elements)
	elements[index-1] = v
	return &BACnetArray[T]{elements: elements}, nil
}

// Append adds one element to the end of the array.
func (a *BACnetArray[T]) Append(v T) {
	a.elements = append(a.elements, v)
}

// MarshalPrimitive encodes all elements concatenated (no wrapping tag).
func (a *BACnetArray[T]) MarshalPrimitive() ([]byte, error) {
	var result []byte
	for _, elem := range a.elements {
		b, err := elem.MarshalPrimitive()
		if err != nil {
			return nil, err
		}
		result = append(result, b...)
	}
	return result, nil
}

// MarshalAt encodes the single element at the given 1-based index.
func (a *BACnetArray[T]) MarshalAt(index uint) ([]byte, error) {
	elem, err := a.Get(index)
	if err != nil {
		return nil, err
	}
	return elem.MarshalPrimitive()
}

// Unmarshal is not required for read-only array properties.
func (a *BACnetArray[T]) Unmarshal(buf []byte) ([]byte, error) {
	return buf, fmt.Errorf("BACnetArray.Unmarshal not implemented")
}

type Date struct {
	value uint32
}

func (d *Date) Unmarshal(buf []byte) ([]byte, error) {
	if len(buf) == 0 {
		return buf, errEmptyBuffer
	}
	tag := (buf[0] & tagNumberMask) >> tagNumberShift
	data, remaining, err := parseVarLen(uint(tag), buf)
	if err != nil {
		return remaining, err
	}
	if len(data) != 4 {
		return remaining, fmt.Errorf("date of %d octets, want 4", len(data))
	}
	d.value = 0
	for _, v := range data {
		d.value = (d.value << 8) | uint32(v)
	}
	return remaining, nil
}

func (d *Date) MarshalPrimitive() ([]byte, error) {
	return binary.BigEndian.AppendUint32([]byte{(applicationTagDate << tagNumberShift) | 4}, d.value), nil
}

type Time struct {
	Hour     uint8
	Minute   uint8
	Second   uint8
	Hundreth uint8
}

func (t *Time) Unmarshal(buf []byte) ([]byte, error) {
	if len(buf) == 0 {
		return buf, errEmptyBuffer
	}
	tag := (buf[0] & tagNumberMask) >> tagNumberShift
	data, remaining, err := parseVarLen(uint(tag), buf)
	if err != nil {
		return remaining, err
	}
	if len(data) != 4 {
		return remaining, fmt.Errorf("time of %d octets, want 4", len(data))
	}
	t.Hour = data[0]
	t.Minute = data[1]
	t.Second = data[2]
	t.Hundreth = data[3]
	return remaining, nil
}

func (t *Time) MarshalPrimitive() ([]byte, error) {
	return []byte{
		(applicationTagTime << tagNumberShift) | 4,
		t.Hour, t.Minute, t.Second, t.Hundreth,
	}, nil
}

type BACnetDateTime struct {
	date Date
	time Time
}

func (t *BACnetDateTime) Unmarshal(buf []byte) ([]byte, error) {
	remaining, err := t.date.Unmarshal(buf)
	if err != nil {
		return remaining, fmt.Errorf("could not unmarshal date: %w", err)
	}
	remaining, err = t.time.Unmarshal(remaining)
	if err != nil {
		return remaining, fmt.Errorf("could not unmarshal time: %w", err)
	}
	return remaining, nil
}

// NewBACnetDateTime returns the date and time of t, in t's location, to the
// hundredth of a second.
func NewBACnetDateTime(t time.Time) BACnetDateTime {
	weekday := uint32(t.Weekday()) //nolint:gosec // 0..6; BACnet: Monday is 1, Sunday 7
	if weekday == 0 {
		weekday = 7
	}
	return BACnetDateTime{
		date: Date{value: uint32(t.Year()-1900)<<24 | uint32(t.Month())<<16 | uint32(t.Day())<<8 | weekday}, //nolint:gosec // BACnet years are 1900..2154
		time: Time{
			Hour:     uint8(t.Hour()),                    //nolint:gosec
			Minute:   uint8(t.Minute()),                  //nolint:gosec
			Second:   uint8(t.Second()),                  //nolint:gosec
			Hundreth: uint8(t.Nanosecond() / 10_000_000), //nolint:gosec
		},
	}
}

// Time returns the date and time in loc. It returns false if a field is
// unspecified (255), a special value (such as "last day of month") or out of
// range: the value then names no single instant.
func (t *BACnetDateTime) Time(loc *time.Location) (time.Time, bool) {
	year := int(t.date.value>>24) + 1900
	month := time.Month(t.date.value >> 16 & 0xff)
	day := int(t.date.value >> 8 & 0xff)
	tm := t.time
	if year == 1900+255 || month < 1 || month > 12 || day < 1 || day > 31 ||
		tm.Hour > 23 || tm.Minute > 59 || tm.Second > 59 || tm.Hundreth > 99 {
		return time.Time{}, false
	}
	v := time.Date(year, month, day, int(tm.Hour), int(tm.Minute), int(tm.Second), int(tm.Hundreth)*10_000_000, loc)
	if v.Day() != day { // 30 February
		return time.Time{}, false
	}
	return v, true
}

func (t *BACnetDateTime) MarshalPrimitive() ([]byte, error) {
	dateBytes, err := t.date.MarshalPrimitive()
	if err != nil {
		return nil, err
	}
	timeBytes, err := t.time.MarshalPrimitive()
	if err != nil {
		return nil, err
	}
	return append(dateBytes, timeBytes...), nil
}

type Abstract struct {
	value []byte
}

// NewAbstract creates an Abstract with pre-set raw application-tagged bytes.
func NewAbstract(data []byte) Abstract {
	return Abstract{value: data}
}

// Value returns the raw inner bytes of the Abstract (without context tag wrapper).
func (a *Abstract) Value() []byte {
	return a.value
}

func (a *Abstract) Unmarshal(buf []byte) ([]byte, error) {
	if len(buf) == 0 {
		return buf, errEmptyBuffer
	}
	if buf[0]&classMask == 0 || buf[0]&lvtMask != 0b110 {
		return buf, fmt.Errorf("buffer not starting with an opening tag")
	}
	open, size, err := tagNumber(buf)
	if err != nil {
		return buf, err
	}
	nested := []uint{open}
	start, pos := size, size
	for {
		if pos >= uint(len(buf)) {
			return buf, fmt.Errorf("end of buffer before closing tag")
		}
		b := buf[pos]
		number, size, err := tagNumber(buf[pos:])
		if err != nil {
			return buf, err
		}
		switch {
		case b&classMask != 0 && b&lvtMask == 0b110:
			nested = append(nested, number)
			pos += size
		case b&classMask != 0 && b&lvtMask == 0b111:
			if nested[len(nested)-1] != number {
				return buf, fmt.Errorf("tag mismatch at offset %d", pos)
			}
			nested = nested[:len(nested)-1]
			if len(nested) == 0 {
				a.value = buf[start:pos]
				return buf[pos+size:], nil
			}
			pos += size
		case b&classMask == 0 && number == uint(applicationTagBoolean):
			pos += size // the value is in the tag
		default:
			_, rest, err := parseVarLen(uint((b&tagNumberMask)>>tagNumberShift), buf[pos:])
			if err != nil {
				return buf, fmt.Errorf("at offset %d: %w", pos, err)
			}
			pos = uint(len(buf) - len(rest))
		}
	}
}

// tagNumber returns the number of the tag at the start of buf and the
// number of octets that encode it.
func tagNumber(buf []byte) (number, size uint, err error) {
	number, err = ReadTag(buf)
	if err != nil {
		return 0, 0, err
	}
	if (buf[0]&tagNumberMask)>>tagNumberShift == 15 {
		return number, 2, nil
	}
	return number, 1, nil
}

func (a *Abstract) MarshalTagged(tag uint8) ([]byte, error) {
	result := make([]byte, 0)
	if tag < 15 {
		result = append(result, tag<<tagNumberShift|0b1110)
	} else {
		result = append(result, uint8(0xf)<<tagNumberShift|0b1110, tag)
	}
	result = append(result, a.value...)
	if tag < 15 {
		result = append(result, tag<<tagNumberShift|0b1111)
	} else {
		result = append(result, uint8(0xf)<<tagNumberShift|0b1111, tag)
	}
	return result, nil
}

// DecodeApplicationValue decodes one BACnet application-tagged primitive value
// from b and returns a Go-native value:
//
//	Null → nil, Boolean → bool, Unsigned → uint64, Signed → int64,
//	Real → float32, Double → float64, CharacterString → string,
//	Enumerated → uint32, ObjectIdentifier → uint32, other → []byte
func DecodeApplicationValue(b []byte) (interface{}, error) {
	if len(b) == 0 {
		return nil, fmt.Errorf("DecodeApplicationValue: empty buffer")
	}
	tagByte := b[0]
	if tagByte&classMask != 0 {
		return b, nil // context/constructed data: return raw bytes
	}
	tag := (tagByte & tagNumberMask) >> tagNumberShift
	switch tag {
	case applicationTagNull:
		return nil, nil
	case applicationTagBoolean:
		var v Boolean
		_, err := v.Unmarshal(b)
		return v.Value(), err
	case applicationTagUnsignedInt:
		var v Unsigned
		_, err := v.Unmarshal(b)
		return v.Value(), err
	case applicationTagSignedInt:
		data, _, err := parseVarLen(uint(tag), b)
		if err != nil {
			return nil, err
		}
		var result int64
		if len(data) > 0 && data[0]&0x80 != 0 {
			result = -1 // sign-extend
		}
		for _, byt := range data {
			result = (result << 8) | int64(byt)
		}
		return result, nil
	case applicationTagReal:
		var v Real
		_, err := v.Unmarshal(b)
		return v.Value(), err
	case applicationTagDouble:
		var v Double
		_, err := v.Unmarshal(b)
		return v.Value(), err
	case applicationTagCharacterString:
		var v CharacterString
		_, err := v.Unmarshal(b)
		return v.Value(), err
	case applicationTagEnumerated:
		var v Enumerated
		_, err := v.Unmarshal(b)
		return v.Value(), err
	case applicationTagObjectID:
		var v BACnetObjectIdentifier
		_, err := v.Unmarshal(b)
		return uint32(v.ObjType())<<22 | (v.Instance() & 0x3fffff), err
	default:
		return b, nil // BitString, Date, Time, OctetString → raw bytes
	}
}

// ErrNotApplicationTagged is returned by DecodeApplicationValues for data
// holding context-tagged values, whose meaning depends on their type.
var ErrNotApplicationTagged = errors.New("not application-tagged values")

// DecodeApplicationValues decodes a sequence of application-tagged primitive
// values, such as a whole array or list, with DecodeApplicationValue. An
// empty buffer is an empty list. Data holding a context tag (a constructed
// type) returns ErrNotApplicationTagged.
func DecodeApplicationValues(b []byte) ([]any, error) {
	values := []any{}
	for len(b) > 0 {
		if b[0]&classMask != 0 {
			return nil, ErrNotApplicationTagged
		}
		n, err := applicationValueLen(b)
		if err != nil {
			return nil, fmt.Errorf("value %d: %w", len(values), err)
		}
		v, err := DecodeApplicationValue(b[:n])
		if err != nil {
			return nil, fmt.Errorf("value %d: %w", len(values), err)
		}
		values = append(values, v)
		b = b[n:]
	}
	return values, nil
}

// ApplicationToContext re-encodes b, a single application-tagged primitive
// value, with context tag number tag (below 15), as a CHOICE alternative of
// the same type is encoded. A BOOLEAN gets its content octet (20.2.3).
func ApplicationToContext(b []byte, tag uint) ([]byte, error) {
	if tag >= 15 {
		return nil, fmt.Errorf("context tag %d: only tags below 15 are supported", tag)
	}
	if len(b) == 0 || b[0]&classMask != 0 {
		return nil, ErrNotApplicationTagged
	}
	n, err := applicationValueLen(b)
	if err != nil {
		return nil, err
	}
	if n != len(b) {
		return nil, fmt.Errorf("%d octets after the value", len(b)-n)
	}
	header := byte(tag)<<tagNumberShift | classMask
	if (b[0]&tagNumberMask)>>tagNumberShift == applicationTagBoolean {
		return []byte{header | 1, b[0] & lvtMask}, nil
	}
	out := slices.Clone(b)
	out[0] = header | b[0]&lvtMask
	return out, nil
}

// applicationValueLen returns the number of octets of the application-tagged
// value b starts with.
func applicationValueLen(b []byte) (int, error) {
	tag, size, err := tagNumber(b)
	if err != nil {
		return 0, err
	}
	if tag == uint(applicationTagBoolean) {
		return int(size), nil // the value is in the tag
	}
	_, rest, err := parseVarLen(uint((b[0]&tagNumberMask)>>tagNumberShift), b)
	if err != nil {
		return 0, err
	}
	return len(b) - len(rest), nil
}

func ReadTag(buf []byte) (uint, error) {
	if len(buf) < 1 {
		return 0, fmt.Errorf("empty buffer")
	}
	tag := uint((buf[0] & tagNumberMask) >> tagNumberShift)
	if tag < 15 {
		return tag, nil
	}
	if len(buf) < 2 {
		return 0, fmt.Errorf("cannot read extended tag")
	}
	return uint(buf[1]), nil
}

func parseVarLen(tag uint, buf []byte) ([]byte, []byte, error) {
	if len(buf) == 0 {
		return nil, buf, errEmptyBuffer
	}
	length := uint(buf[0] & lvtMask)
	offset := uint(1)
	if tag == 15 {
		offset++
	}
	if length > 5 {
		return nil, nil, fmt.Errorf("wrong value for length/value/type field (%d)", length)
	} else if length == 5 {
		if uint(len(buf)) <= offset {
			return nil, nil, fmt.Errorf("buffer too short for extended length")
		}
		if buf[offset] < 254 {
			length = uint(buf[offset])
			offset++
		} else if buf[offset] == 254 {
			offset++
			if uint(len(buf)) <= offset+1 {
				return nil, nil, fmt.Errorf("buffer too short for 2-byte extended length")
			}
			length = uint(buf[offset])
			offset++
			length = (length << 8) | uint(buf[offset])
			offset++
		} else {
			length = 0
			offset++
			if uint(len(buf)) <= offset+3 {
				return nil, nil, fmt.Errorf("buffer too short for 4-byte extended length")
			}
			for range 4 {
				length = (length << 8) | uint(buf[offset])
				offset++
			}
		}
	}
	if len(buf)-int(offset) < int(length) {
		return nil, buf, fmt.Errorf("buffer too short")
	}
	return buf[offset : offset+length], buf[offset+length:], nil
}
