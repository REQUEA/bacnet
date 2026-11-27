package servicelayer

import (
	"context"
	"errors"
	"testing"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/applicationlayer"
	"github.com/REQUEA/bacnet/internal/encoding"
	"github.com/REQUEA/bacnet/networklayer"
)

// The client reports the server's Error with its class and code, for plain
// errors and for the WritePropertyMultiple-Error SEQUENCE.
func TestClientErrorResponse(t *testing.T) {
	client, _, serverAddr := makeLoopbackPair(t)
	ctx, cancel := reqCtx(t)
	defer cancel()

	_, err := client.ReadProperty(ctx, serverAddr, uint16(bacnet.AnalogInput), 999, bacnet.PresentValue, nil)
	var er *ErrorResponse
	if !errors.As(err, &er) || er.Class != bacnet.ObjectError || er.Code != bacnet.UnknownObject {
		t.Errorf("ReadProperty of an unknown object: %v", err)
	}
	if want := "ReadProperty: error ObjectError/UnknownObject"; err == nil || err.Error() != want {
		t.Errorf("message %q, want %q", err, want)
	}

	var spec WriteAccessSpec
	spec.ObjectIdentifier.SetFromValues(uint16(bacnet.BacnetDevice), 1000)
	spec.ListOfProperties = []WritePropertyValue{wpmValue(bacnet.VendorIdentifier, []byte{0x21, 0x63})}
	err = client.WritePropertyMultiple(ctx, serverAddr, []WriteAccessSpec{spec})
	if !errors.As(err, &er) || er.Class != bacnet.PropertyError || er.Code != bacnet.WriteAccessDenied {
		t.Errorf("WritePropertyMultiple of a read-only property: %v", err)
	}
}

func TestClientRejectResponse(t *testing.T) {
	client, _, serverAddr := makeLoopbackPair(t)
	ctx, cancel := reqCtx(t)
	defer cancel()

	_, err := client.ReadRange(ctx, serverAddr, ReadRangeSpec{
		ObjType: uint16(bacnet.BacnetDevice), Instance: 1000, PropID: bacnet.ObjectList,
		ByPosition: &ReadRangeByPosition{ReferenceIndex: 1, Count: 0},
	})
	var rr *RejectResponse
	if !errors.As(err, &rr) || rr.Reason != bacnet.RejectReasonParameterOutOfRange {
		t.Errorf("ReadRange with a count of zero: %v", err)
	}
	if want := "ReadRange: rejected: parameter-out-of-range"; err == nil || err.Error() != want {
		t.Errorf("message %q, want %q", err, want)
	}
}

func TestResponseErrorKinds(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		resp *applicationlayer.ConfServResponse
		want string
	}{
		{&applicationlayer.ConfServResponse{Type: applicationlayer.ResponseAbort, Reason: uint8(bacnet.AbortReasonSegmentationNotSupported)},
			"ReadProperty: aborted by the server: segmentation-not-supported"},
		{&applicationlayer.ConfServResponse{Type: applicationlayer.ResponseAbort, Reason: uint8(bacnet.AbortReasonInvalidApduInThisState), Local: true},
			"ReadProperty: aborted by this device: invalid-apdu-in-this-state"},
		{&applicationlayer.ConfServResponse{Type: applicationlayer.ResponseNetworkReject, NetworkReject: &networklayer.NReportIndication{Reason: networklayer.RejectReasonNoRoute, Network: 5}},
			"ReadProperty: rejected by a router for network 5: no route"},
		{&applicationlayer.ConfServResponse{Type: applicationlayer.ResponseTimeout}, "ReadProperty: no response"},
		{&applicationlayer.ConfServResponse{Type: applicationlayer.ResponseError, Indication: &applicationlayer.APDUIndication{
			Data: append(encoding.MarshalEnumerated(uint32(bacnet.PropertyError)), encoding.MarshalEnumerated(uint32(bacnet.UnknownProperty))...),
		}}, "ReadProperty: error PropertyError/UnknownProperty"},
	}
	for _, tt := range tests {
		if err := responseError(ctx, "ReadProperty", tt.resp); err == nil || err.Error() != tt.want {
			t.Errorf("%q, want %q", err, tt.want)
		}
	}
	if err := responseError(ctx, "ReadProperty", &applicationlayer.ConfServResponse{Type: applicationlayer.ResponseTimeout}); !errors.Is(err, ErrNoResponse) {
		t.Errorf("timeout: %v is not ErrNoResponse", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := responseError(cancelled, "ReadProperty", nil); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
}
