package servicelayer

import (
	"context"
	"fmt"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/applicationlayer"
	"github.com/REQUEA/bacnet/internal/encoding"
	"github.com/REQUEA/bacnet/logger"
	"github.com/REQUEA/bacnet/networklayer"
	"github.com/REQUEA/bacnet/objectmodel"
)

// WritePropertyValue holds a single property write operation.
type WritePropertyValue struct {
	PropertyIdentifier encoding.BACnetPropertyIdentifier
	PropertyArrayIndex encoding.Optional[*encoding.Unsigned]
	Value              encoding.Abstract
	Priority           encoding.Optional[*encoding.Unsigned]
}

// WriteAccessSpec is a single object with a list of property values (used in WPM requests).
type WriteAccessSpec struct {
	ObjectIdentifier encoding.BACnetObjectIdentifier
	ListOfProperties []WritePropertyValue
}

// WritePropertyMultipleRequest is the WPM service request.
type WritePropertyMultipleRequest struct {
	WriteAccessSpecs []WriteAccessSpec
}

func (r *WritePropertyMultipleRequest) Marshal() ([]byte, error) {
	var result []byte
	for _, spec := range r.WriteAccessSpecs {
		objIDBytes, err := spec.ObjectIdentifier.MarshalTagged(0)
		if err != nil {
			return nil, fmt.Errorf("could not marshal object-identifier: %w", err)
		}
		result = append(result, objIDBytes...)
		result = append(result, openingTag(1))
		for _, pv := range spec.ListOfProperties {
			propIDBytes, err := pv.PropertyIdentifier.MarshalTagged(0)
			if err != nil {
				return nil, fmt.Errorf("could not marshal property-identifier: %w", err)
			}
			result = append(result, propIDBytes...)
			if pv.PropertyArrayIndex.Present() {
				idxBytes, err := pv.PropertyArrayIndex.Get().MarshalTagged(1)
				if err != nil {
					return nil, fmt.Errorf("could not marshal property-array-index: %w", err)
				}
				result = append(result, idxBytes...)
			}
			valBytes, err := pv.Value.MarshalTagged(2)
			if err != nil {
				return nil, fmt.Errorf("could not marshal property-value: %w", err)
			}
			result = append(result, valBytes...)
			if pv.Priority.Present() {
				prioBytes, err := pv.Priority.Get().MarshalTagged(3)
				if err != nil {
					return nil, fmt.Errorf("could not marshal priority: %w", err)
				}
				result = append(result, prioBytes...)
			}
		}
		result = append(result, closingTag(1))
	}
	return result, nil
}

