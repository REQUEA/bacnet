package servicelayer

import (
	"context"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/applicationlayer"
	"github.com/REQUEA/bacnet/internal/encoding"
	"github.com/REQUEA/bacnet/logger"
	"github.com/REQUEA/bacnet/networklayer"
	"github.com/REQUEA/bacnet/objectmodel"
)

// covCapable is satisfied by any object that can publish COV notifications.
// changeWatched is implemented by objects that tell others of their changes
// (objectmodel.ObjectBase.PropertyChanged).
type changeWatched interface {
	PropertyChanged(bacnet.PropertyIdentifier)
}

type covCapable interface {
	COVProperties() []bacnet.PropertyIdentifier
	GetProperty(bacnet.PropertyIdentifier) objectmodel.Property
}

// --- Subscription storage ---

type covSubscription struct {
	subscriberProcessID uint32
	subscriber          *bacnet.BACnetAddress
	objectType          uint16
	objectInstance      uint32
	propertyID          *bacnet.PropertyIdentifier // nil = all COV properties (SubscribeCOV)
	propertyArrayIndex  *uint
	covIncrement        *float32 // the SubscribeCOVProperty cov-increment, nil if absent
	confirmed           bool
	expiresAt           time.Time // zero = permanent

	// mu guards lastNotifiedValues: notifications for the same object can
	// be checked concurrently.
	mu                 sync.Mutex
	lastNotifiedValues map[bacnet.PropertyIdentifier][]byte
}

// lastNotified returns the value of pid in the last notification sent, or
// nil.
func (sub *covSubscription) lastNotified(pid bacnet.PropertyIdentifier) []byte {
	sub.mu.Lock()
	defer sub.mu.Unlock()
	return sub.lastNotifiedValues[pid]
}

func (sub *covSubscription) setLastNotified(pid bacnet.PropertyIdentifier, v []byte) {
	sub.mu.Lock()
	defer sub.mu.Unlock()
	sub.lastNotifiedValues[pid] = v
}

func (sub *covSubscription) timeRemaining() uint32 {
	if sub.expiresAt.IsZero() {
		return 0
	}
	remaining := time.Until(sub.expiresAt)
	if remaining <= 0 {
		return 0
	}
	return uint32(remaining.Seconds())
}

// activeCOVSubscriptions returns the subscriptions to the objects of device
// d, for its Active_COV_Subscriptions property. A SubscribeCOV subscription
// is listed as monitoring Present_Value. The COV increment is the one in use:
// the subscription's, or else, for Present_Value, the object's COV_Increment;
// for another numeric property, 0 (any change).
func (sh *ServiceHandler) activeCOVSubscriptions(d *objectmodel.Device) []objectmodel.COVSubscription {
	sh.covMu.Lock()
	subs := make([]*covSubscription, 0, len(sh.covSubscriptions))
	for _, sub := range sh.covSubscriptions {
		if sub != nil {
			subs = append(subs, sub)
		}
	}
	sh.covMu.Unlock()
	var out []objectmodel.COVSubscription
	for _, sub := range subs {
		obj := sh.db.GetObject(bacnet.ObjectType(sub.objectType), sub.objectInstance)
		if obj == nil || obj.GetOwner() != d {
			continue
		}
		pid := bacnet.PresentValue
		if sub.propertyID != nil {
			pid = *sub.propertyID
		}
		e := objectmodel.COVSubscription{
			ProcessID:  sub.subscriberProcessID,
			ObjectType: bacnet.ObjectType(sub.objectType), Instance: sub.objectInstance,
			Property: pid, ArrayIndex: sub.propertyArrayIndex,
			Confirmed: sub.confirmed, TimeRemaining: sub.timeRemaining(),
			COVIncrement: covIncrementInUse(sub, obj, pid),
		}
		if sub.subscriber != nil {
			e.Subscriber = *sub.subscriber
		}
		out = append(out, e)
	}
	return out
}

// covIncrementInUse returns the COV increment applied to property pid of obj
// for sub, nil if the property is not numeric.
func covIncrementInUse(sub *covSubscription, obj objectmodel.Object, pid bacnet.PropertyIdentifier) *float32 {
	if sub.covIncrement != nil {
		v := *sub.covIncrement
		return &v
	}
	value := func(id bacnet.PropertyIdentifier) (float64, bool) {
		p := obj.GetProperty(id)
		if p == nil {
			return 0, false
		}
		b, err := p.MarshalValue()
		if err != nil {
			return 0, false
		}
		return numericValue(b)
	}
	if pid == bacnet.PresentValue {
		// Objects with a numeric Present_Value have COV_Increment; a
		// multi-state one is Unsigned but a state, not a quantity.
		incr, ok := value(bacnet.CovIncrement)
		if !ok {
			return nil
		}
		v := float32(incr)
		return &v
	}
	if _, numeric := value(pid); !numeric {
		return nil
	}
	var zero float32
	return &zero
}

func covSubMatchesKey(sub *covSubscription, addr *bacnet.BACnetAddress, processID uint32, objType uint16, objInstance uint32) bool {
	return sub.subscriberProcessID == processID &&
		sub.objectType == objType &&
		sub.objectInstance == objInstance &&
		sub.subscriber.Equal(addr)
}

