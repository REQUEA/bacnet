package objectmodel

import (
	"errors"
	"fmt"

	"github.com/REQUEA/bacnet"
)

// AccessError is an error from reading or writing a property that carries the
// BACnet error class and code to return to the client. Getters and setters of
// function-backed properties return it to choose that error, for example
// PropertyError/ValueOutOfRange for a rejected setpoint. When the field
// device does not answer, they return another error instead: it is a
// communication failure (IsCommunicationFailure), which sets the object's
// Reliability and which a virtual device does not answer.
type AccessError struct {
	Class bacnet.ErrorClass
	Code  bacnet.ErrorCode
	Err   error // optional underlying error

	communication bool // a function-backed property could not reach its field device
}

// NewAccessError returns an AccessError with the given class and code.
func NewAccessError(class bacnet.ErrorClass, code bacnet.ErrorCode, err error) *AccessError {
	return &AccessError{Class: class, Code: code, Err: err}
}

func (e *AccessError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%v/%v: %v", e.Class, e.Code, e.Err)
	}
	return fmt.Sprintf("%v/%v", e.Class, e.Code)
}

func (e *AccessError) Unwrap() error { return e.Err }

// ErrorClassAndCode returns the class and code of the AccessError in err's
// chain, or the given defaults if there is none.
func ErrorClassAndCode(err error, class bacnet.ErrorClass, code bacnet.ErrorCode) (bacnet.ErrorClass, bacnet.ErrorCode) {
	var ae *AccessError
	if errors.As(err, &ae) {
		return ae.Class, ae.Code
	}
	return class, code
}

// asAccessError returns err unchanged if its chain holds an AccessError,
// otherwise wraps it in one with the given class and code.
func asAccessError(err error, class bacnet.ErrorClass, code bacnet.ErrorCode) error {
	var ae *AccessError
	if errors.As(err, &ae) {
		return err
	}
	return &AccessError{Class: class, Code: code, Err: err}
}

// IsCommunicationFailure reports whether err, from reading or writing a
// property, means that a function-backed property could not reach its field
// device: its getter or setter returned an error other than an *AccessError.
// Such an error is reported as DeviceError/OperationalProblem, unless the
// service chooses not to answer (a virtual device, ASHRAE 135 H.2.2.1).
func IsCommunicationFailure(err error) bool {
	var ae *AccessError
	return errors.As(err, &ae) && ae.communication
}

// fieldError returns the error a getter or setter error is reported as: err
// itself if it holds an AccessError, the application's answer, otherwise a
// DeviceError/OperationalProblem marked as a communication failure.
func fieldError(err error) error {
	if !isCommunicationFailure(err) {
		return err
	}
	return &AccessError{Class: bacnet.DeviceError, Code: bacnet.OperationalProblem, Err: err, communication: true}
}
