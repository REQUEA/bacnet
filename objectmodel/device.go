package objectmodel

import (
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
)

type Device struct {
	mu           sync.RWMutex
	deviceObject *DeviceObject
	objects      []Object
	revision     revisionState
	// namesMu serializes the checks and changes of object names, so that
	// two objects cannot take the same name at the same time.
	namesMu sync.Mutex
	sink    EventSink
}

// eventSink returns the receiver of the device's event notifications.
func (d *Device) eventSink() EventSink {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.sink
}

// setEventSink sets the receiver of the event notifications, and evaluates
// the objects with intrinsic reporting, whose transitions are notified from
// now on.
func (d *Device) setEventSink(s EventSink) {
	d.mu.Lock()
	d.sink = s
	d.mu.Unlock()
	d.evaluateEvents()
}

// evaluateEvents evaluates the event algorithms of the device's objects.
func (d *Device) evaluateEvents() {
	for _, obj := range d.Objects() {
		if r := obj.base().reporter(); r != nil {
			r.evaluate()
		}
	}
}

func NewDevice(deviceObject *DeviceObject) *Device {
	return &Device{
		deviceObject: deviceObject,
		objects:      make([]Object, 0),
	}
}

func (d *Device) DeviceObject() *DeviceObject {
	return d.deviceObject
}

// addObject registers a non-device object with this device, appends its
// identifier to the device object's Object_List and marks its type in
// Protocol_Object_Types_Supported.
// Duplicate checking is the caller's responsibility (done in ObjectDatabase.AddObject).
func (d *Device) addObject(obj Object) {
	obj.setOwner(d)
	d.mu.Lock()
	d.objects = append(d.objects, obj)
	d.mu.Unlock()
	if id := objectID(obj); id != nil {
		d.deviceObject.appendToObjectList(id)
		d.deviceObject.markObjectTypeSupported(bacnet.ObjectType(id.ObjType()))
	}
	if r := obj.base().reporter(); r != nil {
		r.evaluate() // its notification class and recipients may be known now
	}
}

// ErrDuplicateName is the error returned when an object would get the name
// of another object of the same device. Object names are unique within a
// device (ASHRAE 135, 12.1.1.2). Clients writing such a name get
// PropertyError/DuplicateName.
var ErrDuplicateName = NewAccessError(bacnet.PropertyError, bacnet.DuplicateName, nil)

