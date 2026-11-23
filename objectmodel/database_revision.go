package objectmodel

import (
	"sync"
	"sync/atomic"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
)

// revisionState is the Database_Revision bookkeeping of a Device.
type revisionState struct {
	tracking atomic.Bool
	mu       sync.Mutex // serializes increments and guards handler
	handler  func(revision uint64)
}

// EnableDatabaseRevisionTracking makes the device increase its
// Database_Revision on each change of its database: an object added or
// removed, or an Object_Name changed. Call it once the device is set up and
// in service; changes made before are part of the initial database and are
// not counted. The gateway package calls it when the device announces itself.
func (d *Device) EnableDatabaseRevisionTracking() {
	d.revision.tracking.Store(true)
}

// SetDatabaseRevisionHandler registers f, called with the new value after
// each increase of Database_Revision. Use it to save the revision: it must
// never go back, so a device restarted with a database that may differ must
// be created with at least the last saved value, plus one if the database
// changed while the device was stopped.
//
// f is called without any lock of the object model held, so it may read the
// device. Calls can overlap when changes are made concurrently: keep the
// largest value.
func (d *Device) SetDatabaseRevisionHandler(f func(revision uint64)) {
	d.revision.mu.Lock()
	defer d.revision.mu.Unlock()
	d.revision.handler = f
}

// DatabaseRevision returns the current value of Database_Revision.
func (d *Device) DatabaseRevision() uint64 {
	if p, ok := d.deviceObject.GetProperty(bacnet.DatabaseRevision).(*UnsignedProperty); ok {
		p.mu.RLock()
		defer p.mu.RUnlock()
		return p.value.Value()
	}
	return 0
}

// databaseChanged increases Database_Revision if tracking is enabled. It must
// be called without the object database lock held, since it calls the
// handler.
func (d *Device) databaseChanged() {
	if d == nil || !d.revision.tracking.Load() {
		return
	}
	p, ok := d.deviceObject.GetProperty(bacnet.DatabaseRevision).(*UnsignedProperty)
	if !ok {
		return
	}
	var revision uint64
	d.revision.mu.Lock()
	p.update(func(old *encoding.Unsigned) *encoding.Unsigned {
		revision = old.Value() + 1
		v := &encoding.Unsigned{}
		v.SetValue(revision)
		return v
	})
	handler := d.revision.handler
	d.revision.mu.Unlock()
	if handler != nil {
		handler(revision)
	}
}

// objectNameProperty is the Object_Name of an ObjectBase: a character string
// whose changes increase the owner device's Database_Revision.
type objectNameProperty struct {
	*CharacterStringProperty
	obj *ObjectBase
}

func (p *objectNameProperty) SetValue(v any) error {
	cs, ok := v.(*encoding.CharacterString)
	if !ok {
		return p.CharacterStringProperty.SetValue(v) // reports the error
	}
	return p.rename(cs.Value(), func() error { return p.CharacterStringProperty.SetValue(v) })
}

func (p *objectNameProperty) UnmarshalValue(data []byte) error {
	var cs encoding.CharacterString
	if _, err := cs.Unmarshal(data); err != nil {
		return p.CharacterStringProperty.UnmarshalValue(data) // reports the error
	}
	return p.rename(cs.Value(), func() error { return p.CharacterStringProperty.UnmarshalValue(data) })
}

// rename applies a change of name with set, if no other object of the device
// has that name, and counts it in Database_Revision.
func (p *objectNameProperty) rename(name string, set func() error) error {
	owner := p.obj.GetOwner()
	old := nameOf(p.CharacterStringProperty)
	if err := owner.renaming(p.obj, name, set); err != nil {
		return err
	}
	if name != old {
		owner.databaseChanged()
	}
	return nil
}

// nameOf returns the string value of a property, or "" if it is not a
// character string.
func nameOf(p Property) string {
	if p == nil {
		return ""
	}
	if cs, ok := p.GetValue().(*encoding.CharacterString); ok {
		return cs.Value()
	}
	return ""
}
