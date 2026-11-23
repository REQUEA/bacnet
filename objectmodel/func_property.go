package objectmodel

import (
	"fmt"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
)

// FuncProperty is a property whose value lives outside the object model, for
// example in a field device behind a gateway. Every read calls the getter;
// every write calls the setter. A property without a setter is read-only.
//
// Getters and setters are called from service handler goroutines, possibly
// concurrently, so they must be safe for concurrent use. A getter must return
// within the client's APDU timeout (typically a few seconds): for slow field
// networks, return a cached value refreshed elsewhere.
//
// Errors are reported to the client as DeviceError/OperationalProblem, unless
// the getter or setter returns an *AccessError to choose the class and code.
//
// Use the typed constructors (NewRealFuncProperty, ...).
type FuncProperty[V any, E encoding.Marshalable] struct {
	get    func() (V, error)
	set    func(V) error
	encode func(V) E
	decode func(E) V
}

func newFuncProperty[V any, E encoding.Marshalable](
	get func() (V, error), set func(V) error, encode func(V) E, decode func(E) V,
) *FuncProperty[V, E] {
	if get == nil {
		panic("objectmodel: a function-backed property needs a getter")
	}
	return &FuncProperty[V, E]{get: get, set: set, encode: encode, decode: decode}
}

// Get calls the getter.
func (p *FuncProperty[V, E]) Get() (V, error) { return p.get() }

// Set calls the setter. It fails if the property is read-only.
func (p *FuncProperty[V, E]) Set(v V) error {
	if p.set == nil {
		return NewAccessError(bacnet.PropertyError, bacnet.WriteAccessDenied, nil)
	}
	return p.set(v)
}

// GetValue returns the current value in its encoding type, like
// PropertyBase.GetValue. If the getter fails it returns the zero value: use
// Get or MarshalValue to see the error.
func (p *FuncProperty[V, E]) GetValue() any {
	v, err := p.get()
	if err != nil {
		var zero V
		v = zero
	}
	return p.encode(v)
}

// SetValue calls the setter with a value given either in its encoding type
// (as PropertyBase.SetValue takes it) or as a plain Go value.
func (p *FuncProperty[V, E]) SetValue(v any) error {
	switch t := v.(type) {
	case E:
		return p.Set(p.decode(t))
	case V:
		return p.Set(t)
	default:
		return fmt.Errorf("wrong property value type %T", v)
	}
}

func (p *FuncProperty[V, E]) IsWritable() bool { return p.set != nil }

func (p *FuncProperty[V, E]) MarshalValue() ([]byte, error) {
	v, err := p.get()
	if err != nil {
		return nil, asAccessError(err, bacnet.DeviceError, bacnet.OperationalProblem)
	}
	return p.encode(v).MarshalPrimitive()
}

// UnmarshalValue decodes a value written by a client and passes it to the
// setter. A value of the wrong data type is rejected before the setter is called.
func (p *FuncProperty[V, E]) UnmarshalValue(data []byte) error {
	if p.set == nil {
		return NewAccessError(bacnet.PropertyError, bacnet.WriteAccessDenied, nil)
	}
	e := newEncodingValue[E]()
	if _, err := e.Unmarshal(data); err != nil {
		return NewAccessError(bacnet.PropertyError, bacnet.InvalidDataType, err)
	}
	if err := p.set(p.decode(e)); err != nil {
		return asAccessError(err, bacnet.DeviceError, bacnet.OperationalProblem)
	}
	return nil
}

// --- Typed function-backed properties ---

type (
	RealFuncProperty            = FuncProperty[float32, *encoding.Real]
	BooleanFuncProperty         = FuncProperty[bool, *encoding.Boolean]
	UnsignedFuncProperty        = FuncProperty[uint64, *encoding.Unsigned]
	EnumeratedFuncProperty      = FuncProperty[uint32, *encoding.Enumerated]
	IntegerFuncProperty         = FuncProperty[int32, *encoding.Integer]
	CharacterStringFuncProperty = FuncProperty[string, *encoding.CharacterString]
)

// NewRealFuncProperty returns a REAL property backed by get and set (nil for read-only).
func NewRealFuncProperty(get func() (float32, error), set func(float32) error) *RealFuncProperty {
	return newFuncProperty(get, set,
		func(v float32) *encoding.Real { e := &encoding.Real{}; e.SetValue(v); return e },
		func(e *encoding.Real) float32 { return e.Value() })
}

// NewBooleanFuncProperty returns a BOOLEAN property backed by get and set (nil for read-only).
func NewBooleanFuncProperty(get func() (bool, error), set func(bool) error) *BooleanFuncProperty {
	return newFuncProperty(get, set,
		func(v bool) *encoding.Boolean { e := &encoding.Boolean{}; e.SetValue(v); return e },
		func(e *encoding.Boolean) bool { return e.Value() })
}

// NewUnsignedFuncProperty returns an Unsigned property backed by get and set (nil for read-only).
func NewUnsignedFuncProperty(get func() (uint64, error), set func(uint64) error) *UnsignedFuncProperty {
	return newFuncProperty(get, set,
		func(v uint64) *encoding.Unsigned { e := &encoding.Unsigned{}; e.SetValue(v); return e },
		func(e *encoding.Unsigned) uint64 { return e.Value() })
}

// NewEnumeratedFuncProperty returns an ENUMERATED property backed by get and
// set (nil for read-only), e.g. the Present_Value of a binary object.
func NewEnumeratedFuncProperty(get func() (uint32, error), set func(uint32) error) *EnumeratedFuncProperty {
	return newFuncProperty(get, set,
		encoding.NewEnumerated,
		func(e *encoding.Enumerated) uint32 { return e.Value() })
}

// NewIntegerFuncProperty returns an INTEGER property backed by get and set (nil for read-only).
func NewIntegerFuncProperty(get func() (int32, error), set func(int32) error) *IntegerFuncProperty {
	return newFuncProperty(get, set,
		func(v int32) *encoding.Integer { e := &encoding.Integer{}; e.SetValue(v); return e },
		func(e *encoding.Integer) int32 { return e.Value() })
}

// NewCharacterStringFuncProperty returns a CharacterString property backed by get and set (nil for read-only).
func NewCharacterStringFuncProperty(get func() (string, error), set func(string) error) *CharacterStringFuncProperty {
	return newFuncProperty(get, set,
		encoding.NewCharacterString,
		func(e *encoding.CharacterString) string { return e.Value() })
}
