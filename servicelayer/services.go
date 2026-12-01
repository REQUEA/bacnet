package servicelayer

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/REQUEA/bacnet"

	"github.com/REQUEA/bacnet/applicationlayer"
	"github.com/REQUEA/bacnet/internal/encoding"
	"github.com/REQUEA/bacnet/logger"
	"github.com/REQUEA/bacnet/networklayer"
	"github.com/REQUEA/bacnet/objectmodel"
)

// Compile-time check: ServiceHandler implements applicationlayer.ServiceHandler.
var _ applicationlayer.ServiceHandler = (*ServiceHandler)(nil)

type ServiceHandler struct {
	db                  *objectmodel.ObjectDatabase
	applicationEntity   *applicationlayer.ApplicationEntity
	confirmedServices   map[bacnet.BACnetConfirmedServiceChoice]ConfirmedService
	unconfirmedServices map[bacnet.BACnetUnconfirmedServiceChoice]UnconfirmedService
	covSubscriptions    []*covSubscription
	covMu               sync.Mutex
	covNotifyCallback   func(COVNotificationRequest)
	dm                  deviceManagement
	ihave               ihaveState

	offline                      atomic.Bool
	silentOnCommunicationFailure atomic.Bool

	scheduleMu sync.Mutex
	schedule   func(key string, send func()) // nil: announcements are sent at once
}

// NewServiceHandler creates a ServiceHandler for the given ObjectDatabase and wires it into the ApplicationEntity.
func NewServiceHandler(ae *applicationlayer.ApplicationEntity, db *objectmodel.ObjectDatabase) *ServiceHandler {
	sh := &ServiceHandler{
		db:                  db,
		applicationEntity:   ae,
		confirmedServices:   make(map[bacnet.BACnetConfirmedServiceChoice]ConfirmedService),
		unconfirmedServices: make(map[bacnet.BACnetUnconfirmedServiceChoice]UnconfirmedService),
	}
	sh.dm.minute = time.Minute
	sh.RegisterConfirmedService(bacnet.ConfirmedServiceChoiceReadProperty, &ReadPropertyService{sh})
	sh.RegisterConfirmedService(bacnet.ConfirmedServiceChoiceWriteProperty, &WritePropertyService{sh})
	sh.RegisterConfirmedService(bacnet.ConfirmedServiceChoiceReadPropertyMultiple, &ReadPropertyMultipleService{sh})
	sh.RegisterConfirmedService(bacnet.ConfirmedServiceChoiceWritePropertyMultiple, &WritePropertyMultipleService{sh})
	sh.RegisterConfirmedService(bacnet.ConfirmedServiceChoiceReadRange, &ReadRangeService{sh})
	sh.RegisterUnconfirmedService(bacnet.UnconfirmedServiceChoiceWhoIs, &WhoIsService{sh})
	sh.RegisterUnconfirmedService(bacnet.UnconfirmedServiceChoiceIAm, &IAmService{sh})
	sh.RegisterUnconfirmedService(bacnet.UnconfirmedServiceChoiceWhoHas, &WhoHasService{sh})
	sh.RegisterUnconfirmedService(bacnet.UnconfirmedServiceChoiceIHave, &IHaveService{sh})
	sh.RegisterConfirmedService(bacnet.ConfirmedServiceChoiceDeviceCommunicationControl, &DeviceCommunicationControlService{sh})
	sh.RegisterConfirmedService(bacnet.ConfirmedServiceChoiceReinitializeDevice, &ReinitializeDeviceService{sh})
	ae.SetServiceLayer(sh)
	db.SetEventSink(sh.handleEvent)
	return sh
}

func (sh *ServiceHandler) GetDevice(
	serviceChoice bacnet.BACnetConfirmedServiceChoice,
	request []byte,
) *objectmodel.Device {
	service, ok := sh.confirmedServices[serviceChoice]
	if !ok {
		return sh.Device() // the request is rejected
	}
	return service.GetDevice(request)
}

// RegisterCOVServices registers the SubscribeCOV, SubscribeCOVProperty,
// ConfirmedCOVNotification, and UnconfirmedCOVNotification service handlers.
// Call this on devices that need to publish or receive COV notifications.
func (sh *ServiceHandler) RegisterCOVServices() {
	sh.RegisterConfirmedService(bacnet.ConfirmedServiceChoiceSubscribeCov, &SubscribeCOVService{sh})
	sh.RegisterConfirmedService(bacnet.ConfirmedServiceChoiceSubscribeCovProperty, &SubscribeCOVPropertyService{sh})
	sh.RegisterConfirmedService(bacnet.ConfirmedServiceChoiceConfirmedCovNotification, &ConfirmedCOVNotificationService{sh})
	sh.RegisterUnconfirmedService(bacnet.UnconfirmedServiceChoiceUnconfirmedCovNotification, &UnconfirmedCOVNotificationService{sh})
	sh.db.SetCOVSubscriptions(sh.activeCOVSubscriptions)
}

