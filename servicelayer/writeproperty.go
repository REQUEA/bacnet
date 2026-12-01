package servicelayer

import (
	"fmt"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/applicationlayer"
	"github.com/REQUEA/bacnet/internal/encoding"
	"github.com/REQUEA/bacnet/logger"
	"github.com/REQUEA/bacnet/objectmodel"
)

type WritePropertyService struct {
	serviceHandler *ServiceHandler
}

func (s *WritePropertyService) GetDevice(request []byte) *objectmodel.Device {
	return s.serviceHandler.findDeviceForRequest(request)
}

func (s *WritePropertyService) HandleConfServIndication(indication *applicationlayer.APDUIndication) {
	var req WritePropertyRequest
	sendErr := func(class bacnet.ErrorClass, code bacnet.ErrorCode) {
		if err := s.serviceHandler.applicationEntity.SendErrorResponse(
			indication.InvokeID, indication.Source,
			bacnet.ConfirmedServiceChoiceWriteProperty,
			class, code,
		); err != nil {
			logger.Error("could not send error response: ", err)
		}
	}

	if !s.serviceHandler.decodeRequest(indication, bacnet.ConfirmedServiceChoiceWriteProperty, &req) {
		return
	}
	src, _ := s.serviceHandler.resolveObject(req.objectIdentifier.ObjType(), req.objectIdentifier.Instance())
	if src == nil {
		sendErr(bacnet.ObjectError, bacnet.UnknownObject)
		return
	}
	propID := bacnet.PropertyIdentifier(req.propertyIdentifier.Value())
	prop := src.GetProperty(propID)
	if prop == nil {
		sendErr(bacnet.PropertyError, bacnet.UnknownProperty)
		return
	}
	if !prop.IsWritable() {
		sendErr(bacnet.PropertyError, bacnet.WriteAccessDenied)
		return
	}
	if err := writeValue(prop, req.propertyValue.Value(), req.propertyArrayIndex, req.priority); err != nil {
		if s.serviceHandler.dropOnCommunicationFailure(indication, err) {
			return
		}
		logger.Error("could not write property value: ", err)
		sendErr(objectmodel.ErrorClassAndCode(err, bacnet.PropertyError, bacnet.InvalidDataType))
		return
	}
	s.serviceHandler.notifyWrite(src, propID)
	// SimpleAck
	if err := s.serviceHandler.applicationEntity.SendConfServResponse(
		indication.InvokeID, indication.Source,
		bacnet.ConfirmedServiceChoiceWriteProperty,
		nil,
	); err != nil {
		logger.Error("could not send WriteProperty response: ", err)
	}
}

type WritePropertyRequest struct {
	objectIdentifier   encoding.BACnetObjectIdentifier
	propertyIdentifier encoding.BACnetPropertyIdentifier
	propertyArrayIndex encoding.Optional[*encoding.Unsigned]
	propertyValue      encoding.Abstract
	priority           encoding.Optional[*encoding.Unsigned]
}

func (r *WritePropertyRequest) Unmarshal(buf []byte) ([]byte, error) {
	remaining := buf
	seq := sequence{names: []string{"object-identifier", "property-identifier", "", "property-value"}}
	for len(remaining) > 0 {
		tag, err := encoding.ReadTag(remaining)
		if err != nil {
			return remaining, fmt.Errorf("failed to read tag: %w", err)
		}
		if err := seq.check(tag); err != nil {
			return remaining, err
		}
		switch tag {
		case 0:
			remaining, err = r.objectIdentifier.Unmarshal(remaining)
			if err != nil {
				return remaining, fmt.Errorf("error reading object-identifier: %w", err)
			}
		case 1:
			remaining, err = r.propertyIdentifier.Unmarshal(remaining)
			if err != nil {
				return remaining, fmt.Errorf("error reading property-identifier: %w", err)
			}
		case 2:
			var arrayIndex encoding.Unsigned
			remaining, err = arrayIndex.Unmarshal(remaining)
			if err != nil {
				return remaining, fmt.Errorf("error reading property-array-index: %w", err)
			}
			r.propertyArrayIndex.Set(&arrayIndex)
		case 3:
			remaining, err = r.propertyValue.Unmarshal(remaining)
			if err != nil {
				return remaining, fmt.Errorf("error reading property-value: %w", err)
			}
		case 4:
			var prio encoding.Unsigned
			remaining, err = prio.Unmarshal(remaining)
			if err != nil {
				return remaining, fmt.Errorf("error reading priority: %w", err)
			}
			r.priority.Set(&prio)
		default:
			return remaining, rejectf(bacnet.RejectReasonTooManyArguments, "unexpected tag %d", tag)
		}
	}
	return remaining, seq.require(0, 1, 3)
}

