package objectmodel

import (
	"bytes"
	"errors"
	"testing"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
)

func wantAccessError(t *testing.T, err error, class bacnet.ErrorClass, code bacnet.ErrorCode) {
	t.Helper()
	var ae *AccessError
	if !errors.As(err, &ae) || ae.Class != class || ae.Code != code {
		t.Fatalf("error = %v, want %v/%v", err, class, code)
	}
}

func marshalOf(t *testing.T, v encoding.Marshalable) []byte {
	t.Helper()
	b, err := v.MarshalPrimitive()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestCommandPriorities(t *testing.T) {
	ao := NewAnalogOutputObject(1, "Valve", bacnet.Percent, 0)
	changes := 0
	ao.OnPresentValueChange(func() { changes++ })

	if err := ao.Command(50, 10); err != nil {
		t.Fatal(err)
	}
	if err := ao.Command(80, 8); err != nil {
		t.Fatal(err)
	}
	if err := ao.Command(30, 12); err != nil { // below priority 8: no change
		t.Fatal(err)
	}
	if v, p := ao.GetPresentValue(), ao.CurrentCommandPriority(); v != 80 || p != 8 {
		t.Fatalf("present value %v at %d, want 80 at 8", v, p)
	}
	if err := ao.Relinquish(8); err != nil {
		t.Fatal(err)
	}
	if v, p := ao.GetPresentValue(), ao.CurrentCommandPriority(); v != 50 || p != 10 {
		t.Fatalf("present value %v at %d, want 50 at 10", v, p)
	}
	_ = ao.Relinquish(10)
	_ = ao.Relinquish(12)
	if v, p := ao.GetPresentValue(), ao.CurrentCommandPriority(); v != 0 || p != 0 {
		t.Fatalf("present value %v at %d, want relinquish default 0", v, p)
	}
	// 50, 80, back to 50, 30 (priority 12 alone), relinquish default.
	if changes != 5 {
		t.Errorf("%d changes notified, want 5", changes)
	}
	if b := marshalOf(t, ao.GetProperty(bacnet.CurrentCommandPriority).GetValue().(encoding.Marshalable)); !bytes.Equal(b, []byte{0x00}) {
		t.Errorf("Current_Command_Priority = % x, want NULL", b)
	}
}

func TestCommandPriorityLimits(t *testing.T) {
	ao := NewAnalogOutputObject(1, "Valve", bacnet.Percent, 0)
	wantAccessError(t, ao.Command(1, 6), bacnet.PropertyError, bacnet.WriteAccessDenied)
	wantAccessError(t, ao.Command(1, 0), bacnet.ServicesError, bacnet.ParameterOutOfRange)
	wantAccessError(t, ao.Command(1, 17), bacnet.ServicesError, bacnet.ParameterOutOfRange)
	if ao.CurrentCommandPriority() != 0 {
		t.Error("a refused command was applied")
	}
}

func TestCommandAtDecodes(t *testing.T) {
	ao := NewAnalogOutputObject(1, "Valve", bacnet.Percent, 0)
	pv := ao.GetProperty(bacnet.PresentValue).(CommandableProperty)

	if err := pv.CommandAt(marshalOf(t, newReal(42)), 5); err != nil {
		t.Fatal(err)
	}
	if ao.GetPresentValue() != 42 {
		t.Fatalf("present value %v, want 42", ao.GetPresentValue())
	}
	wantAccessError(t, pv.CommandAt(encoding.MarshalEnumerated(1), 5), bacnet.PropertyError, bacnet.InvalidDataType)
	if err := pv.CommandAt([]byte{0x00}, 5); err != nil { // NULL relinquishes
		t.Fatal(err)
	}
	if ao.CurrentCommandPriority() != 0 {
		t.Error("NULL did not relinquish priority 5")
	}
	// A write without priority commands at 16.
	if err := pv.UnmarshalValue(marshalOf(t, newReal(7))); err != nil {
		t.Fatal(err)
	}
	if ao.CurrentCommandPriority() != DefaultPriority {
		t.Errorf("priority %d, want 16", ao.CurrentCommandPriority())
	}
}

func TestPriorityArray(t *testing.T) {
	ao := NewAnalogOutputObject(1, "Valve", bacnet.Percent, 0)
	_ = ao.Command(25, 3)
	pa := ao.GetProperty(bacnet.PriorityArray)
	arr := pa.(ArrayProperty)

	n, err := arr.GetAt(0)
	if err != nil || n.(*encoding.Unsigned).Value() != 16 {
		t.Fatalf("size = %v, %v; want 16", n, err)
	}
	if e, _ := arr.GetAt(3); !bytes.Equal(marshalOf(t, e), marshalOf(t, newReal(25))) {
		t.Errorf("slot 3 = % x, want 25.0", marshalOf(t, e))
	}
	if e, _ := arr.GetAt(4); !bytes.Equal(marshalOf(t, e), []byte{0x00}) {
		t.Errorf("slot 4 = % x, want NULL", marshalOf(t, e))
	}
	if _, err := arr.GetAt(17); err == nil {
		t.Error("index 17 accepted")
	}
	all, err := pa.MarshalValue()
	if err != nil {
		t.Fatal(err)
	}
	if want := 15 + 5; len(all) != want { // 15 NULLs and one REAL
		t.Errorf("Priority_Array is %d bytes, want %d", len(all), want)
	}
	if pa.IsWritable() {
		t.Error("Priority_Array is writable")
	}
}

func TestRelinquishDefault(t *testing.T) {
	ao := NewAnalogOutputObject(1, "Valve", bacnet.Percent, 0)
	changed := false
	ao.OnPresentValueChange(func() { changed = true })
	rd := ao.GetProperty(bacnet.RelinquishDefault)
	if err := rd.UnmarshalValue(marshalOf(t, newReal(12))); err != nil {
		t.Fatal(err)
	}
	if ao.GetPresentValue() != 12 || !changed {
		t.Fatalf("present value %v (changed %v), want 12", ao.GetPresentValue(), changed)
	}
	wantAccessError(t, rd.UnmarshalValue([]byte{0x00}), bacnet.PropertyError, bacnet.InvalidDataType)
}

func TestBinaryValues(t *testing.T) {
	bo := NewBinaryOutputObject(1, "Fan", bacnet.BinaryInactive)
	wantAccessError(t, bo.Command(2, 8), bacnet.PropertyError, bacnet.ValueOutOfRange)
	if err := bo.Command(bacnet.BinaryActive, 8); err != nil {
		t.Fatal(err)
	}
	if bo.GetPresentValue() != bacnet.BinaryActive {
		t.Error("Binary Output not active")
	}

	bv := NewBinaryValueObject(2, "Mode")
	if err := bv.Command(bacnet.BinaryActive, 8); !errors.Is(err, ErrNotCommandable) {
		t.Errorf("Command on a plain Binary Value: %v", err)
	}
	if bv.GetProperty(bacnet.PriorityArray) != nil {
		t.Error("plain Binary Value has a Priority_Array")
	}
	pv := bv.GetProperty(bacnet.PresentValue)
	wantAccessError(t, pv.UnmarshalValue(encoding.MarshalEnumerated(3)), bacnet.PropertyError, bacnet.ValueOutOfRange)
	wantAccessError(t, pv.UnmarshalValue(marshalOf(t, newReal(1))), bacnet.PropertyError, bacnet.InvalidDataType)
	if err := pv.UnmarshalValue(encoding.MarshalEnumerated(1)); err != nil {
		t.Fatal(err)
	}
	if bv.GetPresentValue() != bacnet.BinaryActive {
		t.Error("Binary Value not active")
	}

	cbv := NewCommandableBinaryValueObject(3, "Override", bacnet.BinaryInactive)
	if err := cbv.Command(bacnet.BinaryActive, 4); err != nil {
		t.Fatal(err)
	}
	if cbv.GetPresentValue() != bacnet.BinaryActive {
		t.Error("commandable Binary Value not active")
	}
}

func TestMultiStateValues(t *testing.T) {
	states := []string{"Off", "Low", "High"}
	mo := NewMultiStateOutputObject(1, "Speed", states, 1)
	wantAccessError(t, mo.Command(0, 8), bacnet.PropertyError, bacnet.ValueOutOfRange)
	wantAccessError(t, mo.Command(4, 8), bacnet.PropertyError, bacnet.ValueOutOfRange)
	if err := mo.Command(3, 8); err != nil {
		t.Fatal(err)
	}
	if mo.GetPresentValue() != 3 {
		t.Errorf("present value %d, want 3", mo.GetPresentValue())
	}
	if n := mo.GetProperty(bacnet.NumberOfStates).GetValue().(*encoding.Unsigned).Value(); n != 3 {
		t.Errorf("Number_Of_States = %d", n)
	}
	text, err := mo.GetProperty(bacnet.StateText).(ArrayProperty).GetAt(2)
	if err != nil || text.(*encoding.CharacterString).Value() != "Low" {
		t.Errorf("State_Text[2] = %v, %v", text, err)
	}

	mv := NewMultiStateValueObject(2, "Season", []string{"Winter", "Summer"})
	if mv.GetPresentValue() != 1 {
		t.Errorf("initial state %d, want 1", mv.GetPresentValue())
	}
	if err := mv.SetPresentValue(3); err == nil {
		t.Error("state 3 of 2 accepted")
	}
	u := &encoding.Unsigned{}
	u.SetValue(2)
	if err := mv.GetProperty(bacnet.PresentValue).UnmarshalValue(marshalOf(t, u)); err != nil {
		t.Fatal(err)
	}
	if mv.GetPresentValue() != 2 {
		t.Errorf("present value %d, want 2", mv.GetPresentValue())
	}

	mi := NewMultiStateInputObject(3, "Alarm", []string{"Normal", "Alarm"})
	if err := mi.SetPresentValue(2); err != nil || mi.GetPresentValue() != 2 {
		t.Errorf("Multi-state Input: %v, state %d", err, mi.GetPresentValue())
	}
}

func TestCommandableAnalogValue(t *testing.T) {
	av := NewCommandableAnalogValueObject(1, "Setpoint", bacnet.DegreesCelsius, 20)
	if av.GetPresentValue() != 20 {
		t.Fatalf("present value %v, want relinquish default 20", av.GetPresentValue())
	}
	av.SetPresentValue(21) // commands at 16
	if err := av.Command(18, 9); err != nil {
		t.Fatal(err)
	}
	if av.GetPresentValue() != 18 {
		t.Errorf("present value %v, want 18", av.GetPresentValue())
	}
	_ = av.Relinquish(9)
	if av.GetPresentValue() != 21 {
		t.Errorf("present value %v, want 21 from priority 16", av.GetPresentValue())
	}
	if err := NewAnalogValueObject(2, "Plain", bacnet.DegreesCelsius).Command(1, 8); !errors.Is(err, ErrNotCommandable) {
		t.Errorf("Command on a plain Analog Value: %v", err)
	}
}

func TestCommandableIntegerValue(t *testing.T) {
	iv := NewCommandableIntegerValueObject(1, "Count", bacnet.NoUnits, -5)
	if iv.GetPresentValue() != -5 {
		t.Fatalf("present value %v, want relinquish default -5", iv.GetPresentValue())
	}
	changed := false
	if err := iv.OnPresentValueChange(func() { changed = true }); err != nil {
		t.Fatal(err)
	}
	iv.SetPresentValue(7) // commands at 16
	pv := iv.GetProperty(bacnet.PresentValue).(CommandableProperty)
	wantAccessError(t, pv.CommandAt(marshalOf(t, newReal(1)), 9), bacnet.PropertyError, bacnet.InvalidDataType)
	if err := pv.CommandAt(marshalOf(t, newInteger(-12)), 9); err != nil {
		t.Fatal(err)
	}
	if iv.GetPresentValue() != -12 || iv.cmd.currentPriority() != 9 || !changed {
		t.Errorf("present value %v at %d (changed %v), want -12 at 9",
			iv.GetPresentValue(), iv.cmd.currentPriority(), changed)
	}
	if err := pv.CommandAt([]byte{0x00}, 9); err != nil { // NULL relinquishes
		t.Fatal(err)
	}
	if iv.GetPresentValue() != 7 {
		t.Errorf("present value %v, want 7 from priority 16", iv.GetPresentValue())
	}
	_ = iv.Relinquish(16)
	if iv.GetPresentValue() != -5 {
		t.Errorf("present value %v, want relinquish default -5", iv.GetPresentValue())
	}

	plain := NewIntegerValueObject(2, "Plain", 0, bacnet.NoUnits)
	if err := plain.Command(1, 8); !errors.Is(err, ErrNotCommandable) {
		t.Errorf("Command on a plain Integer Value: %v", err)
	}
	if plain.GetProperty(bacnet.PriorityArray) != nil {
		t.Error("plain Integer Value has a Priority_Array")
	}
}

func TestCommandablePositiveIntegerValue(t *testing.T) {
	pv := NewCommandablePositiveIntegerValueObject(1, "Speed", bacnet.RevolutionsPerMinute, 1500)
	if pv.GetPresentValue() != 1500 {
		t.Fatalf("present value %v, want relinquish default 1500", pv.GetPresentValue())
	}
	changed := false
	if err := pv.OnPresentValueChange(func() { changed = true }); err != nil {
		t.Fatal(err)
	}
	pv.SetPresentValue(1200) // commands at 16
	prop := pv.GetProperty(bacnet.PresentValue).(CommandableProperty)
	wantAccessError(t, prop.CommandAt(marshalOf(t, newInteger(-1)), 9), bacnet.PropertyError, bacnet.InvalidDataType)
	if err := prop.CommandAt(marshalOf(t, newUnsigned(3000)), 9); err != nil {
		t.Fatal(err)
	}
	if pv.GetPresentValue() != 3000 || pv.cmd.currentPriority() != 9 || !changed {
		t.Errorf("present value %v at %d (changed %v), want 3000 at 9",
			pv.GetPresentValue(), pv.cmd.currentPriority(), changed)
	}
	if err := prop.CommandAt([]byte{0x00}, 9); err != nil { // NULL relinquishes
		t.Fatal(err)
	}
	if pv.GetPresentValue() != 1200 {
		t.Errorf("present value %v, want 1200 from priority 16", pv.GetPresentValue())
	}
	_ = pv.Relinquish(16)
	if pv.GetPresentValue() != 1500 {
		t.Errorf("present value %v, want relinquish default 1500", pv.GetPresentValue())
	}

	plain := NewPositiveIntegerValueObject(2, "Plain", 7, bacnet.NoUnits)
	if plain.GetPresentValue() != 7 {
		t.Errorf("plain present value %v, want 7", plain.GetPresentValue())
	}
	if err := plain.Command(1, 8); !errors.Is(err, ErrNotCommandable) {
		t.Errorf("Command on a plain Positive Integer Value: %v", err)
	}
	if plain.GetProperty(bacnet.PriorityArray) != nil {
		t.Error("plain Positive Integer Value has a Priority_Array")
	}
}