func (sh *ServiceHandler) addOrUpdateSubscription(sub *covSubscription) {
	sh.covMu.Lock()
	defer sh.covMu.Unlock()
	for i, existing := range sh.covSubscriptions {
		if existing == nil {
			continue
		}
		if covSubMatchesKey(existing, sub.subscriber, sub.subscriberProcessID, sub.objectType, sub.objectInstance) {
			sh.covSubscriptions[i] = sub
			return
		}
	}
	sh.covSubscriptions = append(sh.covSubscriptions, sub)
	// Schedule expiry if limited lifetime
	if !sub.expiresAt.IsZero() {
		ttl := time.Until(sub.expiresAt)
		s := sub
		time.AfterFunc(ttl, func() {
			sh.expireSubscription(s)
		})
	}
}

func (sh *ServiceHandler) removeSubscription(addr *bacnet.BACnetAddress, processID uint32, objType uint16, objInstance uint32) {
	sh.covMu.Lock()
	defer sh.covMu.Unlock()
	for i, sub := range sh.covSubscriptions {
		if sub != nil && covSubMatchesKey(sub, addr, processID, objType, objInstance) {
			sh.covSubscriptions[i] = nil
			return
		}
	}
}

func (sh *ServiceHandler) expireSubscription(target *covSubscription) {
	sh.covMu.Lock()
	defer sh.covMu.Unlock()
	for i, sub := range sh.covSubscriptions {
		if sub == target {
			sh.covSubscriptions[i] = nil
			return
		}
	}
}

// --- Tag helpers ---

func isOpeningTag(buf []byte, tag uint) bool {
	if len(buf) < 1 {
		return false
	}
	b := buf[0]
	if b&0x0F != 0x0E {
		return false
	}
	hi := (b & 0xF0) >> 4
	if hi == 0x0F {
		return len(buf) >= 2 && uint(buf[1]) == tag
	}
	return uint(hi) == tag
}

func isClosingTag(buf []byte, tag uint) bool {
	if len(buf) < 1 {
		return false
	}
	b := buf[0]
	if b&0x0F != 0x0F {
		return false
	}
	hi := (b & 0xF0) >> 4
	if hi == 0x0F {
		return len(buf) >= 2 && uint(buf[1]) == tag
	}
	return uint(hi) == tag
}

// skipTag advances past a single tag byte (opening or closing), including extended tags.
func skipTag(buf []byte) []byte {
	if len(buf) < 1 {
		return buf
	}
	if (buf[0] >> 4) == 0x0F {
		if len(buf) >= 2 {
			return buf[2:]
		}
		return buf
	}
	return buf[1:]
}

func openingTagBytes(tag byte) []byte {
	if tag < 15 {
		return []byte{tag<<4 | 0x0E}
	}
	return []byte{0xFE, tag}
}

func closingTagBytes(tag byte) []byte {
	if tag < 15 {
		return []byte{tag<<4 | 0x0F}
	}
	return []byte{0xFF, tag}
}

// --- SubscribeCOVRequest ---

type SubscribeCOVRequest struct {
	subscriberProcessIdentifier encoding.Unsigned
	monitoredObjectIdentifier   encoding.BACnetObjectIdentifier
	issueConfirmedNotifications encoding.Optional[*encoding.Boolean]
	lifetime                    encoding.Optional[*encoding.Unsigned]
}

// IsCancel returns true when tags [2] and [3] are absent, indicating a cancellation.
func (r *SubscribeCOVRequest) IsCancel() bool {
	return !r.issueConfirmedNotifications.Present()
}

func (r *SubscribeCOVRequest) Unmarshal(buf []byte) ([]byte, error) {
	remaining := buf
	seq := sequence{names: []string{"subscriber-process-identifier", "monitored-object-identifier"}}
	for len(remaining) > 0 {
		tag, err := encoding.ReadTag(remaining)
		if err != nil {
			return remaining, err
		}
		if tag > 3 || isOpeningTag(remaining, tag) || isClosingTag(remaining, tag) {
			break // the rest of SubscribeCOVProperty
		}
		if err := seq.check(tag); err != nil {
			return remaining, err
		}
		switch tag {
		case 0:
			remaining, err = r.subscriberProcessIdentifier.Unmarshal(remaining)
			if err != nil {
				return remaining, fmt.Errorf("SubscribeCOV: reading subscriber-process-id: %w", err)
			}
		case 1:
			remaining, err = r.monitoredObjectIdentifier.Unmarshal(remaining)
			if err != nil {
				return remaining, fmt.Errorf("SubscribeCOV: reading monitored-object-id: %w", err)
			}
		case 2:
			var confirmed encoding.Boolean
			remaining, err = confirmed.Unmarshal(remaining)
			if err != nil {
				return remaining, fmt.Errorf("SubscribeCOV: reading issue-confirmed: %w", err)
			}
			r.issueConfirmedNotifications.Set(&confirmed)
		case 3:
			var lt encoding.Unsigned
			remaining, err = lt.Unmarshal(remaining)
			if err != nil {
				return remaining, fmt.Errorf("SubscribeCOV: reading lifetime: %w", err)
			}
			r.lifetime.Set(&lt)
		}
	}
	return remaining, seq.require(0, 1)
}

func (r *SubscribeCOVRequest) Marshal() ([]byte, error) {
	result := make([]byte, 0)
	tmp, err := r.subscriberProcessIdentifier.MarshalTagged(0)
	if err != nil {
		return nil, err
	}
	result = append(result, tmp...)
	tmp, err = r.monitoredObjectIdentifier.MarshalTagged(1)
	if err != nil {
		return nil, err
	}
	result = append(result, tmp...)
	if r.issueConfirmedNotifications.Present() {
		tmp, err = r.issueConfirmedNotifications.Get().MarshalTagged(2)
		if err != nil {
			return nil, err
		}
		result = append(result, tmp...)
	}
	if r.lifetime.Present() {
		tmp, err = r.lifetime.Get().MarshalTagged(3)
		if err != nil {
			return nil, err
		}
		result = append(result, tmp...)
	}
	return result, nil
}

