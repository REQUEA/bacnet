package objectmodel_test

import (
	"errors"
	"testing"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
	"github.com/REQUEA/bacnet/objectmodel"
)

// reliabilityOf returns the value of the object's Reliability property.
func reliabilityOf(t *testing.T, o objectmodel.Object) bacnet.ReliabilityValue {
	t.Helper()
	p := o.GetProperty(bacnet.Reliability)
	if p == nil {
		t.Fatal("no Reliability property")
	}
	return bacnet.ReliabilityValue(p.GetValue().(*encoding.Enumerated).Value())
}

func wantReliability(t *testing.T, o *objectmodel.AnalogValueObject, want bacnet.ReliabilityValue) {
	t.Helper()
	if got := reliabilityOf(t, o); got != want {
		t.Errorf("Reliability property = %v, want %v", got, want)
	}
	if got := o.Reliability(); got != want {
		t.Errorf("Reliability() = %v, want %v", got, want)
	}
	if fault := o.StatusFlag(bacnet.StatusFlagFault); fault != (want != bacnet.ReliabilityNoFaultDetected) {
		t.Errorf("FAULT = %v with Reliability %v", fault, want)
	}
}

func TestSetReliability(t *testing.T) {
	av := objectmodel.NewAnalogValueObject(1, "Setpoint", bacnet.DegreesCelsius)
	wantReliability(t, av, bacnet.ReliabilityNoFaultDetected)
	av.SetReliability(bacnet.ReliabilityOverRange)
	wantReliability(t, av, bacnet.ReliabilityOverRange)
	av.SetReliability(bacnet.ReliabilityNoFaultDetected)
	wantReliability(t, av, bacnet.ReliabilityNoFaultDetected)
	if av.GetProperty(bacnet.Reliability).IsWritable() {
		t.Error("Reliability is writable by clients")
	}
}

func TestSetReliabilityAddsProperty(t *testing.T) {
	o := objectmodel.NewObjectBase(bacnet.Accumulator, 1, "Meter")
	o.SetReliability(bacnet.ReliabilityNoFaultDetected)
	if o.GetProperty(bacnet.Reliability) != nil {
		t.Error("Reliability added without a fault")
	}
	o.SetReliability(bacnet.ReliabilityNoSensor)
	if got := reliabilityOf(t, o); got != bacnet.ReliabilityNoSensor {
		t.Errorf("Reliability = %v, want no-sensor", got)
	}
}

// field is a value of a field device that may stop answering.
type field struct {
	value   float32
	readErr error
	setErr  error
}

func (f *field) get() (float32, error) { return f.value, f.readErr }
func (f *field) set(v float32) error {
	if f.setErr != nil {
		return f.setErr
	}
	f.value = v
	return nil
}

func newFieldValue(t *testing.T) (*objectmodel.AnalogValueObject, *field, objectmodel.Property) {
	t.Helper()
	f := &field{value: 21}
	av := objectmodel.NewAnalogValueObject(1, "Setpoint", bacnet.DegreesCelsius)
	if err := av.SetProperty(bacnet.PresentValue, objectmodel.NewRealFuncProperty(f.get, f.set)); err != nil {
		t.Fatal(err)
	}
	return av, f, av.GetProperty(bacnet.PresentValue)
}

func realOf(t *testing.T, p objectmodel.Property) float32 {
	t.Helper()
	b, err := p.MarshalValue()
	if err != nil {
		t.Fatal(err)
	}
	r := &encoding.Real{}
	if _, err := r.Unmarshal(b); err != nil {
		t.Fatal(err)
	}
	return r.Value()
}

func TestFuncPropertyCommunicationFailure(t *testing.T) {
	av, f, pv := newFieldValue(t)
	if v := realOf(t, pv); v != 21 {
		t.Fatalf("present value %v, want 21", v)
	}

	f.value = 30
	f.readErr = errors.New("no answer")
	if v := realOf(t, pv); v != 21 {
		t.Errorf("present value %v during the failure, want the last value read, 21", v)
	}
	wantReliability(t, av, bacnet.ReliabilityCommunicationFailure)

	f.readErr = nil
	if v := realOf(t, pv); v != 30 {
		t.Errorf("present value %v, want 30", v)
	}
	wantReliability(t, av, bacnet.ReliabilityNoFaultDetected)
}

func TestFuncPropertyApplicationFaultFirst(t *testing.T) {
	av, f, pv := newFieldValue(t)
	_ = realOf(t, pv)
	av.SetReliability(bacnet.ReliabilityOverRange)
	f.readErr = errors.New("no answer")
	_ = realOf(t, pv)
	wantReliability(t, av, bacnet.ReliabilityOverRange)

	av.SetReliability(bacnet.ReliabilityNoFaultDetected)
	wantReliability(t, av, bacnet.ReliabilityCommunicationFailure)
	f.readErr = nil
	_ = realOf(t, pv)
	wantReliability(t, av, bacnet.ReliabilityNoFaultDetected)
}

