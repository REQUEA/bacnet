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

func newInteger(v int32) *encoding.Integer {
	i := &encoding.Integer{}
	i.SetValue(v)
	return i
}