// GetRemoteDevice returns the cached remote device with the given instance number,
// or nil if it has not been discovered yet.
func (sh *ServiceHandler) GetRemoteDevice(instance uint32) *objectmodel.RemoteDevice {
	return sh.db.GetRemoteDeviceByInstance(instance)
}

// RegisterConfirmedService makes the handler execute the service with
// service, and marks it in Protocol_Services_Supported of the handler's
// devices, those added later included.
func (sh *ServiceHandler) RegisterConfirmedService(
	serviceChoice bacnet.BACnetConfirmedServiceChoice,
	service ConfirmedService,
) {
	sh.confirmedServices[serviceChoice] = service
	if s, ok := serviceChoice.ServicesSupported(); ok {
		sh.db.MarkServiceSupported(s)
	}
}

// RegisterUnconfirmedService makes the handler execute the service with
// service, and marks it in Protocol_Services_Supported like
// RegisterConfirmedService.
func (sh *ServiceHandler) RegisterUnconfirmedService(
	serviceChoice bacnet.BACnetUnconfirmedServiceChoice,
	service UnconfirmedService,
) {
	sh.unconfirmedServices[serviceChoice] = service
	if s, ok := serviceChoice.ServicesSupported(); ok {
		sh.db.MarkServiceSupported(s)
	}
}

func (sh *ServiceHandler) HandleConfServIndication(
	indication *applicationlayer.APDUIndication,
	serviceChoice bacnet.BACnetConfirmedServiceChoice,
) {
	logger.Tracef("recv confirmed-service-request service=%v invokeID=%d from %s", serviceChoice, indication.InvokeID, indication.Source)
	if sh.CommunicationState() == bacnet.CommunicationDisable &&
		serviceChoice != bacnet.ConfirmedServiceChoiceDeviceCommunicationControl &&
		serviceChoice != bacnet.ConfirmedServiceChoiceReinitializeDevice {
		logger.Trace("communication disabled: request dropped")
		sh.applicationEntity.DropConfServRequest(indication.InvokeID, indication.Source)
		return
	}
	srv, ok := sh.confirmedServices[serviceChoice]
	if ok {
		srv.HandleConfServIndication(indication)
		return
	}
	logger.Trace("unhandled confirmed service: ", serviceChoice)
	if sendErr := sh.applicationEntity.SendRejectResponse(
		indication.InvokeID, indication.Source, bacnet.RejectReasonUnrecognizedService,
	); sendErr != nil {
		logger.Error("could not send reject: ", sendErr)
	}
}

func (sh *ServiceHandler) HandleConfServConfirm(
	indication *applicationlayer.APDUIndication,
	serviceChoice bacnet.BACnetConfirmedServiceChoice,
) {
	srv, ok := sh.confirmedServices[serviceChoice]
	if ok {
		if h, ok := srv.(ConfirmedServiceConfirmHandler); ok {
			h.HandleConfServConfirm(indication)
			return
		}
	}
	logger.Trace("confirmed service confirm not handled: ", serviceChoice)
}

func (sh *ServiceHandler) HandleUnconfServIndication(
	indication *applicationlayer.APDUIndication,
	serviceChoice bacnet.BACnetUnconfirmedServiceChoice,
) {
	logger.Tracef("recv unconfirmed-service-request service=%v from %s", serviceChoice, indication.Source)
	if sh.Offline() && ignoredWhileOffline(serviceChoice) {
		logger.Trace("offline: request ignored")
		return
	}
	if sh.CommunicationState() == bacnet.CommunicationDisable {
		logger.Trace("communication disabled: request ignored")
		return
	}
	srv, ok := sh.unconfirmedServices[serviceChoice]
	if ok {
		srv.HandleUnconfServIndication(indication)
		return
	}
	logger.Trace("unconfirmed service not handled: ", serviceChoice)
}

func (sh *ServiceHandler) HandleSegmentAckIndication(
	_ *applicationlayer.APDUIndication,
	_ bacnet.BACnetConfirmedServiceChoice,
) {
	// TODO: implement
}

func (sh *ServiceHandler) HandleRejectIndication(
	_ *applicationlayer.APDUIndication,
	_ bacnet.BACnetConfirmedServiceChoice,
) {
	// TODO: implement
}

