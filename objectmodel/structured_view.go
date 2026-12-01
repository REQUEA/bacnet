package objectmodel

import (
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
)

// Subordinate is one member of a Structured View: an object of the view's
// device or of another device, with its annotation and node type.
type Subordinate struct {
	// Device is the device that holds the object, 0 for the device of the
	// Structured View.
	Device bacnet.BACnetObjectIdentifier
	// Object is the member. A Structured View as member makes a level of the
	// hierarchy.
	Object bacnet.BACnetObjectIdentifier
	// Annotation describes the member (Subordinate_Annotations).
	Annotation string
	// NodeType classifies the member (Subordinate_Node_Types); unknown, the
	// default, leaves the member's own Node_Type, if it has one, in force.
	NodeType bacnet.NodeTypeValue
}

// SubordinateOf returns obj, an object of the view's device, as a member of a
// Structured View.
func SubordinateOf(obj Object, annotation string) Subordinate {
	var id bacnet.BACnetObjectIdentifier
	if oid := objectID(obj); oid != nil {
		id = bacnet.BACnetObjectIdentifier(uint32(oid.ObjType())<<22 | oid.Instance())
	}
	return Subordinate{Object: id, Annotation: annotation}
}

// StructuredViewObject implements the BACnet Structured View object type
// (ASHRAE 135, 12.29): a container of references to other objects, Structured
// Views included, that organizes them in a hierarchy, by building, floor or
// equipment for example. A gateway that maps the data of many non-BACnet
// devices into its own device uses it to keep their relationships visible
// (H.2.3.1).
//
// The members are set by the application (SetSubordinates); clients read
// them but do not write them. Subordinate_List, Subordinate_Annotations and
// Subordinate_Node_Types always have the same size.
type StructuredViewObject struct {
	*ObjectBase

	mu           sync.Mutex
	subordinates []Subordinate
}

// NewStructuredViewObject creates a Structured View classified as nodeType,
// holding subordinates.
func NewStructuredViewObject(
	instanceID uint32,
	name string,
	nodeType bacnet.NodeTypeValue,
	subordinates ...Subordinate,
) (*StructuredViewObject, error) {
	sv := &StructuredViewObject{ObjectBase: NewObjectBase(bacnet.StructuredView, instanceID, name)}
	sv.properties[bacnet.NodeType] = NewEnumeratedProperty(true, uint32(nodeType))
	if err := sv.SetSubordinates(subordinates...); err != nil {
		return nil, err
	}
	return sv, nil
}

// SetNodeSubtype sets Node_Subtype, a short description of what the view
// represents, adding the property if needed.
func (sv *StructuredViewObject) SetNodeSubtype(subtype string) {
	_ = sv.SetProperty(bacnet.NodeSubtype, NewCharacterStringProperty(true, subtype))
}

// Subordinates returns the members of the view.
func (sv *StructuredViewObject) Subordinates() []Subordinate {
	sv.mu.Lock()
	defer sv.mu.Unlock()
	return slices.Clone(sv.subordinates)
}

// SetSubordinates replaces the members of the view. A member's Device, if
// not 0, must be a device object identifier.
func (sv *StructuredViewObject) SetSubordinates(subordinates ...Subordinate) error {
	list := NewBACnetArrayProperty[*deviceObjectReference](true)
	annotations := NewBACnetArrayProperty[*encoding.CharacterString](true)
	nodeTypes := NewBACnetArrayProperty[*encoding.Enumerated](true)
	for i, s := range subordinates {
		if s.Device != 0 && bacnet.ObjectType(uint32(s.Device)>>22) != bacnet.BacnetDevice {
			return fmt.Errorf("subordinate %d: %w", i+1, errNotADevice)
		}
		list.value.Append(&deviceObjectReference{device: s.Device, object: s.Object})
		annotations.value.Append(encoding.NewCharacterString(s.Annotation))
		nodeTypes.value.Append(encoding.NewEnumerated(uint32(s.NodeType)))
	}
	sv.mu.Lock()
	defer sv.mu.Unlock()
	sv.subordinates = slices.Clone(subordinates)
	sv.ObjectBase.mu.Lock()
	defer sv.ObjectBase.mu.Unlock()
	sv.properties[bacnet.SubordinateList] = list
	sv.properties[bacnet.SubordinateAnnotations] = annotations
	sv.properties[bacnet.SubordinateNodeTypes] = nodeTypes
	return nil
}

var errNotADevice = errors.New("device is not a device object identifier")

// deviceObjectReference is a BACnetDeviceObjectReference: device-identifier
// [0], absent for an object of the local device, and object-identifier [1].
type deviceObjectReference struct {
	device bacnet.BACnetObjectIdentifier // 0: absent
	object bacnet.BACnetObjectIdentifier
}

func (r *deviceObjectReference) MarshalPrimitive() ([]byte, error) {
	var b []byte
	if r.device != 0 {
		dev, err := objectIdentifier(r.device).MarshalTagged(0)
		if err != nil {
			return nil, err
		}
		b = dev
	}
	obj, err := objectIdentifier(r.object).MarshalTagged(1)
	if err != nil {
		return nil, err
	}
	return append(b, obj...), nil
}

// Unmarshal is not needed: Subordinate_List is not written by clients.
func (r *deviceObjectReference) Unmarshal(buf []byte) ([]byte, error) {
	return buf, errors.New("BACnetDeviceObjectReference cannot be decoded")
}

func objectIdentifier(id bacnet.BACnetObjectIdentifier) *encoding.BACnetObjectIdentifier {
	oid := &encoding.BACnetObjectIdentifier{}
	oid.SetFromValues(uint16(uint32(id)>>22), uint32(id)&0x3fffff)
	return oid
}
