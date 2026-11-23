package servicelayer

import (
	"bytes"
	"errors"
	"sync"
	"testing"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
	"github.com/REQUEA/bacnet/objectmodel"
)

// fieldPoint simulates a value held by a field device behind a gateway.
type fieldPoint struct {
	mu      sync.Mutex
	value   float32
	readErr error
	setErr  error
	writes  []float32
}

func (f *fieldPoint) get() (float32, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.value, f.readErr
}

func (f *fieldPoint) set(v float32) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.setErr != nil {
		return f.setErr
	}
	f.writes = append(f.writes, v)
	f.value = v
	return nil
}

// setupFieldObject adds AnalogValue,1 whose Present_Value is backed by a fieldPoint.
func setupFieldObject(t *testing.T) (*ServiceHandler, *mockNetworkEntity, *fieldPoint) {
	t.Helper()
	sh, mock := makeTestSetup()
	field := &fieldPoint{value: 21}
	av := objectmodel.NewAnalogValueObject(1, "Setpoint", bacnet.DegreesCelsius)
	if err := av.SetProperty(bacnet.PresentValue, objectmodel.NewRealFuncProperty(field.get, field.set)); err != nil {
		t.Fatal(err)
	}
	if err := sh.AddObject(sh.Device(), av); err != nil {
		t.Fatal(err)
	}
	return sh, mock, field
}

func buildWritePropertyBytes(objType uint16, instance uint32, propID uint32, value []byte) []byte {
	abstract := encoding.NewAbstract(value)
	valBytes, _ := abstract.MarshalTagged(3)
	return append(buildReadPropertyBytes(objType, instance, propID), valBytes...)
}

func realBytes(v float32) []byte {
	r := &encoding.Real{}
	r.SetValue(v)
	b, _ := r.MarshalPrimitive()
	return b
}

// expectError checks that the last PDU sent is an Error PDU with class and code.
func expectError(t *testing.T, mock *mockNetworkEntity, class bacnet.ErrorClass, code bacnet.ErrorCode) {
	t.Helper()
	sent := mock.getSent()
	if len(sent) == 0 {
		t.Fatal("no PDU sent")
	}
	pdu := sent[len(sent)-1]
	if pdu[0]&0xF0 != 0x50 {
		t.Fatalf("expected Error PDU, got % x", pdu)
	}
	want := slicesConcat(encoding.MarshalEnumerated(uint32(class)), encoding.MarshalEnumerated(uint32(code)))
	if !bytes.Equal(pdu[3:], want) {
		t.Errorf("error = % x, want %v/%v (% x)", pdu[3:], class, code, want)
	}
}

func slicesConcat(a, b []byte) []byte { return append(append([]byte{}, a...), b...) }

func TestReadFuncPropertyCallsGetter(t *testing.T) {
	sh, mock, field := setupFieldObject(t)
	field.value = 19.5

	payload := buildReadPropertyBytes(uint16(bacnet.AnalogValue), 1, uint32(bacnet.PresentValue))
	injectAndWait(sh, buildConfirmedServiceAPDU(1, bacnet.ConfirmedServiceChoiceReadProperty, payload))

	sent := mock.getSent()
	if len(sent) != 1 || sent[0][0]&0xF0 != 0x30 {
		t.Fatalf("expected one ComplexAck, got %v", sent)
	}
	if !bytes.Contains(sent[0], realBytes(19.5)) {
		t.Errorf("ComplexAck % x does not carry the field value 19.5", sent[0])
	}
}

func TestReadFuncPropertyGetterError(t *testing.T) {
	sh, mock, field := setupFieldObject(t)
	field.readErr = objectmodel.NewAccessError(bacnet.CommunicationError, bacnet.Timeout, errors.New("no answer"))

	payload := buildReadPropertyBytes(uint16(bacnet.AnalogValue), 1, uint32(bacnet.PresentValue))
	injectAndWait(sh, buildConfirmedServiceAPDU(1, bacnet.ConfirmedServiceChoiceReadProperty, payload))
	expectError(t, mock, bacnet.CommunicationError, bacnet.Timeout)
}