// --- covPropertyReference (used inside SubscribeCOVPropertyRequest) ---

type covPropertyReference struct {
	propertyIdentifier encoding.BACnetPropertyIdentifier
	propertyArrayIndex encoding.Optional[*encoding.Unsigned]
}

// --- SubscribeCOVPropertyRequest ---

type SubscribeCOVPropertyRequest struct {
	SubscribeCOVRequest
	monitoredPropertyReference covPropertyReference
	covIncrement               encoding.Optional[*encoding.Real]
}

func (r *SubscribeCOVPropertyRequest) Unmarshal(buf []byte) ([]byte, error) {
	remaining, err := r.SubscribeCOVRequest.Unmarshal(buf)
	if err != nil {
		return remaining, err
	}
	// [4] monitored-property-reference (opening tag 4 ... closing tag 4)
	if len(remaining) == 0 {
		return remaining, missingParameter("monitored-property-identifier")
	}
	if !isOpeningTag(remaining, 4) {
		return remaining, rejectf(bacnet.RejectReasonInvalidTag, "expected monitored-property-identifier")
	}
	{
		remaining = skipTag(remaining) // skip opening tag [4]
		// [0] property-identifier
		if tag, err := encoding.ReadTag(remaining); err != nil || tag != 0 || isOpeningTag(remaining, 0) {
			return remaining, fmt.Errorf("SubscribeCOVProperty: expected property-identifier")
		}
		remaining, err = r.monitoredPropertyReference.propertyIdentifier.Unmarshal(remaining)
		if err != nil {
			return remaining, fmt.Errorf("SubscribeCOVProperty: reading property-id: %w", err)
		}
		// [1] property-array-index (optional)
		if len(remaining) > 0 {
			tag, _ := encoding.ReadTag(remaining)
			if tag == 1 && !isOpeningTag(remaining, 1) && !isClosingTag(remaining, 1) {
				var idx encoding.Unsigned
				remaining, err = idx.Unmarshal(remaining)
				if err != nil {
					return remaining, fmt.Errorf("SubscribeCOVProperty: reading array-index: %w", err)
				}
				idxVal := uint(idx.Value())
				r.monitoredPropertyReference.propertyArrayIndex.Set(&idx)
				_ = idxVal
			}
		}
		// closing tag [4]
		if len(remaining) == 0 || !isClosingTag(remaining, 4) {
			return remaining, fmt.Errorf("SubscribeCOVProperty: expected the end of monitored-property-identifier")
		}
		remaining = skipTag(remaining)
	}
	// [5] cov-increment (optional Real)
	if len(remaining) > 0 {
		tag, _ := encoding.ReadTag(remaining)
		if tag == 5 {
			var incr encoding.Real
			remaining, err = incr.Unmarshal(remaining)
			if err != nil {
				return remaining, fmt.Errorf("SubscribeCOVProperty: reading cov-increment: %w", err)
			}
			r.covIncrement.Set(&incr)
		}
	}
	return remaining, nil
}

func (r *SubscribeCOVPropertyRequest) Marshal() ([]byte, error) {
	base, err := r.SubscribeCOVRequest.Marshal()
	if err != nil {
		return nil, err
	}
	result := append([]byte{}, base...)
	// [4] monitored-property-reference
	result = append(result, openingTagBytes(4)...)
	tmp, err := r.monitoredPropertyReference.propertyIdentifier.MarshalTagged(0)
	if err != nil {
		return nil, err
	}
	result = append(result, tmp...)
	if r.monitoredPropertyReference.propertyArrayIndex.Present() {
		tmp, err = r.monitoredPropertyReference.propertyArrayIndex.Get().MarshalTagged(1)
		if err != nil {
			return nil, err
		}
		result = append(result, tmp...)
	}
	result = append(result, closingTagBytes(4)...)
	// [5] cov-increment
	if r.covIncrement.Present() {
		tmp, err = r.covIncrement.Get().MarshalTagged(5)
		if err != nil {
			return nil, err
		}
		result = append(result, tmp...)
	}
	return result, nil
}

// --- COVPropertyValue ---

type COVPropertyValue struct {
	propertyIdentifier encoding.BACnetPropertyIdentifier
	propertyArrayIndex encoding.Optional[*encoding.Unsigned]
	value              encoding.Abstract
	priority           encoding.Optional[*encoding.Unsigned]
}

