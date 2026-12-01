package servicelayer

import (
	"errors"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/applicationlayer"
	"github.com/REQUEA/bacnet/logger"
	"github.com/REQUEA/bacnet/objectmodel"
)

// ErrOffline is returned by IAmBroadcast while the handler is offline.
var ErrOffline = errors.New("device offline")

// SetOffline takes the handler's devices offline, or back online. A gateway
// does so when the non-BACnet device a virtual device represents cannot be
// reached (ASHRAE 135 H.2.2.1): the device then stays silent. It answers no
// confirmed request, not even with an Error, Reject or Abort, and no Who-Is
// or Who-Has, and IAmBroadcast returns ErrOffline. Requests already received
// are still answered. The handler keeps receiving I-Am, I-Have and
// notifications, and can still act as a client.
//
// It reports whether the state changed. Going back online sends nothing: the
// caller announces the device with IAmBroadcast.
func (sh *ServiceHandler) SetOffline(offline bool) bool {
	if sh.offline.Swap(offline) == offline {
		return false
	}
	sh.applicationEntity.SetIgnoreRequests(offline)
	return true
}

// Offline reports whether the handler is offline (SetOffline).
func (sh *ServiceHandler) Offline() bool { return sh.offline.Load() }

// SetSilentOnCommunicationFailure makes the handler drop, without an answer,
// a confirmed request it cannot execute because a function-backed property
// could not reach its field device (objectmodel.IsCommunicationFailure),
// instead of answering DeviceError/OperationalProblem. A virtual device does
// so (ASHRAE 135 H.2.2.1): to the client, the device looks offline.
func (sh *ServiceHandler) SetSilentOnCommunicationFailure(silent bool) {
	sh.silentOnCommunicationFailure.Store(silent)
}

// dropOnCommunicationFailure drops the request of indication, and reports
// true, if err is a communication failure the handler does not answer.
func (sh *ServiceHandler) dropOnCommunicationFailure(indication *applicationlayer.APDUIndication, err error) bool {
	if !sh.silentOnCommunicationFailure.Load() || !objectmodel.IsCommunicationFailure(err) {
		return false
	}
	logger.Trace("field device unreachable, request from ", indication.Source, " dropped: ", err)
	sh.applicationEntity.DropConfServRequest(indication.InvokeID, indication.Source)
	return true
}

// ignoredWhileOffline reports whether an offline handler ignores the
// unconfirmed request choice: those that call for an answer.
func ignoredWhileOffline(choice bacnet.BACnetUnconfirmedServiceChoice) bool {
	return choice == bacnet.UnconfirmedServiceChoiceWhoIs || choice == bacnet.UnconfirmedServiceChoiceWhoHas
}
