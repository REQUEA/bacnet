package objectmodel

import (
	"math"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
)

// PositiveIntegerValueObject implements the BACnet Positive Integer Value
// object type (0x30), whose Present_Value is an Unsigned.
// NewCommandablePositiveIntegerValueObject creates one whose Present_Value
// is commanded.
type PositiveIntegerValueObject struct {
	*ObjectBase
	cmd *commandable[*encoding.Unsigned] // nil if not commandable
}

func NewPositiveIntegerValueObject(
	instanceID uint32,
	name string,
	initialValue uint32,
	units bacnet.Unit,
) *PositiveIntegerValueObject {
	pv := &PositiveIntegerValueObject{ObjectBase: NewObjectBase(bacnet.PositiveIntegerValue, instanceID, name)}
	p := pv.properties
	p[bacnet.PresentValue] = NewUnsignedProperty(false, uint(initialValue))
	addStatusProperties(pv.ObjectBase)
	p[bacnet.Units] = NewEnumeratedProperty(false, uint32(units))
	p[bacnet.CovIncrement] = NewUnsignedProperty(false, 0)
	pv.SetCOVProperties(bacnet.PresentValue, bacnet.StatusFlags)
	return pv
}

// NewCommandablePositiveIntegerValueObject creates a Positive Integer Value
// whose Present_Value is commanded, like an Analog Output's.
func NewCommandablePositiveIntegerValueObject(
	instanceID uint32,
	name string,
	units bacnet.Unit,
	relinquishDefault uint32,
) *PositiveIntegerValueObject {
	pv := NewPositiveIntegerValueObject(instanceID, name, relinquishDefault, units)
	pv.cmd = newCommandable(newUnsigned(uint(relinquishDefault)), nil)
	makeCommandable(pv.ObjectBase, pv.cmd)
	return pv
}

func (pv *PositiveIntegerValueObject) GetPresentValue() uint32 {
	return uint32Of(pv.GetProperty(bacnet.PresentValue).GetValue().(*encoding.Unsigned))
}

// SetPresentValue sets Present_Value, or commands v at DefaultPriority if the
// object is commandable. A commandable object's Present_Value then stays
// that of any higher priority commanded: use Command to command at a chosen
// priority.
func (pv *PositiveIntegerValueObject) SetPresentValue(v uint32) {
	_ = pv.GetProperty(bacnet.PresentValue).SetValue(newUnsigned(uint(v)))
}

// Command commands v at priority. It returns ErrNotCommandable if the object
// was not created with NewCommandablePositiveIntegerValueObject.
func (pv *PositiveIntegerValueObject) Command(v uint32, priority uint) error {
	if pv.cmd == nil {
		return ErrNotCommandable
	}
	u := newUnsigned(uint(v))
	return pv.cmd.command(&u, priority)
}

// Relinquish releases the command at priority.
func (pv *PositiveIntegerValueObject) Relinquish(priority uint) error {
	if pv.cmd == nil {
		return ErrNotCommandable
	}
	return pv.cmd.command(nil, priority)
}

// OnPresentValueChange registers f, called after each change of
// Present_Value of a commandable Positive Integer Value. See
// AnalogOutputObject.OnPresentValueChange.
func (pv *PositiveIntegerValueObject) OnPresentValueChange(f func()) error {
	if pv.cmd == nil {
		return ErrNotCommandable
	}
	pv.cmd.setOnChange(f)
	return nil
}

// SetWriteCheck registers f, which vets the writes of clients to
// Present_Value and Relinquish_Default of a commandable object. See
// WriteCheck. It returns ErrNotCommandable if the object is not commandable.
func (pv *PositiveIntegerValueObject) SetWriteCheck(f WriteCheck) error {
	if pv.cmd == nil {
		return ErrNotCommandable
	}
	pv.cmd.setWriteCheck(f)
	return nil
}

// PrioritySlots returns the Priority_Array of a commandable object: the
// value commanded at each priority, from 1, nil where none is.
func (pv *PositiveIntegerValueObject) PrioritySlots() ([16]*uint32, error) {
	if pv.cmd == nil {
		return [16]*uint32{}, ErrNotCommandable
	}
	return prioritySlots(pv.cmd, uint32Of), nil
}

// RelinquishDefault returns Relinquish_Default of a commandable object.
func (pv *PositiveIntegerValueObject) RelinquishDefault() (uint32, error) {
	if pv.cmd == nil {
		var zero uint32
		return zero, ErrNotCommandable
	}
	x := pv.cmd.relinquishDefault()
	return uint32Of(x), nil
}

// SetRelinquishDefault sets Relinquish_Default of a commandable object,
// Present_Value when no priority is commanded. The write check does not vet
// it.
func (pv *PositiveIntegerValueObject) SetRelinquishDefault(v uint32) error {
	if pv.cmd == nil {
		return ErrNotCommandable
	}
	return pv.cmd.setRelinquishDefault(newUnsigned(uint(v)))
}

// uint32Of returns an Unsigned as the 32 bits the object keeps, saturated.
func uint32Of(u *encoding.Unsigned) uint32 {
	return uint32(min(u.Value(), math.MaxUint32))
}
