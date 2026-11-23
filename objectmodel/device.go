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

type DeviceObject struct {
	mu         sync.RWMutex
	owner      *Device
	properties map[bacnet.PropertyIdentifier]Property
}

func (o *DeviceObject) GetOwner() *Device {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.owner
}

func (o *DeviceObject) setOwner(d *Device) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.owner = d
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
	properties := make(map[bacnet.PropertyIdentifier]Property)

	properties[bacnet.ObjectIdentifier] = NewObjectIdentifierProperty(
		true, uint16(id>>22), uint32(id)&0x3fffff,
	)
	properties[bacnet.ObjectName] = NewCharacterStringProperty(false, objectName)
	properties[bacnet.ObjectTypeProp] = NewEnumeratedProperty(true, uint32(bacnet.BacnetDevice))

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

	propertyList := NewBACnetArrayProperty[*encoding.Enumerated](true)
	properties[bacnet.PropertyList] = propertyList

	propertyList.value.Set(
		encoding.NewEnumerated(uint32(bacnet.SystemStatus)),
		encoding.NewEnumerated(uint32(bacnet.VendorName)),
		encoding.NewEnumerated(uint32(bacnet.VendorIdentifier)),
		encoding.NewEnumerated(uint32(bacnet.ModelName)),
		encoding.NewEnumerated(uint32(bacnet.FirmwareRevision)),
		encoding.NewEnumerated(uint32(bacnet.ApplicationSoftwareVersion)),
		encoding.NewEnumerated(uint32(bacnet.ProtocolVersion)),
		encoding.NewEnumerated(uint32(bacnet.ProtocolRevision)),
		encoding.NewEnumerated(uint32(bacnet.ProtocolServicesSupported)),
		encoding.NewEnumerated(uint32(bacnet.ProtocolObjectTypesSupported)),
		encoding.NewEnumerated(uint32(bacnet.ObjectList)),
		encoding.NewEnumerated(uint32(bacnet.MaxApduLengthAccepted)),
		encoding.NewEnumerated(uint32(bacnet.SegmentationSupported)),
		encoding.NewEnumerated(uint32(bacnet.ApduTimeout)),
		encoding.NewEnumerated(uint32(bacnet.NumberOfApduRetries)),
		encoding.NewEnumerated(uint32(bacnet.DeviceAddressBinding)),
		encoding.NewEnumerated(uint32(bacnet.DatabaseRevision)),
		encoding.NewEnumerated(uint32(bacnet.MaxSegmentsAccepted)),
		encoding.NewEnumerated(uint32(bacnet.ApduSegmentTimeout)),
	)

	return &DeviceObject{
		properties: properties,
	}
}

// SetProperty adds or replaces a property on the DeviceObject.
// Useful for optional properties or test setup.
func (o *DeviceObject) SetProperty(id bacnet.PropertyIdentifier, p Property) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.properties[id] = p
}

func (o *DeviceObject) GetProperty(id bacnet.PropertyIdentifier) Property {
	o.mu.RLock()
	defer o.mu.RUnlock()
	p, ok := o.properties[id]
	if !ok {
		return nil
	}
	return p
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

// COVProperties returns nil because device objects do not publish COV notifications.
func (o *DeviceObject) COVProperties() []bacnet.PropertyIdentifier {
	return nil
}

// AllPropertyIdentifiers returns all property identifiers present on the device object.
func (o *DeviceObject) AllPropertyIdentifiers() []bacnet.PropertyIdentifier {
	o.mu.RLock()
	defer o.mu.RUnlock()
	ids := make([]bacnet.PropertyIdentifier, 0, len(o.properties))
	for id := range o.properties {
		ids = append(ids, id)
	}
	return ids
}
