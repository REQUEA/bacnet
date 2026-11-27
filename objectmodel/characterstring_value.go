package objectmodel

import (
	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
)

// CharacterStringValueObject implements the BACnet CharacterString Value object type.
type CharacterStringValueObject struct {
	*ObjectBase
}

func NewCharacterStringValueObject(
	instanceID uint32,
	name string,
	initialValue string,
) *CharacterStringValueObject {
	csv := &CharacterStringValueObject{ObjectBase: NewObjectBase(bacnet.CharacterstringValue, instanceID, name)}
	p := csv.properties
	p[bacnet.PresentValue] = NewCharacterStringProperty(false, initialValue)
	addStatusProperties(csv.ObjectBase)
	csv.SetCOVProperties(bacnet.PresentValue, bacnet.StatusFlags)
	return csv
}

// Typed accessors.

func (csv *CharacterStringValueObject) GetPresentValue() string {
	return csv.GetProperty(bacnet.PresentValue).GetValue().(*encoding.CharacterString).Value()
}

func (csv *CharacterStringValueObject) SetPresentValue(v string) {
	_ = csv.GetProperty(bacnet.PresentValue).SetValue(encoding.NewCharacterString(v))
}