// unmarshal parses a single COVPropertyValue from buf and returns the remaining bytes.
// Fields are parsed sequentially (BACnet SEQUENCE ordering): [0] required, [1] optional,
// [2] required, [3] optional.
func (v *COVPropertyValue) unmarshal(buf []byte) ([]byte, error) {
	remaining := buf
	var err error

	// [0] property-identifier (required)
	remaining, err = v.propertyIdentifier.Unmarshal(remaining)
	if err != nil {
		return buf, fmt.Errorf("COVPropertyValue: reading property-id: %w", err)
	}

	// [1] property-array-index (optional)
	if len(remaining) > 0 {
		tag, _ := encoding.ReadTag(remaining)
		if tag == 1 && !isOpeningTag(remaining, 1) && !isClosingTag(remaining, 1) {
			var idx encoding.Unsigned
			remaining, err = idx.Unmarshal(remaining)
			if err != nil {
				return remaining, fmt.Errorf("COVPropertyValue: reading array-index: %w", err)
			}
			v.propertyArrayIndex.Set(&idx)
		}
	}

	// [2] value (required, Abstract with opening/closing tag 2)
	if len(remaining) == 0 {
		return remaining, fmt.Errorf("COVPropertyValue: missing value field")
	}
	remaining, err = v.value.Unmarshal(remaining)
	if err != nil {
		return remaining, fmt.Errorf("COVPropertyValue: reading value: %w", err)
	}

	// [3] time-increment / priority (optional)
	if len(remaining) > 0 {
		tag, _ := encoding.ReadTag(remaining)
		if tag == 3 && !isOpeningTag(remaining, 3) && !isClosingTag(remaining, 3) {
			var prio encoding.Unsigned
			remaining, err = prio.Unmarshal(remaining)
			if err != nil {
				return remaining, fmt.Errorf("COVPropertyValue: reading priority: %w", err)
			}
			v.priority.Set(&prio)
		}
	}

	return remaining, nil
}

func (v *COVPropertyValue) marshal() ([]byte, error) {
	result := make([]byte, 0)
	tmp, err := v.propertyIdentifier.MarshalTagged(0)
	if err != nil {
		return nil, err
	}
	result = append(result, tmp...)
	if v.propertyArrayIndex.Present() {
		tmp, err = v.propertyArrayIndex.Get().MarshalTagged(1)
		if err != nil {
			return nil, err
		}
		result = append(result, tmp...)
	}
	tmp, err = v.value.MarshalTagged(2)
	if err != nil {
		return nil, err
	}
	result = append(result, tmp...)
	if v.priority.Present() {
		tmp, err = v.priority.Get().MarshalTagged(3)
		if err != nil {
			return nil, err
		}
		result = append(result, tmp...)
	}
	return result, nil
}

// --- COVNotificationRequest (same body for confirmed and unconfirmed) ---

type COVNotificationRequest struct {
	subscriberProcessIdentifier encoding.Unsigned
	initiatingDeviceIdentifier  encoding.BACnetObjectIdentifier
	monitoredObjectIdentifier   encoding.BACnetObjectIdentifier
	timeRemaining               encoding.Unsigned
	listOfValues                []COVPropertyValue
}

// MonitoredObjectIdentifier returns the object type and instance of the monitored object.
func (r *COVNotificationRequest) MonitoredObjectIdentifier() (objType uint16, instance uint32) {
	return r.monitoredObjectIdentifier.ObjType(), r.monitoredObjectIdentifier.Instance()
}

// ListOfValues returns the list of property values included in the notification.
func (r *COVNotificationRequest) ListOfValues() []COVPropertyValue {
	return r.listOfValues
}

// PropertyIdentifier returns the property identifier for this COV property value.
func (v *COVPropertyValue) PropertyIdentifier() bacnet.PropertyIdentifier {
	return bacnet.PropertyIdentifier(v.propertyIdentifier.Value())
}

// Value returns the raw application-tagged bytes of the property value.
func (v *COVPropertyValue) Value() []byte {
	return v.value.Value()
}

func (r *COVNotificationRequest) Unmarshal(buf []byte) ([]byte, error) {
	remaining := buf
	seq := sequence{names: []string{
		"subscriber-process-identifier", "initiating-device-identifier",
		"monitored-object-identifier", "time-remaining", "list-of-values",
	}}
	for len(remaining) > 0 {
		tag, err := encoding.ReadTag(remaining)
		if err != nil {
			return remaining, err
		}
		if err := seq.check(tag); err != nil {
			return remaining, err
		}
		if isOpeningTag(remaining, 4) {
			remaining = skipTag(remaining) // skip opening tag [4]
			for len(remaining) > 0 && !isClosingTag(remaining, 4) {
				var v COVPropertyValue
				var err error
				remaining, err = v.unmarshal(remaining)
				if err != nil {
					return remaining, fmt.Errorf("COVNotification: reading list-of-values: %w", err)
				}
				r.listOfValues = append(r.listOfValues, v)
			}
			if len(remaining) == 0 {
				return remaining, fmt.Errorf("COVNotification: list-of-values not closed")
			}
			remaining = skipTag(remaining) // skip closing tag [4]
			break
		}
		switch tag {
		case 0:
			remaining, err = r.subscriberProcessIdentifier.Unmarshal(remaining)
			if err != nil {
				return remaining, fmt.Errorf("COVNotification: reading subscriber-process-id: %w", err)
			}
		case 1:
			remaining, err = r.initiatingDeviceIdentifier.Unmarshal(remaining)
			if err != nil {
				return remaining, fmt.Errorf("COVNotification: reading initiating-device-id: %w", err)
			}
		case 2:
			remaining, err = r.monitoredObjectIdentifier.Unmarshal(remaining)
			if err != nil {
				return remaining, fmt.Errorf("COVNotification: reading monitored-object-id: %w", err)
			}
		case 3:
			remaining, err = r.timeRemaining.Unmarshal(remaining)
			if err != nil {
				return remaining, fmt.Errorf("COVNotification: reading time-remaining: %w", err)
			}
		default:
			return remaining, rejectf(bacnet.RejectReasonTooManyArguments, "COVNotification: unexpected tag %d", tag)
		}
	}
	return remaining, seq.require(0, 1, 2, 3, 4)
}