func (r *WritePropertyMultipleRequest) Unmarshal(buf []byte) ([]byte, error) {
	remaining := buf
	for len(remaining) > 0 {
		var spec WriteAccessSpec

		// objectIdentifier [0]
		tag, err := encoding.ReadTag(remaining)
		if err != nil {
			return remaining, fmt.Errorf("expected object-identifier tag: %w", err)
		}
		if tag != 0 {
			return remaining, fmt.Errorf("expected context tag 0 for object-identifier, got %d", tag)
		}
		remaining, err = spec.ObjectIdentifier.Unmarshal(remaining)
		if err != nil {
			return remaining, fmt.Errorf("could not unmarshal object-identifier: %w", err)
		}

		// listOfProperties [1]: opening tag
		if len(remaining) < 1 || remaining[0] != openingTag(1) {
			return remaining, fmt.Errorf("expected opening tag [1] for listOfProperties")
		}
		remaining = remaining[1:]

		// parse property values until closing tag [1]
		for len(remaining) > 0 && remaining[0] != closingTag(1) {
			var pv WritePropertyValue

			// propertyIdentifier [0]
			tag, err = encoding.ReadTag(remaining)
			if err != nil {
				return remaining, fmt.Errorf("error reading property-identifier tag: %w", err)
			}
			if tag != 0 {
				return remaining, fmt.Errorf("expected context tag 0 for property-identifier, got %d", tag)
			}
			remaining, err = pv.PropertyIdentifier.Unmarshal(remaining)
			if err != nil {
				return remaining, fmt.Errorf("could not unmarshal property-identifier: %w", err)
			}

			// optional arrayIndex [1]
			if len(remaining) > 0 {
				nextTag, err2 := encoding.ReadTag(remaining)
				if err2 == nil && nextTag == 1 {
					var arrayIdx encoding.Unsigned
					remaining, err = arrayIdx.Unmarshal(remaining)
					if err != nil {
						return remaining, fmt.Errorf("could not unmarshal property-array-index: %w", err)
					}
					pv.PropertyArrayIndex.Set(&arrayIdx)
				}
			}

			// propertyValue [2]: Abstract opening/closing tags
			nextTag, err2 := encoding.ReadTag(remaining)
			if err2 != nil || nextTag != 2 {
				return remaining, fmt.Errorf("expected context tag 2 for property-value")
			}
			remaining, err = pv.Value.Unmarshal(remaining)
			if err != nil {
				return remaining, fmt.Errorf("could not unmarshal property-value: %w", err)
			}

			// optional priority [3]
			if len(remaining) > 0 && remaining[0] != closingTag(1) {
				nextTag, err2 = encoding.ReadTag(remaining)
				if err2 == nil && nextTag == 3 {
					var prio encoding.Unsigned
					remaining, err = prio.Unmarshal(remaining)
					if err != nil {
						return remaining, fmt.Errorf("could not unmarshal priority: %w", err)
					}
					pv.Priority.Set(&prio)
				}
			}

			spec.ListOfProperties = append(spec.ListOfProperties, pv)
		}

		// consume closing tag [1]
		if len(remaining) < 1 || remaining[0] != closingTag(1) {
			return remaining, fmt.Errorf("expected closing tag [1] for listOfProperties")
		}
		remaining = remaining[1:]

		r.WriteAccessSpecs = append(r.WriteAccessSpecs, spec)
	}
	return remaining, nil
}

// WritePropertyMultipleService is the server-side handler for WPM.
type WritePropertyMultipleService struct {
	serviceHandler *ServiceHandler
}

func (s *WritePropertyMultipleService) GetDevice(request []byte) *objectmodel.Device {
	return s.serviceHandler.findDeviceForRequest(request)
}

func (s *WritePropertyMultipleService) HandleConfServIndication(indication *applicationlayer.APDUIndication) {
	var req WritePropertyMultipleRequest
	sendErr := func(class bacnet.ErrorClass, code bacnet.ErrorCode) {
		if err := s.serviceHandler.applicationEntity.SendErrorResponse(
			indication.InvokeID, indication.Source,
			bacnet.ConfirmedServiceChoiceWritePropertyMultiple,
			class, code,
		); err != nil {
			logger.Error("could not send error response: ", err)
		}
	}

	_, err := req.Unmarshal(indication.Data)
	if err != nil {
		logger.Error("could not unmarshal WritePropertyMultiple request: ", err)
		sendErr(bacnet.ServicesError, bacnet.ServiceRequestDenied)
		return
	}

	// The writes are made in the order of the request. The first one that
	// fails ends the service, and the writes made before it are kept: the
	// WritePropertyMultiple-Error tells the client which write failed
	// (ASHRAE 135, 15.10).
	for _, spec := range req.WriteAccessSpecs {
		src, _ := s.serviceHandler.resolveObject(spec.ObjectIdentifier.ObjType(), spec.ObjectIdentifier.Instance())
		for _, pv := range spec.ListOfProperties {
			class, code, failed := s.write(src, pv)
			if failed {
				s.sendError(indication, class, code, &spec.ObjectIdentifier, pv)
				return
			}
		}
	}

	if err := s.serviceHandler.applicationEntity.SendConfServResponse(
		indication.InvokeID, indication.Source,
		bacnet.ConfirmedServiceChoiceWritePropertyMultiple,
		nil,
	); err != nil {
		logger.Error("could not send WritePropertyMultiple response: ", err)
	}
}

