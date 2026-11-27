package servicelayer

import (
	"context"
	"errors"
	"fmt"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/applicationlayer"
	"github.com/REQUEA/bacnet/internal/encoding"
	"github.com/REQUEA/bacnet/networklayer"
)

// ErrNoResponse is the error of a confirmed request that got no answer after
// the retries.
var ErrNoResponse = errors.New("no response")

// ErrConstructedValue is returned by ReadPropertyValues for a property whose
// values are of a constructed type, which ReadPropertyRaw returns undecoded.
var ErrConstructedValue = encoding.ErrNotApplicationTagged

// ErrorResponse is the error of a confirmed request the server answered with
// an Error PDU.
type ErrorResponse struct {
	Service string
	Class   bacnet.ErrorClass
	Code    bacnet.ErrorCode
}

func (e *ErrorResponse) Error() string {
	return fmt.Sprintf("%s: error %v/%v", e.Service, e.Class, e.Code)
}

// RejectResponse is the error of a confirmed request the server rejected.
type RejectResponse struct {
	Service string
	Reason  bacnet.RejectReason
}

func (e *RejectResponse) Error() string {
	return fmt.Sprintf("%s: rejected: %v", e.Service, e.Reason)
}

// AbortResponse is the error of a confirmed request whose transaction was
// aborted, by the server or, if Local, by this device.
type AbortResponse struct {
	Service string
	Reason  bacnet.AbortReason
	Local   bool
}

func (e *AbortResponse) Error() string {
	by := "the server"
	if e.Local {
		by = "this device"
	}
	return fmt.Sprintf("%s: aborted by %s: %v", e.Service, by, e.Reason)
}

// NetworkRejectResponse is the error of a confirmed request a router
// rejected with Reject-Message-To-Network.
type NetworkRejectResponse struct {
	Service string
	Reason  networklayer.RejectReason
	Network bacnet.NetworkNumber
}

func (e *NetworkRejectResponse) Error() string {
	return fmt.Sprintf("%s: rejected by a router for network %d: %v", e.Service, e.Network, e.Reason)
}

// responseError returns the error of a confirmed request of service that
// ended with resp, nil if it was acknowledged. A nil resp means ctx ended
// first.
func responseError(ctx context.Context, service string, resp *applicationlayer.ConfServResponse) error {
	if resp == nil {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("%s: %w", service, err)
		}
		return fmt.Errorf("%s: %w", service, ErrNoResponse)
	}
	switch resp.Type {
	case applicationlayer.ResponseConfirm:
		return nil
	case applicationlayer.ResponseError:
		e := &ErrorResponse{Service: service}
		if resp.Indication != nil {
			e.Class, e.Code = decodeErrorClassAndCode(resp.Indication.Data)
		}
		return e
	case applicationlayer.ResponseReject:
		return &RejectResponse{Service: service, Reason: bacnet.RejectReason(resp.Reason)}
	case applicationlayer.ResponseAbort:
		return &AbortResponse{Service: service, Reason: bacnet.AbortReason(resp.Reason), Local: resp.Local}
	case applicationlayer.ResponseNetworkReject:
		e := &NetworkRejectResponse{Service: service}
		if r := resp.NetworkReject; r != nil {
			e.Reason, e.Network = r.Reason, r.Network
		}
		return e
	case applicationlayer.ResponseTimeout:
		return fmt.Errorf("%s: %w", service, ErrNoResponse)
	}
	return fmt.Errorf("%s: unknown response type %d", service, resp.Type)
}

// decodeErrorClassAndCode returns the class and code that start the error
// of an Error PDU. Services whose error is a SEQUENCE (WritePropertyMultiple,
// CreateObject, ...) put them in context tag [0]. It returns Device/Other
// if they cannot be read.
func decodeErrorClassAndCode(data []byte) (bacnet.ErrorClass, bacnet.ErrorCode) {
	if len(data) > 0 && data[0] == openingTag(0) {
		data = data[1:]
	}
	var class, code encoding.Enumerated
	rest, err := class.Unmarshal(data)
	if err == nil {
		_, err = code.Unmarshal(rest)
	}
	if err != nil {
		return bacnet.DeviceError, bacnet.Other
	}
	return bacnet.ErrorClass(class.Value()), bacnet.ErrorCode(code.Value()) //nolint:gosec // error classes are < 2^16
}
