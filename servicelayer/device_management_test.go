package servicelayer

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
	"github.com/REQUEA/bacnet/networklayer"
	"github.com/REQUEA/bacnet/objectmodel"
)

const valveName = "Valve"

const (
	pduSimpleAck   = 0x20
	pduError       = 0x50
	pduUnconfirmed = 0x10
)

// lastPDU returns the last PDU sent, failing the test if none was.
func lastPDU(t *testing.T, mock *mockNetworkEntity) []byte {
	t.Helper()
	sent := mock.getSent()
	if len(sent) == 0 {
		t.Fatal("no PDU sent")
	}
	return sent[len(sent)-1]
}

func expectSimpleAck(t *testing.T, mock *mockNetworkEntity) {
	t.Helper()
	if pdu := lastPDU(t, mock); pdu[0]&0xF0 != pduSimpleAck {
		t.Fatalf("expected SimpleAck, got % x", pdu)
	}
}

// unconfirmedSent returns the unconfirmed requests of a given service sent.
func unconfirmedSent(mock *mockNetworkEntity, choice bacnet.BACnetUnconfirmedServiceChoice) [][]byte {
	var result [][]byte
	for _, pdu := range mock.getSent() {
		if pdu[0]&0xF0 == pduUnconfirmed && pdu[1] == byte(choice) {
			result = append(result, pdu)
		}
	}
	return result
}

func injectUnconfirmed(sh *ServiceHandler, choice bacnet.BACnetUnconfirmedServiceChoice, payload []byte) {
	ind := &networklayer.NPDUIndication{
		Source: remoteAddr(),
		Dest:   localAddr(),
		Apdu:   append([]byte{pduUnconfirmed, byte(choice)}, payload...),
	}
	sh.applicationEntity.HandleNUnitDataIndication(ind)
	time.Sleep(20 * time.Millisecond)
}

