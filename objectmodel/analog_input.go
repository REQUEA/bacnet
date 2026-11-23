package objectmodel

import (
	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
)

// AnalogInputObject implements the BACnet Analog Input object type.
type AnalogInputObject struct {
	*ObjectBase
}

func NewAnalogInputObject(
	instanceID uint32,
	name string,
	units bacnet.Unit,
) *AnalogInputObject {
	ai := &AnalogInputObject{ObjectBase: NewObjectBase(bacnet.AnalogInput, instanceID, name)}
	p := ai.properties
	p[bacnet.PresentValue] = NewRealProperty(false, 0.0)
	p[bacnet.StatusFlags] = newStatusFlagsProperty()
	p[bacnet.EventState] = NewEnumeratedProperty(true, uint32(bacnet.EventStateNormal))
	p[bacnet.OutOfService] = NewBooleanProperty(false, false)
	p[bacnet.Units] = NewEnumeratedProperty(false, uint32(units))
	p[bacnet.CovIncrement] = NewRealProperty(false, 0.0)
	ai.SetCOVProperties(bacnet.PresentValue, bacnet.StatusFlags)
	return ai
}

// Typed accessors.

func (ai *AnalogInputObject) GetPresentValue() float32 {
	return ai.GetProperty(bacnet.PresentValue).GetValue().(*encoding.Real).Value()
}

func (ai *AnalogInputObject) SetPresentValue(v float32) {
	r := &encoding.Real{}
	r.SetValue(v)
	_ = ai.GetProperty(bacnet.PresentValue).SetValue(r)
}

func (ai *AnalogInputObject) IsOutOfService() bool {
	return ai.GetProperty(bacnet.OutOfService).GetValue().(*encoding.Boolean).Value()
}

func (ai *AnalogInputObject) SetOutOfService(v bool) {
	b := &encoding.Boolean{}
	b.SetValue(v)
	_ = ai.GetProperty(bacnet.OutOfService).SetValue(b)
}

// SetStatusFlag sets or clears the given Status_Flags bit.
func (ai *AnalogInputObject) SetStatusFlag(flag bacnet.BACnetStatusFlag, set bool) {
	setStatusFlag(ai.ObjectBase, flag, set)
}
