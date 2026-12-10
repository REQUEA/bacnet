package objectmodel_test

import (
	"testing"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/objectmodel"
)

func TestNewObjectTypesSupported(t *testing.T) {
	db, dev := newTestDevice(t)
	objs := []objectmodel.Object{
		objectmodel.NewAnalogOutputObject(1, "AO", bacnet.Percent, 0),
		objectmodel.NewBinaryInputObject(1, "BI"),
		objectmodel.NewBinaryOutputObject(1, "BO", bacnet.BinaryInactive),
		objectmodel.NewBinaryValueObject(1, "BV"),
		objectmodel.NewMultiStateInputObject(1, "MSI", []string{"a"}),
		objectmodel.NewMultiStateOutputObject(1, "MSO", []string{"a"}, 1),
		objectmodel.NewMultiStateValueObject(1, "MSV", []string{"a"}),
		objectmodel.NewPositiveIntegerValueObject(1, "PIV", 0, bacnet.NoUnits),
	}
	for _, o := range objs {
		if err := db.AddObject(dev, o); err != nil {
			t.Fatal(err)
		}
	}
	for _, ot := range []bacnet.ObjectType{
		bacnet.AnalogOutput, bacnet.BinaryInput, bacnet.BinaryOutput, bacnet.BinaryValue,
		bacnet.MultiStateInput, bacnet.MultiStateOutput, bacnet.MultiStateValue,
		bacnet.PositiveIntegerValue,
	} {
		if !objectTypeSupported(t, dev, ot) {
			t.Errorf("%v not in Protocol_Object_Types_Supported", ot)
		}
	}
}

// The required properties of each type (ASHRAE 135, clause 12), beyond
// Object_Identifier, Object_Name, Object_Type and Property_List.
func TestRequiredProperties(t *testing.T) {
	status := []bacnet.PropertyIdentifier{bacnet.PresentValue, bacnet.StatusFlags, bacnet.EventState, bacnet.OutOfService}
	command := []bacnet.PropertyIdentifier{bacnet.PriorityArray, bacnet.RelinquishDefault, bacnet.CurrentCommandPriority}
	states := []bacnet.PropertyIdentifier{bacnet.NumberOfStates}
	cat := func(lists ...[]bacnet.PropertyIdentifier) []bacnet.PropertyIdentifier {
		var r []bacnet.PropertyIdentifier
		for _, l := range lists {
			r = append(r, l...)
		}
		return r
	}
	tests := []struct {
		obj      objectmodel.Object
		required []bacnet.PropertyIdentifier
	}{
		{objectmodel.NewAnalogOutputObject(1, "AO", bacnet.Percent, 0), cat(status, command, []bacnet.PropertyIdentifier{bacnet.Units})},
		{objectmodel.NewCommandableAnalogValueObject(1, "AV", bacnet.Percent, 0), cat(status, command, []bacnet.PropertyIdentifier{bacnet.Units})},
		{objectmodel.NewIntegerValueObject(1, "IV", 0, bacnet.NoUnits), cat(status, []bacnet.PropertyIdentifier{bacnet.Units})},
		{objectmodel.NewCommandableIntegerValueObject(1, "IV", bacnet.NoUnits, 0), cat(status, command, []bacnet.PropertyIdentifier{bacnet.Units})},
		{objectmodel.NewPositiveIntegerValueObject(1, "PIV", 0, bacnet.NoUnits), cat(status, []bacnet.PropertyIdentifier{bacnet.Units})},
		{objectmodel.NewCommandablePositiveIntegerValueObject(1, "PIV", bacnet.NoUnits, 0), cat(status, command, []bacnet.PropertyIdentifier{bacnet.Units})},
		{objectmodel.NewBinaryInputObject(1, "BI"), cat(status, []bacnet.PropertyIdentifier{bacnet.Polarity})},
		{objectmodel.NewBinaryOutputObject(1, "BO", bacnet.BinaryInactive), cat(status, command, []bacnet.PropertyIdentifier{bacnet.Polarity})},
		{objectmodel.NewBinaryValueObject(1, "BV"), status},
		{objectmodel.NewCommandableBinaryValueObject(1, "BV", bacnet.BinaryInactive), cat(status, command)},
		{objectmodel.NewMultiStateInputObject(1, "MSI", []string{"a"}), cat(status, states)},
		{objectmodel.NewMultiStateOutputObject(1, "MSO", []string{"a"}, 1), cat(status, command, states)},
		{objectmodel.NewMultiStateValueObject(1, "MSV", []string{"a"}), cat(status, states)},
		{objectmodel.NewCommandableMultiStateValueObject(1, "MSV", []string{"a"}, 1), cat(status, command, states)},
	}
	for _, tt := range tests {
		for _, id := range tt.required {
			if tt.obj.GetProperty(id) == nil {
				t.Errorf("%T %v: no %v", tt.obj, tt.obj.GetProperty(bacnet.ObjectName).GetValue(), id)
			}
		}
	}
}
