package servicelayer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/applicationlayer"
	"github.com/REQUEA/bacnet/internal/encoding"
	"github.com/REQUEA/bacnet/logger"
	"github.com/REQUEA/bacnet/networklayer"
	"github.com/REQUEA/bacnet/objectmodel"
)

// ConfirmedServiceChoiceAcknowledgeAlarm is the AcknowledgeAlarm service
// choice (bacnet.ConfirmedServiceChoiceAcknowledgeAlaram).
const confirmedServiceChoiceAcknowledgeAlarm = bacnet.ConfirmedServiceChoiceAcknowledgeAlaram

// maxEventSummaries is the number of objects a GetEventInformation-ACK
// lists at most; more-events tells the client to ask for the next ones.
const maxEventSummaries = 16

// recipientLookup is how long a notification for a device recipient whose
// address is not known waits for its I-Am.
var recipientLookup = 3 * time.Second

// RegisterEventServices registers the AcknowledgeAlarm and
// GetEventInformation services, which a device with intrinsic reporting
// executes (objectmodel.EnableIntrinsicReporting). Event notifications are
// sent whether or not they are registered.
func (sh *ServiceHandler) RegisterEventServices() {
	sh.RegisterConfirmedService(confirmedServiceChoiceAcknowledgeAlarm, &AcknowledgeAlarmService{sh})
	sh.RegisterConfirmedService(bacnet.ConfirmedServiceChoiceGetEventInformation, &GetEventInformationService{sh})
}

// handleEvent receives the event state changes of the objects of the
// handler's devices: it notifies COV subscribers of the new Status_Flags and
// sends the event notification, if any, to its recipients.
func (sh *ServiceHandler) handleEvent(obj objectmodel.Object, n *objectmodel.EventNotification) {
	sh.CheckAndNotifyCOV(obj, bacnet.StatusFlags)
	if n != nil {
		sh.sendEventNotification(obj, n)
	}
}

// sendEventNotification sends n to each of its recipients.
func (sh *ServiceHandler) sendEventNotification(obj objectmodel.Object, n *objectmodel.EventNotification) {
	if sh.mayInitiate() != nil {
		return // DeviceCommunicationControl: notifications are not sent
	}
	device, ok := deviceIdentifier(obj)
	if !ok {
		return
	}
	for _, d := range n.Recipients {
		data, err := marshalEventNotification(d.ProcessID, device, n)
		if err != nil {
			logger.Error("could not marshal event notification: ", err)
			continue
		}
		go sh.deliverEvent(d, data, networkPriority(n.Priority))
	}
}

// deliverEvent sends an encoded event notification to destination d.
func (sh *ServiceHandler) deliverEvent(d objectmodel.Destination, data []byte, priority networklayer.NPDUPriority) {
	addr := d.Address
	if d.Device != nil {
		dev, err := sh.FindDevice(*d.Device, recipientLookup)
		if err != nil {
			logger.Error("event notification for device ", *d.Device, ": ", err)
			return
		}
		addr = dev.Address()
	}
	if !d.Confirmed {
		if err := sh.applicationEntity.SendUnconfirmedService(
			bacnet.UnconfirmedServiceChoiceUnconfirmedEventNotification, addr, priority, data,
		); err != nil {
			logger.Error("UnconfirmedEventNotification to ", addr, ": ", err)
		}
		return
	}
	future := sh.applicationEntity.SendConfServRequest(
		bacnet.ConfirmedServiceChoiceConfirmedEventNotification, addr, true, priority, data)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := responseError(ctx, "ConfirmedEventNotification", future.WaitResponse(ctx)); err != nil {
		logger.Error("ConfirmedEventNotification to ", addr, ": ", err)
	}
}

// networkPriority returns the network priority of an event of priority p:
// 0-63 life safety, 64-127 critical equipment, 128-191 urgent, 192-255
// normal (*to confirm against 135-2024*).
func networkPriority(p uint8) networklayer.NPDUPriority {
	switch {
	case p < 64:
		return networklayer.LifeSafety
	case p < 128:
		return networklayer.CriticalEquipment
	case p < 192:
		return networklayer.UrgentPriority
	}
	return networklayer.NormalPriority
}