func marshalRequest(t *testing.T, r interface{ Marshal() ([]byte, error) }) []byte {
	t.Helper()
	b, err := r.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func dcc(t *testing.T, sh *ServiceHandler, invokeID uint, state bacnet.CommunicationState, minutes uint16, password string) {
	t.Helper()
	req := DeviceCommunicationControlRequest{Duration: minutes, State: state}
	if password != "" {
		req.SetPassword(password)
	}
	injectAndWait(sh, buildConfirmedServiceAPDU(invokeID, bacnet.ConfirmedServiceChoiceDeviceCommunicationControl, marshalRequest(t, &req)))
}

func readObjectName(sh *ServiceHandler, invokeID uint) {
	injectAndWait(sh, buildConfirmedServiceAPDU(invokeID, bacnet.ConfirmedServiceChoiceReadProperty,
		buildReadPropertyBytes(uint16(bacnet.BacnetDevice), 1000, uint32(bacnet.ObjectName))))
}

// --- WriteProperty with priority ---

func setupOutput(t *testing.T) (*ServiceHandler, *mockNetworkEntity, *objectmodel.AnalogOutputObject) {
	t.Helper()
	sh, mock := makeTestSetup()
	ao := objectmodel.NewAnalogOutputObject(1, valveName, bacnet.Percent, 0)
	if err := sh.AddObject(sh.Device(), ao); err != nil {
		t.Fatal(err)
	}
	return sh, mock, ao
}

func writeAt(sh *ServiceHandler, invokeID uint, value []byte, priority uint64) {
	payload := buildWritePropertyBytes(uint16(bacnet.AnalogOutput), 1, uint32(bacnet.PresentValue), value)
	if priority != 0 {
		payload = append(payload, marshalContextUnsigned(4, priority)...)
	}
	injectAndWait(sh, buildConfirmedServiceAPDU(invokeID, bacnet.ConfirmedServiceChoiceWriteProperty, payload))
}

func TestWritePropertyPriority(t *testing.T) {
	sh, mock, ao := setupOutput(t)

	writeAt(sh, 1, realBytes(60), 9)
	expectSimpleAck(t, mock)
	writeAt(sh, 2, realBytes(40), 0) // no priority: 16
	expectSimpleAck(t, mock)
	if v, p := ao.GetPresentValue(), ao.CurrentCommandPriority(); v != 60 || p != 9 {
		t.Fatalf("present value %v at %d, want 60 at 9", v, p)
	}
	writeAt(sh, 3, []byte{0x00}, 9) // NULL relinquishes
	expectSimpleAck(t, mock)
	if v, p := ao.GetPresentValue(), ao.CurrentCommandPriority(); v != 40 || p != 16 {
		t.Fatalf("present value %v at %d, want 40 at 16", v, p)
	}

	writeAt(sh, 4, realBytes(1), 6)
	expectError(t, mock, bacnet.PropertyError, bacnet.WriteAccessDenied)
	writeAt(sh, 5, realBytes(1), 17)
	expectError(t, mock, bacnet.ServicesError, bacnet.ParameterOutOfRange)
	writeAt(sh, 6, encoding.MarshalEnumerated(1), 8)
	expectError(t, mock, bacnet.PropertyError, bacnet.InvalidDataType)
}

func TestWritePropertyMultiplePriority(t *testing.T) {
	sh, mock, ao := setupOutput(t)
	var prio encoding.Unsigned
	prio.SetValue(3)
	pv := WritePropertyValue{Value: encoding.NewAbstract(realBytes(75))}
	pv.PropertyIdentifier.SetValue(uint32(bacnet.PresentValue))
	pv.Priority.Set(&prio)
	spec := WriteAccessSpec{ListOfProperties: []WritePropertyValue{pv}}
	spec.ObjectIdentifier.SetFromValues(uint16(bacnet.AnalogOutput), 1)
	req := WritePropertyMultipleRequest{WriteAccessSpecs: []WriteAccessSpec{spec}}
	injectAndWait(sh, buildConfirmedServiceAPDU(1, bacnet.ConfirmedServiceChoiceWritePropertyMultiple, marshalRequest(t, &req)))
	expectSimpleAck(t, mock)
	if v, p := ao.GetPresentValue(), ao.CurrentCommandPriority(); v != 75 || p != 3 {
		t.Fatalf("present value %v at %d, want 75 at 3", v, p)
	}
}

func TestWritePropertyWriteCheck(t *testing.T) {
	sh, mock, ao := setupOutput(t)
	var seen []objectmodel.ClientWrite
	ao.SetWriteCheck(func(w objectmodel.ClientWrite) error {
		seen = append(seen, w)
		return errors.New("piloting disabled")
	})

	writeAt(sh, 1, realBytes(60), 9)
	expectError(t, mock, bacnet.PropertyError, bacnet.WriteAccessDenied)
	writeAt(sh, 2, []byte{0x00}, 0)
	expectError(t, mock, bacnet.PropertyError, bacnet.WriteAccessDenied)
	injectAndWait(sh, buildConfirmedServiceAPDU(3, bacnet.ConfirmedServiceChoiceWriteProperty,
		buildWritePropertyBytes(uint16(bacnet.AnalogOutput), 1, uint32(bacnet.RelinquishDefault), realBytes(10))))
	expectError(t, mock, bacnet.PropertyError, bacnet.WriteAccessDenied)

	want := []objectmodel.ClientWrite{
		{Property: bacnet.PresentValue, Priority: 9},
		{Property: bacnet.PresentValue, Priority: 16, Relinquish: true},
		{Property: bacnet.RelinquishDefault},
	}
	if len(seen) != len(want) {
		t.Fatalf("check saw %+v, want %+v", seen, want)
	}
	for i := range want {
		if seen[i] != want[i] {
			t.Errorf("write %d seen as %+v, want %+v", i, seen[i], want[i])
		}
	}
	if ao.CurrentCommandPriority() != 0 || ao.RelinquishDefault() != 0 {
		t.Errorf("refused writes applied: priority %d, relinquish default %v", ao.CurrentCommandPriority(), ao.RelinquishDefault())
	}

	// The same through WritePropertyMultiple.
	pv := WritePropertyValue{Value: encoding.NewAbstract(realBytes(75))}
	pv.PropertyIdentifier.SetValue(uint32(bacnet.PresentValue))
	spec := WriteAccessSpec{ListOfProperties: []WritePropertyValue{pv}}
	spec.ObjectIdentifier.SetFromValues(uint16(bacnet.AnalogOutput), 1)
	req := WritePropertyMultipleRequest{WriteAccessSpecs: []WriteAccessSpec{spec}}
	injectAndWait(sh, buildConfirmedServiceAPDU(4, bacnet.ConfirmedServiceChoiceWritePropertyMultiple, marshalRequest(t, &req)))
	if pdu := lastPDU(t, mock); pdu[0]&0xF0 != 0x50 {
		t.Errorf("WritePropertyMultiple: expected an Error PDU, got % x", pdu)
	}
	if ao.CurrentCommandPriority() != 0 {
		t.Error("refused WritePropertyMultiple applied")
	}
}

func TestReadPriorityArrayElement(t *testing.T) {
	sh, mock, ao := setupOutput(t)
	_ = ao.Command(33, 8)
	read := func(invokeID uint, index uint64) []byte {
		payload := append(buildReadPropertyBytes(uint16(bacnet.AnalogOutput), 1, uint32(bacnet.PriorityArray)),
			marshalContextUnsigned(2, index)...)
		injectAndWait(sh, buildConfirmedServiceAPDU(invokeID, bacnet.ConfirmedServiceChoiceReadProperty, payload))
		pdu := lastPDU(t, mock)
		if pdu[0]&0xF0 != 0x30 {
			t.Fatalf("index %d: expected ComplexAck, got % x", index, pdu)
		}
		var ack ReadPropertyAck
		if _, err := ack.Unmarshal(pdu[3:]); err != nil {
			t.Fatal(err)
		}
		return ack.propertyValue.Value()
	}
	if v := read(1, 8); !bytes.Equal(v, realBytes(33)) {
		t.Errorf("Priority_Array[8] = % x", v)
	}
	if v := read(2, 1); !bytes.Equal(v, []byte{0x00}) {
		t.Errorf("Priority_Array[1] = % x, want NULL", v)
	}
	if v := read(3, 0); !bytes.Equal(v, []byte{0x21, 16}) {
		t.Errorf("Priority_Array[0] = % x, want 16", v)
	}
}

// --- DeviceCommunicationControl ---

func TestDCCPassword(t *testing.T) {
	sh, mock := makeTestSetup()
	sh.SetPassword("secret")
	dcc(t, sh, 1, bacnet.CommunicationDisableInitiation, 0, "wrong")
	expectError(t, mock, bacnet.SecurityError, bacnet.PasswordFailure)
	dcc(t, sh, 2, bacnet.CommunicationDisableInitiation, 0, "")
	expectError(t, mock, bacnet.SecurityError, bacnet.PasswordFailure)
	if sh.CommunicationState() != bacnet.CommunicationEnable {
		t.Fatal("state changed with a wrong password")
	}
	dcc(t, sh, 3, bacnet.CommunicationDisableInitiation, 0, "secret")
	expectSimpleAck(t, mock)
	if sh.CommunicationState() != bacnet.CommunicationDisableInitiation {
		t.Fatal("state not changed")
	}
}

func TestDCCDisableInitiation(t *testing.T) {
	sh, mock := makeTestSetup()
	dcc(t, sh, 1, bacnet.CommunicationDisableInitiation, 0, "")
	expectSimpleAck(t, mock)

	if err := sh.IAmBroadcast(); !errors.Is(err, ErrCommunicationDisabled) {
		t.Errorf("IAmBroadcast: %v", err)
	}
	if err := sh.WhoIs(nil, nil); !errors.Is(err, ErrCommunicationDisabled) {
		t.Errorf("WhoIs: %v", err)
	}
	if n := len(unconfirmedSent(mock, bacnet.UnconfirmedServiceChoiceIAm)); n != 0 {
		t.Fatalf("%d I-Am sent while initiation is disabled", n)
	}
	// Requests are still answered, and I-Am still answers Who-Is.
	readObjectName(sh, 2)
	if pdu := lastPDU(t, mock); pdu[0]&0xF0 != 0x30 {
		t.Errorf("ReadProperty not answered: % x", pdu)
	}
	injectUnconfirmed(sh, bacnet.UnconfirmedServiceChoiceWhoIs, nil)
	if n := len(unconfirmedSent(mock, bacnet.UnconfirmedServiceChoiceIAm)); n != 1 {
		t.Errorf("%d I-Am in answer to Who-Is, want 1", n)
	}

	dcc(t, sh, 3, bacnet.CommunicationEnable, 0, "")
	if err := sh.IAmBroadcast(); err != nil {
		t.Errorf("IAmBroadcast after enable: %v", err)
	}
}

func TestDCCDisable(t *testing.T) {
	sh, mock := makeTestSetup()
	dcc(t, sh, 1, bacnet.CommunicationDisable, 0, "")
	expectSimpleAck(t, mock)
	before := len(mock.getSent())

	readObjectName(sh, 2)
	injectUnconfirmed(sh, bacnet.UnconfirmedServiceChoiceWhoIs, nil)
	// Past the APDU timeout (1 s): a dropped request must not be aborted.
	time.Sleep(1200 * time.Millisecond)
	if sent := mock.getSent(); len(sent) != before {
		t.Fatalf("sent while disabled: % x", sent[before:])
	}

	// DeviceCommunicationControl is still answered.
	dcc(t, sh, 3, bacnet.CommunicationEnable, 0, "")
	expectSimpleAck(t, mock)
	readObjectName(sh, 4)
	if pdu := lastPDU(t, mock); pdu[0]&0xF0 != 0x30 {
		t.Errorf("ReadProperty not answered after enable: % x", pdu)
	}
}

func TestDCCDuration(t *testing.T) {
	sh, mock := makeTestSetup()
	sh.dm.minute = 50 * time.Millisecond
	dcc(t, sh, 1, bacnet.CommunicationDisableInitiation, 1, "")
	expectSimpleAck(t, mock)
	if sh.CommunicationState() != bacnet.CommunicationDisableInitiation {
		t.Fatal("not disabled")
	}
	time.Sleep(150 * time.Millisecond)
	if sh.CommunicationState() != bacnet.CommunicationEnable {
		t.Fatal("not enabled again after the duration")
	}

	// A later request replaces the timer of an earlier one.
	dcc(t, sh, 2, bacnet.CommunicationDisableInitiation, 2, "")
	dcc(t, sh, 3, bacnet.CommunicationDisableInitiation, 0, "")
	time.Sleep(200 * time.Millisecond)
	if sh.CommunicationState() != bacnet.CommunicationDisableInitiation {
		t.Fatal("the timer of a replaced request enabled communication")
	}
}

// --- ReinitializeDevice ---

func reinit(t *testing.T, sh *ServiceHandler, invokeID uint, state bacnet.ReinitializedState, password string) {
	t.Helper()
	req := ReinitializeDeviceRequest{State: state}
	if password != "" {
		req.SetPassword(password)
	}
	injectAndWait(sh, buildConfirmedServiceAPDU(invokeID, bacnet.ConfirmedServiceChoiceReinitializeDevice, marshalRequest(t, &req)))
}

func TestReinitializeDevice(t *testing.T) {
	sh, mock := makeTestSetup()
	sh.SetPassword("pw")
	dcc(t, sh, 1, bacnet.CommunicationDisable, 0, "pw")

	reinit(t, sh, 2, bacnet.ReinitializeWarmstart, "bad")
	expectError(t, mock, bacnet.SecurityError, bacnet.PasswordFailure)

	reinit(t, sh, 3, bacnet.ReinitializeStartBackup, "pw")
	expectError(t, mock, bacnet.ServicesError, bacnet.OptionalFunctionalityNotSupported)

	reinit(t, sh, 4, bacnet.ReinitializeWarmstart, "pw")
	sent := mock.getSent()
	if len(sent) < 2 || sent[len(sent)-2][0]&0xF0 != pduSimpleAck {
		t.Fatalf("warmstart not acknowledged: % x", sent)
	}
	if sh.CommunicationState() != bacnet.CommunicationEnable {
		t.Error("communication not enabled after warmstart")
	}
	if n := len(unconfirmedSent(mock, bacnet.UnconfirmedServiceChoiceIAm)); n != 1 {
		t.Errorf("%d I-Am after warmstart, want 1", n)
	}
}

func TestReinitializeHandler(t *testing.T) {
	sh, mock := makeTestSetup()
	var got []bacnet.ReinitializedState
	sh.SetReinitializeHandler(func(s bacnet.ReinitializedState) error {
		got = append(got, s)
		if s == bacnet.ReinitializeColdstart {
			return objectmodel.NewAccessError(bacnet.DeviceError, bacnet.ConfigurationInProgress, nil)
		}
		return nil
	})
	reinit(t, sh, 1, bacnet.ReinitializeColdstart, "")
	expectError(t, mock, bacnet.DeviceError, bacnet.ConfigurationInProgress)
	reinit(t, sh, 2, bacnet.ReinitializeStartBackup, "")
	expectSimpleAck(t, mock)
	if len(got) != 2 || got[0] != bacnet.ReinitializeColdstart || got[1] != bacnet.ReinitializeStartBackup {
		t.Errorf("handler called with %v", got)
	}
	if n := len(unconfirmedSent(mock, bacnet.UnconfirmedServiceChoiceIAm)); n != 0 {
		t.Errorf("%d I-Am after a refused coldstart and a backup", n)
	}
}

// --- Who-Has ---

func TestWhoHas(t *testing.T) {
	sh, mock, _ := setupOutput(t)
	wantIHave, err := marshalIHave(
		oid(bacnet.BacnetDevice, 1000), oid(bacnet.AnalogOutput, 1), encoding.NewCharacterString(valveName))
	if err != nil {
		t.Fatal(err)
	}
	ask := func(req WhoHasRequest) [][]byte {
		t.Helper()
		before := len(unconfirmedSent(mock, bacnet.UnconfirmedServiceChoiceIHave))
		injectUnconfirmed(sh, bacnet.UnconfirmedServiceChoiceWhoHas, marshalRequest(t, &req))
		return unconfirmedSent(mock, bacnet.UnconfirmedServiceChoiceIHave)[before:]
	}

	byName := ask(WhoHasRequest{ObjectName: valveName})
	if len(byName) != 1 || !bytes.Equal(byName[0][2:], wantIHave) {
		t.Fatalf("I-Have for a name: % x, want % x", byName, wantIHave)
	}
	byID := ask(WhoHasRequest{ObjectID: oid(bacnet.AnalogOutput, 1)})
	if len(byID) != 1 || !bytes.Equal(byID[0][2:], wantIHave) {
		t.Fatalf("I-Have for an identifier: % x", byID)
	}
	if got := ask(WhoHasRequest{ObjectID: oid(bacnet.BacnetDevice, 1000)}); len(got) != 1 {
		t.Errorf("%d I-Have for the device object", len(got))
	}
	if got := ask(WhoHasRequest{ObjectName: "Missing"}); len(got) != 0 {
		t.Errorf("%d I-Have for a missing object", len(got))
	}
	if got := ask(WhoHasRequest{HasRange: true, Low: 1, High: 999, ObjectName: valveName}); len(got) != 0 {
		t.Errorf("%d I-Have outside the instance range", len(got))
	}
	if got := ask(WhoHasRequest{HasRange: true, Low: 1000, High: 1000, ObjectName: valveName}); len(got) != 1 {
		t.Errorf("%d I-Have inside the instance range", len(got))
	}

	sh.SetCommunicationState(bacnet.CommunicationDisableInitiation, 0)
	if got := ask(WhoHasRequest{ObjectName: valveName}); len(got) != 0 {
		t.Errorf("%d I-Have while initiation is disabled", len(got))
	}
}

func TestWhoHasRequestRoundTrip(t *testing.T) {
	for _, req := range []WhoHasRequest{
		{ObjectName: "Zone temp"},
		{HasRange: true, Low: 10, High: 70000, ObjectID: oid(bacnet.BinaryOutput, 5)},
	} {
		var got WhoHasRequest
		if _, err := got.Unmarshal(marshalRequest(t, &req)); err != nil {
			t.Fatal(err)
		}
		if got.HasRange != req.HasRange || got.Low != req.Low || got.High != req.High ||
			got.ObjectName != req.ObjectName || (got.ObjectID == nil) != (req.ObjectID == nil) {
			t.Errorf("round trip of %+v gave %+v", req, got)
		}
	}
}

func oid(t bacnet.ObjectType, instance uint32) *encoding.BACnetObjectIdentifier {
	id := &encoding.BACnetObjectIdentifier{}
	id.SetFromValues(uint16(t), instance)
	return id
}
