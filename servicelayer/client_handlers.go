package servicelayer

import (
	"context"
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
	"github.com/REQUEA/bacnet/networklayer"
)

// ReadPropertyRaw sends a ReadProperty request to dest and waits for the response.
// On success, returns the raw application-tagged property value bytes from the ACK.
// Pass nil for arrayIndex to read the whole property.
func (sh *ServiceHandler) ReadPropertyRaw(
	ctx context.Context,
	dest *bacnet.BACnetAddress,
	objType uint16,
	instance uint32,
	propID bacnet.PropertyIdentifier,
	arrayIndex *uint,
) ([]byte, error) {
	if err := sh.mayInitiate(); err != nil {
		return nil, err
	}
	var req ReadPropertyRequest
	req.objectIdentifier.SetFromValues(objType, instance)
	req.propertyIdentifier.SetValue(uint32(propID))
	if arrayIndex != nil {
		var idx encoding.Unsigned
		idx.SetValue(uint64(*arrayIndex))
		req.propertyArrayIndex.Set(&idx)
	}
	data, err := req.Marshal()
	if err != nil {
		return nil, fmt.Errorf("ReadProperty: could not marshal request: %w", err)
	}
	future := sh.applicationEntity.SendConfServRequest(
		bacnet.ConfirmedServiceChoiceReadProperty,
		dest, true, networklayer.NormalPriority, data,
	)
	resp := future.WaitResponse(ctx)
	if err := responseError(ctx, "ReadProperty", resp); err != nil {
		return nil, err
	}
	var ack ReadPropertyAck
	if _, err := ack.Unmarshal(resp.Indication.Data); err != nil {
		return nil, fmt.Errorf("ReadProperty: could not unmarshal ACK: %w", err)
	}
	return ack.propertyValue.Value(), nil
}

// ReadProperty sends a ReadProperty request and returns the decoded Go value.
// The concrete type depends on the BACnet application tag in the response
// (float32 for Real, bool for Boolean, uint64 for Unsigned, string for CharacterString, etc.).
//
// A property holding one value returns that value. One holding none or
// several, such as a whole array or list, returns them as []any; an array
// or list that happens to hold one element returns that element alone, so
// use ReadPropertyValues to always get a slice. Values of a constructed type
// (context-tagged) are returned as the raw []byte of the whole property.
func (sh *ServiceHandler) ReadProperty(
	ctx context.Context,
	dest *bacnet.BACnetAddress,
	objType uint16,
	instance uint32,
	propID bacnet.PropertyIdentifier,
	arrayIndex *uint,
) (interface{}, error) {
	raw, err := sh.ReadPropertyRaw(ctx, dest, objType, instance, propID, arrayIndex)
	if err != nil {
		return nil, err
	}
	values, err := encoding.DecodeApplicationValues(raw)
	switch {
	case errors.Is(err, ErrConstructedValue):
		return raw, nil
	case err != nil:
		return nil, fmt.Errorf("ReadProperty: %w", err)
	case len(values) == 1:
		return values[0], nil
	default:
		return values, nil
	}
}

// ReadPropertyValues sends a ReadProperty request and returns every value of
// the property, decoded as by ReadProperty: one element for a single value,
// all the elements of an array or list (none for an empty one). It returns
// ErrConstructedValue for values of a constructed type.
func (sh *ServiceHandler) ReadPropertyValues(
	ctx context.Context,
	dest *bacnet.BACnetAddress,
	objType uint16,
	instance uint32,
	propID bacnet.PropertyIdentifier,
	arrayIndex *uint,
) ([]any, error) {
	raw, err := sh.ReadPropertyRaw(ctx, dest, objType, instance, propID, arrayIndex)
	if err != nil {
		return nil, err
	}
	values, err := encoding.DecodeApplicationValues(raw)
	if err != nil {
		return nil, fmt.Errorf("ReadProperty: %w", err)
	}
	return values, nil
}

// WriteProperty sends a WriteProperty request to dest and waits for the response.
// valueBytes are the pre-encoded application-tagged property value bytes.
// Pass nil for arrayIndex to write the whole property.
// Pass nil for priority to use default priority.
func (sh *ServiceHandler) WriteProperty(
	ctx context.Context,
	dest *bacnet.BACnetAddress,
	objType uint16,
	instance uint32,
	propID bacnet.PropertyIdentifier,
	arrayIndex *uint,
	valueBytes []byte,
	priority *uint8,
) error {
	if err := sh.mayInitiate(); err != nil {
		return err
	}
	var req WritePropertyRequest
	req.objectIdentifier.SetFromValues(objType, instance)
	req.propertyIdentifier.SetValue(uint32(propID))
	if arrayIndex != nil {
		var idx encoding.Unsigned
		idx.SetValue(uint64(*arrayIndex))
		req.propertyArrayIndex.Set(&idx)
	}
	req.propertyValue = encoding.NewAbstract(valueBytes)
	if priority != nil {
		var prio encoding.Unsigned
		prio.SetValue(uint64(*priority))
		req.priority.Set(&prio)
	}
	data, err := req.Marshal()
	if err != nil {
		return fmt.Errorf("WriteProperty: could not marshal request: %w", err)
	}
	future := sh.applicationEntity.SendConfServRequest(
		bacnet.ConfirmedServiceChoiceWriteProperty,
		dest, true, networklayer.NormalPriority, data,
	)
	resp := future.WaitResponse(ctx)
	if err := responseError(ctx, "WriteProperty", resp); err != nil {
		return err
	}
	return nil
}

