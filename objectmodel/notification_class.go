package objectmodel

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
)

// TimeOfDay is a time of day, to the hundredth of a second. A field of 255
// is unspecified and matches any value.
type TimeOfDay struct {
	Hour, Minute, Second, Hundredth uint8
}

// Destination is an entry of the Recipient_List of a Notification Class
// (BACnetDestination): who gets the event notifications, on which days and
// times, and for which transitions.
type Destination struct {
	ValidDays        [7]bool // Monday to Sunday
	FromTime, ToTime TimeOfDay
	// The recipient: a device, whose address is found with Who-Is, or an
	// address. Exactly one is set.
	Device  *uint32
	Address *bacnet.BACnetAddress
	// ProcessID is the process identifier of the notifications.
	ProcessID uint32
	// Confirmed sends ConfirmedEventNotification, otherwise
	// UnconfirmedEventNotification.
	Confirmed bool
	// Transitions: to-offnormal, to-fault, to-normal.
	Transitions [3]bool
}

// AllWeek returns a destination valid every day at every time, for all
// transitions, without its recipient.
func AllWeek() Destination {
	return Destination{
		ValidDays:   [7]bool{true, true, true, true, true, true, true},
		ToTime:      TimeOfDay{23, 59, 59, 99},
		Transitions: [3]bool{true, true, true},
	}
}

// matches reports whether the destination gets the notification of
// transition tr at time t.
func (d *Destination) matches(t time.Time, tr bacnet.EventTransition) bool {
	day := (int(t.Weekday()) + 6) % 7 // Monday is 0
	if !d.ValidDays[day] || !d.Transitions[tr] {
		return false
	}
	now := [4]uint8{uint8(t.Hour()), uint8(t.Minute()), uint8(t.Second()), uint8(t.Nanosecond() / 10_000_000)} //nolint:gosec // in range
	from := [4]uint8{d.FromTime.Hour, d.FromTime.Minute, d.FromTime.Second, d.FromTime.Hundredth}
	to := [4]uint8{d.ToTime.Hour, d.ToTime.Minute, d.ToTime.Second, d.ToTime.Hundredth}
	return compareTime(now, from) >= 0 && compareTime(now, to) <= 0
}

// compareTime compares two times field by field; an unspecified (255) field
// of b matches any value.
func compareTime(a, b [4]uint8) int {
	for i := range a {
		if b[i] == 255 || a[i] == b[i] {
			continue
		}
		if a[i] < b[i] {
			return -1
		}
		return 1
	}
	return 0
}

// NotificationClassObject implements the Notification Class object type
// (ASHRAE 135, 12.21): the priorities, acknowledgment requirements and
// recipients of the event notifications of the objects whose
// Notification_Class is its instance number.
//
// Properties: Notification_Class, Priority (W, per element), Ack_Required
// (W), Recipient_List (W).
type NotificationClassObject struct {
	*ObjectBase
	priority *BACnetArrayProperty[*encoding.Unsigned]

	mu          sync.Mutex
	ackRequired [3]bool
	recipients  []Destination
}

// NewNotificationClass returns a Notification Class. priorities are those
// of the to-offnormal, to-fault and to-normal notifications (0 is the
// highest), and ackRequired tells which transitions need acknowledging.
func NewNotificationClass(instance uint32, name string, priorities [3]uint8, ackRequired [3]bool) *NotificationClassObject {
	nc := &NotificationClassObject{
		ObjectBase:  NewObjectBase(bacnet.NotificationClass, instance, name),
		priority:    NewBACnetArrayProperty[*encoding.Unsigned](false),
		ackRequired: ackRequired,
	}
	for _, p := range priorities {
		nc.priority.value.Append(newUnsigned(uint(p)))
	}
	p := nc.properties
	p[bacnet.NotificationClassProp] = NewUnsignedProperty(true, uint(instance))
	p[bacnet.Priority] = nc.priority
	p[bacnet.AckRequired] = NewBitStringFuncProperty(3,
		locked(&nc.mu, func() []bool { return nc.ackRequired[:] }),
		func(v []bool) error {
			nc.mu.Lock()
			defer nc.mu.Unlock()
			copy(nc.ackRequired[:], v)
			return nil
		})
	p[bacnet.RecipientList] = &recipientListProperty{nc}
	return nc
}

