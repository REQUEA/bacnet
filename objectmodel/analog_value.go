package objectmodel

import (
	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
)

// AnalogValueObject implements the BACnet Analog Value object type.
// NewCommandableAnalogValueObject creates one whose Present_Value is
// commanded.
type AnalogValueObject struct {
	*ObjectBase
	cmd *commandable[*encoding.Real] // nil if not commandable
}

func NewAnalogValueObject(
	instanceID uint32,
	name string,
	units bacnet.Unit,
) *AnalogValueObject {
	av := &AnalogValueObject{ObjectBase: NewObjectBase(bacnet.AnalogValue, instanceID, name)}
	p := av.properties
	p[bacnet.PresentValue] = NewRealProperty(false, 0.0)
	addStatusProperties(av.ObjectBase)
	p[bacnet.Units] = NewEnumeratedProperty(false, uint32(units))
	p[bacnet.CovIncrement] = newCOVIncrementProperty()
	av.SetCOVProperties(bacnet.PresentValue, bacnet.StatusFlags)
	return av
}

func (av *AnalogValueObject) GetPresentValue() float32 {
	return av.GetProperty(bacnet.PresentValue).GetValue().(*encoding.Real).Value()
}

// SetPresentValue sets Present_Value, or commands v at DefaultPriority if the
// object is commandable. A commandable object's Present_Value then stays
// that of any higher priority commanded: use Command to command at a chosen
// priority.
func (av *AnalogValueObject) SetPresentValue(v float32) {
	r := &encoding.Real{}
	r.SetValue(v)
	_ = av.GetProperty(bacnet.PresentValue).SetValue(r)
}

// NewCommandableAnalogValueObject creates an Analog Value whose Present_Value
// is commanded, like an Analog Output's.
func NewCommandableAnalogValueObject(
	instanceID uint32,
	name string,
	units bacnet.Unit,
	relinquishDefault float32,
) *AnalogValueObject {
	av := NewAnalogValueObject(instanceID, name, units)
	av.cmd = newCommandable(newReal(relinquishDefault), nil)
	makeCommandable(av.ObjectBase, av.cmd)
	return av
}

// Command commands v at priority. It returns ErrNotCommandable if the object
// was not created with NewCommandableAnalogValueObject.
func (av *AnalogValueObject) Command(v float32, priority uint) error {
	if av.cmd == nil {
		return ErrNotCommandable
	}
	r := newReal(v)
	return av.cmd.command(&r, priority)
}

// Relinquish releases the command at priority.
func (av *AnalogValueObject) Relinquish(priority uint) error {
	if av.cmd == nil {
		return ErrNotCommandable
	}
	return av.cmd.command(nil, priority)
}

// OnPresentValueChange registers f, called after each change of
// Present_Value of a commandable Analog Value. See
// AnalogOutputObject.OnPresentValueChange.
func (av *AnalogValueObject) OnPresentValueChange(f func()) error {
	if av.cmd == nil {
		return ErrNotCommandable
	}
	av.cmd.setOnChange(f)
	return nil
}

// SetWriteCheck registers f, which vets the writes of clients to
// Present_Value and Relinquish_Default of a commandable object. See
// WriteCheck. It returns ErrNotCommandable if the object is not commandable.
func (av *AnalogValueObject) SetWriteCheck(f WriteCheck) error {
	if av.cmd == nil {
		return ErrNotCommandable
	}
	av.cmd.setWriteCheck(f)
	return nil
}

// PrioritySlots returns the Priority_Array of a commandable object: the
// value commanded at each priority, from 1, nil where none is.
func (av *AnalogValueObject) PrioritySlots() ([16]*float32, error) {
	if av.cmd == nil {
		return [16]*float32{}, ErrNotCommandable
	}
	return prioritySlots(av.cmd, func(x *encoding.Real) float32 { return x.Value() }), nil
}

// RelinquishDefault returns Relinquish_Default of a commandable object.
func (av *AnalogValueObject) RelinquishDefault() (float32, error) {
	if av.cmd == nil {
		var zero float32
		return zero, ErrNotCommandable
	}
	x := av.cmd.relinquishDefault()
	return x.Value(), nil
}

// SetRelinquishDefault sets Relinquish_Default of a commandable object,
// Present_Value when no priority is commanded. The write check does not vet
// it.
func (av *AnalogValueObject) SetRelinquishDefault(v float32) error {
	if av.cmd == nil {
		return ErrNotCommandable
	}
	return av.cmd.setRelinquishDefault(newReal(v))
}

// SetPresentValueLimits sets Min_Pres_Value and Max_Pres_Value, the range
// Present_Value can be commanded within, Relinquish_Default included. A value
// out of range is refused with PropertyError/ValueOutOfRange, whether a
// client or the application commands it. The first call adds the two
// properties, read-only for clients. It fails, changing nothing, if lo > hi,
// either is NaN, or Relinquish_Default or a value commanded is out of
// range. It returns ErrNotCommandable if the
// object is not commandable.
func (av *AnalogValueObject) SetPresentValueLimits(lo, hi float32) error {
	if av.cmd == nil {
		return ErrNotCommandable
	}
	return setPresentValueLimits(av.ObjectBase, av.cmd, lo, hi)
}
