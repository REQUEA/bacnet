package objectmodel

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"sync"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
)

// priorityLevels is the number of command priorities (ASHRAE 135, 19.2).
const priorityLevels = 16

// DefaultPriority is the priority of a command written without one.
const DefaultPriority = 16

// minimumOnOffPriority is reserved for the minimum on/off time algorithm and
// cannot be written by clients (ASHRAE 135, 19.2.1.1).
const minimumOnOffPriority = 6

// ErrNotCommandable is returned when commanding an object created without a
// Priority_Array.
var ErrNotCommandable = errors.New("the object is not commandable")

// CommandableProperty is implemented by the Present_Value of commandable
// objects. WriteProperty and WritePropertyMultiple call CommandAt with the
// request's priority, DefaultPriority if it has none; an application-tagged
// NULL relinquishes the command at that priority.
type CommandableProperty interface {
	Property
	CommandAt(data []byte, priority uint) error
}

// ClientWrite is a client's write to a commandable object, as its write
// check sees it (SetWriteCheck), before anything changes.
type ClientWrite struct {
	// Property is PresentValue or RelinquishDefault.
	Property bacnet.PropertyIdentifier
	// Priority is the priority of a Present_Value write (1..16), 0 for a
	// Relinquish_Default write.
	Priority uint
	// Relinquish is true for a NULL written to Present_Value.
	Relinquish bool
}

// WriteCheck vets the writes of clients to Present_Value and
// Relinquish_Default of a commandable object: WriteProperty and
// WritePropertyMultiple. An error refuses the write and nothing changes. The
// client gets the class and code of an *AccessError, and WriteAccessDenied
// for any other error. The application's own calls (Command, Relinquish,
// SetPresentValue, SetRelinquishDefault) are not vetted.
//
// It runs on the goroutine handling the request, without locks held: it must
// not block.
type WriteCheck func(ClientWrite) error

// commandable holds the Priority_Array and Relinquish_Default of a
// commandable object, from which its Present_Value follows: the value at the
// highest priority (lowest number) commanded, or Relinquish_Default if none
// is. T is the encoding type of Present_Value.
type commandable[T encoding.Marshalable] struct {
	mu         sync.Mutex
	slots      [priorityLevels]T
	set        [priorityLevels]bool
	relinquish T
	check      func(T) error // value check, nil if any value of T is valid
	onChange   func()
	vetWrite   WriteCheck // vets client writes, nil to accept them all
}

func newCommandable[T encoding.Marshalable](relinquishDefault T, check func(T) error) *commandable[T] {
	return &commandable[T]{relinquish: relinquishDefault, check: check}
}

// effective returns Present_Value and the priority it comes from, 0 for
// Relinquish_Default. c.mu must be held.
func (c *commandable[T]) effective() (T, uint) {
	for i := range priorityLevels {
		if c.set[i] {
			return c.slots[i], uint(i + 1)
		}
	}
	return c.relinquish, 0
}

func (c *commandable[T]) presentValue() T {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, _ := c.effective()
	return v
}

func (c *commandable[T]) currentPriority() uint {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, p := c.effective()
	return p
}

// change applies f under the lock and calls the change handler if
// Present_Value changed.
func (c *commandable[T]) change(f func() error) error {
	c.mu.Lock()
	before, _ := c.effective()
	if err := f(); err != nil {
		c.mu.Unlock()
		return err
	}
	after, _ := c.effective()
	onChange := c.onChange
	c.mu.Unlock()
	if onChange != nil && !sameValue(before, after) {
		onChange()
	}
	return nil
}

// command sets the slot of priority to v, or relinquishes it if v is nil.
func (c *commandable[T]) command(v *T, priority uint) error {
	if err := checkPriority(priority); err != nil {
		return err
	}
	return c.change(func() error {
		if v != nil && c.check != nil {
			if err := c.check(*v); err != nil {
				return err
			}
		}
		if v == nil {
			var zero T
			c.slots[priority-1], c.set[priority-1] = zero, false
		} else {
			c.slots[priority-1], c.set[priority-1] = *v, true
		}
		return nil
	})
}

// commandAt decodes an application-tagged value written by a client, or
// NULL, has the write check vet it, and commands it.
func (c *commandable[T]) commandAt(data []byte, priority uint) error {
	if err := checkPriority(priority); err != nil {
		return err
	}
	relinquish := encoding.IsNull(data)
	if err := c.vet(ClientWrite{Property: bacnet.PresentValue, Priority: priority, Relinquish: relinquish}); err != nil {
		return err
	}
	if relinquish {
		if len(data) != 1 {
			return NewAccessError(bacnet.PropertyError, bacnet.InvalidDataType, nil)
		}
		return c.command(nil, priority)
	}
	v, err := decodeValue[T](data)
	if err != nil {
		return err
	}
	return c.command(&v, priority)
}

