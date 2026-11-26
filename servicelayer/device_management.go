package servicelayer

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/applicationlayer"
	"github.com/REQUEA/bacnet/internal/encoding"
	"github.com/REQUEA/bacnet/logger"
	"github.com/REQUEA/bacnet/networklayer"
	"github.com/REQUEA/bacnet/objectmodel"
)

// ErrCommunicationDisabled is returned by the client functions while
// DeviceCommunicationControl has disabled the initiation of messages.
var ErrCommunicationDisabled = errors.New("communication disabled by DeviceCommunicationControl")

// deviceManagement is the state of the DeviceCommunicationControl and
// ReinitializeDevice services. It applies to all the devices of the handler:
// the requests are addressed to a network address, not to a device.
type deviceManagement struct {
	mu       sync.Mutex
	state    bacnet.CommunicationState
	timer    *time.Timer
	timerGen uint64 // invalidates the timer of a replaced state
	password string
	reinit   func(bacnet.ReinitializedState) error
	minute   time.Duration // unit of the DCC time duration; a minute but in tests
}

// SetPassword sets the password that DeviceCommunicationControl and
// ReinitializeDevice requests must carry. An empty password, the default,
// accepts any request.
func (sh *ServiceHandler) SetPassword(password string) {
	sh.dm.mu.Lock()
	defer sh.dm.mu.Unlock()
	sh.dm.password = password
}

// SetReinitializeHandler registers f, called for each ReinitializeDevice
// request with a valid password. f accepts the request by returning nil, or
// refuses it with an error; an *objectmodel.AccessError chooses the error
// class and code, Services/ServiceRequestDenied otherwise. f runs before the
// reply is sent, so it must not block: perform a restart after returning.
//
// After an accepted coldstart or warmstart, communication is enabled again
// and an I-Am is broadcast, as a restarted device does.
//
// Without a handler, coldstart, warmstart and activate-changes are accepted
// and the backup and restore states are refused with
// Services/OptionalFunctionalityNotSupported.
func (sh *ServiceHandler) SetReinitializeHandler(f func(bacnet.ReinitializedState) error) {
	sh.dm.mu.Lock()
	defer sh.dm.mu.Unlock()
	sh.dm.reinit = f
}

// CommunicationState returns the state DeviceCommunicationControl set.
func (sh *ServiceHandler) CommunicationState() bacnet.CommunicationState {
	sh.dm.mu.Lock()
	defer sh.dm.mu.Unlock()
	return sh.dm.state
}

// SetCommunicationState sets the communication state, as a
// DeviceCommunicationControl request does. A non-zero duration, for a state
// other than enable, enables communication again after it.
func (sh *ServiceHandler) SetCommunicationState(state bacnet.CommunicationState, duration time.Duration) {
	sh.dm.mu.Lock()
	defer sh.dm.mu.Unlock()
	if sh.dm.timer != nil {
		sh.dm.timer.Stop()
		sh.dm.timer = nil
	}
	sh.dm.timerGen++
	sh.dm.state = state
	if state == bacnet.CommunicationEnable || duration <= 0 {
		return
	}
	gen := sh.dm.timerGen
	sh.dm.timer = time.AfterFunc(duration, func() {
		sh.dm.mu.Lock()
		defer sh.dm.mu.Unlock()
		if sh.dm.timerGen != gen {
			return // replaced by a later request
		}
		sh.dm.state = bacnet.CommunicationEnable
		sh.dm.timer = nil
		logger.Info("communication enabled again: DeviceCommunicationControl duration elapsed")
	})
}

// mayInitiate returns ErrCommunicationDisabled unless the handler may
// initiate messages.
func (sh *ServiceHandler) mayInitiate() error {
	if sh.CommunicationState() != bacnet.CommunicationEnable {
		return ErrCommunicationDisabled
	}
	return nil
}

