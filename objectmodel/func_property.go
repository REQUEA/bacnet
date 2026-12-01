package objectmodel

import (
	"errors"
	"fmt"
	"sync"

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
// A getter or setter error other than an *AccessError is taken as a failure
// to reach the field device. Once the property is added to an object with
// ObjectBase.SetProperty, such a failure sets the object's Reliability to
// COMMUNICATION_FAILURE and the FAULT bit of its Status_Flags, until a later
// call succeeds. Meanwhile reads return the last value the getter returned,
// so that clients see a value flagged as faulty rather than an error; a read
// fails only if the getter never succeeded and the property has no initial
// value (WithInitialValue). Writes still fail.
//
// Errors are reported to the client as DeviceError/OperationalProblem
// (IsCommunicationFailure is true for them), except by virtual devices, which
// do not answer the request (gateway package). A getter or setter returns an
// *AccessError to choose the class and code instead; such an error is the
// application's answer, not a communication failure, and leaves Reliability
// unchanged.
//
// Use the typed constructors (NewRealFuncProperty, ...).
type FuncProperty[V any, E encoding.Marshalable] struct {
	get    func() (V, error)
	set    func(V) error
	encode func(V) E
	decode func(E) V

	mu    sync.Mutex
	owner *ObjectBase
	last  *V // last value the getter returned
}

func newFuncProperty[V any, E encoding.Marshalable](
	get func() (V, error), set func(V) error, encode func(V) E, decode func(E) V,
) *FuncProperty[V, E] {
	if get == nil {
		panic("objectmodel: a function-backed property needs a getter")
	}
	return &FuncProperty[V, E]{get: get, set: set, encode: encode, decode: decode}
}

func (p *FuncProperty[V, E]) bind(o *ObjectBase) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.owner = o
}

// isCommunicationFailure reports whether err is a failure to reach the
// field device, rather than an answer chosen by the application.
func isCommunicationFailure(err error) bool {
	var ae *AccessError
	return err != nil && !errors.As(err, &ae)
}

// report passes the result of a getter or setter call to the object holding
// the property.
func (p *FuncProperty[V, E]) report(err error) {
	p.mu.Lock()
	owner := p.owner
	p.mu.Unlock()
	if owner != nil && (err == nil || isCommunicationFailure(err)) {
		owner.communicationResult(p, err == nil)
	}
}

// WithInitialValue gives p the value that reads return, during a
// communication failure, until the getter first succeeds. Without it, such a
// read fails. A gateway that models non-BACnet data as objects of its own
// device must return values, not errors, when the non-BACnet device is
// offline (ASHRAE 135 H.2.3.2): give its function-backed properties an
// initial value. It returns p, and has no effect once the getter has
// succeeded.
func (p *FuncProperty[V, E]) WithInitialValue(v V) *FuncProperty[V, E] {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.last == nil {
		p.last = &v
	}
	return p
}

// Get calls the getter and returns its result, error included.
func (p *FuncProperty[V, E]) Get() (V, error) {
	v, err := p.get()
	p.report(err)
	if err == nil {
		p.mu.Lock()
		p.last = &v
		p.mu.Unlock()
	}
	return v, err
}

// read calls the getter. On a communication failure of a property held by
// an object, it returns the last value read, or the initial value, if there
// is one.
func (p *FuncProperty[V, E]) read() (V, error) {
	v, err := p.Get()
	if !isCommunicationFailure(err) {
		return v, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.owner != nil && p.last != nil {
		return *p.last, nil
	}
	return v, err
}

// Set calls the setter. It fails if the property is read-only.
func (p *FuncProperty[V, E]) Set(v V) error {
	if p.set == nil {
		return NewAccessError(bacnet.PropertyError, bacnet.WriteAccessDenied, nil)
	}
	err := p.set(v)
	p.report(err)
	return err
}

// GetValue returns the current value in its encoding type, like
// PropertyBase.GetValue. During a communication failure it returns the last
// value read, or the initial value; if the getter fails otherwise, or never
// succeeded and there is no initial value, it returns the zero value: use Get
// or MarshalValue to see the error.
func (p *FuncProperty[V, E]) GetValue() any {
	v, err := p.read()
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
	v, err := p.read()
	if err != nil {
		return nil, fieldError(err)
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
	if err := p.Set(p.decode(e)); err != nil {
		return fieldError(err)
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
	BitStringFuncProperty       = FuncProperty[[]bool, *encoding.BitString]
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

// NewBitStringFuncProperty returns a BIT STRING property of n bits backed by
// get and set (nil for read-only). get returns the bits in order; set gets n
// bits, those a client leaves out being false.
func NewBitStringFuncProperty(n uint, get func() ([]bool, error), set func([]bool) error) *BitStringFuncProperty {
	return newFuncProperty(get, set,
		func(v []bool) *encoding.BitString { return bitString(n, v) },
		func(e *encoding.BitString) []bool {
			v := make([]bool, n)
			for i := range n {
				v[i] = e.GetBit(i)
			}
			return v
		})
}

// bitString returns the bit string of n bits holding bits.
func bitString(n uint, bits []bool) *encoding.BitString {
	bs := encoding.NewBitStringLen(n)
	for i, set := range bits {
		if set && uint(i) < n {
			bs.SetBit(uint(i))
		}
	}
	return bs
}
