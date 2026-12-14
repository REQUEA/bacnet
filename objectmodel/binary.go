package objectmodel

import (
	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
)

// BinaryInputObject implements the BACnet Binary Input object type.
type BinaryInputObject struct {
	*ObjectBase
}

func NewBinaryInputObject(instanceID uint32, name string) *BinaryInputObject {
	bi := &BinaryInputObject{ObjectBase: NewObjectBase(bacnet.BinaryInput, instanceID, name)}
	addStatusProperties(bi.ObjectBase)
	bi.properties[bacnet.PresentValue] = newInputValue(newBinaryProperty(), localCopy(checkBinary))
	bi.properties[bacnet.Polarity] = NewEnumeratedProperty(false, uint32(bacnet.PolarityNormal))
	bi.SetCOVProperties(bacnet.PresentValue, bacnet.StatusFlags)
	return bi
}

func (bi *BinaryInputObject) GetPresentValue() bacnet.BinaryPV {
	return binaryValueOf(bi.GetProperty(bacnet.PresentValue))
}

// SetPresentValue sets Present_Value. It fails if v is not inactive or active.
func (bi *BinaryInputObject) SetPresentValue(v bacnet.BinaryPV) error {
	return bi.GetProperty(bacnet.PresentValue).SetValue(encoding.NewEnumerated(uint32(v)))
}

// BinaryOutputObject implements the BACnet Binary Output object type. Its
// Present_Value is commanded, like an Analog Output's.
type BinaryOutputObject struct {
	*ObjectBase
	cmd *commandable[*encoding.Enumerated]
}

func NewBinaryOutputObject(instanceID uint32, name string, relinquishDefault bacnet.BinaryPV) *BinaryOutputObject {
	bo := &BinaryOutputObject{
		ObjectBase: NewObjectBase(bacnet.BinaryOutput, instanceID, name),
		cmd:        newCommandable(encoding.NewEnumerated(uint32(relinquishDefault)), checkBinary),
	}
	addStatusProperties(bo.ObjectBase)
	makeCommandable(bo.ObjectBase, bo.cmd)
	bo.properties[bacnet.Polarity] = NewEnumeratedProperty(false, uint32(bacnet.PolarityNormal))
	bo.SetCOVProperties(bacnet.PresentValue, bacnet.StatusFlags)
	return bo
}

func (bo *BinaryOutputObject) GetPresentValue() bacnet.BinaryPV {
	return bacnet.BinaryPV(bo.cmd.presentValue().Value())
}

// Command commands v at priority (1..16, 6 excepted).
func (bo *BinaryOutputObject) Command(v bacnet.BinaryPV, priority uint) error {
	e := encoding.NewEnumerated(uint32(v))
	return bo.cmd.command(&e, priority)
}

// Relinquish releases the command at priority.
func (bo *BinaryOutputObject) Relinquish(priority uint) error {
	return bo.cmd.command(nil, priority)
}

// CurrentCommandPriority returns the priority Present_Value comes from, or 0
// if it is Relinquish_Default.
func (bo *BinaryOutputObject) CurrentCommandPriority() uint { return bo.cmd.currentPriority() }

// OnPresentValueChange registers f, called after each change of
// Present_Value. See AnalogOutputObject.OnPresentValueChange.
func (bo *BinaryOutputObject) OnPresentValueChange(f func()) { bo.cmd.setOnChange(f) }

// SetWriteCheck registers f, which vets the writes of clients to
// Present_Value and Relinquish_Default. See WriteCheck.
func (bo *BinaryOutputObject) SetWriteCheck(f WriteCheck) { bo.cmd.setWriteCheck(f) }

// PrioritySlots returns the Priority_Array: the value commanded at each
// priority, from 1, nil where none is.
func (bo *BinaryOutputObject) PrioritySlots() [16]*bacnet.BinaryPV {
	return prioritySlots(bo.cmd, func(x *encoding.Enumerated) bacnet.BinaryPV { return bacnet.BinaryPV(x.Value()) })
}

// RelinquishDefault returns Relinquish_Default.
func (bo *BinaryOutputObject) RelinquishDefault() bacnet.BinaryPV {
	x := bo.cmd.relinquishDefault()
	return bacnet.BinaryPV(x.Value())
}

// SetRelinquishDefault sets Relinquish_Default, Present_Value when no
// priority is commanded. The write check does not vet it.
func (bo *BinaryOutputObject) SetRelinquishDefault(v bacnet.BinaryPV) error {
	return bo.cmd.setRelinquishDefault(encoding.NewEnumerated(uint32(v)))
}

// SetFeedbackValue sets Feedback_Value, the actual state of the output, and
// evaluates the COMMAND_FAILURE algorithm of intrinsic reporting. The
// property is added by the first call.
func (bo *BinaryOutputObject) SetFeedbackValue(v bacnet.BinaryPV) error {
	if err := checkBinary(encoding.NewEnumerated(uint32(v))); err != nil {
		return err
	}
	if err := bo.SetProperty(bacnet.FeedbackValue, NewEnumeratedProperty(true, uint32(v))); err != nil {
		return err
	}
	bo.PropertyChanged(bacnet.FeedbackValue)
	return nil
}