// deviceIdentifier returns the Object_Identifier of the device holding obj.
func deviceIdentifier(obj objectmodel.Object) (*encoding.BACnetObjectIdentifier, bool) {
	d := obj.GetOwner()
	if d == nil {
		return nil, false
	}
	oid, ok := d.DeviceObject().GetProperty(bacnet.ObjectIdentifier).GetValue().(*encoding.BACnetObjectIdentifier)
	return oid, ok
}

// marshalEventNotification encodes a ConfirmedEventNotification or
// UnconfirmedEventNotification request (ASHRAE 135, 13.8). An ack
// notification has no ackRequired, fromState and eventValues.
func marshalEventNotification(processID uint32, device *encoding.BACnetObjectIdentifier, n *objectmodel.EventNotification) ([]byte, error) {
	var out []byte
	add := func(b []byte, err error) error {
		if err != nil {
			return err
		}
		out = append(out, b...)
		return nil
	}
	unsigned := func(tag uint, v uint64) ([]byte, error) {
		u := &encoding.Unsigned{}
		u.SetValue(v)
		return u.MarshalTagged(tag)
	}
	enumerated := func(tag uint, v uint32) ([]byte, error) { return encoding.NewEnumerated(v).MarshalTagged(tag) }
	var object encoding.BACnetObjectIdentifier
	object.SetFromValues(uint16(n.ObjectType), n.Instance)
	ack := n.NotifyType == bacnet.NotifyAckNotification
	err := errors.Join(
		add(unsigned(0, uint64(processID))),
		add(device.MarshalTagged(1)),
		add(object.MarshalTagged(2)),
		add(constructedField(3, objectmodel.EncodeTimeStamp(n.TimeStamp)), nil),
		add(unsigned(4, uint64(n.NotificationClass))),
		add(unsigned(5, uint64(n.Priority))),
		add(enumerated(6, uint32(n.EventType))),
		add(enumerated(8, uint32(n.NotifyType))),
	)
	if err != nil {
		return nil, err
	}
	if !ack {
		b := &encoding.Boolean{}
		b.SetValue(n.AckRequired)
		if err := errors.Join(add(b.MarshalTagged(9)), add(enumerated(10, uint32(n.FromState)))); err != nil {
			return nil, err
		}
	}
	if err := add(enumerated(11, uint32(n.ToState))); err != nil {
		return nil, err
	}
	if !ack && n.Values != nil {
		out = append(out, constructedField(12, n.Values)...)
	}
	return out, nil
}

// constructedField encloses inner in opening and closing tags tag.
func constructedField(tag uint8, inner []byte) []byte {
	a := encoding.NewAbstract(inner)
	b, _ := a.MarshalTagged(tag) // never fails below tag 15
	return b
}

// --- AcknowledgeAlarm ---

// AcknowledgeAlarmService executes AcknowledgeAlarm (ASHRAE 135, 13.5): it
// acknowledges a transition of an object with intrinsic reporting, and sends
// the ack notification to the recipients of its notification class.
type AcknowledgeAlarmService struct {
	serviceHandler *ServiceHandler
}

func (s *AcknowledgeAlarmService) GetDevice([]byte) *objectmodel.Device {
	return s.serviceHandler.Device()
}

func (s *AcknowledgeAlarmService) HandleConfServIndication(indication *applicationlayer.APDUIndication) {
	sh := s.serviceHandler
	const choice = confirmedServiceChoiceAcknowledgeAlarm
	var req AcknowledgeAlarmRequest
	if !sh.decodeRequest(indication, choice, &req) {
		return
	}
	obj := sh.db.GetObject(req.ObjectType, req.Instance)
	if obj == nil {
		sh.sendServiceError(indication, choice, nil, bacnet.ObjectError, bacnet.UnknownObject)
		return
	}
	n, err := objectmodel.Acknowledge(obj, req.EventState, req.TimeStamp.matches, time.Now())
	if err != nil {
		sh.sendServiceError(indication, choice, err, bacnet.ServicesError, bacnet.Other)
		return
	}
	sh.sendSimpleAck(indication, choice)
	logger.Info("AcknowledgeAlarm from ", indication.Source, " (", req.Source, "): ", req.ObjectType, " ", req.Instance, " ", req.EventState)
	if n != nil {
		sh.sendEventNotification(obj, n)
	}
}

