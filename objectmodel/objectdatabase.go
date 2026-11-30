package objectmodel

import (
	"fmt"
	"slices"
	"sync"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
)

// ObjectModel is the interface for accessing local and remote devices.
type ObjectModel interface {
	AddDevice(device *Device) error
	AddObject(device *Device, obj Object) error
	GetDevices() []*Device
	FindDeviceByObjectID(objType bacnet.ObjectType, instance uint32) *Device
	GetObject(objType bacnet.ObjectType, instance uint32) Object
	AddRemoteDevice(device RemoteDevice)
	GetRemoteDevice(addr *bacnet.BACnetAddress) *RemoteDevice
	GetRemoteDeviceByInstance(instance uint32) *RemoteDevice
	GetAllRemoteDevices() []*RemoteDevice
}

// ObjectDatabase is the central object model for a BACnet stack.
// It holds local devices and delegates remote-device lookups to a RemoteDeviceCache.
//
// It is safe for concurrent use: devices and objects can be added while the
// stack is serving requests.
type ObjectDatabase struct {
	mu           sync.RWMutex
	devices      []*Device
	objectsByKey map[uint32]Object // global index: object identifier uint32 → Object
	remoteCache  *RemoteDeviceCache
	// services are the services marked with MarkServiceSupported.
	services []bacnet.BACnetServicesSupported
	sink     EventSink
	// covSubscriptions are the entries of Active_COV_Subscriptions, set with
	// SetCOVSubscriptions.
	covSubscriptions func(d *Device) []COVSubscription
}

// compile-time check
var _ ObjectModel = (*ObjectDatabase)(nil)

// NewObjectDatabase creates a new ObjectDatabase backed by the given RemoteDeviceCache.
func NewObjectDatabase(remoteCache *RemoteDeviceCache) *ObjectDatabase {
	return &ObjectDatabase{
		devices:      make([]*Device, 0),
		objectsByKey: make(map[uint32]Object),
		remoteCache:  remoteCache,
	}
}

// AddObject registers obj with device in this database.
// Returns an error if an object with the same (type, instance) is already registered
// on any device in this database.
func (db *ObjectDatabase) AddObject(device *Device, obj Object) error {
	p := obj.GetProperty(bacnet.ObjectIdentifier)
	if p == nil {
		return fmt.Errorf("object has no ObjectIdentifier property")
	}
	id, ok := p.GetValue().(*encoding.BACnetObjectIdentifier)
	if !ok {
		return fmt.Errorf("ObjectIdentifier property has wrong type")
	}
	key := uint32(id.ObjType())<<22 | id.Instance()&0x3fffff
	db.mu.Lock()
	if _, exists := db.objectsByKey[key]; exists {
		db.mu.Unlock()
		return fmt.Errorf("object %d:%d already registered in database", id.ObjType(), id.Instance())
	}
	if err := device.addNamedObject(obj); err != nil {
		db.mu.Unlock()
		return err
	}
	db.objectsByKey[key] = obj
	db.mu.Unlock()
	device.databaseChanged()
	return nil
}

// RemoveObject removes the object with the given type and instance from the
// database and from its device's Object_List. Device objects cannot be
// removed this way.
func (db *ObjectDatabase) RemoveObject(objType bacnet.ObjectType, instance uint32) error {
	if objType == bacnet.BacnetDevice {
		return fmt.Errorf("device object %d cannot be removed", instance)
	}
	key := uint32(objType)<<22 | instance&0x3fffff
	db.mu.Lock()
	obj, ok := db.objectsByKey[key]
	if !ok {
		db.mu.Unlock()
		return fmt.Errorf("object %d:%d not in database", objType, instance)
	}
	owner := obj.GetOwner()
	if owner != nil {
		owner.removeObject(obj)
	}
	delete(db.objectsByKey, key)
	db.mu.Unlock()
	owner.databaseChanged()
	return nil
}

