package objectmodel

import (
	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
)

// AnalogOutputObject implements the BACnet Analog Output object type. Its
// Present_Value is commanded: clients write it with a priority, and it is
// the value of the highest priority commanded, or Relinquish_Default.
type AnalogOutputObject struct {
	*ObjectBase
	cmd *commandable[*encoding.Real]
}

func NewAnalogOutputObject(
	instanceID uint32,
	name string,
	units bacnet.Unit,
	relinquishDefault float32,
) *AnalogOutputObject {
	ao := &AnalogOutputObject{
		ObjectBase: NewObjectBase(bacnet.AnalogOutput, instanceID, name),
		cmd:        newCommandable(newReal(relinquishDefault), nil),
	}
	addStatusProperties(ao.ObjectBase)
	makeCommandable(ao.ObjectBase, ao.cmd)
	p := ao.properties
	p[bacnet.Units] = NewEnumeratedProperty(false, uint32(units))
	p[bacnet.CovIncrement] = newCOVIncrementProperty()
	ao.SetCOVProperties(bacnet.PresentValue, bacnet.StatusFlags)
	return ao
}

// GetPresentValue returns the commanded value.
func (ao *AnalogOutputObject) GetPresentValue() float32 {
	return ao.cmd.presentValue().Value()
}

// Command commands v at priority (1..16, 6 excepted).
func (ao *AnalogOutputObject) Command(v float32, priority uint) error {
	r := newReal(v)
	return ao.cmd.command(&r, priority)
}

// Relinquish releases the command at priority.
func (ao *AnalogOutputObject) Relinquish(priority uint) error {
	return ao.cmd.command(nil, priority)
}

// CurrentCommandPriority returns the priority Present_Value comes from, or 0
// if it is Relinquish_Default.
func (ao *AnalogOutputObject) CurrentCommandPriority() uint { return ao.cmd.currentPriority() }

// OnPresentValueChange registers f, called after each change of
// Present_Value by a command, a relinquish or a new Relinquish_Default. It
// runs on the goroutine that made the change, without locks held.
func (ao *AnalogOutputObject) OnPresentValueChange(f func()) { ao.cmd.setOnChange(f) }

// SetWriteCheck registers f, which vets the writes of clients to
// Present_Value and Relinquish_Default. See WriteCheck.
func (ao *AnalogOutputObject) SetWriteCheck(f WriteCheck) { ao.cmd.setWriteCheck(f) }

// PrioritySlots returns the Priority_Array: the value commanded at each
// priority, from 1, nil where none is.
func (ao *AnalogOutputObject) PrioritySlots() [16]*float32 {
	return prioritySlots(ao.cmd, func(x *encoding.Real) float32 { return x.Value() })
}

// RelinquishDefault returns Relinquish_Default.
func (ao *AnalogOutputObject) RelinquishDefault() float32 {
	x := ao.cmd.relinquishDefault()
	return x.Value()
}

// SetRelinquishDefault sets Relinquish_Default, Present_Value when no
// priority is commanded. The write check does not vet it.
func (ao *AnalogOutputObject) SetRelinquishDefault(v float32) error {
	return ao.cmd.setRelinquishDefault(newReal(v))
}

// SetPresentValueLimits sets Min_Pres_Value and Max_Pres_Value, the range
// Present_Value can be commanded within, Relinquish_Default included. A value
// out of range is refused with PropertyError/ValueOutOfRange, whether a
// client or the application commands it. The first call adds the two
// properties, read-only for clients. It fails, changing nothing, if lo > hi,
// either is NaN, or Relinquish_Default or a value commanded is out of
// range.
func (ao *AnalogOutputObject) SetPresentValueLimits(lo, hi float32) error {
	return setPresentValueLimits(ao.ObjectBase, ao.cmd, lo, hi)
}
