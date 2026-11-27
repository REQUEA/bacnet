package bacnet

import "strconv"

// RejectReason is the reason carried by a Reject PDU (ASHRAE 135, 21,
// BACnetRejectReason). It is not an ErrorCode: the ErrorCode values named
// Reject... are what an Error PDU reports for a rejected request.
type RejectReason uint8

//go:generate stringer -type=RejectReason -trimprefix=RejectReason
const (
	RejectReasonOther                    RejectReason = 0
	RejectReasonBufferOverflow           RejectReason = 1
	RejectReasonInconsistentParameters   RejectReason = 2
	RejectReasonInvalidParameterDataType RejectReason = 3
	RejectReasonInvalidTag               RejectReason = 4
	RejectReasonMissingRequiredParameter RejectReason = 5
	RejectReasonParameterOutOfRange      RejectReason = 6
	RejectReasonTooManyArguments         RejectReason = 7
	RejectReasonUndefinedEnumeration     RejectReason = 8
	RejectReasonUnrecognizedService      RejectReason = 9
)

// AbortReason is the reason carried by an Abort PDU (ASHRAE 135, 21,
// BACnetAbortReason). It is not an ErrorCode: the ErrorCode values named
// Abort... are what an Error PDU reports for an aborted transaction.
type AbortReason uint8

//go:generate stringer -type=AbortReason -trimprefix=AbortReason
const (
	AbortReasonOther                         AbortReason = 0
	AbortReasonBufferOverflow                AbortReason = 1
	AbortReasonInvalidApduInThisState        AbortReason = 2
	AbortReasonPreemptedByHigherPriorityTask AbortReason = 3
	AbortReasonSegmentationNotSupported      AbortReason = 4
	AbortReasonSecurityError                 AbortReason = 5
	AbortReasonInsufficientSecurity          AbortReason = 6
	AbortReasonWindowSizeOutOfRange          AbortReason = 7
	AbortReasonApplicationExceededReplyTime  AbortReason = 8
	AbortReasonOutOfResources                AbortReason = 9
	AbortReasonTsmTimeout                    AbortReason = 10
	AbortReasonApduTooLong                   AbortReason = 11
)

var rejectReasonNames = [...]string{
	"other", "buffer-overflow", "inconsistent-parameters", "invalid-parameter-data-type",
	"invalid-tag", "missing-required-parameter", "parameter-out-of-range",
	"too-many-arguments", "undefined-enumeration", "unrecognized-service",
}

func (r RejectReason) String() string {
	if int(r) < len(rejectReasonNames) {
		return rejectReasonNames[r]
	}
	return "reject-reason(" + strconv.Itoa(int(r)) + ")"
}

var abortReasonNames = [...]string{
	"other", "buffer-overflow", "invalid-apdu-in-this-state", "preempted-by-higher-priority-task",
	"segmentation-not-supported", "security-error", "insufficient-security",
	"window-size-out-of-range", "application-exceeded-reply-time", "out-of-resources",
	"tsm-timeout", "apdu-too-long",
}

func (r AbortReason) String() string {
	if int(r) < len(abortReasonNames) {
		return abortReasonNames[r]
	}
	return "abort-reason(" + strconv.Itoa(int(r)) + ")"
}
