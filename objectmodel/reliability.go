package objectmodel

import (
	"sync"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
)

// reliabilityState is the information Reliability is computed from.
type reliabilityState struct {
	mu sync.Mutex
	// set is the value given by the application with SetReliability.
	set bacnet.ReliabilityValue
	// failing holds the function-backed properties whose last getter or
	// setter call failed.
	failing map[any]struct{}
	// outOfService is the value of Out_Of_Service. While it is true,
	// Reliability is simulated, the value clients write.
	outOfService bool
	simulated    bacnet.ReliabilityValue
}

// value returns the Reliability these values give: the simulated value while
// the object is out of service; otherwise the application's value if it
// reports a fault, or else COMMUNICATION_FAILURE while a function-backed
// property fails.
func (r *reliabilityState) value() bacnet.ReliabilityValue {
	if r.outOfService {
		return r.simulated
	}
	if r.set != bacnet.ReliabilityNoFaultDetected {
		return r.set
	}
	if len(r.failing) > 0 {
		return bacnet.ReliabilityCommunicationFailure
	}
	return bacnet.ReliabilityNoFaultDetected
}

// addStatusProperties adds Status_Flags, Event_State, Reliability and
// Out_Of_Service, which the input, output and value object types all have.
func addStatusProperties(o *ObjectBase) {
	p := o.properties
	p[bacnet.StatusFlags] = NewStatusFlagsProperty()
	p[bacnet.EventState] = NewEnumeratedProperty(true, uint32(bacnet.EventStateNormal))
	p[bacnet.Reliability] = &reliabilityProperty{o}
	p[bacnet.OutOfService] = newOutOfServiceProperty(o)
}

// SetReliability sets the object's Reliability, for example to
// bacnet.ReliabilityCommunicationFailure when a gateway loses the field device
// the object stands for, and back to bacnet.ReliabilityNoFaultDetected when
// it answers again. The FAULT bit of Status_Flags follows: it is set when
// Reliability is not NO_FAULT_DETECTED, as the Status_Flags definition of
// each object type requires.
//
// The object gets a Reliability property if it has none. If the application
// replaced Reliability with a property of its own type, that property is
// left alone, but FAULT still follows the value set here.
//
// While a function-backed property of the object fails, Reliability is
// COMMUNICATION_FAILURE unless the value set here reports another fault.
// While the object is out of service, Reliability is the value clients
// write, and the value set here is shown once it is back in service.
//
// Call CheckAndNotifyCOV(obj, bacnet.StatusFlags) on the service handler
// afterwards to notify COV subscribers.
func (o *ObjectBase) SetReliability(r bacnet.ReliabilityValue) {
	o.rel.mu.Lock()
	defer o.rel.mu.Unlock()
	o.rel.set = r
	o.applyReliability()
}

// Reliability returns the object's Reliability: the value given to
// SetReliability, or COMMUNICATION_FAILURE while a function-backed property
// fails.
func (o *ObjectBase) Reliability() bacnet.ReliabilityValue {
	o.rel.mu.Lock()
	defer o.rel.mu.Unlock()
	return o.rel.value()
}

// communicationResult records whether the last getter or setter call of the
// function-backed property p reached the field device.
func (o *ObjectBase) communicationResult(p any, ok bool) {
	o.rel.mu.Lock()
	defer o.rel.mu.Unlock()
	if _, failing := o.rel.failing[p]; failing != ok {
		return // no change
	}
	if ok {
		delete(o.rel.failing, p)
	} else {
		if o.rel.failing == nil {
			o.rel.failing = make(map[any]struct{})
		}
		o.rel.failing[p] = struct{}{}
	}
	o.applyReliability()
}

// applyReliability writes the current Reliability to the property and to the
// FAULT bit of Status_Flags. o.rel.mu must be held.
func (o *ObjectBase) applyReliability() {
	r := o.rel.value()
	o.mu.Lock()
	p, present := o.properties[bacnet.Reliability]
	if !present && r != bacnet.ReliabilityNoFaultDetected {
		p = &reliabilityProperty{o}
		o.properties[bacnet.Reliability] = p
	}
	o.mu.Unlock()
	// A reliabilityProperty shows the value computed here; a plain
	// enumerated one, as the Network_Port object has, holds it.
	if e, ok := p.(*EnumeratedProperty); ok {
		e.update(func(*encoding.Enumerated) *encoding.Enumerated { return encoding.NewEnumerated(uint32(r)) })
	}
	o.SetStatusFlag(bacnet.StatusFlagFault, r != bacnet.ReliabilityNoFaultDetected)
	if rep := o.reporter(); rep != nil {
		go rep.evaluate() // it reads Reliability, whose lock is held
	}
}