// TimeStamp is a BACnetTimeStamp, as encoded: the time [0], sequence-number
// [1] or dateTime [2] alternative.
type TimeStamp []byte

// NewTimeStamp returns the dateTime time stamp of t.
func NewTimeStamp(t time.Time) TimeStamp { return objectmodel.EncodeTimeStamp(t) }

// Time returns the time of a dateTime time stamp, and false for another
// alternative or an unspecified date or time.
func (ts TimeStamp) Time() (time.Time, bool) {
	if len(ts) < 2 || ts[0] != 0x2E {
		return time.Time{}, false
	}
	var dt encoding.BACnetDateTime
	if _, err := dt.Unmarshal(ts[1:]); err != nil {
		return time.Time{}, false
	}
	return dt.Time(time.Local)
}

// matches reports whether the time stamp is that of a transition at t: the
// same date and time, or the same time of day for a time alternative.
func (ts TimeStamp) matches(t time.Time) bool {
	own := objectmodel.EncodeTimeStamp(t)
	switch {
	case len(ts) > 0 && ts[0] == 0x2E:
		return bytes.Equal(ts, own)
	case len(ts) == 5 && ts[0] == 0x0C: // time [0]: the time of day of own
		return bytes.Equal(ts[1:], own[7:11])
	}
	return false
}

// AcknowledgeAlarmRequest is the AcknowledgeAlarm service request.
type AcknowledgeAlarmRequest struct {
	ProcessID  uint32
	ObjectType bacnet.ObjectType
	Instance   uint32
	EventState bacnet.BACnetEventState
	// TimeStamp is that of the transition acknowledged.
	TimeStamp TimeStamp
	Source    string
	// AckTime is the time of acknowledgment.
	AckTime TimeStamp
}

func (r *AcknowledgeAlarmRequest) Unmarshal(buf []byte) ([]byte, error) {
	f := fieldReader{buf: buf}
	pid := f.unsigned(0)
	oid := f.object(1)
	state := f.enumerated(2)
	r.TimeStamp = f.constructed(3)
	r.Source = f.characterString(4)
	r.AckTime = f.constructed(5)
	if f.err != nil {
		return f.buf, f.err
	}
	if pid > 0xFFFFFFFF {
		return f.buf, rejectf(bacnet.RejectReasonParameterOutOfRange, "process identifier %d", pid)
	}
	r.ProcessID = uint32(pid)
	r.ObjectType, r.Instance = bacnet.ObjectType(oid.ObjType()), oid.Instance()
	r.EventState = bacnet.BACnetEventState(state)
	return f.buf, nil
}

func (r *AcknowledgeAlarmRequest) Marshal() ([]byte, error) {
	pid := &encoding.Unsigned32{}
	pid.SetValue(r.ProcessID)
	var oid encoding.BACnetObjectIdentifier
	oid.SetFromValues(uint16(r.ObjectType), r.Instance)
	var out []byte
	for _, f := range []func() ([]byte, error){
		func() ([]byte, error) { return pid.MarshalTagged(0) },
		func() ([]byte, error) { return oid.MarshalTagged(1) },
		func() ([]byte, error) { return encoding.NewEnumerated(uint32(r.EventState)).MarshalTagged(2) },
		func() ([]byte, error) { return constructedField(3, r.TimeStamp), nil },
		func() ([]byte, error) { return encoding.NewCharacterString(r.Source).MarshalTagged(4) },
		func() ([]byte, error) { return constructedField(5, r.AckTime), nil },
	} {
		b, err := f()
		if err != nil {
			return nil, err
		}
		out = append(out, b...)
	}
	return out, nil
}