// maxPasswordLength is the length limit of the password of
// DeviceCommunicationControl and ReinitializeDevice (ASHRAE 135, 16.1.1.1.3
// and 16.4.1.1.2).
const maxPasswordLength = 20

// DeviceCommunicationControl sends a DeviceCommunicationControl request to
// dest (ASHRAE 135, 16.1) and waits for the response. duration is in minutes,
// 0 for no limit; it is ignored by the device for CommunicationEnable. An
// empty password sends none.
func (sh *ServiceHandler) DeviceCommunicationControl(
	ctx context.Context,
	dest *bacnet.BACnetAddress,
	state bacnet.CommunicationState,
	duration uint16,
	password string,
) error {
	const service = "DeviceCommunicationControl"
	req := DeviceCommunicationControlRequest{Duration: duration, State: state}
	if err := setPassword(service, password, req.SetPassword); err != nil {
		return err
	}
	return sh.sendSimpleRequest(ctx, dest, service, bacnet.ConfirmedServiceChoiceDeviceCommunicationControl, &req)
}

// ReinitializeDevice sends a ReinitializeDevice request to dest (ASHRAE 135,
// 16.4) and waits for the response. An empty password sends none.
func (sh *ServiceHandler) ReinitializeDevice(
	ctx context.Context,
	dest *bacnet.BACnetAddress,
	state bacnet.ReinitializedState,
	password string,
) error {
	const service = "ReinitializeDevice"
	req := ReinitializeDeviceRequest{State: state}
	if err := setPassword(service, password, req.SetPassword); err != nil {
		return err
	}
	return sh.sendSimpleRequest(ctx, dest, service, bacnet.ConfirmedServiceChoiceReinitializeDevice, &req)
}

func setPassword(service, password string, set func(string)) error {
	if password == "" {
		return nil
	}
	if n := utf8.RuneCountInString(password); n > maxPasswordLength {
		return fmt.Errorf("%s: password of %d characters, at most %d", service, n, maxPasswordLength)
	}
	set(password)
	return nil
}

// sendSimpleRequest sends a confirmed request answered by a Simple-ACK.
func (sh *ServiceHandler) sendSimpleRequest(
	ctx context.Context,
	dest *bacnet.BACnetAddress,
	service string,
	choice bacnet.BACnetConfirmedServiceChoice,
	req interface{ Marshal() ([]byte, error) },
) error {
	if err := sh.mayInitiate(); err != nil {
		return err
	}
	data, err := req.Marshal()
	if err != nil {
		return fmt.Errorf("%s: could not marshal request: %w", service, err)
	}
	future := sh.applicationEntity.SendConfServRequest(choice, dest, true, networklayer.NormalPriority, data)
	return responseError(ctx, service, future.WaitResponse(ctx))
}

// ReadPropertyMultiple sends a ReadPropertyMultiple request to dest and waits for the response.
func (sh *ServiceHandler) ReadPropertyMultiple(
	ctx context.Context,
	dest *bacnet.BACnetAddress,
	specs []ReadAccessSpec,
) ([]ReadAccessResult, error) {
	if err := sh.mayInitiate(); err != nil {
		return nil, err
	}
	req := ReadPropertyMultipleRequest{AccessSpecs: specs}
	data, err := req.Marshal()
	if err != nil {
		return nil, fmt.Errorf("ReadPropertyMultiple: could not marshal request: %w", err)
	}
	future := sh.applicationEntity.SendConfServRequest(
		bacnet.ConfirmedServiceChoiceReadPropertyMultiple,
		dest, true, networklayer.NormalPriority, data,
	)
	resp := future.WaitResponse(ctx)
	if err := responseError(ctx, "ReadPropertyMultiple", resp); err != nil {
		return nil, err
	}
	results, err := UnmarshalRPMAck(resp.Indication.Data)
	if err != nil {
		return nil, fmt.Errorf("ReadPropertyMultiple: could not unmarshal ACK: %w", err)
	}
	return results, nil
}