func (c *commandable[T]) setRelinquishDefault(v T) error {
	return c.change(func() error {
		if c.check != nil {
			if err := c.check(v); err != nil {
				return err
			}
		}
		c.relinquish = v
		return nil
	})
}

func (c *commandable[T]) relinquishDefault() T {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.relinquish
}

// setCheck replaces the value check. It fails, changing nothing, if
// Relinquish_Default or a value commanded does not pass the new check.
func (c *commandable[T]) setCheck(check func(T) error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if check != nil {
		if err := check(c.relinquish); err != nil {
			return fmt.Errorf("relinquish default: %w", err)
		}
		for i := range priorityLevels {
			if c.set[i] {
				if err := check(c.slots[i]); err != nil {
					return fmt.Errorf("priority %d: %w", i+1, err)
				}
			}
		}
	}
	c.check = check
	return nil
}

func (c *commandable[T]) setWriteCheck(f WriteCheck) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.vetWrite = f
}

// vet has the write check vet a client write. A refusal is an AccessError,
// WriteAccessDenied unless the check chose another.
func (c *commandable[T]) vet(w ClientWrite) error {
	c.mu.Lock()
	f := c.vetWrite
	c.mu.Unlock()
	if f == nil {
		return nil
	}
	if err := f(w); err != nil {
		return asAccessError(err, bacnet.PropertyError, bacnet.WriteAccessDenied)
	}
	return nil
}

// prioritySlots returns the 16 slots of the Priority_Array, nil where a
// priority is not commanded, each converted by conv.
func prioritySlots[T encoding.Marshalable, V any](c *commandable[T], conv func(T) V) [priorityLevels]*V {
	c.mu.Lock()
	defer c.mu.Unlock()
	var result [priorityLevels]*V
	for i := range priorityLevels {
		if c.set[i] {
			v := conv(c.slots[i])
			result[i] = &v
		}
	}
	return result
}

func (c *commandable[T]) setOnChange(f func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onChange = f
}

// checkPriority returns the error for a priority clients cannot write.
func checkPriority(priority uint) error {
	switch {
	case priority < 1 || priority > priorityLevels:
		return NewAccessError(bacnet.ServicesError, bacnet.ParameterOutOfRange,
			fmt.Errorf("priority %d out of 1..16", priority))
	case priority == minimumOnOffPriority:
		return NewAccessError(bacnet.PropertyError, bacnet.WriteAccessDenied,
			fmt.Errorf("priority 6 is reserved for minimum on/off times"))
	}
	return nil
}

// decodeValue decodes one application-tagged value of type T. A value of
// another type, or anything after it, is PropertyError/InvalidDataType.
func decodeValue[T encoding.Marshalable](data []byte) (T, error) {
	var zero T
	v := newEncodingValue[T]()
	model, err := v.MarshalPrimitive()
	if err != nil {
		return zero, err
	}
	want, _ := encoding.ApplicationTag(model)
	if got, ok := encoding.ApplicationTag(data); !ok || got != want {
		return zero, NewAccessError(bacnet.PropertyError, bacnet.InvalidDataType, nil)
	}
	rest, err := v.Unmarshal(data)
	if err != nil || len(rest) != 0 {
		return zero, NewAccessError(bacnet.PropertyError, bacnet.InvalidDataType, err)
	}
	return v, nil
}

func sameValue[T encoding.Marshalable](a, b T) bool {
	ab, errA := a.MarshalPrimitive()
	bb, errB := b.MarshalPrimitive()
	return errA == nil && errB == nil && bytes.Equal(ab, bb)
}

// --- Properties of a commandable object ---

// commandedValue is the Present_Value of a commandable object.
type commandedValue[T encoding.Marshalable] struct{ c *commandable[T] }

func (p *commandedValue[T]) GetValue() any    { return p.c.presentValue() }
func (p *commandedValue[T]) IsWritable() bool { return true }

// SetValue commands v at DefaultPriority.
func (p *commandedValue[T]) SetValue(v any) error {
	t, ok := v.(T)
	if !ok {
		return fmt.Errorf("wrong property value type %T", v)
	}
	return p.c.command(&t, DefaultPriority)
}

func (p *commandedValue[T]) MarshalValue() ([]byte, error) {
	return p.c.presentValue().MarshalPrimitive()
}

