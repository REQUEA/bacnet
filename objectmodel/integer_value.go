package objectmodel

import (
	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
)

// IntegerValueObject implements the BACnet Integer Value object type (0x2d).
// NewCommandableIntegerValueObject creates one whose Present_Value is
// commanded.
type IntegerValueObject struct {
	*ObjectBase
	cmd *commandable[*encoding.Integer] // nil if not commandable
}

func NewIntegerValueObject(
	instanceID uint32,
	name string,
	initialValue int32,
	units bacnet.Unit,
) *IntegerValueObject {
	iv := &IntegerValueObject{ObjectBase: NewObjectBase(bacnet.IntegerValue, instanceID, name)}
	p := iv.properties
	p[bacnet.PresentValue] = NewIntegerProperty(false, initialValue)
	addStatusProperties(iv.ObjectBase)
	p[bacnet.Units] = NewEnumeratedProperty(false, uint32(units))
	// The COV_Increment of an Integer Value is an Unsigned.
	p[bacnet.CovIncrement] = NewUnsignedProperty(false, 0)
	iv.SetCOVProperties(bacnet.PresentValue, bacnet.StatusFlags)
	return iv
}

// NewCommandableIntegerValueObject creates an Integer Value whose
// Present_Value is commanded, like an Analog Output's.
func NewCommandableIntegerValueObject(
	instanceID uint32,
	name string,
	units bacnet.Unit,
	relinquishDefault int32,
) *IntegerValueObject {
	iv := NewIntegerValueObject(instanceID, name, relinquishDefault, units)
	iv.cmd = newCommandable(newInteger(relinquishDefault), nil)
	makeCommandable(iv.ObjectBase, iv.cmd)
	return iv
}

// Typed accessors.

func (iv *IntegerValueObject) GetPresentValue() int32 {
	return iv.GetProperty(bacnet.PresentValue).GetValue().(*encoding.Integer).Value()
}

// SetPresentValue sets Present_Value, or commands v at DefaultPriority if the
// object is commandable. A commandable object's Present_Value then stays
// that of any higher priority commanded: use Command to command at a chosen
// priority.
func (iv *IntegerValueObject) SetPresentValue(v int32) {
	_ = iv.GetProperty(bacnet.PresentValue).SetValue(newInteger(v))
}

// Command commands v at priority. It returns ErrNotCommandable if the object
// was not created with NewCommandableIntegerValueObject.
func (iv *IntegerValueObject) Command(v int32, priority uint) error {
	if iv.cmd == nil {
		return ErrNotCommandable
	}
	i := newInteger(v)
	return iv.cmd.command(&i, priority)
}

// Relinquish releases the command at priority.
func (iv *IntegerValueObject) Relinquish(priority uint) error {
	if iv.cmd == nil {
		return ErrNotCommandable
	}
	return iv.cmd.command(nil, priority)
}

// OnPresentValueChange registers f, called after each change of
// Present_Value of a commandable Integer Value. See
// AnalogOutputObject.OnPresentValueChange.
func (iv *IntegerValueObject) OnPresentValueChange(f func()) error {
	if iv.cmd == nil {
		return ErrNotCommandable
	}
	iv.cmd.setOnChange(f)
	return nil
}

// SetWriteCheck registers f, which vets the writes of clients to
// Present_Value and Relinquish_Default of a commandable object. See
// WriteCheck. It returns ErrNotCommandable if the object is not commandable.
func (iv *IntegerValueObject) SetWriteCheck(f WriteCheck) error {
	if iv.cmd == nil {
		return ErrNotCommandable
	}
	iv.cmd.setWriteCheck(f)
	return nil
}

// PrioritySlots returns the Priority_Array of a commandable object: the
// value commanded at each priority, from 1, nil where none is.
func (iv *IntegerValueObject) PrioritySlots() ([16]*int32, error) {
	if iv.cmd == nil {
		return [16]*int32{}, ErrNotCommandable
	}
	return prioritySlots(iv.cmd, func(x *encoding.Integer) int32 { return x.Value() }), nil
}

// RelinquishDefault returns Relinquish_Default of a commandable object.
func (iv *IntegerValueObject) RelinquishDefault() (int32, error) {
	if iv.cmd == nil {
		var zero int32
		return zero, ErrNotCommandable
	}
	x := iv.cmd.relinquishDefault()
	return x.Value(), nil
}

// SetRelinquishDefault sets Relinquish_Default of a commandable object,
// Present_Value when no priority is commanded. The write check does not vet
// it.
func (iv *IntegerValueObject) SetRelinquishDefault(v int32) error {
	if iv.cmd == nil {
		return ErrNotCommandable
	}
	return iv.cmd.setRelinquishDefault(newInteger(v))
}

func newInteger(v int32) *encoding.Integer {
	i := &encoding.Integer{}
	i.SetValue(v)
	return i
}