// AcknowledgeAlarm acknowledges, on device dest, the transition of an object
// to eventState that took place at eventTime (from an event notification or
// GetEventInformation). source names who acknowledges.
func (sh *ServiceHandler) AcknowledgeAlarm(
	ctx context.Context,
	dest *bacnet.BACnetAddress,
	processID uint32,
	objType bacnet.ObjectType,
	instance uint32,
	eventState bacnet.BACnetEventState,
	eventTime TimeStamp,
	source string,
) error {
	req := AcknowledgeAlarmRequest{
		ProcessID: processID, ObjectType: objType, Instance: instance, EventState: eventState,
		TimeStamp: eventTime, Source: source, AckTime: NewTimeStamp(time.Now()),
	}
	return sh.sendSimpleRequest(ctx, dest, "AcknowledgeAlarm", confirmedServiceChoiceAcknowledgeAlarm, &req)
}

// --- GetEventInformation ---

// GetEventInformationService executes GetEventInformation (ASHRAE 135,
// 13.12): the objects whose event state is not NORMAL, or with a transition
// not acknowledged.
type GetEventInformationService struct {
	serviceHandler *ServiceHandler
}

func (s *GetEventInformationService) GetDevice([]byte) *objectmodel.Device {
	return s.serviceHandler.Device()
}

func (s *GetEventInformationService) HandleConfServIndication(indication *applicationlayer.APDUIndication) {
	sh := s.serviceHandler
	const choice = bacnet.ConfirmedServiceChoiceGetEventInformation
	var req getEventInformationRequest
	if !sh.decodeRequest(indication, choice, &req) {
		return
	}
	device := sh.Device()
	if device == nil {
		sh.sendServiceError(indication, choice, nil, bacnet.DeviceError, bacnet.OperationalProblem)
		return
	}
	summaries := device.EventSummaries()
	if req.after != nil {
		for i, s := range summaries {
			if s.ObjectType == bacnet.ObjectType(req.after.ObjType()) && s.Instance == req.after.Instance() {
				summaries = summaries[i+1:]
				break
			}
		}
	}
	more := len(summaries) > maxEventSummaries
	if more {
		summaries = summaries[:maxEventSummaries]
	}
	data, err := marshalEventInformation(summaries, more)
	if err != nil {
		sh.sendServiceError(indication, choice, err, bacnet.DeviceError, bacnet.OperationalProblem)
		return
	}
	if err := sh.applicationEntity.SendConfServResponse(indication.InvokeID, indication.Source, choice, data); err != nil {
		logger.Error("could not send GetEventInformation-ACK: ", err)
	}
}

type getEventInformationRequest struct {
	after *encoding.BACnetObjectIdentifier
}

func (r *getEventInformationRequest) Unmarshal(buf []byte) ([]byte, error) {
	if len(buf) == 0 {
		return buf, nil
	}
	f := fieldReader{buf: buf}
	oid := f.object(0)
	if f.err != nil {
		return f.buf, f.err
	}
	r.after = &oid
	return f.buf, nil
}

// marshalEventInformation encodes a GetEventInformation-ACK.
func marshalEventInformation(summaries []objectmodel.EventSummary, more bool) ([]byte, error) {
	var list []byte
	for _, s := range summaries {
		var oid encoding.BACnetObjectIdentifier
		oid.SetFromValues(uint16(s.ObjectType), s.Instance)
		b, err := oid.MarshalTagged(0)
		if err != nil {
			return nil, err
		}
		list = append(list, b...)
		b, _ = encoding.NewEnumerated(uint32(s.EventState)).MarshalTagged(1)
		list = append(list, b...)
		b, _ = transitionBits(s.AckedTransitions).MarshalTagged(2)
		list = append(list, b...)
		var stamps []byte
		for _, t := range s.EventTimeStamps {
			stamps = append(stamps, objectmodel.EncodeTimeStamp(t)...)
		}
		list = append(list, constructedField(3, stamps)...)
		b, _ = encoding.NewEnumerated(uint32(s.NotifyType)).MarshalTagged(4)
		list = append(list, b...)
		b, _ = transitionBits(s.EventEnable).MarshalTagged(5)
		list = append(list, b...)
		var priorities []byte
		for _, p := range s.EventPriorities {
			u := &encoding.Unsigned{}
			u.SetValue(uint64(p))
			b, _ := u.MarshalPrimitive()
			priorities = append(priorities, b...)
		}
		list = append(list, constructedField(6, priorities)...)
	}
	out := constructedField(0, list)
	b := &encoding.Boolean{}
	b.SetValue(more)
	m, err := b.MarshalTagged(1)
	if err != nil {
		return nil, err
	}
	return append(out, m...), nil
}

