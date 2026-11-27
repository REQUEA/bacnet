package objectmodel

import (
	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
)

// IntegerValueObject implements the BACnet Integer Value object type (0x2d).
type IntegerValueObject struct {
	*ObjectBase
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

// Typed accessors.

func (iv *IntegerValueObject) GetPresentValue() int32 {
	return iv.GetProperty(bacnet.PresentValue).GetValue().(*encoding.Integer).Value()
}

func (iv *IntegerValueObject) SetPresentValue(v int32) {
	i := &encoding.Integer{}
	i.SetValue(v)
	_ = iv.GetProperty(bacnet.PresentValue).SetValue(i)
}
