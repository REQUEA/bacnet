package objectmodel_test

import (
	"errors"
	"testing"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
	"github.com/REQUEA/bacnet/objectmodel"
)

func wantAccessError(t *testing.T, err error, code bacnet.ErrorCode) {
	t.Helper()
	var ae *objectmodel.AccessError
	if !errors.As(err, &ae) || ae.Code != code {
		t.Errorf("error = %v, want %v", err, code)
	}
}

func boolBytes(v bool) []byte {
	b := &encoding.Boolean{}
	b.SetValue(v)
	data, _ := b.MarshalPrimitive()
	return data
}

func realBytes(v float32) []byte {
	data, _ := objectmodel.NewRealProperty(false, v).MarshalValue()
	return data
}

func TestOutOfServiceStatusFlag(t *testing.T) {
	ai := objectmodel.NewAnalogInputObject(1, "Temp", bacnet.NoUnits)
	ai.SetOutOfService(true)
	if !ai.StatusFlag(bacnet.StatusFlagOutOfService) {
		t.Error("OUT_OF_SERVICE not set by SetOutOfService")
	}
	// A client writing Out_Of_Service.
	if err := ai.GetProperty(bacnet.OutOfService).UnmarshalValue(boolBytes(false)); err != nil {
		t.Fatal(err)
	}
	if ai.IsOutOfService() || ai.StatusFlag(bacnet.StatusFlagOutOfService) {
		t.Error("OUT_OF_SERVICE still set after a client wrote FALSE")
	}
	wantAccessError(t, ai.GetProperty(bacnet.OutOfService).UnmarshalValue(realBytes(1)), bacnet.InvalidDataType)
}

func TestInputPresentValueOutOfService(t *testing.T) {
	ai := objectmodel.NewAnalogInputObject(1, "Temp", bacnet.NoUnits)
	pv := ai.GetProperty(bacnet.PresentValue)
	ai.SetPresentValue(20)
	wantAccessError(t, pv.UnmarshalValue(realBytes(5)), bacnet.WriteAccessDenied)

	ai.SetOutOfService(true)
	if ai.GetPresentValue() != 20 {
		t.Errorf("present value %v out of service, want the last value, 20", ai.GetPresentValue())
	}
	ai.SetPresentValue(21) // the physical input changes: not shown
	if ai.GetPresentValue() != 20 {
		t.Errorf("present value %v: the physical input is shown out of service", ai.GetPresentValue())
	}
	if err := pv.UnmarshalValue(realBytes(99)); err != nil {
		t.Fatal(err)
	}
	if ai.GetPresentValue() != 99 {
		t.Errorf("present value %v, want the simulated 99", ai.GetPresentValue())
	}
	wantAccessError(t, pv.UnmarshalValue(boolBytes(true)), bacnet.InvalidDataType)

	ai.SetOutOfService(false)
	if ai.GetPresentValue() != 21 {
		t.Errorf("present value %v back in service, want the physical input, 21", ai.GetPresentValue())
	}
}

func TestFunctionBackedInputOutOfService(t *testing.T) {
	f := &field{value: 20}
	calls := 0
	get := func() (float32, error) { calls++; return f.get() }
	ai := objectmodel.NewAnalogInputObject(1, "Temp", bacnet.NoUnits)
	if err := ai.SetProperty(bacnet.PresentValue, objectmodel.NewRealFuncProperty(get, nil)); err != nil {
		t.Fatal(err)
	}
	pv := ai.GetProperty(bacnet.PresentValue)
	wantAccessError(t, pv.UnmarshalValue(realBytes(5)), bacnet.WriteAccessDenied)

	ai.SetOutOfService(true)
	calls = 0
	f.readErr = errors.New("no answer")
	if err := pv.UnmarshalValue(realBytes(7)); err != nil {
		t.Fatal(err)
	}
	if v := realOf(t, pv); v != 7 || calls != 0 {
		t.Errorf("present value %v after %d getter calls, want 7 without calling the getter", v, calls)
	}
	if ai.Reliability() != bacnet.ReliabilityNoFaultDetected {
		t.Errorf("Reliability %v out of service", ai.Reliability())
	}

	ai.SetOutOfService(false)
	f.readErr = nil
	f.value = 23
	if v := realOf(t, pv); v != 23 {
		t.Errorf("present value %v back in service, want 23 from the getter", v)
	}
}

func TestCheckedInputsOutOfService(t *testing.T) {
	bi := objectmodel.NewBinaryInputObject(1, "Door")
	bi.SetOutOfService(true)
	pv := bi.GetProperty(bacnet.PresentValue)
	wantAccessError(t, pv.UnmarshalValue(encoding.MarshalEnumerated(2)), bacnet.ValueOutOfRange)
	if err := pv.UnmarshalValue(encoding.MarshalEnumerated(1)); err != nil || bi.GetPresentValue() != bacnet.BinaryActive {
		t.Errorf("Binary Input: %v, %v", err, bi.GetPresentValue())
	}

	mi := objectmodel.NewMultiStateInputObject(2, "Mode", []string{"Off", "On"})
	mi.SetOutOfService(true)
	u := &encoding.Unsigned{}
	u.SetValue(3)
	b, _ := u.MarshalPrimitive()
	wantAccessError(t, mi.GetProperty(bacnet.PresentValue).UnmarshalValue(b), bacnet.ValueOutOfRange)
}

func TestReliabilityOutOfService(t *testing.T) {
	av := objectmodel.NewAnalogValueObject(1, "Setpoint", bacnet.NoUnits)
	rel := av.GetProperty(bacnet.Reliability)
	overRange := encoding.MarshalEnumerated(uint32(bacnet.ReliabilityOverRange))
	if rel.IsWritable() {
		t.Error("Reliability writable in service")
	}
	wantAccessError(t, rel.UnmarshalValue(overRange), bacnet.WriteAccessDenied)

	av.SetReliability(bacnet.ReliabilityNoSensor)
	av.SetOutOfService(true)
	wantReliability(t, av, bacnet.ReliabilityNoSensor) // starts from the value shown
	if err := rel.UnmarshalValue(overRange); err != nil {
		t.Fatal(err)
	}
	wantReliability(t, av, bacnet.ReliabilityOverRange)
	av.SetReliability(bacnet.ReliabilityNoFaultDetected) // the application's value: not shown
	wantReliability(t, av, bacnet.ReliabilityOverRange)
	if err := rel.UnmarshalValue(encoding.MarshalEnumerated(uint32(bacnet.ReliabilityNoFaultDetected))); err != nil {
		t.Fatal(err)
	}
	wantReliability(t, av, bacnet.ReliabilityNoFaultDetected)

	av.SetReliability(bacnet.ReliabilityOpenLoop)
	av.SetOutOfService(false)
	wantReliability(t, av, bacnet.ReliabilityOpenLoop)
}