// nameTaken reports whether an object of the device other than except,
// device object included, is named name. d.namesMu must be held.
func (d *Device) nameTaken(name string, except *ObjectBase) bool {
	if d.deviceObject.ObjectBase != except && nameOf(d.deviceObject.GetProperty(bacnet.ObjectName)) == name {
		return true
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	for _, obj := range d.objects {
		if obj.base() != except && nameOf(obj.GetProperty(bacnet.ObjectName)) == name {
			return true
		}
	}
	return false
}

// renaming calls set, which gives obj the name name, unless another object
// of the device has it. A nil device (an object not in a device yet) accepts
// any name.
func (d *Device) renaming(obj *ObjectBase, name string, set func() error) error {
	if d == nil {
		return set()
	}
	d.namesMu.Lock()
	defer d.namesMu.Unlock()
	if d.nameTaken(name, obj) {
		return fmt.Errorf("object name %q: %w", name, ErrDuplicateName)
	}
	return set()
}

// addNamedObject adds obj like addObject, unless its name is taken.
func (d *Device) addNamedObject(obj Object) error {
	d.namesMu.Lock()
	defer d.namesMu.Unlock()
	if name := nameOf(obj.GetProperty(bacnet.ObjectName)); d.nameTaken(name, obj.base()) {
		return fmt.Errorf("object name %q: %w", name, ErrDuplicateName)
	}
	d.addObject(obj)
	return nil
}

// removeObject removes obj from this device and from Object_List.
func (d *Device) removeObject(obj Object) {
	d.mu.Lock()
	d.objects = slices.DeleteFunc(d.objects, func(o Object) bool { return o == obj })
	d.mu.Unlock()
	obj.setOwner(nil)
	if id := objectID(obj); id != nil {
		d.deviceObject.removeFromObjectList(id)
	}
}

// Objects returns the device's objects, the device object excluded, in the
// order they were added.
func (d *Device) Objects() []Object {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return slices.Clone(d.objects)
}

// writeFlusher is a property that can keep client writes for later: a
// FuncProperty with WithWriteBehind.
type writeFlusher interface {
	flushWrite() error
}

// FlushWrites passes the pending client writes of the device's objects to
// their setters (FuncProperty.WithWriteBehind and Flush), for example when
// the sleeping field device the device represents wakes up. It returns the
// errors of the setters, joined; the writes that failed to reach the field
// device stay pending.
func (d *Device) FlushWrites() error {
	var errs []error
	for _, obj := range d.Objects() {
		for _, id := range obj.AllPropertyIdentifiers() {
			if f, ok := obj.GetProperty(id).(writeFlusher); ok {
				if err := f.flushWrite(); err != nil {
					errs = append(errs, fmt.Errorf("%v %v: %w", objectID(obj), id, err))
				}
			}
		}
	}
	return errors.Join(errs...)
}

// objectID returns the Object_Identifier of obj, or nil if it has none.
func objectID(obj Object) *encoding.BACnetObjectIdentifier {
	p := obj.GetProperty(bacnet.ObjectIdentifier)
	if p == nil {
		return nil
	}
	id, _ := p.GetValue().(*encoding.BACnetObjectIdentifier)
	return id
}

// ObjectByName returns the object of the device, device object included,
// whose Object_Name is name, or nil.
func (d *Device) ObjectByName(name string) Object {
	if nameOf(d.deviceObject.GetProperty(bacnet.ObjectName)) == name {
		return d.deviceObject
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	for _, obj := range d.objects {
		if nameOf(obj.GetProperty(bacnet.ObjectName)) == name {
			return obj
		}
	}
	return nil
}

// GetObject returns the first object matching the given type and instance, or nil.
func (d *Device) GetObject(objType bacnet.ObjectType, instance uint32) Object {
	d.mu.RLock()
	defer d.mu.RUnlock()
	for _, obj := range d.objects {
		id := objectID(obj)
		if id == nil {
			continue
		}
		if id.ObjType() == uint16(objType) && id.Instance() == instance {
			return obj
		}
	}
	return nil
}

// DeviceObject is the Device object of a local device. Like any other object
// it is built on ObjectBase: optional properties can be added with
// SetProperty, and Property_List follows them.
type DeviceObject struct {
	*ObjectBase
}

func NewDeviceObject(
	id bacnet.BACnetObjectIdentifier,
	objectName string,
	deviceStatus bacnet.BACnetDeviceStatus,
	vendorName string,
	vendorID uint16,
	modelName string,
	firmwareRevision string,
	applicationSoftwareVersion string,
	servicesSupported []bacnet.BACnetServicesSupported,
	objectTypesSupported []bacnet.BACnetObjectTypesSupported,
	maxApduLenAccepted uint,
	segmentationSupported bacnet.SegmentationSupport,
	apduTimeout uint,
	numberOfApduRetries uint,
	databaseRevision uint,
	maxSegmentsAccepted uint,
) *DeviceObject {
	o := &DeviceObject{ObjectBase: NewObjectBase(bacnet.BacnetDevice, uint32(id)&0x3fffff, objectName)}
	properties := o.properties

	properties[bacnet.SystemStatus] = NewEnumeratedProperty(false, uint32(deviceStatus))
	properties[bacnet.VendorName] = NewCharacterStringProperty(false, vendorName)
	properties[bacnet.VendorIdentifier] = NewUnsigned16Property(true, vendorID)
	properties[bacnet.ModelName] = NewCharacterStringProperty(true, modelName)
	properties[bacnet.FirmwareRevision] = NewCharacterStringProperty(false, firmwareRevision)
	properties[bacnet.ApplicationSoftwareVersion] = NewCharacterStringProperty(true, applicationSoftwareVersion)
	properties[bacnet.ProtocolVersion] = NewUnsignedProperty(true, ProtocolVersion)
	properties[bacnet.ProtocolRevision] = NewUnsignedProperty(true, ProtocolRevision)
	properties[bacnet.ProtocolServicesSupported] = NewServiceSupportedProperty(true, servicesSupported...)
	properties[bacnet.ProtocolObjectTypesSupported] = NewObjectTypesSupportedProperty(true, objectTypesSupported...)
	objectList := NewBACnetArrayProperty[*encoding.BACnetObjectIdentifier](true)
	selfID := &encoding.BACnetObjectIdentifier{}
	selfID.SetFromValues(uint16(id>>22), uint32(id)&0x3fffff)
	objectList.value.Append(selfID)
	properties[bacnet.ObjectList] = objectList
	properties[bacnet.MaxApduLengthAccepted] = NewUnsignedProperty(true, maxApduLenAccepted)
	properties[bacnet.SegmentationSupported] = NewEnumeratedProperty(true, uint32(segmentationSupported))
	properties[bacnet.ApduTimeout] = NewUnsignedProperty(true, apduTimeout)
	properties[bacnet.NumberOfApduRetries] = NewUnsignedProperty(true, numberOfApduRetries)
	properties[bacnet.DeviceAddressBinding] = NewBACnetListProperty[bacnet.BACnetAddresBinding](true)
	properties[bacnet.DatabaseRevision] = NewUnsignedProperty(true, databaseRevision)
	if segmentationSupported == bacnet.SegmentationSupportNone ||
		segmentationSupported == bacnet.SegmentationSupportTransmit {
		properties[bacnet.MaxSegmentsAccepted] = NewUnsignedProperty(true, 1)
	} else {
		properties[bacnet.MaxSegmentsAccepted] = NewUnsignedProperty(true, maxSegmentsAccepted)
	}
	properties[bacnet.ApduSegmentTimeout] = NewUnsignedProperty(false, 5000)
	properties[bacnet.LocalDate], properties[bacnet.LocalTime] = clockProperties()
	o.markObjectTypeSupported(bacnet.BacnetDevice)

	return o
}

// appendToObjectList adds id to Object_List. The list is replaced by an
// extended copy, so a concurrent read sees either the old or the new list.
func (o *DeviceObject) appendToObjectList(id *encoding.BACnetObjectIdentifier) {
	if p, ok := o.GetProperty(bacnet.ObjectList).(*BACnetArrayProperty[*encoding.BACnetObjectIdentifier]); ok {
		p.update(func(old *encoding.BACnetArray[*encoding.BACnetObjectIdentifier]) *encoding.BACnetArray[*encoding.BACnetObjectIdentifier] {
			return old.Appended(id)
		})
	}
}

// removeFromObjectList removes id from Object_List, replacing the list by a
// copy like appendToObjectList.
func (o *DeviceObject) removeFromObjectList(id *encoding.BACnetObjectIdentifier) {
	if p, ok := o.GetProperty(bacnet.ObjectList).(*BACnetArrayProperty[*encoding.BACnetObjectIdentifier]); ok {
		p.update(func(old *encoding.BACnetArray[*encoding.BACnetObjectIdentifier]) *encoding.BACnetArray[*encoding.BACnetObjectIdentifier] {
			return old.Filtered(func(e *encoding.BACnetObjectIdentifier) bool {
				return e.ObjType() != id.ObjType() || e.Instance() != id.Instance()
			})
		})
	}
}

// markObjectTypeSupported sets the bit of t in Protocol_Object_Types_Supported,
// so that the types of the objects the device holds are always listed.
// Proprietary types, beyond the bit string, are left out.
func (o *DeviceObject) markObjectTypeSupported(t bacnet.ObjectType) {
	o.setSupportedBit(bacnet.ProtocolObjectTypesSupported, uint(t))
}

// markServiceSupported sets the bit of s in Protocol_Services_Supported.
func (o *DeviceObject) markServiceSupported(s bacnet.BACnetServicesSupported) {
	o.setSupportedBit(bacnet.ProtocolServicesSupported, uint(s))
}

// setSupportedBit sets a bit of the bit string property id, replacing it by
// an updated copy. Bits beyond the bit string are left out.
func (o *DeviceObject) setSupportedBit(id bacnet.PropertyIdentifier, bit uint) {
	p, ok := o.GetProperty(id).(*BitStringProperty)
	if !ok {
		return
	}
	p.update(func(old *encoding.BitString) *encoding.BitString {
		if bit >= old.Len() || old.GetBit(bit) {
			return old
		}
		updated := encoding.NewBitStringLen(old.Len())
		for b := range old.Len() {
			if old.GetBit(b) {
				updated.SetBit(b)
			}
		}
		return updated.SetBit(bit)
	})
}