func TestReadPropertyMultipleFuncPropertyGetterError(t *testing.T) {
	sh, mock, field := setupFieldObject(t)
	field.readErr = errors.New("field bus down")

	// objectIdentifier [0], listOfPropertyReferences [1] { propertyIdentifier [0] }
	payload := marshalContextObjectID(0, uint16(bacnet.AnalogValue), 1)
	payload = append(payload, openingTag(1))
	payload = append(payload, marshalContextUnsigned(0, uint64(bacnet.PresentValue))...)
	payload = append(payload, closingTag(1))
	injectAndWait(sh, buildConfirmedServiceAPDU(1, bacnet.ConfirmedServiceChoiceReadPropertyMultiple, payload))

	sent := mock.getSent()
	if len(sent) != 1 || sent[0][0]&0xF0 != 0x30 {
		t.Fatalf("expected one ComplexAck, got %v", sent)
	}
	want := marshalPropertyError(bacnet.DeviceError, bacnet.OperationalProblem)
	if !bytes.Contains(sent[0], want) {
		t.Errorf("ComplexAck % x does not carry access error % x", sent[0], want)
	}
}

func TestWriteFuncPropertyCallsSetter(t *testing.T) {
	sh, mock, field := setupFieldObject(t)

	payload := buildWritePropertyBytes(uint16(bacnet.AnalogValue), 1, uint32(bacnet.PresentValue), realBytes(23))
	injectAndWait(sh, buildConfirmedServiceAPDU(1, bacnet.ConfirmedServiceChoiceWriteProperty, payload))

	sent := mock.getSent()
	if len(sent) != 1 || sent[0][0]&0xF0 != 0x20 {
		t.Fatalf("expected one SimpleAck, got %v", sent)
	}
	if len(field.writes) != 1 || field.writes[0] != 23 {
		t.Errorf("field writes = %v, want [23]", field.writes)
	}
}

func TestWriteFuncPropertySetterError(t *testing.T) {
	sh, mock, field := setupFieldObject(t)
	field.setErr = objectmodel.NewAccessError(bacnet.PropertyError, bacnet.ValueOutOfRange, nil)

	payload := buildWritePropertyBytes(uint16(bacnet.AnalogValue), 1, uint32(bacnet.PresentValue), realBytes(99))
	injectAndWait(sh, buildConfirmedServiceAPDU(1, bacnet.ConfirmedServiceChoiceWriteProperty, payload))
	expectError(t, mock, bacnet.PropertyError, bacnet.ValueOutOfRange)
}

func TestWriteFuncPropertyWrongType(t *testing.T) {
	sh, mock, field := setupFieldObject(t)

	b := &encoding.Boolean{}
	b.SetValue(true)
	boolBytes, _ := b.MarshalPrimitive()
	payload := buildWritePropertyBytes(uint16(bacnet.AnalogValue), 1, uint32(bacnet.PresentValue), boolBytes)
	injectAndWait(sh, buildConfirmedServiceAPDU(1, bacnet.ConfirmedServiceChoiceWriteProperty, payload))
	expectError(t, mock, bacnet.PropertyError, bacnet.InvalidDataType)
	if len(field.writes) != 0 {
		t.Errorf("setter called with a value of the wrong type: %v", field.writes)
	}
}

func TestWriteReadOnlyFuncProperty(t *testing.T) {
	sh, mock := makeTestSetup()
	ai := objectmodel.NewAnalogInputObject(1, "Temp", bacnet.DegreesCelsius)
	_ = ai.SetProperty(bacnet.PresentValue, objectmodel.NewRealFuncProperty(func() (float32, error) { return 1, nil }, nil))
	if err := sh.AddObject(sh.Device(), ai); err != nil {
		t.Fatal(err)
	}

	payload := buildWritePropertyBytes(uint16(bacnet.AnalogInput), 1, uint32(bacnet.PresentValue), realBytes(5))
	injectAndWait(sh, buildConfirmedServiceAPDU(1, bacnet.ConfirmedServiceChoiceWriteProperty, payload))
	expectError(t, mock, bacnet.PropertyError, bacnet.WriteAccessDenied)
}

func TestWriteDuplicateObjectName(t *testing.T) {
	sh, mock, _ := setupFieldObject(t) // AV,1 "Setpoint"
	if err := sh.AddObject(sh.Device(), objectmodel.NewAnalogInputObject(1, "Temp", bacnet.DegreesCelsius)); err != nil {
		t.Fatal(err)
	}
	name, _ := encoding.NewCharacterString("Temp").MarshalPrimitive()
	payload := buildWritePropertyBytes(uint16(bacnet.AnalogValue), 1, uint32(bacnet.ObjectName), name)
	injectAndWait(sh, buildConfirmedServiceAPDU(1, bacnet.ConfirmedServiceChoiceWriteProperty, payload))
	expectError(t, mock, bacnet.PropertyError, bacnet.DuplicateName)
}
