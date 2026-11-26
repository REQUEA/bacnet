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
	p[bacnet.StatusFlags] = NewStatusFlagsProperty()
	p[bacnet.EventState] = NewEnumeratedProperty(true, uint32(bacnet.EventStateNormal))
	p[bacnet.OutOfService] = NewBooleanProperty(false, false)
	p[bacnet.Units] = NewEnumeratedProperty(false, uint32(units))
	av.SetCOVProperties(bacnet.PresentValue, bacnet.StatusFlags)
	return av
}

func (av *AnalogValueObject) GetPresentValue() float32 {
	return av.GetProperty(bacnet.PresentValue).GetValue().(*encoding.Real).Value()
}

// SetPresentValue sets Present_Value, or commands v at DefaultPriority if the
// object is commandable.
func (av *AnalogValueObject) SetPresentValue(v float32) {
	r := &encoding.Real{}
	r.SetValue(v)
	_ = av.GetProperty(bacnet.PresentValue).SetValue(r)
}