// checkPassword returns the error to send if password does not match the
// configured one.
func (sh *ServiceHandler) checkPassword(password encoding.Optional[*encoding.CharacterString]) error {
	sh.dm.mu.Lock()
	want := sh.dm.password
	sh.dm.mu.Unlock()
	if want == "" {
		return nil
	}
	if !password.Present() || password.Get().Value() != want {
		return objectmodel.NewAccessError(bacnet.SecurityError, bacnet.PasswordFailure, nil)
	}
	return nil
}

// sendServiceError sends an Error for err: the class and code of its
// AccessError, or the given defaults.
func (sh *ServiceHandler) sendServiceError(
	indication *applicationlayer.APDUIndication,
	choice bacnet.BACnetConfirmedServiceChoice,
	err error, class bacnet.ErrorClass, code bacnet.ErrorCode,
) {
	class, code = objectmodel.ErrorClassAndCode(err, class, code)
	if sendErr := sh.applicationEntity.SendErrorResponse(
		indication.InvokeID, indication.Source, choice, class, code,
	); sendErr != nil {
		logger.Error("could not send error response: ", sendErr)
	}
}

func (sh *ServiceHandler) sendSimpleAck(indication *applicationlayer.APDUIndication, choice bacnet.BACnetConfirmedServiceChoice) {
	if err := sh.applicationEntity.SendConfServResponse(
		indication.InvokeID, indication.Source, choice, nil,
	); err != nil {
		logger.Error("could not send ", choice, " response: ", err)
	}
}

// --- DeviceCommunicationControl ---

// DeviceCommunicationControlService handles DeviceCommunicationControl
// requests (ASHRAE 135, 16.1).
//
//   - enable: the handler answers and initiates messages normally.
//   - disable: it answers only DeviceCommunicationControl and
//     ReinitializeDevice, and initiates nothing.
//   - disable-initiation: it answers all requests but initiates nothing,
//     except I-Am in answer to Who-Is.
//
// Initiating covers I-Am broadcasts, COV notifications and the client
// functions, which return ErrCommunicationDisabled.
type DeviceCommunicationControlService struct {
	serviceHandler *ServiceHandler
}

func (s *DeviceCommunicationControlService) GetDevice([]byte) *objectmodel.Device {
	return s.serviceHandler.Device()
}

func (s *DeviceCommunicationControlService) HandleConfServIndication(indication *applicationlayer.APDUIndication) {
	sh := s.serviceHandler
	const choice = bacnet.ConfirmedServiceChoiceDeviceCommunicationControl
	var req DeviceCommunicationControlRequest
	if _, err := req.Unmarshal(indication.Data); err != nil {
		logger.Error("could not unmarshal DeviceCommunicationControl request: ", err)
		sh.sendServiceError(indication, choice, err, bacnet.ServicesError, bacnet.ServiceRequestDenied)
		return
	}
	if req.State > bacnet.CommunicationDisableInitiation {
		sh.sendServiceError(indication, choice, nil, bacnet.ServicesError, bacnet.ParameterOutOfRange)
		return
	}
	if err := sh.checkPassword(req.password); err != nil {
		sh.sendServiceError(indication, choice, err, bacnet.SecurityError, bacnet.PasswordFailure)
		return
	}
	// Reply before disabling: the reply is not an initiated message.
	sh.sendSimpleAck(indication, choice)
	var duration time.Duration
	if req.Duration > 0 {
		sh.dm.mu.Lock()
		duration = time.Duration(req.Duration) * sh.dm.minute
		sh.dm.mu.Unlock()
	}
	sh.SetCommunicationState(req.State, duration)
	logger.Info("DeviceCommunicationControl from ", indication.Source, ": state ", req.State, ", duration ", req.Duration, " min")
}

// DeviceCommunicationControlRequest is the DeviceCommunicationControl
// service request.
type DeviceCommunicationControlRequest struct {
	Duration uint16 // minutes, 0 for no limit
	State    bacnet.CommunicationState
	password encoding.Optional[*encoding.CharacterString]
}

// SetPassword sets the request's password.
func (r *DeviceCommunicationControlRequest) SetPassword(p string) {
	r.password.Set(encoding.NewCharacterString(p))
}