func transitionBits(bits [3]bool) *encoding.BitString {
	bs := encoding.NewBitStringLen(3)
	for i, set := range bits {
		if set {
			bs.SetBit(uint(i))
		}
	}
	return bs
}

// EventSummary is an entry of a GetEventInformation-ACK.
type EventSummary struct {
	ObjectType       bacnet.ObjectType
	Instance         uint32
	EventState       bacnet.BACnetEventState
	AckedTransitions [3]bool // to-offnormal, to-fault, to-normal
	EventTimeStamps  [3]TimeStamp
	NotifyType       bacnet.NotifyTypeValue
	EventEnable      [3]bool
	EventPriorities  [3]uint32
}

// GetEventInformation asks device dest for its objects in alarm or with
// transitions not acknowledged, starting after the object after (nil: from
// the first). more tells that the device has others: ask again after the
// last one returned.
func (sh *ServiceHandler) GetEventInformation(
	ctx context.Context,
	dest *bacnet.BACnetAddress,
	after *bacnet.BACnetObjectIdentifier,
) (summaries []EventSummary, more bool, err error) {
	if err := sh.mayInitiate(); err != nil {
		return nil, false, err
	}
	const service = "GetEventInformation"
	var data []byte
	if after != nil {
		var oid encoding.BACnetObjectIdentifier
		oid.SetFromValues(uint16(*after>>22), uint32(*after)&0x3FFFFF)
		if data, err = oid.MarshalTagged(0); err != nil {
			return nil, false, err
		}
	}
	future := sh.applicationEntity.SendConfServRequest(
		bacnet.ConfirmedServiceChoiceGetEventInformation, dest, true, networklayer.NormalPriority, data)
	resp := future.WaitResponse(ctx)
	if err := responseError(ctx, service, resp); err != nil {
		return nil, false, err
	}
	summaries, more, err = unmarshalEventInformation(resp.Indication.Data)
	if err != nil {
		return nil, false, fmt.Errorf("%s: %w", service, err)
	}
	return summaries, more, nil
}

func unmarshalEventInformation(buf []byte) ([]EventSummary, bool, error) {
	f := fieldReader{buf: buf}
	list := f.constructed(0)
	more := f.boolean(1)
	if f.err != nil {
		return nil, false, f.err
	}
	var out []EventSummary
	l := fieldReader{buf: list}
	for len(l.buf) > 0 && l.err == nil {
		var s EventSummary
		oid := l.object(0)
		s.ObjectType, s.Instance = bacnet.ObjectType(oid.ObjType()), oid.Instance()
		s.EventState = bacnet.BACnetEventState(l.enumerated(1))
		s.AckedTransitions = l.transitions(2)
		stamps := fieldReader{buf: l.constructed(3)}
		for i := range s.EventTimeStamps {
			s.EventTimeStamps[i] = stamps.timeStamp()
		}
		if stamps.err != nil {
			return nil, false, stamps.err
		}
		s.NotifyType = bacnet.NotifyTypeValue(l.enumerated(4))
		s.EventEnable = l.transitions(5)
		priorities := l.constructed(6)
		for i := range s.EventPriorities {
			var u encoding.Unsigned
			var err error
			if priorities, err = u.Unmarshal(priorities); err != nil {
				return nil, false, fmt.Errorf("event priorities: %w", err)
			}
			s.EventPriorities[i] = uint32(u.Value()) //nolint:gosec // priorities are below 256
		}
		out = append(out, s)
	}
	return out, more, l.err
}