// AddRecipient appends a destination to Recipient_List.
func (nc *NotificationClassObject) AddRecipient(d Destination) error {
	if err := d.check(); err != nil {
		return err
	}
	nc.mu.Lock()
	defer nc.mu.Unlock()
	nc.recipients = append(nc.recipients, d)
	return nil
}

// Recipients returns Recipient_List.
func (nc *NotificationClassObject) Recipients() []Destination {
	nc.mu.Lock()
	defer nc.mu.Unlock()
	return slices.Clone(nc.recipients)
}

// route returns the priority and acknowledgment requirement of transition
// tr, and the destinations its notification goes to at time t.
func (nc *NotificationClassObject) route(t time.Time, tr bacnet.EventTransition) (priority uint8, ackRequired bool, to []Destination) {
	if e, err := nc.priority.GetAt(uint(tr) + 1); err == nil {
		if u, ok := e.(*encoding.Unsigned); ok && u.Value() <= 255 {
			priority = uint8(u.Value()) //nolint:gosec // checked above
		}
	}
	nc.mu.Lock()
	defer nc.mu.Unlock()
	for _, d := range nc.recipients {
		if d.matches(t, tr) {
			to = append(to, d)
		}
	}
	return priority, nc.ackRequired[tr], to
}

func (d *Destination) check() error {
	if (d.Device == nil) == (d.Address == nil) {
		return errors.New("destination: exactly one of Device and Address")
	}
	if d.Address != nil && d.Address.Mac == nil {
		return errors.New("destination: address without MAC")
	}
	return nil
}

// recipientListProperty is Recipient_List, a BACnetLIST of BACnetDestination.
type recipientListProperty struct {
	nc *NotificationClassObject
}

func (p *recipientListProperty) GetValue() any    { return p.nc.Recipients() }
func (p *recipientListProperty) IsWritable() bool { return true }
func (p *recipientListProperty) SetValue(v any) error {
	list, ok := v.([]Destination)
	if !ok {
		return fmt.Errorf("wrong property value type %T", v)
	}
	for i := range list {
		if err := list[i].check(); err != nil {
			return err
		}
	}
	p.nc.mu.Lock()
	defer p.nc.mu.Unlock()
	p.nc.recipients = slices.Clone(list)
	return nil
}

func (p *recipientListProperty) MarshalValue() ([]byte, error) {
	var out []byte
	for _, d := range p.nc.Recipients() {
		b, err := marshalDestination(&d)
		if err != nil {
			return nil, err
		}
		out = append(out, b...)
	}
	return out, nil
}

func (p *recipientListProperty) UnmarshalValue(data []byte) error {
	var list []Destination
	for len(data) > 0 {
		var d Destination
		var err error
		if data, err = unmarshalDestination(data, &d); err != nil {
			return NewAccessError(bacnet.PropertyError, bacnet.InvalidDataType, fmt.Errorf("destination %d: %w", len(list)+1, err))
		}
		list = append(list, d)
	}
	return p.SetValue(list)
}