// UnmarshalValue commands the value at DefaultPriority.
func (p *commandedValue[T]) UnmarshalValue(data []byte) error {
	return p.c.commandAt(data, DefaultPriority)
}

func (p *commandedValue[T]) CommandAt(data []byte, priority uint) error {
	return p.c.commandAt(data, priority)
}

// priorityArray is the read-only Priority_Array: 16 slots holding a value or
// NULL.
type priorityArray[T encoding.Marshalable] struct{ c *commandable[T] }

func (p *priorityArray[T]) elements() [priorityLevels]encoding.Marshalable {
	p.c.mu.Lock()
	defer p.c.mu.Unlock()
	var result [priorityLevels]encoding.Marshalable
	for i := range priorityLevels {
		if p.c.set[i] {
			result[i] = p.c.slots[i]
		} else {
			result[i] = &encoding.Null{}
		}
	}
	return result
}

// GetValue returns the 16 slots as a BACnetArray of values and NULLs.
func (p *priorityArray[T]) GetValue() any {
	elements := p.elements()
	a := encoding.NewBACnetArray[encoding.Marshalable]()
	a.Set(elements[:]...)
	return a
}

func (p *priorityArray[T]) IsWritable() bool { return false }

func (p *priorityArray[T]) SetValue(any) error {
	return NewAccessError(bacnet.PropertyError, bacnet.WriteAccessDenied, nil)
}

func (p *priorityArray[T]) UnmarshalValue([]byte) error {
	return NewAccessError(bacnet.PropertyError, bacnet.WriteAccessDenied, nil)
}

func (p *priorityArray[T]) MarshalValue() ([]byte, error) {
	var result []byte
	for _, e := range p.elements() {
		b, err := e.MarshalPrimitive()
		if err != nil {
			return nil, err
		}
		result = append(result, b...)
	}
	return result, nil
}

func (p *priorityArray[T]) GetAt(position uint) (encoding.Marshalable, error) {
	if position == 0 {
		n := &encoding.Unsigned{}
		n.SetValue(priorityLevels)
		return n, nil
	}
	if position > priorityLevels {
		return nil, fmt.Errorf("index %d out of bounds (len=%d)", position, priorityLevels)
	}
	return p.elements()[position-1], nil
}

func (p *priorityArray[T]) SetAt(uint, encoding.Marshalable) error {
	return NewAccessError(bacnet.PropertyError, bacnet.WriteAccessDenied, nil)
}

// relinquishDefault is the Relinquish_Default property: Present_Value when no
// priority is commanded.
type relinquishDefault[T encoding.Marshalable] struct{ c *commandable[T] }

func (p *relinquishDefault[T]) GetValue() any {
	p.c.mu.Lock()
	defer p.c.mu.Unlock()
	return p.c.relinquish
}

func (p *relinquishDefault[T]) IsWritable() bool { return true }

func (p *relinquishDefault[T]) SetValue(v any) error {
	t, ok := v.(T)
	if !ok {
		return fmt.Errorf("wrong property value type %T", v)
	}
	return p.c.setRelinquishDefault(t)
}

func (p *relinquishDefault[T]) MarshalValue() ([]byte, error) {
	p.c.mu.Lock()
	defer p.c.mu.Unlock()
	return p.c.relinquish.MarshalPrimitive()
}

// UnmarshalValue sets the value a client writes, once the write check
// accepts it.
func (p *relinquishDefault[T]) UnmarshalValue(data []byte) error {
	if err := p.c.vet(ClientWrite{Property: bacnet.RelinquishDefault}); err != nil {
		return err
	}
	v, err := decodeValue[T](data)
	if err != nil {
		return err
	}
	return p.c.setRelinquishDefault(v)
}

// currentCommandPriority is the read-only Current_Command_Priority: the
// priority Present_Value comes from, or NULL when it is Relinquish_Default.
type currentCommandPriority[T encoding.Marshalable] struct{ c *commandable[T] }

func (p *currentCommandPriority[T]) value() encoding.Marshalable {
	priority := p.c.currentPriority()
	if priority == 0 {
		return &encoding.Null{}
	}
	u := &encoding.Unsigned{}
	u.SetValue(uint64(priority))
	return u
}

func (p *currentCommandPriority[T]) GetValue() any    { return p.value() }
func (p *currentCommandPriority[T]) IsWritable() bool { return false }

func (p *currentCommandPriority[T]) SetValue(any) error {
	return NewAccessError(bacnet.PropertyError, bacnet.WriteAccessDenied, nil)
}

func (p *currentCommandPriority[T]) UnmarshalValue([]byte) error {
	return NewAccessError(bacnet.PropertyError, bacnet.WriteAccessDenied, nil)
}

