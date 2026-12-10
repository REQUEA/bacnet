package objectmodel

import (
	"fmt"
	"reflect"
	"sync"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
)

const (
	ProtocolVersion  = 1
	ProtocolRevision = 30
)

// Object is a BACnet object. To define an object type outside this package,
// embed *ObjectBase, which implements it.
type Object interface {
	GetOwner() *Device
	GetProperty(bacnet.PropertyIdentifier) Property
	AllPropertyIdentifiers() []bacnet.PropertyIdentifier
	// COVProperties returns the property identifiers that trigger COV notifications.
	// Returns nil if the object does not support COV.
	COVProperties() []bacnet.PropertyIdentifier
	setOwner(*Device)
	base() *ObjectBase
}

// PresentValueSetter is implemented by the objects with a float32
// Present_Value set by the application: Analog Input and Analog Value. Analog
// Output is commanded with Command instead.
type PresentValueSetter interface {
	SetPresentValue(float32)
}

type Property interface {
	GetValue() any
	SetValue(any) error
	IsWritable() bool
	// MarshalValue serialises the property's current value as application-tagged bytes.
	MarshalValue() ([]byte, error)
	// UnmarshalValue parses application-tagged bytes and updates the property value in place.
	UnmarshalValue([]byte) error
}

// PropertyBase is the generic base for all scalar property types.
// T must be a pointer to an encoding type that implements encoding.Marshalable.
//
// It is safe for concurrent use: application code can update a value while
// service handlers read or write it. Values are replaced, never modified in
// place, so a value returned by GetValue is not changed by a later write.
type PropertyBase[T encoding.Marshalable] struct {
	mu       sync.RWMutex
	value    T
	readOnly bool
}

func (p *PropertyBase[T]) GetValue() any {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.value
}

func (p *PropertyBase[T]) IsWritable() bool {
	return !p.readOnly
}

func (p *PropertyBase[T]) SetValue(v any) error {
	if p.readOnly {
		return fmt.Errorf("trying to set a read only property")
	}
	newValue, ok := v.(T)
	if !ok {
		return fmt.Errorf("wrong property value type")
	}
	p.mu.Lock()
	p.value = newValue
	p.mu.Unlock()
	return nil
}

func (p *PropertyBase[T]) MarshalValue() ([]byte, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.value.MarshalPrimitive()
}

func (p *PropertyBase[T]) UnmarshalValue(data []byte) error {
	if p.readOnly {
		return fmt.Errorf("trying to set a read only property")
	}
	// Decode into a new value and swap it in, so that values handed out by
	// GetValue are never modified.
	newValue := newEncodingValue[T]()
	if _, err := newValue.Unmarshal(data); err != nil {
		return err
	}
	p.mu.Lock()
	p.value = newValue
	p.mu.Unlock()
	return nil
}

// update replaces the value with f(current value), atomically and regardless
// of readOnly (read-only means read-only for clients, not for the
// application). f must return a new value, not modify the one it receives.
func (p *PropertyBase[T]) update(f func(T) T) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.value = f(p.value)
}

// newEncodingValue allocates a zero value for T, a pointer to an encoding type.
func newEncodingValue[T encoding.Marshalable]() T {
	var zero T
	return reflect.New(reflect.TypeOf(zero).Elem()).Interface().(T)
}

// --- Scalar property type aliases ---

type ObjectIdentifierProperty = PropertyBase[*encoding.BACnetObjectIdentifier]

func NewObjectIdentifierProperty(readOnly bool, objType uint16, instance uint32) *ObjectIdentifierProperty {
	v := &encoding.BACnetObjectIdentifier{}
	v.SetFromValues(objType, instance)
	return &ObjectIdentifierProperty{value: v, readOnly: readOnly}
}

type CharacterStringProperty = PropertyBase[*encoding.CharacterString]

func NewCharacterStringProperty(readOnly bool, s string) *CharacterStringProperty {
	return &CharacterStringProperty{value: encoding.NewCharacterString(s), readOnly: readOnly}
}

