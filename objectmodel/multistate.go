package objectmodel

import (
	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
)

// The multi-state object types take their states as a list of names: the
// object has len(states) states, numbered from 1, and the names are its
// State_Text. Present_Value is a state number, and writes outside
// 1..Number_Of_States fail with PropertyError/ValueOutOfRange.

// MultiStateInputObject implements the BACnet Multi-state Input object type.
type MultiStateInputObject struct {
	*ObjectBase
}

// NewMultiStateInputObject creates a Multi-state Input in state 1. It panics
// if states is empty.
func NewMultiStateInputObject(instanceID uint32, name string, states []string) *MultiStateInputObject {
	mi := &MultiStateInputObject{ObjectBase: NewObjectBase(bacnet.MultiStateInput, instanceID, name)}
	addStatusProperties(mi.ObjectBase)
	addStates(mi.ObjectBase, states)
	mi.properties[bacnet.PresentValue] = newInputValue(newStateProperty(states), localCopy(checkStates(uint(len(states)))))
	mi.SetCOVProperties(bacnet.PresentValue, bacnet.StatusFlags)
	return mi
}

func (mi *MultiStateInputObject) GetPresentValue() uint {
	return stateOf(mi.GetProperty(bacnet.PresentValue))
}

// SetPresentValue sets Present_Value. It fails if state is not a state of
// the object.
func (mi *MultiStateInputObject) SetPresentValue(state uint) error {
	return mi.GetProperty(bacnet.PresentValue).SetValue(newUnsigned(state))
}

// MultiStateOutputObject implements the BACnet Multi-state Output object
// type. Its Present_Value is commanded, like an Analog Output's.
type MultiStateOutputObject struct {
	*ObjectBase
	cmd *commandable[*encoding.Unsigned]
}

// NewMultiStateOutputObject creates a Multi-state Output. It panics if states
// is empty or relinquishDefault is not one of its states.
func NewMultiStateOutputObject(instanceID uint32, name string, states []string, relinquishDefault uint) *MultiStateOutputObject {
	mo := &MultiStateOutputObject{
		ObjectBase: NewObjectBase(bacnet.MultiStateOutput, instanceID, name),
		cmd:        newStateCommandable(states, relinquishDefault),
	}
	addStatusProperties(mo.ObjectBase)
	addStates(mo.ObjectBase, states)
	makeCommandable(mo.ObjectBase, mo.cmd)
	mo.SetCOVProperties(bacnet.PresentValue, bacnet.StatusFlags)
	return mo
}

func (mo *MultiStateOutputObject) GetPresentValue() uint {
	return uint(mo.cmd.presentValue().Value())
}

// Command commands state at priority (1..16, 6 excepted).
func (mo *MultiStateOutputObject) Command(state uint, priority uint) error {
	u := newUnsigned(state)
	return mo.cmd.command(&u, priority)
}

// Relinquish releases the command at priority.
func (mo *MultiStateOutputObject) Relinquish(priority uint) error {
	return mo.cmd.command(nil, priority)
}

// CurrentCommandPriority returns the priority Present_Value comes from, or 0
// if it is Relinquish_Default.
func (mo *MultiStateOutputObject) CurrentCommandPriority() uint { return mo.cmd.currentPriority() }

// SetFeedbackValue sets Feedback_Value, the actual state of the output, and
// evaluates the COMMAND_FAILURE algorithm of intrinsic reporting. The
// property is added by the first call.
func (mo *MultiStateOutputObject) SetFeedbackValue(state uint) error {
	if err := checkStates(stateOf(mo.GetProperty(bacnet.NumberOfStates)))(newUnsigned(state)); err != nil {
		return err
	}
	if err := mo.SetProperty(bacnet.FeedbackValue, NewUnsignedProperty(true, state)); err != nil {
		return err
	}
	mo.PropertyChanged(bacnet.FeedbackValue)
	return nil
}

// OnPresentValueChange registers f, called after each change of
// Present_Value. See AnalogOutputObject.OnPresentValueChange.
func (mo *MultiStateOutputObject) OnPresentValueChange(f func()) { mo.cmd.setOnChange(f) }

// SetWriteCheck registers f, which vets the writes of clients to
// Present_Value and Relinquish_Default. See WriteCheck.
func (mo *MultiStateOutputObject) SetWriteCheck(f WriteCheck) { mo.cmd.setWriteCheck(f) }

// PrioritySlots returns the Priority_Array: the value commanded at each
// priority, from 1, nil where none is.
func (mo *MultiStateOutputObject) PrioritySlots() [16]*uint {
	return prioritySlots(mo.cmd, func(x *encoding.Unsigned) uint { return uint(x.Value()) })
}

// RelinquishDefault returns Relinquish_Default.
func (mo *MultiStateOutputObject) RelinquishDefault() uint {
	x := mo.cmd.relinquishDefault()
	return uint(x.Value())
}

// SetRelinquishDefault sets Relinquish_Default, Present_Value when no
// priority is commanded. The write check does not vet it.
func (mo *MultiStateOutputObject) SetRelinquishDefault(v uint) error {
	return mo.cmd.setRelinquishDefault(newUnsigned(v))
}

// MultiStateValueObject implements the BACnet Multi-state Value object type.
// NewCommandableMultiStateValueObject creates one whose Present_Value is
// commanded.
type MultiStateValueObject struct {
	*ObjectBase
	cmd *commandable[*encoding.Unsigned] // nil if not commandable
}