func (p *currentCommandPriority[T]) MarshalValue() ([]byte, error) {
	return p.value().MarshalPrimitive()
}

// makeCommandable gives o the properties of a commandable object:
// Present_Value, Priority_Array, Relinquish_Default and
// Current_Command_Priority, all backed by c.
func makeCommandable[T encoding.Marshalable](o *ObjectBase, c *commandable[T]) {
	o.properties[bacnet.PresentValue] = &commandedValue[T]{c}
	o.properties[bacnet.PriorityArray] = &priorityArray[T]{c}
	o.properties[bacnet.RelinquishDefault] = &relinquishDefault[T]{c}
	o.properties[bacnet.CurrentCommandPriority] = &currentCommandPriority[T]{c}
}

// --- Value checks ---

// checkedProperty is a writable property whose values are checked before
// being set, such as the Present_Value of a Multi-state Value, which must be
// within 1..Number_Of_States.
type checkedProperty[T encoding.Marshalable] struct {
	*PropertyBase[T]
	check func(T) error
}

func newCheckedProperty[T encoding.Marshalable](readOnly bool, v T, check func(T) error) *checkedProperty[T] {
	return &checkedProperty[T]{PropertyBase: &PropertyBase[T]{value: v, readOnly: readOnly}, check: check}
}

func (p *checkedProperty[T]) SetValue(v any) error {
	if t, ok := v.(T); ok {
		if err := p.check(t); err != nil {
			return err
		}
	}
	return p.PropertyBase.SetValue(v)
}

func (p *checkedProperty[T]) UnmarshalValue(data []byte) error {
	if p.readOnly {
		return NewAccessError(bacnet.PropertyError, bacnet.WriteAccessDenied, nil)
	}
	v, err := decodeValue[T](data)
	if err != nil {
		return err
	}
	if err := p.check(v); err != nil {
		return err
	}
	p.mu.Lock()
	p.value = v
	p.mu.Unlock()
	return nil
}

// newCOVIncrementProperty returns a writable REAL COV_Increment, 0 at first
// (any change of Present_Value is reported). A negative increment is refused.
func newCOVIncrementProperty() *checkedProperty[*encoding.Real] {
	return newCheckedProperty(false, newReal(0), func(v *encoding.Real) error {
		if v.Value() < 0 || math.IsNaN(float64(v.Value())) {
			return NewAccessError(bacnet.PropertyError, bacnet.ValueOutOfRange,
				fmt.Errorf("COV_Increment %v", v.Value()))
		}
		return nil
	})
}

func checkBinary(v *encoding.Enumerated) error {
	if v.Value() > uint32(bacnet.BinaryActive) {
		return NewAccessError(bacnet.PropertyError, bacnet.ValueOutOfRange,
			fmt.Errorf("binary value %d", v.Value()))
	}
	return nil
}

func checkStates(numberOfStates uint) func(*encoding.Unsigned) error {
	return func(v *encoding.Unsigned) error {
		if v.Value() < 1 || v.Value() > uint64(numberOfStates) {
			return NewAccessError(bacnet.PropertyError, bacnet.ValueOutOfRange,
				fmt.Errorf("state %d out of 1..%d", v.Value(), numberOfStates))
		}
		return nil
	}
}

func newReal(v float32) *encoding.Real {
	r := &encoding.Real{}
	r.SetValue(v)
	return r
}

// --- Present_Value limits ---

// setPresentValueLimits gives a commandable analog object Min_Pres_Value and
// Max_Pres_Value, read-only, and makes them the value check of c.
func setPresentValueLimits(o *ObjectBase, c *commandable[*encoding.Real], lo, hi float32) error {
	if math.IsNaN(float64(lo)) || math.IsNaN(float64(hi)) || lo > hi {
		return fmt.Errorf("present value limits %v..%v", lo, hi)
	}
	if err := c.setCheck(checkRange(lo, hi)); err != nil {
		return err
	}
	if err := o.SetProperty(bacnet.MinPresValue, NewRealProperty(true, lo)); err != nil {
		return err
	}
	return o.SetProperty(bacnet.MaxPresValue, NewRealProperty(true, hi))
}

// checkRange refuses a REAL outside lo..hi, NaN included.
func checkRange(lo, hi float32) func(*encoding.Real) error {
	return func(v *encoding.Real) error {
		if !(v.Value() >= lo && v.Value() <= hi) {
			return NewAccessError(bacnet.PropertyError, bacnet.ValueOutOfRange,
				fmt.Errorf("%v out of %v..%v", v.Value(), lo, hi))
		}
		return nil
	}
}