func TestFuncPropertyAccessErrorIsNotAFault(t *testing.T) {
	av, f, pv := newFieldValue(t)
	_ = realOf(t, pv)
	f.readErr = objectmodel.NewAccessError(bacnet.PropertyError, bacnet.ValueOutOfRange, nil)
	if _, err := pv.MarshalValue(); err == nil {
		t.Error("access error not returned")
	}
	wantReliability(t, av, bacnet.ReliabilityNoFaultDetected)

	f.setErr = objectmodel.NewAccessError(bacnet.PropertyError, bacnet.ValueOutOfRange, nil)
	if err := pv.SetValue(float32(99)); err == nil {
		t.Error("setter error not returned")
	}
	wantReliability(t, av, bacnet.ReliabilityNoFaultDetected)
}

func TestFuncPropertyNeverRead(t *testing.T) {
	av, f, pv := newFieldValue(t)
	f.readErr = errors.New("no answer")
	if _, err := pv.MarshalValue(); err == nil {
		t.Error("read succeeded without any value read")
	}
	wantReliability(t, av, bacnet.ReliabilityCommunicationFailure)
}

func TestFuncPropertySetterFailure(t *testing.T) {
	av, f, pv := newFieldValue(t)
	f.setErr = errors.New("no answer")
	if err := pv.SetValue(float32(22)); err == nil {
		t.Fatal("setter error not returned")
	}
	wantReliability(t, av, bacnet.ReliabilityCommunicationFailure)
	f.setErr = nil
	if err := pv.SetValue(float32(22)); err != nil {
		t.Fatal(err)
	}
	wantReliability(t, av, bacnet.ReliabilityNoFaultDetected)
}

func TestUnboundFuncPropertyReturnsErrors(t *testing.T) {
	f := &field{value: 21}
	p := objectmodel.NewRealFuncProperty(f.get, nil)
	_ = realOf(t, p)
	f.readErr = errors.New("no answer")
	if _, err := p.MarshalValue(); err == nil {
		t.Error("a property outside any object returned a stale value")
	}
}

func TestTwoFailingProperties(t *testing.T) {
	av, f, pv := newFieldValue(t)
	g := &field{value: 1}
	if err := av.SetProperty(bacnet.CovIncrement, objectmodel.NewRealFuncProperty(g.get, nil)); err != nil {
		t.Fatal(err)
	}
	inc := av.GetProperty(bacnet.CovIncrement)
	f.readErr = errors.New("no answer")
	g.readErr = errors.New("no answer")
	_, _ = pv.MarshalValue()
	_, _ = inc.MarshalValue()
	f.readErr = nil
	_ = realOf(t, pv)
	wantReliability(t, av, bacnet.ReliabilityCommunicationFailure) // inc still failing
	g.readErr = nil
	_ = realOf(t, inc)
	wantReliability(t, av, bacnet.ReliabilityNoFaultDetected)
}

func TestFuncPropertyInitialValue(t *testing.T) {
	f := &field{value: 21, readErr: errors.New("no answer")}
	av := objectmodel.NewAnalogValueObject(1, "Setpoint", bacnet.DegreesCelsius)
	if err := av.SetProperty(bacnet.PresentValue,
		objectmodel.NewRealFuncProperty(f.get, f.set).WithInitialValue(18)); err != nil {
		t.Fatal(err)
	}
	pv := av.GetProperty(bacnet.PresentValue)
	if v := realOf(t, pv); v != 18 {
		t.Errorf("present value %v before any value read, want the initial value, 18", v)
	}
	wantReliability(t, av, bacnet.ReliabilityCommunicationFailure)

	f.readErr = nil
	if v := realOf(t, pv); v != 21 {
		t.Errorf("present value %v, want 21", v)
	}
	wantReliability(t, av, bacnet.ReliabilityNoFaultDetected)

	// Once a value is read, the initial value is gone for good.
	pv.(*objectmodel.RealFuncProperty).WithInitialValue(5)
	f.readErr = errors.New("no answer")
	if v := realOf(t, pv); v != 21 {
		t.Errorf("present value %v during the failure, want the last value read, 21", v)
	}
}

func TestUnboundFuncPropertyIgnoresInitialValue(t *testing.T) {
	f := &field{readErr: errors.New("no answer")}
	p := objectmodel.NewRealFuncProperty(f.get, nil).WithInitialValue(18)
	if _, err := p.MarshalValue(); err == nil {
		t.Error("a property outside any object returned its initial value")
	}
}