func (r *DeviceCommunicationControlRequest) Unmarshal(buf []byte) ([]byte, error) {
	remaining := buf
	haveState := false
	for len(remaining) > 0 {
		tag, err := encoding.ReadTag(remaining)
		if err != nil {
			return remaining, err
		}
		switch tag {
		case 0:
			var d encoding.Unsigned16
			if remaining, err = d.Unmarshal(remaining); err != nil {
				return remaining, fmt.Errorf("time-duration: %w", err)
			}
			r.Duration = d.Value()
		case 1:
			var e encoding.Enumerated
			if remaining, err = e.Unmarshal(remaining); err != nil {
				return remaining, fmt.Errorf("enable-disable: %w", err)
			}
			r.State = bacnet.CommunicationState(e.Value())
			haveState = true
		case 2:
			var p encoding.CharacterString
			if remaining, err = p.Unmarshal(remaining); err != nil {
				return remaining, fmt.Errorf("password: %w", err)
			}
			r.password.Set(&p)
		default:
			return remaining, fmt.Errorf("unexpected tag %d", tag)
		}
	}
	if !haveState {
		return remaining, fmt.Errorf("missing enable-disable")
	}
	return remaining, nil
}

func (r *DeviceCommunicationControlRequest) Marshal() ([]byte, error) {
	var result []byte
	if r.Duration > 0 {
		d := &encoding.Unsigned16{}
		d.SetValue(r.Duration)
		b, err := d.MarshalTagged(0)
		if err != nil {
			return nil, err
		}
		result = append(result, contextTag(b)...)
	}
	b, err := encoding.NewEnumerated(uint32(r.State)).MarshalTagged(1)
	if err != nil {
		return nil, err
	}
	result = append(result, b...)
	if r.password.Present() {
		b, err := r.password.Get().MarshalTagged(2)
		if err != nil {
			return nil, err
		}
		result = append(result, b...)
	}
	return result, nil
}

// contextTag sets the context class bit of a value encoded by
// UnsignedBase.MarshalTagged, which leaves it to the caller.
func contextTag(b []byte) []byte {
	b[0] |= 0x08
	return b
}

// --- ReinitializeDevice ---

// ReinitializeDeviceService handles ReinitializeDevice requests (ASHRAE 135,
// 16.4). See ServiceHandler.SetReinitializeHandler.
type ReinitializeDeviceService struct {
	serviceHandler *ServiceHandler
}

func (s *ReinitializeDeviceService) GetDevice([]byte) *objectmodel.Device {
	return s.serviceHandler.Device()
}

func (s *ReinitializeDeviceService) HandleConfServIndication(indication *applicationlayer.APDUIndication) {
	sh := s.serviceHandler
	const choice = bacnet.ConfirmedServiceChoiceReinitializeDevice
	var req ReinitializeDeviceRequest
	if _, err := req.Unmarshal(indication.Data); err != nil {
		logger.Error("could not unmarshal ReinitializeDevice request: ", err)
		sh.sendServiceError(indication, choice, err, bacnet.ServicesError, bacnet.ServiceRequestDenied)
		return
	}
	if req.State > bacnet.ReinitializeActivateChanges {
		sh.sendServiceError(indication, choice, nil, bacnet.ServicesError, bacnet.ParameterOutOfRange)
		return
	}
	if err := sh.checkPassword(req.password); err != nil {
		sh.sendServiceError(indication, choice, err, bacnet.SecurityError, bacnet.PasswordFailure)
		return
	}
	sh.dm.mu.Lock()
	handler := sh.dm.reinit
	sh.dm.mu.Unlock()
	if handler != nil {
		if err := handler(req.State); err != nil {
			sh.sendServiceError(indication, choice, err, bacnet.ServicesError, bacnet.ServiceRequestDenied)
			return
		}
	} else if req.State != bacnet.ReinitializeColdstart &&
		req.State != bacnet.ReinitializeWarmstart &&
		req.State != bacnet.ReinitializeActivateChanges {
		sh.sendServiceError(indication, choice, nil, bacnet.ServicesError, bacnet.OptionalFunctionalityNotSupported)
		return
	}
	sh.sendSimpleAck(indication, choice)
	logger.Info("ReinitializeDevice from ", indication.Source, ": state ", req.State)
	if req.State == bacnet.ReinitializeColdstart || req.State == bacnet.ReinitializeWarmstart {
		sh.SetCommunicationState(bacnet.CommunicationEnable, 0)
		if err := sh.IAmBroadcast(); err != nil {
			logger.Error("I-Am after ReinitializeDevice failed: ", err)
		}
	}
}