func (sh *ServiceHandler) HandleAbortIndication(
	_ *applicationlayer.APDUIndication,
	_ bacnet.BACnetConfirmedServiceChoice,
	_ uint8,
) {
	// TODO: implement
}

// findDeviceForRequest decodes the first BACnetObjectIdentifier in the request bytes
// and returns the local device that owns the named object. If the bytes cannot
// be decoded or the object is not found, it returns the first device: the
// service then rejects the request or reports the unknown object.
func (sh *ServiceHandler) findDeviceForRequest(request []byte) *objectmodel.Device {
	var oid encoding.BACnetObjectIdentifier
	if _, err := oid.Unmarshal(request); err != nil {
		return sh.Device()
	}
	if obj := sh.db.GetObject(bacnet.ObjectType(oid.ObjType()), oid.Instance()); obj != nil {
		return obj.GetOwner()
	}
	return sh.Device()
}

// propertySource is satisfied by DeviceObject and any Object (AnalogInput, etc.).
type propertySource interface {
	GetProperty(bacnet.PropertyIdentifier) objectmodel.Property
	AllPropertyIdentifiers() []bacnet.PropertyIdentifier
}

// resolveObject finds the property source for the given object identifier across all registered devices.
func (sh *ServiceHandler) resolveObject(objType uint16, instance uint32) (propertySource, *objectmodel.Device) {
	if obj := sh.db.GetObject(bacnet.ObjectType(objType), instance); obj != nil {
		return obj, obj.GetOwner()
	}
	return nil, nil
}

// sendIAmForDevice broadcasts an IAm for the given local device.
func (sh *ServiceHandler) sendIAmForDevice(device *objectmodel.Device) error {
	devObj := device.DeviceObject()
	idProp := devObj.GetProperty(bacnet.ObjectIdentifier)
	if idProp == nil {
		return fmt.Errorf("device object has no ObjectIdentifier property")
	}
	oid, ok := idProp.GetValue().(*encoding.BACnetObjectIdentifier)
	if !ok {
		return fmt.Errorf("wrong type for ObjectIdentifier property")
	}
	maxApduProp := devObj.GetProperty(bacnet.MaxApduLengthAccepted)
	if maxApduProp == nil {
		return fmt.Errorf("device object has no MaxApduLengthAccepted property")
	}
	maxApduUnsigned, ok := maxApduProp.GetValue().(*encoding.Unsigned)
	if !ok {
		return fmt.Errorf("wrong type for MaxApduLengthAccepted property")
	}
	segProp := devObj.GetProperty(bacnet.SegmentationSupported)
	if segProp == nil {
		return fmt.Errorf("device object has no SegmentationSupported property")
	}
	segEnum, ok := segProp.GetValue().(*encoding.Enumerated)
	if !ok {
		return fmt.Errorf("wrong type for SegmentationSupported property")
	}
	vendorProp := devObj.GetProperty(bacnet.VendorIdentifier)
	if vendorProp == nil {
		return fmt.Errorf("device object has no VendorIdentifier property")
	}
	vendorUnsigned, ok := vendorProp.GetValue().(*encoding.Unsigned16)
	if !ok {
		return fmt.Errorf("wrong type for VendorIdentifier property")
	}
	iamReq := NewIAmRequest(
		oid.ObjType(), oid.Instance(),
		maxApduUnsigned.Value(), segEnum.Value(), vendorUnsigned.Value(),
	)
	data, err := iamReq.Marshal()
	if err != nil {
		return fmt.Errorf("could not marshal IAm request: %w", err)
	}
	dest := &bacnet.BACnetAddress{Network: bacnet.BroadcastDNET}
	return sh.announce(fmt.Sprintf("I-Am %d", oid.Instance()), func() error {
		return sh.applicationEntity.SendIAmRequest(dest, networklayer.NormalPriority, data)
	})
}

// SetAnnouncementScheduler makes the handler pass each I-Am and I-Have it
// sends, those answering Who-Is and Who-Has included, to schedule instead of
// sending it at once. schedule calls send when the message is to go out; key
// names the message (the same key for the same device, and object for an
// I-Have), so that schedule can drop a duplicate of a message still waiting.
// A gateway spaces out the announcements of its many devices this way
// (ASHRAE 135 H.2.2.2).
//
// send does nothing if, meanwhile, the handler has gone offline or
// DeviceCommunicationControl has disabled communication. A nil schedule
// sends at once again.
func (sh *ServiceHandler) SetAnnouncementScheduler(schedule func(key string, send func())) {
	sh.scheduleMu.Lock()
	defer sh.scheduleMu.Unlock()
	sh.schedule = schedule
}