// BinaryValueObject implements the BACnet Binary Value object type.
// NewCommandableBinaryValueObject creates one whose Present_Value is
// commanded.
type BinaryValueObject struct {
	*ObjectBase
	cmd *commandable[*encoding.Enumerated] // nil if not commandable
}

func NewBinaryValueObject(instanceID uint32, name string) *BinaryValueObject {
	bv := &BinaryValueObject{ObjectBase: NewObjectBase(bacnet.BinaryValue, instanceID, name)}
	addStatusProperties(bv.ObjectBase)
	bv.properties[bacnet.PresentValue] = newBinaryProperty()
	bv.SetCOVProperties(bacnet.PresentValue, bacnet.StatusFlags)
	return bv
}

// NewCommandableBinaryValueObject creates a Binary Value whose Present_Value
// is commanded.
func NewCommandableBinaryValueObject(instanceID uint32, name string, relinquishDefault bacnet.BinaryPV) *BinaryValueObject {
	bv := NewBinaryValueObject(instanceID, name)
	bv.cmd = newCommandable(encoding.NewEnumerated(uint32(relinquishDefault)), checkBinary)
	makeCommandable(bv.ObjectBase, bv.cmd)
	return bv
}

func (bv *BinaryValueObject) GetPresentValue() bacnet.BinaryPV {
	return binaryValueOf(bv.GetProperty(bacnet.PresentValue))
}

// SetPresentValue sets Present_Value, or commands v at DefaultPriority if the
// object is commandable. It fails if v is not inactive or active.
func (bv *BinaryValueObject) SetPresentValue(v bacnet.BinaryPV) error {
	return bv.GetProperty(bacnet.PresentValue).SetValue(encoding.NewEnumerated(uint32(v)))
}

// Command commands v at priority. It returns ErrNotCommandable if the object
// was not created with NewCommandableBinaryValueObject.
func (bv *BinaryValueObject) Command(v bacnet.BinaryPV, priority uint) error {
	if bv.cmd == nil {
		return ErrNotCommandable
	}
	e := encoding.NewEnumerated(uint32(v))
	return bv.cmd.command(&e, priority)
}

// Relinquish releases the command at priority.
func (bv *BinaryValueObject) Relinquish(priority uint) error {
	if bv.cmd == nil {
		return ErrNotCommandable
	}
	return bv.cmd.command(nil, priority)
}

// OnPresentValueChange registers f, called after each change of
// Present_Value of a commandable Binary Value. See
// AnalogOutputObject.OnPresentValueChange.
func (bv *BinaryValueObject) OnPresentValueChange(f func()) error {
	if bv.cmd == nil {
		return ErrNotCommandable
	}
	bv.cmd.setOnChange(f)
	return nil
}

// SetWriteCheck registers f, which vets the writes of clients to
// Present_Value and Relinquish_Default of a commandable object. See
// WriteCheck. It returns ErrNotCommandable if the object is not commandable.
func (bv *BinaryValueObject) SetWriteCheck(f WriteCheck) error {
	if bv.cmd == nil {
		return ErrNotCommandable
	}
	bv.cmd.setWriteCheck(f)
	return nil
}

// PrioritySlots returns the Priority_Array of a commandable object: the
// value commanded at each priority, from 1, nil where none is.
func (bv *BinaryValueObject) PrioritySlots() ([16]*bacnet.BinaryPV, error) {
	if bv.cmd == nil {
		return [16]*bacnet.BinaryPV{}, ErrNotCommandable
	}
	return prioritySlots(bv.cmd, func(x *encoding.Enumerated) bacnet.BinaryPV { return bacnet.BinaryPV(x.Value()) }), nil
}

// RelinquishDefault returns Relinquish_Default of a commandable object.
func (bv *BinaryValueObject) RelinquishDefault() (bacnet.BinaryPV, error) {
	if bv.cmd == nil {
		var zero bacnet.BinaryPV
		return zero, ErrNotCommandable
	}
	x := bv.cmd.relinquishDefault()
	return bacnet.BinaryPV(x.Value()), nil
}

// SetRelinquishDefault sets Relinquish_Default of a commandable object,
// Present_Value when no priority is commanded. The write check does not vet
// it.
func (bv *BinaryValueObject) SetRelinquishDefault(v bacnet.BinaryPV) error {
	if bv.cmd == nil {
		return ErrNotCommandable
	}
	return bv.cmd.setRelinquishDefault(encoding.NewEnumerated(uint32(v)))
}

// newBinaryProperty returns a writable binary Present_Value, inactive.
func newBinaryProperty() *checkedProperty[*encoding.Enumerated] {
	return newCheckedProperty(false, encoding.NewEnumerated(uint32(bacnet.BinaryInactive)), checkBinary)
}

func binaryValueOf(p Property) bacnet.BinaryPV {
	if e, ok := p.GetValue().(*encoding.Enumerated); ok {
		return bacnet.BinaryPV(e.Value())
	}
	return bacnet.BinaryInactive
}