// NewMultiStateValueObject creates a Multi-state Value in state 1. It panics
// if states is empty.
func NewMultiStateValueObject(instanceID uint32, name string, states []string) *MultiStateValueObject {
	mv := &MultiStateValueObject{ObjectBase: NewObjectBase(bacnet.MultiStateValue, instanceID, name)}
	addStatusProperties(mv.ObjectBase)
	addStates(mv.ObjectBase, states)
	mv.properties[bacnet.PresentValue] = newStateProperty(states)
	mv.SetCOVProperties(bacnet.PresentValue, bacnet.StatusFlags)
	return mv
}

// NewCommandableMultiStateValueObject creates a Multi-state Value whose
// Present_Value is commanded. It panics if states is empty or
// relinquishDefault is not one of its states.
func NewCommandableMultiStateValueObject(instanceID uint32, name string, states []string, relinquishDefault uint) *MultiStateValueObject {
	mv := NewMultiStateValueObject(instanceID, name, states)
	mv.cmd = newStateCommandable(states, relinquishDefault)
	makeCommandable(mv.ObjectBase, mv.cmd)
	return mv
}

func (mv *MultiStateValueObject) GetPresentValue() uint {
	return stateOf(mv.GetProperty(bacnet.PresentValue))
}

// SetPresentValue sets Present_Value, or commands state at DefaultPriority if
// the object is commandable. It fails if state is not a state of the object.
func (mv *MultiStateValueObject) SetPresentValue(state uint) error {
	return mv.GetProperty(bacnet.PresentValue).SetValue(newUnsigned(state))
}

// Command commands state at priority. It returns ErrNotCommandable if the
// object was not created with NewCommandableMultiStateValueObject.
func (mv *MultiStateValueObject) Command(state uint, priority uint) error {
	if mv.cmd == nil {
		return ErrNotCommandable
	}
	u := newUnsigned(state)
	return mv.cmd.command(&u, priority)
}

// Relinquish releases the command at priority.
func (mv *MultiStateValueObject) Relinquish(priority uint) error {
	if mv.cmd == nil {
		return ErrNotCommandable
	}
	return mv.cmd.command(nil, priority)
}

// OnPresentValueChange registers f, called after each change of
// Present_Value of a commandable Multi-state Value. See
// AnalogOutputObject.OnPresentValueChange.
func (mv *MultiStateValueObject) OnPresentValueChange(f func()) error {
	if mv.cmd == nil {
		return ErrNotCommandable
	}
	mv.cmd.setOnChange(f)
	return nil
}

// SetWriteCheck registers f, which vets the writes of clients to
// Present_Value and Relinquish_Default of a commandable object. See
// WriteCheck. It returns ErrNotCommandable if the object is not commandable.
func (mv *MultiStateValueObject) SetWriteCheck(f WriteCheck) error {
	if mv.cmd == nil {
		return ErrNotCommandable
	}
	mv.cmd.setWriteCheck(f)
	return nil
}

// PrioritySlots returns the Priority_Array of a commandable object: the
// value commanded at each priority, from 1, nil where none is.
func (mv *MultiStateValueObject) PrioritySlots() ([16]*uint, error) {
	if mv.cmd == nil {
		return [16]*uint{}, ErrNotCommandable
	}
	return prioritySlots(mv.cmd, func(x *encoding.Unsigned) uint { return uint(x.Value()) }), nil
}

// RelinquishDefault returns Relinquish_Default of a commandable object.
func (mv *MultiStateValueObject) RelinquishDefault() (uint, error) {
	if mv.cmd == nil {
		var zero uint
		return zero, ErrNotCommandable
	}
	x := mv.cmd.relinquishDefault()
	return uint(x.Value()), nil
}

// SetRelinquishDefault sets Relinquish_Default of a commandable object,
// Present_Value when no priority is commanded. The write check does not vet
// it.
func (mv *MultiStateValueObject) SetRelinquishDefault(v uint) error {
	if mv.cmd == nil {
		return ErrNotCommandable
	}
	return mv.cmd.setRelinquishDefault(newUnsigned(v))
}

// addStates adds Number_Of_States and State_Text.
func addStates(o *ObjectBase, states []string) {
	needStates(states)
	o.properties[bacnet.NumberOfStates] = NewUnsignedProperty(true, uint(len(states)))
	text := NewBACnetArrayProperty[*encoding.CharacterString](true)
	for _, s := range states {
		text.value.Append(encoding.NewCharacterString(s))
	}
	o.properties[bacnet.StateText] = text
}

// newStateProperty returns a writable Present_Value in state 1.
func newStateProperty(states []string) *checkedProperty[*encoding.Unsigned] {
	return newCheckedProperty(false, newUnsigned(1), checkStates(uint(len(states))))
}

func needStates(states []string) {
	if len(states) == 0 {
		panic("objectmodel: a multi-state object needs at least one state")
	}
}

func newStateCommandable(states []string, relinquishDefault uint) *commandable[*encoding.Unsigned] {
	needStates(states)
	check := checkStates(uint(len(states)))
	rd := newUnsigned(relinquishDefault)
	if err := check(rd); err != nil {
		panic("objectmodel: relinquish default is not a state of the object")
	}
	return newCommandable(rd, check)
}

func stateOf(p Property) uint {
	if u, ok := p.GetValue().(*encoding.Unsigned); ok {
		return uint(u.Value())
	}
	return 0
}

func newUnsigned(v uint) *encoding.Unsigned {
	u := &encoding.Unsigned{}
	u.SetValue(uint64(v))
	return u
}
