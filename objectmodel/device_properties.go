package objectmodel

import (
	"errors"
	"fmt"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
)

// computedProperty is a read-only property whose value is encoded on each
// read.
type computedProperty struct {
	marshal func() ([]byte, error)
}

func (p *computedProperty) GetValue() any {
	b, _ := p.marshal()
	return b
}
func (p *computedProperty) SetValue(any) error            { return errors.New("read-only") }
func (p *computedProperty) IsWritable() bool              { return false }
func (p *computedProperty) MarshalValue() ([]byte, error) { return p.marshal() }
func (p *computedProperty) UnmarshalValue([]byte) error {
	return NewAccessError(bacnet.PropertyError, bacnet.WriteAccessDenied, nil)
}

// clockProperties returns Local_Date and Local_Time, the date and time of the
// clock of the host (12.11.23, 12.11.24).
func clockProperties() (date, tod Property) {
	now := func() []byte {
		dt := encoding.NewBACnetDateTime(time.Now())
		b, _ := dt.MarshalPrimitive() // date then time, 5 octets each
		return b
	}
	date = &computedProperty{func() ([]byte, error) { return now()[:5], nil }}
	tod = &computedProperty{func() ([]byte, error) { return now()[5:], nil }}
	return date, tod
}

// SetDeviceUUID sets Device_UUID (12.11.69), required in a device with a
// BACnet/SC network port. It is the UUID the device uses in BACnet/SC
// connections.
func (o *DeviceObject) SetDeviceUUID(uuid [16]byte) {
	_ = o.SetProperty(bacnet.DeviceUUID, NewOctetStringProperty(true, uuid[:]))
}

// COVSubscription is an entry of Active_COV_Subscriptions (12.11.39,
// BACnetCOVSubscription).
type COVSubscription struct {
	Subscriber bacnet.BACnetAddress
	ProcessID  uint32
	ObjectType bacnet.ObjectType
	Instance   uint32
	Property   bacnet.PropertyIdentifier
	ArrayIndex *uint
	Confirmed  bool
	// TimeRemaining is in seconds, 0 for a subscription without lifetime.
	TimeRemaining uint32
	// COVIncrement is the increment in use, nil for a property that is not
	// numeric.
	COVIncrement *float32
}

// SetCOVSubscriptions gives the Device objects of the database, present and
// future, the Active_COV_Subscriptions property, whose entries for device d
// are subscriptions(d). The service layer sets it when it executes
// SubscribeCOV.
func (db *ObjectDatabase) SetCOVSubscriptions(subscriptions func(d *Device) []COVSubscription) {
	db.mu.Lock()
	db.covSubscriptions = subscriptions
	devices := append([]*Device(nil), db.devices...)
	db.mu.Unlock()
	for _, d := range devices {
		d.setCOVSubscriptions(subscriptions)
	}
}

func (d *Device) setCOVSubscriptions(subscriptions func(d *Device) []COVSubscription) {
	_ = d.deviceObject.SetProperty(bacnet.ActiveCovSubscriptions, &computedProperty{func() ([]byte, error) {
		var out []byte
		for _, s := range subscriptions(d) {
			b, err := marshalCOVSubscription(&s)
			if err != nil {
				return nil, err
			}
			out = append(out, b...)
		}
		return out, nil
	}})
}

func marshalCOVSubscription(s *COVSubscription) ([]byte, error) {
	// recipient [0] BACnetRecipientProcess: recipient [0] BACnetRecipient
	// (address [1]), process-identifier [1].
	network := &encoding.Unsigned16{}
	network.SetValue(uint16(s.Subscriber.Network))
	n, _ := network.MarshalPrimitive()
	var mac []byte
	if s.Subscriber.Mac != nil {
		mac = s.Subscriber.Mac.GetBytes()
	}
	m, _ := encoding.NewOctetString(mac).MarshalPrimitive()
	pid := &encoding.Unsigned32{}
	pid.SetValue(s.ProcessID)
	p, err := pid.MarshalTagged(1)
	if err != nil {
		return nil, err
	}
	out := constructed(0, append(constructed(0, constructed(1, append(n, m...))), p...))

	// monitored-property-reference [1] BACnetObjectPropertyReference.
	var oid encoding.BACnetObjectIdentifier
	oid.SetFromValues(uint16(s.ObjectType), s.Instance)
	ref, err := oid.MarshalTagged(0)
	if err != nil {
		return nil, err
	}
	b, err := encoding.NewEnumerated(uint32(s.Property)).MarshalTagged(1)
	if err != nil {
		return nil, err
	}
	ref = append(ref, b...)
	if s.ArrayIndex != nil {
		if b, err = newUnsigned(*s.ArrayIndex).MarshalTagged(2); err != nil {
			return nil, err
		}
		ref = append(ref, b...)
	}
	out = append(out, constructed(1, ref)...)

	confirmed := &encoding.Boolean{}
	confirmed.SetValue(s.Confirmed)
	if b, err = confirmed.MarshalTagged(2); err != nil {
		return nil, err
	}
	out = append(out, b...)
	if b, err = newUnsigned(uint(s.TimeRemaining)).MarshalTagged(3); err != nil {
		return nil, err
	}
	out = append(out, b...)
	if s.COVIncrement != nil {
		r := &encoding.Real{}
		r.SetValue(*s.COVIncrement)
		if b, err = r.MarshalTagged(4); err != nil {
			return nil, fmt.Errorf("cov-increment: %w", err)
		}
		out = append(out, b...)
	}
	return out, nil
}