// write makes one write of a WritePropertyMultiple to src, nil if the object
// does not exist. It returns the error class and code, and true, if the
// write failed.
func (s *WritePropertyMultipleService) write(
	src propertySource, pv WritePropertyValue,
) (bacnet.ErrorClass, bacnet.ErrorCode, bool) {
	if src == nil {
		return bacnet.ObjectError, bacnet.UnknownObject, true
	}
	propID := bacnet.PropertyIdentifier(pv.PropertyIdentifier.Value())
	prop := src.GetProperty(propID)
	if prop == nil {
		return bacnet.PropertyError, bacnet.UnknownProperty, true
	}
	if !prop.IsWritable() {
		return bacnet.PropertyError, bacnet.WriteAccessDenied, true
	}
	if err := writeValue(prop, pv.Value.Value(), pv.PropertyArrayIndex, pv.Priority); err != nil {
		logger.Error("could not write property value: ", err)
		class, code := objectmodel.ErrorClassAndCode(err, bacnet.PropertyError, bacnet.InvalidDataType)
		return class, code, true
	}
	s.serviceHandler.notifyWrite(src, propID)
	return 0, 0, false
}

// sendError sends a WritePropertyMultiple-Error: the error, and the first
// failed write attempt as a BACnetObjectPropertyReference.
func (s *WritePropertyMultipleService) sendError(
	indication *applicationlayer.APDUIndication,
	class bacnet.ErrorClass, code bacnet.ErrorCode,
	objectID *encoding.BACnetObjectIdentifier, pv WritePropertyValue,
) {
	payload, err := marshalWPMError(class, code, objectID, pv)
	if err == nil {
		err = s.serviceHandler.applicationEntity.SendErrorPayload(
			indication.InvokeID, indication.Source,
			bacnet.ConfirmedServiceChoiceWritePropertyMultiple, payload)
	}
	if err != nil {
		logger.Error("could not send WritePropertyMultiple error: ", err)
	}
}

// marshalWPMError encodes a WritePropertyMultiple-Error:
//
//	errorType               [0] Error
//	firstFailedWriteAttempt [1] BACnetObjectPropertyReference
func marshalWPMError(
	class bacnet.ErrorClass, code bacnet.ErrorCode,
	objectID *encoding.BACnetObjectIdentifier, pv WritePropertyValue,
) ([]byte, error) {
	result := []byte{openingTag(0)}
	result = append(result, encoding.MarshalEnumerated(uint32(class))...)
	result = append(result, encoding.MarshalEnumerated(uint32(code))...)
	result = append(result, closingTag(0), openingTag(1))
	b, err := objectID.MarshalTagged(0)
	if err != nil {
		return nil, err
	}
	result = append(result, b...)
	if b, err = pv.PropertyIdentifier.MarshalTagged(1); err != nil {
		return nil, err
	}
	result = append(result, b...)
	if pv.PropertyArrayIndex.Present() {
		if b, err = pv.PropertyArrayIndex.Get().MarshalTagged(2); err != nil {
			return nil, err
		}
		result = append(result, b...)
	}
	return append(result, closingTag(1)), nil
}

// WritePropertyMultiple sends a WritePropertyMultiple request and waits for the response.
func (sh *ServiceHandler) WritePropertyMultiple(
	ctx context.Context,
	dest *bacnet.BACnetAddress,
	specs []WriteAccessSpec,
) error {
	if err := sh.mayInitiate(); err != nil {
		return err
	}
	req := WritePropertyMultipleRequest{WriteAccessSpecs: specs}
	data, err := req.Marshal()
	if err != nil {
		return fmt.Errorf("WritePropertyMultiple: could not marshal request: %w", err)
	}
	future := sh.applicationEntity.SendConfServRequest(
		bacnet.ConfirmedServiceChoiceWritePropertyMultiple,
		dest, true, networklayer.NormalPriority, data,
	)
	resp := future.WaitResponse(ctx)
	if resp == nil {
		return fmt.Errorf("WritePropertyMultiple: timeout or cancelled")
	}
	if resp.Type != applicationlayer.ResponseConfirm {
		return fmt.Errorf("WritePropertyMultiple: request failed (response type %d)", resp.Type)
	}
	return nil
}