func (r *COVNotificationRequest) Marshal() ([]byte, error) {
	result := make([]byte, 0)
	tmp, err := r.subscriberProcessIdentifier.MarshalTagged(0)
	if err != nil {
		return nil, err
	}
	result = append(result, tmp...)
	tmp, err = r.initiatingDeviceIdentifier.MarshalTagged(1)
	if err != nil {
		return nil, err
	}
	result = append(result, tmp...)
	tmp, err = r.monitoredObjectIdentifier.MarshalTagged(2)
	if err != nil {
		return nil, err
	}
	result = append(result, tmp...)
	tmp, err = r.timeRemaining.MarshalTagged(3)
	if err != nil {
		return nil, err
	}
	result = append(result, tmp...)
	// [4] list-of-values
	result = append(result, openingTagBytes(4)...)
	for i := range r.listOfValues {
		tmp, err = r.listOfValues[i].marshal()
		if err != nil {
			return nil, err
		}
		result = append(result, tmp...)
	}
	result = append(result, closingTagBytes(4)...)
	return result, nil
}

// --- COV service structs ---

// findDeviceForCOVRequest decodes a SubscribeCOVRequest from request bytes and returns
// the device that owns the monitored object. SubscribeCOV has process-id at tag 0 and
// monitored-object-id at tag 1, so findDeviceForRequest (which expects an OID first)
// cannot be reused.
func findDeviceForCOVRequest(sh *ServiceHandler, request []byte) *objectmodel.Device {
	var req SubscribeCOVRequest
	if _, err := req.Unmarshal(request); err != nil {
		return sh.Device()
	}
	objType := req.monitoredObjectIdentifier.ObjType()
	instance := req.monitoredObjectIdentifier.Instance()
	if obj := sh.db.GetObject(bacnet.ObjectType(objType), instance); obj != nil {
		return obj.GetOwner()
	}
	return sh.Device()
}

// SubscribeCOVService handles SubscribeCOV confirmed service requests.
type SubscribeCOVService struct {
	serviceHandler *ServiceHandler
}

func (s *SubscribeCOVService) GetDevice(request []byte) *objectmodel.Device {
	return findDeviceForCOVRequest(s.serviceHandler, request)
}

func (s *SubscribeCOVService) HandleConfServIndication(indication *applicationlayer.APDUIndication) {
	sh := s.serviceHandler
	var req SubscribeCOVRequest
	if !sh.decodeRequest(indication, bacnet.ConfirmedServiceChoiceSubscribeCov, &req) {
		return
	}
	objType := req.monitoredObjectIdentifier.ObjType()
	objInstance := req.monitoredObjectIdentifier.Instance()

	src, _ := sh.resolveObject(objType, objInstance)
	if src == nil {
		if sendErr := sh.applicationEntity.SendErrorResponse(
			indication.InvokeID, indication.Source,
			bacnet.ConfirmedServiceChoiceSubscribeCov,
			bacnet.ObjectError, bacnet.UnknownObject,
		); sendErr != nil {
			logger.Error("could not send error response: ", sendErr)
		}
		return
	}
	covSrc, ok := src.(covCapable)
	if !ok || len(covSrc.COVProperties()) == 0 {
		if sendErr := sh.applicationEntity.SendErrorResponse(
			indication.InvokeID, indication.Source,
			bacnet.ConfirmedServiceChoiceSubscribeCov,
			bacnet.ServicesError, bacnet.OptionalFunctionalityNotSupported,
		); sendErr != nil {
			logger.Error("could not send error response: ", sendErr)
		}
		return
	}

	processID := uint32(req.subscriberProcessIdentifier.Value()) //nolint:gosec

	if req.IsCancel() {
		sh.removeSubscription(indication.Source, processID, objType, objInstance)
		_ = sh.applicationEntity.SendConfServResponse(
			indication.InvokeID, indication.Source,
			bacnet.ConfirmedServiceChoiceSubscribeCov, nil,
		)
		return
	}

	confirmed := req.issueConfirmedNotifications.Get().Value()
	lifetime := uint32(req.lifetime.Get().Value()) //nolint:gosec

	sub := &covSubscription{
		subscriberProcessID: processID,
		subscriber:          indication.Source,
		objectType:          objType,
		objectInstance:      objInstance,
		confirmed:           confirmed,
		lastNotifiedValues:  make(map[bacnet.PropertyIdentifier][]byte),
	}
	if lifetime > 0 {
		sub.expiresAt = time.Now().Add(time.Duration(lifetime) * time.Second)
	}
	sh.addOrUpdateSubscription(sub)

	// Send initial notification with current values.
	if data, err := sh.buildCOVNotification(sub, covSrc); err == nil {
		sh.sendCOVNotificationToSubscriber(sub, data)
	}

	_ = sh.applicationEntity.SendConfServResponse(
		indication.InvokeID, indication.Source,
		bacnet.ConfirmedServiceChoiceSubscribeCov, nil,
	)
}

// SubscribeCOVPropertyService handles SubscribeCOVProperty confirmed service requests.
type SubscribeCOVPropertyService struct {
	serviceHandler *ServiceHandler
}

func (s *SubscribeCOVPropertyService) GetDevice(request []byte) *objectmodel.Device {
	return findDeviceForCOVRequest(s.serviceHandler, request)
}