func marshalDestination(d *Destination) ([]byte, error) {
	days := make([]bool, 7)
	copy(days, d.ValidDays[:])
	out, _ := bitString(7, days).MarshalPrimitive()
	for _, t := range []TimeOfDay{d.FromTime, d.ToTime} {
		b, _ := (&encoding.Time{Hour: t.Hour, Minute: t.Minute, Second: t.Second, Hundreth: t.Hundredth}).MarshalPrimitive()
		out = append(out, b...)
	}
	if d.Device != nil {
		var oid encoding.BACnetObjectIdentifier
		oid.SetFromValues(uint16(bacnet.BacnetDevice), *d.Device)
		b, err := oid.MarshalTagged(0)
		if err != nil {
			return nil, err
		}
		out = append(out, b...)
	} else {
		network := &encoding.Unsigned16{}
		network.SetValue(uint16(d.Address.Network))
		n, _ := network.MarshalPrimitive()
		mac, _ := encoding.NewOctetString(d.Address.Mac.GetBytes()).MarshalPrimitive()
		out = append(out, constructed(1, append(n, mac...))...)
	}
	pid := &encoding.Unsigned32{}
	pid.SetValue(d.ProcessID)
	b, _ := pid.MarshalPrimitive()
	out = append(out, b...)
	confirmed := &encoding.Boolean{}
	confirmed.SetValue(d.Confirmed)
	b, _ = confirmed.MarshalPrimitive()
	out = append(out, b...)
	b, _ = bitString(3, d.Transitions[:]).MarshalPrimitive()
	return append(out, b...), nil
}

func unmarshalDestination(buf []byte, d *Destination) ([]byte, error) {
	var days encoding.BitString
	buf, err := days.Unmarshal(buf)
	if err != nil {
		return buf, fmt.Errorf("valid days: %w", err)
	}
	for i := range d.ValidDays {
		d.ValidDays[i] = days.GetBit(uint(i))
	}
	for _, t := range []*TimeOfDay{&d.FromTime, &d.ToTime} {
		var et encoding.Time
		if buf, err = et.Unmarshal(buf); err != nil {
			return buf, fmt.Errorf("time: %w", err)
		}
		*t = TimeOfDay{et.Hour, et.Minute, et.Second, et.Hundreth}
	}
	switch {
	case len(buf) > 0 && buf[0] == 0x0C: // device [0]
		var oid encoding.BACnetObjectIdentifier
		if buf, err = oid.Unmarshal(buf); err != nil {
			return buf, fmt.Errorf("recipient device: %w", err)
		}
		if bacnet.ObjectType(oid.ObjType()) != bacnet.BacnetDevice {
			return buf, fmt.Errorf("recipient %d:%d is not a device", oid.ObjType(), oid.Instance())
		}
		instance := oid.Instance()
		d.Device = &instance
	case len(buf) > 0 && buf[0] == 0x1E: // address [1]
		var network encoding.Unsigned16
		if buf, err = network.Unmarshal(buf[1:]); err != nil {
			return buf, fmt.Errorf("recipient network: %w", err)
		}
		var mac encoding.OctetString
		if buf, err = mac.Unmarshal(buf); err != nil {
			return buf, fmt.Errorf("recipient MAC: %w", err)
		}
		if len(buf) == 0 || buf[0] != 0x1F {
			return buf, errors.New("recipient address not closed")
		}
		buf = buf[1:]
		m := bacnet.AbstractMAC(mac.Value())
		d.Address = &bacnet.BACnetAddress{Network: bacnet.NetworkNumber(network.Value()), Mac: &m}
	default:
		return buf, errors.New("no recipient")
	}
	var pid encoding.Unsigned32
	if buf, err = pid.Unmarshal(buf); err != nil {
		return buf, fmt.Errorf("process identifier: %w", err)
	}
	d.ProcessID = pid.Value()
	var confirmed encoding.Boolean
	if buf, err = confirmed.Unmarshal(buf); err != nil {
		return buf, fmt.Errorf("issue confirmed notifications: %w", err)
	}
	d.Confirmed = confirmed.Value()
	var transitions encoding.BitString
	if buf, err = transitions.Unmarshal(buf); err != nil {
		return buf, fmt.Errorf("transitions: %w", err)
	}
	for i := range d.Transitions {
		d.Transitions[i] = transitions.GetBit(uint(i))
	}
	return buf, nil
}
