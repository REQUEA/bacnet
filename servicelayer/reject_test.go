package servicelayer

import (
	"bytes"
	"testing"

	"github.com/REQUEA/bacnet"
)

// A malformed request, or one for a service the device does not execute, is
// answered with a Reject PDU naming the reason (ASHRAE 135, 18.8).
func TestMalformedRequestsAreRejected(t *testing.T) {
	const (
		device1000    = "\x0c\x02\x00\x03\xe8"
		presentValue  = "\x19\x55"
		dcc           = bacnet.ConfirmedServiceChoiceDeviceCommunicationControl
		readProperty  = bacnet.ConfirmedServiceChoiceReadProperty
		subscribeCOV  = bacnet.ConfirmedServiceChoiceSubscribeCov
		atomicRead    = bacnet.BACnetConfirmedServiceChoice(6)
		writeProperty = bacnet.ConfirmedServiceChoiceWriteProperty
	)
	tests := []struct {
		name    string
		choice  bacnet.BACnetConfirmedServiceChoice
		request string
		want    bacnet.RejectReason
	}{
		{"service not executed", atomicRead, device1000, bacnet.RejectReasonUnrecognizedService},
		{"missing property-identifier", readProperty, device1000, bacnet.RejectReasonMissingRequiredParameter},
		{"missing object-identifier", readProperty, presentValue, bacnet.RejectReasonMissingRequiredParameter},
		{"tags out of order", readProperty, presentValue + device1000, bacnet.RejectReasonInvalidTag},
		{"repeated tag", readProperty, device1000 + device1000 + presentValue, bacnet.RejectReasonInvalidTag},
		{"extra parameter", readProperty, device1000 + presentValue + "\x39\x01", bacnet.RejectReasonTooManyArguments},
		{"missing property-value", writeProperty, device1000 + presentValue, bacnet.RejectReasonMissingRequiredParameter},
		{"data after the request", subscribeCOV, "\x09\x01\x1c\x00\x00\x00\x01\x59\x00", bacnet.RejectReasonTooManyArguments},
		{"undefined enable-disable", dcc, "\x19\x03", bacnet.RejectReasonUndefinedEnumeration},
		{"empty ReadPropertyMultiple", bacnet.ConfirmedServiceChoiceReadPropertyMultiple, "", bacnet.RejectReasonMissingRequiredParameter},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sh, mock := makeTestSetup()
			sh.RegisterCOVServices()
			invokeID := uint(i + 1)
			injectAndWait(sh, buildConfirmedServiceAPDU(invokeID, tt.choice, []byte(tt.request)))
			want := []byte{0x60, byte(invokeID), byte(tt.want)}
			if pdu := lastPDU(t, mock); !bytes.Equal(pdu, want) {
				t.Errorf("reply % x, want Reject %v (% x)", pdu, tt.want, want)
			}
		})
	}
}