func (s *SubscribeCOVPropertyService) HandleConfServIndication(indication *applicationlayer.APDUIndication) {
	sh := s.serviceHandler
	var req SubscribeCOVPropertyRequest
	if !sh.decodeRequest(indication, bacnet.ConfirmedServiceChoiceSubscribeCovProperty, &req) {
		return
	}
	objType := req.monitoredObjectIdentifier.ObjType()
	objInstance := req.monitoredObjectIdentifier.Instance()

	src, _ := sh.resolveObject(objType, objInstance)
	if src == nil {
		if sendErr := sh.applicationEntity.SendErrorResponse(
			indication.InvokeID, indication.Source,
			bacnet.ConfirmedServiceChoiceSubscribeCovProperty,
			bacnet.ObjectError, bacnet.UnknownObject,
		); sendErr != nil {
			logger.Error("could not send error response: ", sendErr)
		}
		return
	}
	covSrc, ok := src.(covCapable)
	if !ok || len(covSrc.COVProperties()) == 0 {
		if sendErr := sh.applicationEntity.SendErrorResponse(
			indication.InvokeID, indication.Source,
			bacnet.ConfirmedServiceChoiceSubscribeCovProperty,
			bacnet.ServicesError, bacnet.OptionalFunctionalityNotSupported,
		); sendErr != nil {
			logger.Error("could not send error response: ", sendErr)
		}
		return
	}

	processID := uint32(req.subscriberProcessIdentifier.Value()) //nolint:gosec
	propID := bacnet.PropertyIdentifier(req.monitoredPropertyReference.propertyIdentifier.Value())

	if req.IsCancel() {
		sh.removeSubscription(indication.Source, processID, objType, objInstance)
		_ = sh.applicationEntity.SendConfServResponse(
			indication.InvokeID, indication.Source,
			bacnet.ConfirmedServiceChoiceSubscribeCovProperty, nil,
		)
		return
	}

	// Validate that the requested property exists on the object.
	if covSrc.GetProperty(propID) == nil {
		if sendErr := sh.applicationEntity.SendErrorResponse(
			indication.InvokeID, indication.Source,
			bacnet.ConfirmedServiceChoiceSubscribeCovProperty,
			bacnet.PropertyError, bacnet.UnknownProperty,
		); sendErr != nil {
			logger.Error("could not send error response: ", sendErr)
		}
		return
	}

	confirmed := req.issueConfirmedNotifications.Get().Value()
	lifetime := uint32(req.lifetime.Get().Value()) //nolint:gosec

	sub := &covSubscription{
		subscriberProcessID: processID,
		subscriber:          indication.Source,
		objectType:          objType,
		objectInstance:      objInstance,
		propertyID:          &propID,
		confirmed:           confirmed,
		lastNotifiedValues:  make(map[bacnet.PropertyIdentifier][]byte),
	}
	if req.covIncrement.Present() {
		v := req.covIncrement.Get().Value()
		sub.covIncrement = &v
	}
	if req.monitoredPropertyReference.propertyArrayIndex.Present() {
		idxVal := uint(req.monitoredPropertyReference.propertyArrayIndex.Get().Value())
		sub.propertyArrayIndex = &idxVal
	}
	if lifetime > 0 {
		sub.expiresAt = time.Now().Add(time.Duration(lifetime) * time.Second)
	}
	sh.addOrUpdateSubscription(sub)

	// Send initial notification.
	if data, err := sh.buildCOVNotification(sub, covSrc); err == nil {
		sh.sendCOVNotificationToSubscriber(sub, data)
	}

	_ = sh.applicationEntity.SendConfServResponse(
		indication.InvokeID, indication.Source,
		bacnet.ConfirmedServiceChoiceSubscribeCovProperty, nil,
	)
}

// ConfirmedCOVNotificationService handles incoming ConfirmedCOVNotification requests.
type ConfirmedCOVNotificationService struct {
	serviceHandler *ServiceHandler
}

func (s *ConfirmedCOVNotificationService) GetDevice(_ []byte) *objectmodel.Device {
	return s.serviceHandler.Device()
}

func (s *ConfirmedCOVNotificationService) HandleConfServConfirm(
	indication *applicationlayer.APDUIndication,
) {
	logger.Trace("confirmed COV notification acknowledged by ", indication.Source)
}

func (s *ConfirmedCOVNotificationService) HandleConfServIndication(indication *applicationlayer.APDUIndication) {
	sh := s.serviceHandler
	var notif COVNotificationRequest
	if !sh.decodeRequest(indication, bacnet.ConfirmedServiceChoiceConfirmedCovNotification, &notif) {
		return
	}
	sh.covMu.Lock()
	cb := sh.covNotifyCallback
	sh.covMu.Unlock()
	if cb != nil {
		cb(notif)
	}
	_ = sh.applicationEntity.SendConfServResponse(
		indication.InvokeID, indication.Source,
		bacnet.ConfirmedServiceChoiceConfirmedCovNotification, nil,
	)
}

// UnconfirmedCOVNotificationService handles incoming UnconfirmedCOVNotification requests.
type UnconfirmedCOVNotificationService struct {
	serviceHandler *ServiceHandler
}

func (s *UnconfirmedCOVNotificationService) HandleUnconfServIndication(indication *applicationlayer.APDUIndication) {
	sh := s.serviceHandler
	var notif COVNotificationRequest
	if _, err := notif.Unmarshal(indication.Data); err != nil {
		logger.Error("could not unmarshal UnconfirmedCOVNotification: ", err)
		return
	}
	sh.covMu.Lock()
	cb := sh.covNotifyCallback
	sh.covMu.Unlock()
	if cb != nil {
		cb(notif)
	}
}

// --- COV notification dispatch ---

