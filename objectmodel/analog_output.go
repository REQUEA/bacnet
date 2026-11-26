package objectmodel

import (
	"errors"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
)

// ErrNotCommandable is returned when commanding an object created without a
// Priority_Array.
var ErrNotCommandable = errors.New("the object is not commandable")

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
	p[bacnet.CovIncrement] = NewRealProperty(false, 0.0)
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

// addStatusProperties adds Status_Flags, Event_State and Out_Of_Service, which
// the input, output and value object types all have.
func addStatusProperties(o *ObjectBase) {
	p := o.properties
	p[bacnet.StatusFlags] = NewStatusFlagsProperty()
	p[bacnet.EventState] = NewEnumeratedProperty(true, uint32(bacnet.EventStateNormal))
	p[bacnet.OutOfService] = NewBooleanProperty(false, false)
}

func newReal(v float32) *encoding.Real {
	r := &encoding.Real{}
	r.SetValue(v)
	return r
}