func (r *WritePropertyRequest) Marshal() ([]byte, error) {
	result := make([]byte, 0)
	tmp, err := r.objectIdentifier.MarshalTagged(0)
	if err != nil {
		return nil, err
	}
	result = append(result, tmp...)
	tmp, err = r.propertyIdentifier.MarshalTagged(1)
	if err != nil {
		return nil, err
	}
	result = append(result, tmp...)
	if r.propertyArrayIndex.Present() {
		tmp, err = r.propertyArrayIndex.Get().MarshalTagged(2)
		if err != nil {
			return nil, err
		}
		result = append(result, tmp...)
	}
	tmp, err = r.propertyValue.MarshalTagged(3)
	if err != nil {
		return nil, err
	}
	result = append(result, tmp...)
	if r.priority.Present() {
		tmp, err = r.priority.Get().MarshalTagged(4)
		if err != nil {
			return nil, err
		}
		result = append(result, tmp...)
	}
	return result, nil
}

// writeValue writes application-tagged data to prop, or to one element of it
// if index is present. The Present_Value of a commandable object is
// commanded at the given priority, DefaultPriority if absent; other
// properties ignore the priority (ASHRAE 135, 15.9.1.1.5).
func writeValue(
	prop objectmodel.Property,
	data []byte,
	index encoding.Optional[*encoding.Unsigned],
	priority encoding.Optional[*encoding.Unsigned],
) error {
	if index.Present() {
		if _, ok := prop.(objectmodel.ArrayProperty); !ok {
			return objectmodel.NewAccessError(bacnet.PropertyError, bacnet.PropertyIsNotAnArray, nil)
		}
		w, ok := prop.(objectmodel.ArrayElementWriter)
		if !ok {
			return objectmodel.NewAccessError(bacnet.PropertyError, bacnet.WriteAccessDenied, nil)
		}
		return w.UnmarshalValueAt(uint(min(index.Get().Value(), 1<<32-1)), data)
	}
	if cp, ok := prop.(objectmodel.CommandableProperty); ok {
		p := uint(objectmodel.DefaultPriority)
		if priority.Present() {
			p = uint(min(priority.Get().Value(), 1<<16)) // out of range either way
		}
		return cp.CommandAt(data, p)
	}
	return prop.UnmarshalValue(data)
}

// notifyWrite sends the COV notifications for a write of propID. A new
// Relinquish_Default can change Present_Value, so it is notified too.
// Out_Of_Service and Reliability change Status_Flags, and Out_Of_Service the
// Present_Value shown by an input: a notification carries all the COV
// properties, so notifying Status_Flags covers both.
func (sh *ServiceHandler) notifyWrite(src propertySource, propID bacnet.PropertyIdentifier) {
	covSrc, ok := src.(covCapable)
	if !ok {
		return
	}
	switch propID {
	case bacnet.RelinquishDefault:
		sh.CheckAndNotifyCOV(covSrc, bacnet.PresentValue)
	case bacnet.OutOfService, bacnet.Reliability:
		sh.CheckAndNotifyCOV(covSrc, bacnet.StatusFlags)
		return
	}
	sh.CheckAndNotifyCOV(covSrc, propID)
}