// announce sends an I-Am or I-Have with send, through the scheduler if
// there is one. It returns the error of send, sent at once.
func (sh *ServiceHandler) announce(key string, send func() error) error {
	sh.scheduleMu.Lock()
	schedule := sh.schedule
	sh.scheduleMu.Unlock()
	if schedule == nil {
		return send()
	}
	schedule(key, func() {
		if sh.Offline() || sh.CommunicationState() == bacnet.CommunicationDisable {
			return
		}
		if err := send(); err != nil {
			logger.Error("could not send ", key, ": ", err)
		}
	})
	return nil
}

// SetCOVNotificationCallback registers a callback invoked when this stack
// receives a COV notification (confirmed or unconfirmed).
func (sh *ServiceHandler) SetCOVNotificationCallback(cb func(COVNotificationRequest)) {
	sh.covMu.Lock()
	sh.covNotifyCallback = cb
	sh.covMu.Unlock()
}

// FindDevice returns the remote device with the given instance, using the
// cache when possible or broadcasting WhoIs and waiting up to timeout.
func (sh *ServiceHandler) FindDevice(instance uint32, timeout time.Duration) (*objectmodel.RemoteDevice, error) {
	if dev := sh.db.GetRemoteDeviceByInstance(instance); dev != nil {
		return dev, nil
	}
	if err := sh.WhoIs(&instance, &instance); err != nil {
		return nil, err
	}
	time.Sleep(timeout)
	if dev := sh.db.GetRemoteDeviceByInstance(instance); dev != nil {
		return dev, nil
	}
	return nil, fmt.Errorf("device instance %d not found", instance)
}

// Device returns the first local device registered with this handler.
func (sh *ServiceHandler) Device() *objectmodel.Device {
	devices := sh.db.GetDevices()
	if len(devices) > 0 {
		return devices[0]
	}
	return nil
}

// AddDevice appends an additional local device to this service handler.
func (sh *ServiceHandler) AddDevice(device *objectmodel.Device) {
	if err := sh.db.AddDevice(device); err != nil {
		logger.Error("AddDevice: ", err)
	}
}

// AddObject registers obj with device in the object database.
func (sh *ServiceHandler) AddObject(device *objectmodel.Device, obj objectmodel.Object) error {
	return sh.db.AddObject(device, obj)
}

// WhoIs sends a WhoIs broadcast. Pass nil for both limits to query all devices.
func (sh *ServiceHandler) WhoIs(lowLimit, highLimit *uint32) error {
	if err := sh.mayInitiate(); err != nil {
		return err
	}
	req := NewWhoIsRequest(lowLimit, highLimit)
	data, err := req.Marshal()
	if err != nil {
		return fmt.Errorf("could not marshal WhoIs request: %w", err)
	}
	dest := &bacnet.BACnetAddress{Network: bacnet.BroadcastDNET}
	return sh.applicationEntity.SendWhoIsRequest(dest, networklayer.NormalPriority, data)
}

// IAmBroadcast sends an IAm broadcast for all local devices. It returns
// ErrCommunicationDisabled, and sends nothing, while DeviceCommunicationControl
// disables initiation, and ErrOffline while the handler is offline.
func (sh *ServiceHandler) IAmBroadcast() error {
	if sh.Offline() {
		return ErrOffline
	}
	if err := sh.mayInitiate(); err != nil {
		return err
	}
	for _, device := range sh.db.GetDevices() {
		if err := sh.sendIAmForDevice(device); err != nil {
			logger.Error("IAm broadcast failed: ", err)
		}
	}
	return nil
}

type ConfirmedService interface {
	GetDevice(serviceRequest []byte) *objectmodel.Device
	HandleConfServIndication(*applicationlayer.APDUIndication)
}

type UnconfirmedService interface {
	HandleUnconfServIndication(*applicationlayer.APDUIndication)
}

// ConfirmedServiceConfirmHandler is an optional extension of ConfirmedService
// for services that must observe when their outgoing request is acknowledged.
type ConfirmedServiceConfirmHandler interface {
	HandleConfServConfirm(*applicationlayer.APDUIndication)
}

// Helpers

// openingTag returns the byte for a context-class opening tag with the given tag number.
func openingTag(n byte) byte { return (n << 4) | 0x0E }

// closingTag returns the byte for a context-class closing tag with the given tag number.
func closingTag(n byte) byte { return (n << 4) | 0x0F }
