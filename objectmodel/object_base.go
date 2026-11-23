package objectmodel

import (
	"fmt"
	"slices"
	"sync"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
)

// ObjectBase implements Object. Embed *ObjectBase to define an object type,
// in this package or in your own:
//
//	type Meter struct {
//		*objectmodel.ObjectBase
//	}
//
//	func NewMeter(instance uint32, name string) *Meter {
//		m := &Meter{ObjectBase: objectmodel.NewObjectBase(bacnet.Accumulator, instance, name)}
//		_ = m.SetProperty(bacnet.PresentValue, objectmodel.NewUnsignedFuncProperty(readMeter, nil))
//		return m
//	}
//
// Property_List is computed from the properties present, so it never needs to
// be maintained by hand. ObjectBase is safe for concurrent use.
type ObjectBase struct {
	mu            sync.RWMutex
	owner         *Device
	properties    map[bacnet.PropertyIdentifier]Property
	covProperties []bacnet.PropertyIdentifier
}

// NewObjectBase creates an object with the three required identification
// properties: Object_Identifier, Object_Name and Object_Type.
func NewObjectBase(objType bacnet.ObjectType, instance uint32, name string) *ObjectBase {
	return &ObjectBase{
		properties: map[bacnet.PropertyIdentifier]Property{
			bacnet.ObjectIdentifier: NewObjectIdentifierProperty(true, uint16(objType), instance),
			bacnet.ObjectName:       NewCharacterStringProperty(false, name),
			bacnet.ObjectTypeProp:   NewEnumeratedProperty(true, uint32(objType)),
		},
	}
}

// propertiesNotListed are the properties Property_List leaves out (ASHRAE 135, 12.1.1.4).
var propertiesNotListed = []bacnet.PropertyIdentifier{
	bacnet.ObjectIdentifier, bacnet.ObjectName, bacnet.ObjectTypeProp, bacnet.PropertyList,
}

func (o *ObjectBase) GetOwner() *Device {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.owner
}

func (o *ObjectBase) setOwner(d *Device) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.owner = d
}

// GetProperty returns the property, or nil if the object does not have it.
func (o *ObjectBase) GetProperty(id bacnet.PropertyIdentifier) Property {
	if id == bacnet.PropertyList {
		return o.propertyList()
	}
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.properties[id]
}

// SetProperty adds a property or replaces an existing one. The identification
// properties (Object_Identifier, Object_Type) and Property_List cannot be
// replaced.
func (o *ObjectBase) SetProperty(id bacnet.PropertyIdentifier, p Property) error {
	switch id {
	case bacnet.ObjectIdentifier, bacnet.ObjectTypeProp, bacnet.PropertyList:
		return fmt.Errorf("property %v cannot be replaced", id)
	}
	if p == nil {
		return fmt.Errorf("property %v: nil property", id)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.properties[id] = p
	return nil
}

// AllPropertyIdentifiers returns the identifiers of all the object's
// properties, Property_List included, in ascending order.
func (o *ObjectBase) AllPropertyIdentifiers() []bacnet.PropertyIdentifier {
	o.mu.RLock()
	ids := make([]bacnet.PropertyIdentifier, 0, len(o.properties)+1)
	for id := range o.properties {
		ids = append(ids, id)
	}
	o.mu.RUnlock()
	ids = append(ids, bacnet.PropertyList)
	slices.Sort(ids)
	return ids
}

// COVProperties returns the properties whose changes trigger COV
// notifications, or nil if the object does not support COV.
func (o *ObjectBase) COVProperties() []bacnet.PropertyIdentifier {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return slices.Clone(o.covProperties)
}

// SetCOVProperties sets the properties whose changes trigger COV notifications.
func (o *ObjectBase) SetCOVProperties(ids ...bacnet.PropertyIdentifier) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.covProperties = slices.Clone(ids)
}

// propertyList builds Property_List from the properties currently present.
func (o *ObjectBase) propertyList() Property {
	list := NewBACnetArrayProperty[*encoding.Enumerated](true)
	for _, id := range o.AllPropertyIdentifiers() {
		if !slices.Contains(propertiesNotListed, id) {
			list.value.Append(encoding.NewEnumerated(uint32(id)))
		}
	}
	return list
}