// ReinitializeDeviceRequest is the ReinitializeDevice service request.
type ReinitializeDeviceRequest struct {
	State    bacnet.ReinitializedState
	password encoding.Optional[*encoding.CharacterString]
}

// SetPassword sets the request's password.
func (r *ReinitializeDeviceRequest) SetPassword(p string) {
	r.password.Set(encoding.NewCharacterString(p))
}

func (r *ReinitializeDeviceRequest) Unmarshal(buf []byte) ([]byte, error) {
	remaining := buf
	haveState := false
	for len(remaining) > 0 {
		tag, err := encoding.ReadTag(remaining)
		if err != nil {
			return remaining, err
		}
		switch tag {
		case 0:
			var e encoding.Enumerated
			if remaining, err = e.Unmarshal(remaining); err != nil {
				return remaining, fmt.Errorf("reinitialized-state-of-device: %w", err)
			}
			r.State = bacnet.ReinitializedState(e.Value())
			haveState = true
		case 1:
			var p encoding.CharacterString
			if remaining, err = p.Unmarshal(remaining); err != nil {
				return remaining, fmt.Errorf("password: %w", err)
			}
			r.password.Set(&p)
		default:
			return remaining, fmt.Errorf("unexpected tag %d", tag)
		}
	}
	if !haveState {
		return remaining, fmt.Errorf("missing reinitialized-state-of-device")
	}
	return remaining, nil
}

func (r *ReinitializeDeviceRequest) Marshal() ([]byte, error) {
	result, err := encoding.NewEnumerated(uint32(r.State)).MarshalTagged(0)
	if err != nil {
		return nil, err
	}
	if r.password.Present() {
		b, err := r.password.Get().MarshalTagged(1)
		if err != nil {
			return nil, err
		}
		result = append(result, b...)
	}
	return result, nil
}

// --- Who-Has / I-Have ---

// WhoHasService answers Who-Has requests with an I-Have for each device of
// the handler, within the requested instance range, that holds the object
// (ASHRAE 135, 16.9).
type WhoHasService struct {
	serviceHandler *ServiceHandler
}

func (s *WhoHasService) HandleUnconfServIndication(indication *applicationlayer.APDUIndication) {
	sh := s.serviceHandler
	var req WhoHasRequest
	if _, err := req.Unmarshal(indication.Data); err != nil {
		logger.Error("could not unmarshal Who-Has request: ", err)
		return
	}
	if sh.mayInitiate() != nil {
		return // I-Have is not among the messages disable-initiation allows
	}
	for _, device := range sh.db.GetDevices() {
		devID := device.DeviceObject().GetProperty(bacnet.ObjectIdentifier).GetValue().(*encoding.BACnetObjectIdentifier)
		if req.HasRange && (devID.Instance() < req.Low || devID.Instance() > req.High) {
			continue
		}
		obj := req.find(device)
		if obj == nil {
			continue
		}
		objID, ok := obj.GetProperty(bacnet.ObjectIdentifier).GetValue().(*encoding.BACnetObjectIdentifier)
		if !ok {
			continue
		}
		name, ok := obj.GetProperty(bacnet.ObjectName).GetValue().(*encoding.CharacterString)
		if !ok {
			continue
		}
		data, err := marshalIHave(devID, objID, name)
		if err != nil {
			logger.Error("could not marshal I-Have: ", err)
			continue
		}
		dest := &bacnet.BACnetAddress{Network: bacnet.BroadcastDNET}
		if err := sh.applicationEntity.SendUnconfirmedService(
			bacnet.UnconfirmedServiceChoiceIHave, dest, networklayer.NormalPriority, data,
		); err != nil {
			logger.Error("could not send I-Have: ", err)
		}
	}
}