// --- Event notifications received ---

// EventNotificationRequest is a ConfirmedEventNotification or
// UnconfirmedEventNotification received.
type EventNotificationRequest struct {
	Source            *bacnet.BACnetAddress
	Confirmed         bool
	ProcessID         uint32
	InitiatingDevice  uint32 // instance
	ObjectType        bacnet.ObjectType
	Instance          uint32
	TimeStamp         TimeStamp
	NotificationClass uint32
	Priority          uint8
	EventType         bacnet.EventTypeValue
	MessageText       string
	NotifyType        bacnet.NotifyTypeValue
	AckRequired       bool
	FromState         bacnet.BACnetEventState
	ToState           bacnet.BACnetEventState
	// EventValues is the event-values parameter as encoded: the
	// alternative of BACnetNotificationParameters for EventType. Empty for
	// an ack notification.
	EventValues []byte
}

func (r *EventNotificationRequest) Unmarshal(buf []byte) ([]byte, error) {
	f := fieldReader{buf: buf}
	pid := f.unsigned(0)
	device := f.object(1)
	object := f.object(2)
	r.TimeStamp = f.constructed(3)
	nc := f.unsigned(4)
	priority := f.unsigned(5)
	r.EventType = bacnet.EventTypeValue(f.enumerated(6))
	if f.next(7) {
		r.MessageText = f.characterString(7)
	}
	r.NotifyType = bacnet.NotifyTypeValue(f.enumerated(8))
	if f.next(9) {
		r.AckRequired = f.boolean(9)
	}
	if f.next(10) {
		r.FromState = bacnet.BACnetEventState(f.enumerated(10))
	}
	r.ToState = bacnet.BACnetEventState(f.enumerated(11))
	if f.next(12) {
		r.EventValues = f.constructed(12)
	}
	if f.err != nil {
		return f.buf, f.err
	}
	if pid > 0xFFFFFFFF || nc > 0xFFFFFFFF || priority > 255 {
		return f.buf, rejectf(bacnet.RejectReasonParameterOutOfRange, "process identifier, notification class or priority out of range")
	}
	r.ProcessID, r.NotificationClass, r.Priority = uint32(pid), uint32(nc), uint8(priority)
	r.InitiatingDevice = device.Instance()
	r.ObjectType, r.Instance = bacnet.ObjectType(object.ObjType()), object.Instance()
	return f.buf, nil
}

// SetEventNotificationCallback registers cb, called for each
// ConfirmedEventNotification and UnconfirmedEventNotification received, and
// the services receiving them. A confirmed notification is acknowledged once
// cb returns.
func (sh *ServiceHandler) SetEventNotificationCallback(cb func(EventNotificationRequest)) {
	sh.RegisterConfirmedService(bacnet.ConfirmedServiceChoiceConfirmedEventNotification, &confirmedEventNotificationService{sh, cb})
	sh.RegisterUnconfirmedService(bacnet.UnconfirmedServiceChoiceUnconfirmedEventNotification, &unconfirmedEventNotificationService{cb})
}

type confirmedEventNotificationService struct {
	serviceHandler *ServiceHandler
	cb             func(EventNotificationRequest)
}

func (s *confirmedEventNotificationService) GetDevice([]byte) *objectmodel.Device {
	return s.serviceHandler.Device()
}

func (s *confirmedEventNotificationService) HandleConfServIndication(indication *applicationlayer.APDUIndication) {
	const choice = bacnet.ConfirmedServiceChoiceConfirmedEventNotification
	var req EventNotificationRequest
	if !s.serviceHandler.decodeRequest(indication, choice, &req) {
		return
	}
	req.Source, req.Confirmed = indication.Source, true
	s.cb(req)
	s.serviceHandler.sendSimpleAck(indication, choice)
}

