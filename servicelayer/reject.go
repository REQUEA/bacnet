package servicelayer

import (
	"errors"
	"fmt"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/applicationlayer"
	"github.com/REQUEA/bacnet/logger"
)

// rejectError is a request decoding error that names its Reject reason.
type rejectError struct {
	reason bacnet.RejectReason
	msg    string
}

func (e *rejectError) Error() string { return e.msg + " (" + e.reason.String() + ")" }

func rejectf(reason bacnet.RejectReason, format string, args ...any) error {
	return &rejectError{reason: reason, msg: fmt.Sprintf(format, args...)}
}

func missingParameter(name string) error {
	return rejectf(bacnet.RejectReasonMissingRequiredParameter, "missing %s", name)
}

// sequence checks that the context tags of a SEQUENCE come in increasing
// order, each at most once, and that the required ones are present. names
// gives the parameters' names by context tag.
type sequence struct {
	names []string
	next  uint
	seen  uint64
}

func (s *sequence) check(tag uint) error {
	if tag < s.next {
		return rejectf(bacnet.RejectReasonInvalidTag, "context tag %d out of order or repeated", tag)
	}
	s.next = tag + 1
	if tag < 64 {
		s.seen |= 1 << tag
	}
	return nil
}

// require returns a missing-required-parameter error naming the first of
// tags that was not seen.
func (s *sequence) require(tags ...uint) error {
	for _, t := range tags {
		if s.seen&(1<<t) == 0 {
			return missingParameter(s.names[t])
		}
	}
	return nil
}

// rejectReason is the Reject reason for a request that failed to decode
// with err, remaining being the data not decoded. An error that does not
// name its reason is a missing parameter if the data ran out, a wrong tag
// otherwise.
func rejectReason(err error, remaining []byte) bacnet.RejectReason {
	var re *rejectError
	if errors.As(err, &re) {
		return re.reason
	}
	if len(remaining) == 0 {
		return bacnet.RejectReasonMissingRequiredParameter
	}
	return bacnet.RejectReasonInvalidTag
}

type requestDecoder interface {
	Unmarshal([]byte) ([]byte, error)
}

// decodeRequest decodes the confirmed request of indication into req. A
// malformed request, including one followed by data that is not part of it,
// is answered with a Reject (ASHRAE 135, 18.8) and decodeRequest returns
// false.
func (sh *ServiceHandler) decodeRequest(
	indication *applicationlayer.APDUIndication,
	choice bacnet.BACnetConfirmedServiceChoice,
	req requestDecoder,
) bool {
	remaining, err := req.Unmarshal(indication.Data)
	if err == nil && len(remaining) > 0 {
		err = rejectf(bacnet.RejectReasonTooManyArguments, "%d octets after the request", len(remaining))
	}
	if err == nil {
		return true
	}
	reason := rejectReason(err, remaining)
	logger.Errorf("rejecting %v request from %s: %v", choice, indication.Source, err)
	if sendErr := sh.applicationEntity.SendRejectResponse(indication.InvokeID, indication.Source, reason); sendErr != nil {
		logger.Error("could not send reject: ", sendErr)
	}
	return false
}