// WhoHasRequest is the Who-Has service request: an object identifier or an
// object name, and optionally the range of device instances asked.
type WhoHasRequest struct {
	HasRange   bool
	Low, High  uint32
	ObjectID   *encoding.BACnetObjectIdentifier // set when searching by identifier
	ObjectName string                           // used when ObjectID is nil
}

// find returns the object of device the request asks for, or nil.
func (r *WhoHasRequest) find(device *objectmodel.Device) objectmodel.Object {
	if r.ObjectID == nil {
		return device.ObjectByName(r.ObjectName)
	}
	t, i := bacnet.ObjectType(r.ObjectID.ObjType()), r.ObjectID.Instance()
	if t == bacnet.BacnetDevice {
		dev := device.DeviceObject()
		if id, ok := dev.GetProperty(bacnet.ObjectIdentifier).GetValue().(*encoding.BACnetObjectIdentifier); ok && id.Instance() == i {
			return dev
		}
		return nil
	}
	return device.GetObject(t, i)
}

func (r *WhoHasRequest) Unmarshal(buf []byte) ([]byte, error) {
	remaining := buf
	limits := 0
	found := false
	for len(remaining) > 0 {
		tag, err := encoding.ReadTag(remaining)
		if err != nil {
			return remaining, err
		}
		switch tag {
		case 0, 1:
			var u encoding.Unsigned32
			if remaining, err = u.Unmarshal(remaining); err != nil {
				return remaining, fmt.Errorf("device instance limit: %w", err)
			}
			if tag == 0 {
				r.Low = u.Value()
			} else {
				r.High = u.Value()
			}
			limits++
		case 2:
			var id encoding.BACnetObjectIdentifier
			if remaining, err = id.Unmarshal(remaining); err != nil {
				return remaining, fmt.Errorf("object identifier: %w", err)
			}
			r.ObjectID = &id
			found = true
		case 3:
			var name encoding.CharacterString
			if remaining, err = name.Unmarshal(remaining); err != nil {
				return remaining, fmt.Errorf("object name: %w", err)
			}
			r.ObjectName = name.Value()
			found = true
		default:
			return remaining, fmt.Errorf("unexpected tag %d", tag)
		}
	}
	if limits != 0 && limits != 2 {
		return remaining, fmt.Errorf("expected 0 or 2 device instance limits, got %d", limits)
	}
	if !found {
		return remaining, fmt.Errorf("missing object identifier or name")
	}
	r.HasRange = limits == 2
	return remaining, nil
}

func (r *WhoHasRequest) Marshal() ([]byte, error) {
	var result []byte
	if r.HasRange {
		for tag, v := range []uint32{r.Low, r.High} {
			u := &encoding.Unsigned32{}
			u.SetValue(v)
			b, err := u.MarshalTagged(uint(tag))
			if err != nil {
				return nil, err
			}
			result = append(result, contextTag(b)...)
		}
	}
	if r.ObjectID != nil {
		b, err := r.ObjectID.MarshalTagged(2)
		if err != nil {
			return nil, err
		}
		return append(result, b...), nil
	}
	b, err := encoding.NewCharacterString(r.ObjectName).MarshalTagged(3)
	if err != nil {
		return nil, err
	}
	return append(result, b...), nil
}

// marshalIHave encodes an I-Have request: device identifier, object
// identifier and object name, application-tagged.
func marshalIHave(dev, obj *encoding.BACnetObjectIdentifier, name *encoding.CharacterString) ([]byte, error) {
	var result []byte
	for _, v := range []encoding.Marshalable{dev, obj, name} {
		b, err := v.MarshalPrimitive()
		if err != nil {
			return nil, err
		}
		result = append(result, b...)
	}
	return result, nil
}
