package objectmodel

import (
	"sync"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
)

type Device struct {
	mu           sync.RWMutex
	deviceObject *DeviceObject
	objects      []Object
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

// addObject registers a non-device object with this device and appends its
// identifier to the device object's ObjectList property.
// Duplicate checking is the caller's responsibility (done in ObjectDatabase.AddObject).
func (d *Device) addObject(obj Object) {
	obj.setOwner(d)
	d.mu.Lock()
	d.objects = append(d.objects, obj)
	d.mu.Unlock()
	if p := obj.GetProperty(bacnet.ObjectIdentifier); p != nil {
		if id, ok := p.GetValue().(*encoding.BACnetObjectIdentifier); ok {
			d.deviceObject.appendToObjectList(id)
		}
	}
}

// GetObject returns the first object matching the given type and instance, or nil.
func (d *Device) GetObject(objType bacnet.ObjectType, instance uint32) Object {
	d.mu.RLock()
	defer d.mu.RUnlock()
	for _, obj := range d.objects {
		p := obj.GetProperty(bacnet.ObjectIdentifier)
		if p == nil {
			continue
		}
		id, ok := p.GetValue().(*encoding.BACnetObjectIdentifier)
		if !ok {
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