// CheckAndNotifyCOV sends COV notifications to all matching subscribers after
// a property value has changed. Call this after a successful WriteProperty.
// It also tells the Trend Logs logging the property's changes
// (ObjectBase.PropertyChanged).
func (sh *ServiceHandler) CheckAndNotifyCOV(src covCapable, changedPropID bacnet.PropertyIdentifier) {
	if w, ok := src.(changeWatched); ok {
		w.PropertyChanged(changedPropID)
	}
	covProps := src.COVProperties()
	if len(covProps) == 0 {
		return
	}
	// Check if changedPropID is in the object's COV property list.
	found := false
	for _, pid := range covProps {
		if pid == changedPropID {
			found = true
			break
		}
	}
	if !found {
		return
	}

	// Get the object's type and instance so we can match subscriptions.
	oidProp := src.GetProperty(bacnet.ObjectIdentifier)
	if oidProp == nil {
		return
	}
	oid, ok := oidProp.GetValue().(*encoding.BACnetObjectIdentifier)
	if !ok {
		return
	}
	objType := oid.ObjType()
	objInstance := oid.Instance()

	sh.covMu.Lock()
	subs := make([]*covSubscription, len(sh.covSubscriptions))
	copy(subs, sh.covSubscriptions)
	sh.covMu.Unlock()

	for _, sub := range subs {
		if sub == nil {
			continue
		}
		if sub.objectType != objType || sub.objectInstance != objInstance {
			continue
		}
		// For SubscribeCOVProperty: only fire when the specific property changed.
		if sub.propertyID != nil && *sub.propertyID != changedPropID {
			continue
		}
		if belowCOVIncrement(sub, src, changedPropID) {
			continue
		}
		data, err := sh.buildCOVNotification(sub, src)
		if err != nil {
			logger.Error("buildCOVNotification failed: ", err)
			continue
		}
		sh.sendCOVNotificationToSubscriber(sub, data)
	}
}

// belowCOVIncrement reports whether the change of property pid of src is
// too small to notify sub: a numeric value that moved by less than the
// increment since the last notification (ASHRAE 135, 13.1). The increment is
// the subscription's own, from SubscribeCOVProperty, or else, for
// Present_Value, the object's COV_Increment. An increment of 0 reports any
// change.
func belowCOVIncrement(sub *covSubscription, src covCapable, pid bacnet.PropertyIdentifier) bool {
	var increment float64
	switch {
	case sub.covIncrement != nil:
		increment = float64(*sub.covIncrement)
	case pid == bacnet.PresentValue:
		p := src.GetProperty(bacnet.CovIncrement)
		if p == nil {
			return false
		}
		b, err := p.MarshalValue()
		if err != nil {
			return false
		}
		v, ok := numericValue(b)
		if !ok {
			return false
		}
		increment = v
	default:
		return false
	}
	if increment <= 0 {
		return false
	}
	prop := src.GetProperty(pid)
	if prop == nil {
		return false
	}
	cur, err := prop.MarshalValue()
	if err != nil {
		return false
	}
	last := sub.lastNotified(pid)
	curVal, ok1 := numericValue(cur)
	lastVal, ok2 := numericValue(last)
	return ok1 && ok2 && math.Abs(curVal-lastVal) < increment
}

// numericValue decodes an application-tagged Unsigned, INTEGER, REAL or
// Double.
func numericValue(b []byte) (float64, bool) {
	tag, ok := encoding.ApplicationTag(b)
	if !ok {
		return 0, false
	}
	switch tag {
	case 2:
		var u encoding.Unsigned
		if _, err := u.Unmarshal(b); err == nil {
			return float64(u.Value()), true
		}
	case 3:
		var i encoding.Integer
		if _, err := i.Unmarshal(b); err == nil {
			return float64(i.Value()), true
		}
	case 4:
		var r encoding.Real
		if _, err := r.Unmarshal(b); err == nil {
			return float64(r.Value()), true
		}
	case 5:
		var d encoding.Double
		if _, err := d.Unmarshal(b); err == nil {
			return d.Value(), true
		}
	}
	return 0, false
}

func (sh *ServiceHandler) sendCOVNotificationToSubscriber(sub *covSubscription, data []byte) {
	if sh.mayInitiate() != nil {
		return // DeviceCommunicationControl: notifications are not sent
	}
	if sub.confirmed {
		sh.applicationEntity.SendConfServRequest(
			bacnet.ConfirmedServiceChoiceConfirmedCovNotification,
			sub.subscriber, false, networklayer.NormalPriority, data,
		)
	} else {
		_ = sh.applicationEntity.SendUnconfirmedService(
			bacnet.UnconfirmedServiceChoiceUnconfirmedCovNotification,
			sub.subscriber, networklayer.NormalPriority, data,
		)
	}
}