// AddDevice registers a local device, with the objects it already holds:
// a device can be given its objects before joining a database, or move from
// one database to another. Returns an error, and registers nothing, if the
// device object or one of its objects is already registered.
func (db *ObjectDatabase) AddDevice(device *Device) error {
	devObj := device.DeviceObject()
	if devObj == nil {
		return fmt.Errorf("device has no DeviceObject")
	}
	idProp := devObj.GetProperty(bacnet.ObjectIdentifier)
	if idProp == nil {
		return fmt.Errorf("DeviceObject has no ObjectIdentifier property")
	}
	oid, ok := idProp.GetValue().(*encoding.BACnetObjectIdentifier)
	if !ok {
		return fmt.Errorf("ObjectIdentifier property has wrong type")
	}
	key := uint32(oid.ObjType())<<22 | oid.Instance()&0x3fffff
	objects := device.Objects()
	keys := make(map[uint32]Object, len(objects))
	for _, obj := range objects {
		id := objectID(obj)
		if id == nil {
			return fmt.Errorf("object of device %d has no ObjectIdentifier property", oid.Instance())
		}
		k := uint32(id.ObjType())<<22 | id.Instance()&0x3fffff
		if _, dup := keys[k]; dup || k == key {
			return fmt.Errorf("device %d holds object %d:%d twice", oid.Instance(), id.ObjType(), id.Instance())
		}
		keys[k] = obj
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	if _, exists := db.objectsByKey[key]; exists {
		return fmt.Errorf("device with object identifier %d:%d already registered", oid.ObjType(), oid.Instance())
	}
	for k := range keys {
		if _, exists := db.objectsByKey[k]; exists {
			return fmt.Errorf("object %d:%d of device %d already registered in database", k>>22, k&0x3fffff, oid.Instance())
		}
	}
	devObj.setOwner(device)
	db.objectsByKey[key] = devObj
	for k, obj := range keys {
		obj.setOwner(device)
		db.objectsByKey[k] = obj
	}
	db.devices = append(db.devices, device)
	for _, s := range db.services {
		devObj.markServiceSupported(s)
	}
	if db.sink != nil {
		go device.setEventSink(db.sink)
	}
	if db.covSubscriptions != nil {
		device.setCOVSubscriptions(db.covSubscriptions)
	}
	return nil
}

// SetEventSink sets the receiver of the event notifications of the
// database's devices, present and future. The service layer sets it.
func (db *ObjectDatabase) SetEventSink(s EventSink) {
	db.mu.Lock()
	db.sink = s
	devices := slices.Clone(db.devices)
	db.mu.Unlock()
	for _, d := range devices {
		d.setEventSink(s)
	}
}

// MarkServiceSupported sets the bit of s in Protocol_Services_Supported of
// every device of the database, present and future. The service layer calls
// it for each service it executes, so that the property always lists them;
// bits given to NewDeviceObject are kept.
func (db *ObjectDatabase) MarkServiceSupported(s bacnet.BACnetServicesSupported) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if !slices.Contains(db.services, s) {
		db.services = append(db.services, s)
	}
	for _, d := range db.devices {
		d.DeviceObject().markServiceSupported(s)
	}
}

// GetDevices returns a snapshot of the registered local devices.
func (db *ObjectDatabase) GetDevices() []*Device {
	db.mu.RLock()
	defer db.mu.RUnlock()
	return slices.Clone(db.devices)
}

// FindDeviceByObjectID returns the local device whose DeviceObject has the given type and instance.
func (db *ObjectDatabase) FindDeviceByObjectID(objType bacnet.ObjectType, instance uint32) *Device {
	key := uint32(objType)<<22 | instance&0x3fffff
	db.mu.RLock()
	obj, ok := db.objectsByKey[key]
	db.mu.RUnlock()
	if ok {
		return obj.GetOwner()
	}
	return nil
}

// GetObject returns the object matching the given type and instance, or nil.
func (db *ObjectDatabase) GetObject(objType bacnet.ObjectType, instance uint32) Object {
	db.mu.RLock()
	defer db.mu.RUnlock()
	return db.objectsByKey[uint32(objType)<<22|instance&0x3fffff]
}

// AddRemoteDevice adds or updates a remote device in the cache.
func (db *ObjectDatabase) AddRemoteDevice(device RemoteDevice) {
	db.remoteCache.Add(device)
}

// GetRemoteDevice returns the remote device at the given address, or nil.
func (db *ObjectDatabase) GetRemoteDevice(addr *bacnet.BACnetAddress) *RemoteDevice {
	return db.remoteCache.Get(addr)
}

// GetRemoteDeviceByInstance returns the first remote device with the given instance number, or nil.
func (db *ObjectDatabase) GetRemoteDeviceByInstance(instance uint32) *RemoteDevice {
	return db.remoteCache.GetByInstance(instance)
}

// GetAllRemoteDevices returns a snapshot of all known remote devices.
func (db *ObjectDatabase) GetAllRemoteDevices() []*RemoteDevice {
	return db.remoteCache.GetAll()
}
