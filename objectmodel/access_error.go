package objectmodel

import (
	"errors"
	"fmt"

	"github.com/REQUEA/bacnet"
)

// AccessError is an error from reading or writing a property that carries the
// BACnet error class and code to return to the client. Getters and setters of
// function-backed properties return it to choose that error, for example
// PropertyError/ValueOutOfRange for a rejected setpoint, or
// CommunicationError/Timeout when the field device does not answer.
type AccessError struct {
	Class bacnet.ErrorClass
	Code  bacnet.ErrorCode
	Err   error // optional underlying error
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