type unconfirmedEventNotificationService struct {
	cb func(EventNotificationRequest)
}

func (s *unconfirmedEventNotificationService) HandleUnconfServIndication(indication *applicationlayer.APDUIndication) {
	var req EventNotificationRequest
	if rest, err := req.Unmarshal(indication.Data); err != nil || len(rest) > 0 {
		logger.Error("could not decode UnconfirmedEventNotification from ", indication.Source, ": ", err)
		return
	}
	req.Source = indication.Source
	s.cb(req)
}

// --- Decoding ---

// fieldReader decodes the context-tagged fields of a service request in
// order. The first error stops it: later reads return zero values.
type fieldReader struct {
	buf []byte
	err error
}

// next reports whether the next field has context tag tag.
func (f *fieldReader) next(tag uint) bool {
	if f.err != nil || len(f.buf) == 0 || f.buf[0]&0x08 == 0 {
		return false
	}
	n, err := encoding.ReadTag(f.buf)
	return err == nil && n == tag
}

// expect checks that the next field has context tag tag.
func (f *fieldReader) expect(tag uint) bool {
	if f.err != nil {
		return false
	}
	if !f.next(tag) {
		if len(f.buf) == 0 {
			f.err = rejectf(bacnet.RejectReasonMissingRequiredParameter, "missing parameter [%d]", tag)
		} else {
			f.err = rejectf(bacnet.RejectReasonInvalidTag, "parameter [%d] expected", tag)
		}
		return false
	}
	return true
}

func (f *fieldReader) decode(tag uint, v encoding.Unmarshalable) {
	if !f.expect(tag) {
		return
	}
	rest, err := v.Unmarshal(f.buf)
	if err != nil {
		f.err = fmt.Errorf("parameter [%d]: %w", tag, err)
		return
	}
	f.buf = rest
}

func (f *fieldReader) unsigned(tag uint) uint64 {
	var u encoding.Unsigned
	f.decode(tag, &u)
	return u.Value()
}

func (f *fieldReader) enumerated(tag uint) uint32 {
	var e encoding.Enumerated
	f.decode(tag, &e)
	return e.Value()
}

func (f *fieldReader) boolean(tag uint) bool {
	var b encoding.Boolean
	f.decode(tag, &b)
	return b.Value()
}

func (f *fieldReader) object(tag uint) encoding.BACnetObjectIdentifier {
	var o encoding.BACnetObjectIdentifier
	f.decode(tag, &o)
	return o
}

func (f *fieldReader) characterString(tag uint) string {
	var s encoding.CharacterString
	f.decode(tag, &s)
	return s.Value()
}

func (f *fieldReader) transitions(tag uint) [3]bool {
	var bs encoding.BitString
	f.decode(tag, &bs)
	return [3]bool{bs.GetBit(0), bs.GetBit(1), bs.GetBit(2)}
}

// constructed returns the content of the constructed field [tag].
func (f *fieldReader) constructed(tag uint) []byte {
	if !f.expect(tag) {
		return nil
	}
	var a encoding.Abstract
	rest, err := a.Unmarshal(f.buf)
	if err != nil {
		f.err = fmt.Errorf("parameter [%d]: %w", tag, err)
		return nil
	}
	f.buf = rest
	return a.Value()
}

// timeStamp returns the next BACnetTimeStamp, as encoded.
func (f *fieldReader) timeStamp() TimeStamp {
	if f.err != nil || len(f.buf) == 0 {
		f.err = errors.Join(f.err, errors.New("missing time stamp"))
		return nil
	}
	start := f.buf
	switch {
	case f.next(0): // time
		var t encoding.Time
		f.decode(0, &t)
	case f.next(1): // sequence number
		f.unsigned(1)
	case f.next(2): // dateTime
		f.constructed(2)
	default:
		f.err = errors.New("invalid time stamp")
	}
	if f.err != nil {
		return nil
	}
	return TimeStamp(start[:len(start)-len(f.buf)])
}