// EnumeratedProperty stores any BACnet enumerated or unsigned-integer value
// (ObjectType, DeviceStatus, SegmentationSupport, PropertyIdentifier, …).
type EnumeratedProperty = PropertyBase[*encoding.Enumerated]

func NewEnumeratedProperty(readOnly bool, v uint32) *EnumeratedProperty {
	return &EnumeratedProperty{value: encoding.NewEnumerated(v), readOnly: readOnly}
}

type Unsigned16Property = PropertyBase[*encoding.Unsigned16]

func NewUnsigned16Property(readOnly bool, u uint16) *Unsigned16Property {
	v := &encoding.Unsigned16{}
	v.SetValue(u)
	return &Unsigned16Property{value: v, readOnly: readOnly}
}

type UnsignedProperty = PropertyBase[*encoding.Unsigned]

func NewUnsignedProperty(readOnly bool, u uint) *UnsignedProperty {
	v := &encoding.Unsigned{}
	v.SetValue(uint64(u))
	return &UnsignedProperty{value: v, readOnly: readOnly}
}

type BitStringProperty = PropertyBase[*encoding.BitString]

type OctetStringProperty = PropertyBase[*encoding.OctetString]

func NewOctetStringProperty(readOnly bool, b []byte) *OctetStringProperty {
	return &OctetStringProperty{value: encoding.NewOctetString(b), readOnly: readOnly}
}

type RealProperty = PropertyBase[*encoding.Real]

func NewRealProperty(readOnly bool, v float32) *RealProperty {
	r := &encoding.Real{}
	r.SetValue(v)
	return &RealProperty{value: r, readOnly: readOnly}
}

type BooleanProperty = PropertyBase[*encoding.Boolean]

func NewBooleanProperty(readOnly bool, v bool) *BooleanProperty {
	b := &encoding.Boolean{}
	b.SetValue(v)
	return &BooleanProperty{value: b, readOnly: readOnly}
}

type IntegerProperty = PropertyBase[*encoding.Integer]

func NewIntegerProperty(readOnly bool, v int32) *IntegerProperty {
	i := &encoding.Integer{}
	i.SetValue(v)
	return &IntegerProperty{value: i, readOnly: readOnly}
}

// Sizes of Protocol_Services_Supported and Protocol_Object_Types_Supported:
// one bit per service or object type defined by the protocol revision this
// stack implements. Clients expect every bit, set or not, to be encoded.
// Update them when a service or object type is added to the bacnet package.
const (
	servicesSupportedBits    = uint(bacnet.ServicesSupportedAuthRequest) + 1
	objectTypesSupportedBits = uint(bacnet.ObjectTypesSupportedColorTemperature) + 1
)

// NewServiceSupportedProperty builds a BitString property for ProtocolServicesSupported.
func NewServiceSupportedProperty(
	readOnly bool,
	services ...bacnet.BACnetServicesSupported,
) *BitStringProperty {
	bs := encoding.NewBitStringLen(servicesSupportedBits)
	for _, s := range services {
		bs.SetBit(uint(s))
	}
	return &BitStringProperty{value: bs, readOnly: readOnly}
}

// NewObjectTypesSupportedProperty builds a BitString property for ProtocolObjectTypesSupported.
func NewObjectTypesSupportedProperty(
	readOnly bool,
	types ...bacnet.BACnetObjectTypesSupported,
) *BitStringProperty {
	bs := encoding.NewBitStringLen(objectTypesSupportedBits)
	for _, s := range types {
		bs.SetBit(uint(s))
	}
	return &BitStringProperty{value: bs, readOnly: readOnly}
}

// --- Array property ---

// ArrayProperty is implemented by BACnetArrayProperty.
// GetAt(0) returns the element count as *encoding.Unsigned.
// GetAt(n) for n≥1 returns the n-th element (1-based).
type ArrayProperty interface {
	GetAt(position uint) (encoding.Marshalable, error)
	SetAt(position uint, value encoding.Marshalable) error
}

type BACnetArrayProperty[T encoding.Marshalable] struct {
	PropertyBase[*encoding.BACnetArray[T]]
}