func (sh *ServiceHandler) buildCOVNotification(sub *covSubscription, src covCapable) ([]byte, error) {
	devices := sh.db.GetDevices()
	if len(devices) == 0 {
		return nil, fmt.Errorf("no local device for COV notification")
	}
	devOidProp := devices[0].DeviceObject().GetProperty(bacnet.ObjectIdentifier)
	if devOidProp == nil {
		return nil, fmt.Errorf("device has no ObjectIdentifier")
	}
	devOid, ok := devOidProp.GetValue().(*encoding.BACnetObjectIdentifier)
	if !ok {
		return nil, fmt.Errorf("device ObjectIdentifier wrong type")
	}

	// Determine which properties to include.
	covProps := src.COVProperties()
	propIDs := covProps
	if sub.propertyID != nil {
		propIDs = []bacnet.PropertyIdentifier{*sub.propertyID}
	}

	values := make([]COVPropertyValue, 0, len(propIDs))
	for _, pid := range propIDs {
		prop := src.GetProperty(pid)
		if prop == nil {
			continue
		}
		valBytes, err := prop.MarshalValue()
		if err != nil {
			continue
		}
		var cpv COVPropertyValue
		cpv.propertyIdentifier.SetValue(uint32(pid))
		cpv.value = encoding.NewAbstract(valBytes)
		values = append(values, cpv)
		sub.setLastNotified(pid, valBytes)
	}

	var notif COVNotificationRequest
	notif.subscriberProcessIdentifier.SetValue(uint64(sub.subscriberProcessID))
	notif.initiatingDeviceIdentifier.SetFromValues(devOid.ObjType(), devOid.Instance())
	notif.monitoredObjectIdentifier.SetFromValues(sub.objectType, sub.objectInstance)
	notif.timeRemaining.SetValue(uint64(sub.timeRemaining()))
	notif.listOfValues = values

	return notif.Marshal()
}

// --- Client-side methods ---

// SubscribeCOV sends a SubscribeCOV request and waits for SimpleAck.
func (sh *ServiceHandler) SubscribeCOV(
	ctx context.Context,
	dest *bacnet.BACnetAddress,
	processID uint32,
	objType uint16,
	objInstance uint32,
	confirmed bool,
	lifetime uint32,
) error {
	if err := sh.mayInitiate(); err != nil {
		return err
	}
	var req SubscribeCOVRequest
	req.subscriberProcessIdentifier.SetValue(uint64(processID))
	req.monitoredObjectIdentifier.SetFromValues(objType, objInstance)
	var confirmedBool encoding.Boolean
	confirmedBool.SetValue(confirmed)
	req.issueConfirmedNotifications.Set(&confirmedBool)
	var lt encoding.Unsigned
	lt.SetValue(uint64(lifetime))
	req.lifetime.Set(&lt)

	data, err := req.Marshal()
	if err != nil {
		return fmt.Errorf("SubscribeCOV: marshal: %w", err)
	}
	future := sh.applicationEntity.SendConfServRequest(
		bacnet.ConfirmedServiceChoiceSubscribeCov,
		dest, true, networklayer.NormalPriority, data,
	)
	resp := future.WaitResponse(ctx)
	if err := responseError(ctx, "SubscribeCOV", resp); err != nil {
		return err
	}
	return nil
}

// CancelCOV sends a SubscribeCOV cancellation (tags [2],[3] absent).
func (sh *ServiceHandler) CancelCOV(
	ctx context.Context,
	dest *bacnet.BACnetAddress,
	processID uint32,
	objType uint16,
	objInstance uint32,
) error {
	if err := sh.mayInitiate(); err != nil {
		return err
	}
	var req SubscribeCOVRequest
	req.subscriberProcessIdentifier.SetValue(uint64(processID))
	req.monitoredObjectIdentifier.SetFromValues(objType, objInstance)
	// No issueConfirmedNotifications and no lifetime → cancel.

	data, err := req.Marshal()
	if err != nil {
		return fmt.Errorf("CancelCOV: marshal: %w", err)
	}
	future := sh.applicationEntity.SendConfServRequest(
		bacnet.ConfirmedServiceChoiceSubscribeCov,
		dest, true, networklayer.NormalPriority, data,
	)
	resp := future.WaitResponse(ctx)
	if err := responseError(ctx, "CancelCOV", resp); err != nil {
		return err
	}
	return nil
}

// SubscribeCOVProperty sends a SubscribeCOVProperty request and waits for SimpleAck.
func (sh *ServiceHandler) SubscribeCOVProperty(
	ctx context.Context,
	dest *bacnet.BACnetAddress,
	processID uint32,
	objType uint16,
	objInstance uint32,
	propID bacnet.PropertyIdentifier,
	propArrayIndex *uint,
	covIncrement *float32,
	confirmed bool,
	lifetime uint32,
) error {
	if err := sh.mayInitiate(); err != nil {
		return err
	}
	var req SubscribeCOVPropertyRequest
	req.subscriberProcessIdentifier.SetValue(uint64(processID))
	req.monitoredObjectIdentifier.SetFromValues(objType, objInstance)
	var confirmedBool encoding.Boolean
	confirmedBool.SetValue(confirmed)
	req.issueConfirmedNotifications.Set(&confirmedBool)
	var lt encoding.Unsigned
	lt.SetValue(uint64(lifetime))
	req.lifetime.Set(&lt)
	req.monitoredPropertyReference.propertyIdentifier.SetValue(uint32(propID))
	if propArrayIndex != nil {
		var idx encoding.Unsigned
		idx.SetValue(uint64(*propArrayIndex))
		req.monitoredPropertyReference.propertyArrayIndex.Set(&idx)
	}
	if covIncrement != nil {
		var incr encoding.Real
		incr.SetValue(*covIncrement)
		req.covIncrement.Set(&incr)
	}

	data, err := req.Marshal()
	if err != nil {
		return fmt.Errorf("SubscribeCOVProperty: marshal: %w", err)
	}
	future := sh.applicationEntity.SendConfServRequest(
		bacnet.ConfirmedServiceChoiceSubscribeCovProperty,
		dest, true, networklayer.NormalPriority, data,
	)
	resp := future.WaitResponse(ctx)
	if err := responseError(ctx, "SubscribeCOVProperty", resp); err != nil {
		return err
	}
	return nil
}