func NewBACnetArrayProperty[T encoding.Marshalable](readOnly bool) *BACnetArrayProperty[T] {
	return &BACnetArrayProperty[T]{
		PropertyBase: PropertyBase[*encoding.BACnetArray[T]]{
			value:    encoding.NewBACnetArray[T](),
			readOnly: readOnly,
		},
	}
}

func (p *BACnetArrayProperty[T]) GetAt(position uint) (encoding.Marshalable, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if position == 0 {
		count := &encoding.Unsigned{}
		count.SetValue(uint64(p.value.Len()))
		return count, nil
	}
	return p.value.Get(position)
}

// ArrayElementWriter is implemented by array properties whose elements
// clients can write one at a time (WriteProperty with an array index).
type ArrayElementWriter interface {
	// UnmarshalValueAt replaces the element at the 1-based position by the
	// application-tagged value data.
	UnmarshalValueAt(position uint, data []byte) error
}

// UnmarshalValueAt replaces one element of a writable array. Index 0, the
// array size, cannot be written: arrays are not resized by clients.
func (p *BACnetArrayProperty[T]) UnmarshalValueAt(position uint, data []byte) error {
	if p.readOnly || position == 0 {
		return NewAccessError(bacnet.PropertyError, bacnet.WriteAccessDenied, nil)
	}
	v := newEncodingValue[T]()
	if _, err := v.Unmarshal(data); err != nil {
		return NewAccessError(bacnet.PropertyError, bacnet.InvalidDataType, err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	updated, err := p.value.Replaced(position, v)
	if err != nil {
		return NewAccessError(bacnet.PropertyError, bacnet.InvalidArrayIndex, err)
	}
	p.value = updated
	return nil
}

func (p *BACnetArrayProperty[T]) SetAt(_ uint, value encoding.Marshalable) error {
	if p.readOnly {
		return fmt.Errorf("trying to set a read only property")
	}
	v, ok := value.(T)
	if !ok {
		return fmt.Errorf("wrong element type for array property")
	}
	_ = v
	return fmt.Errorf("SetAt not fully implemented for BACnetArrayProperty")
}

// --- Range property ---

// RangeReadResult holds the result of a ReadRange operation (ASHRAE 135,
// 15.8.1.3.1). FirstItem and LastItem tell whether the items include the
// first and the last item of the list; both are false when no item is
// returned. MoreItems tells that items matching the request were left out.
type RangeReadResult struct {
	Items               [][]byte // each item as application-tagged bytes
	FirstItem           bool
	LastItem            bool
	MoreItems           bool
	FirstSequenceNumber *uint32 // sequence number of the first item, for BySequenceNumber/ByTime reads
}

// RangeProperty is implemented by properties that support ReadRange.
type RangeProperty interface {
	ReadByPosition(referenceIndex uint32, count int32) (*RangeReadResult, error)
	ReadBySequenceNumber(seqNum uint32, count int32) (*RangeReadResult, error)
	ReadByTime(refTime time.Time, count int32) (*RangeReadResult, error)
}

// --- List property (DeviceAddressBinding only; marshal not supported) ---

type BACnetListProperty[T any] struct {
	value    bacnet.BACnetList[T]
	readOnly bool
}

func NewBACnetListProperty[T any](readOnly bool) *BACnetListProperty[T] {
	return &BACnetListProperty[T]{
		value:    bacnet.NewBACnetList[T](),
		readOnly: readOnly,
	}
}

func (p *BACnetListProperty[T]) GetValue() any    { return p.value }
func (p *BACnetListProperty[T]) IsWritable() bool { return !p.readOnly }

func (p *BACnetListProperty[T]) SetValue(v any) error {
	if p.readOnly {
		return fmt.Errorf("trying to set a read only property")
	}
	newValue, ok := v.(bacnet.BACnetList[T])
	if !ok {
		return fmt.Errorf("wrong property value type")
	}
	p.value = newValue
	return nil
}

func (p *BACnetListProperty[T]) MarshalValue() ([]byte, error) {
	return []byte{}, nil
}

func (p *BACnetListProperty[T]) UnmarshalValue([]byte) error {
	return fmt.Errorf("unmarshal not supported for BACnetList properties")
}
