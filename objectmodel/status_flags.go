package objectmodel

import (
	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
)

// statusFlagCount is the number of bits of Status_Flags: in-alarm, fault,
// overridden, out-of-service.
const statusFlagCount = 4

// NewStatusFlagsProperty returns a read-only Status_Flags property with all
// four flags (in-alarm, fault, overridden, out-of-service) cleared. Change the
// flags with ObjectBase.SetStatusFlag.
func NewStatusFlagsProperty() *BitStringProperty {
	return &BitStringProperty{value: encoding.NewBitStringLen(statusFlagCount), readOnly: true}
}

// SetStatusFlag sets or clears one bit of the object's Status_Flags. It does
// nothing if the object has no Status_Flags property created with
// NewStatusFlagsProperty. The flags are replaced by an updated copy, so
// concurrent readers never see a partial change.
//
// Call CheckAndNotifyCOV(obj, bacnet.StatusFlags) on the service handler
// afterwards to notify subscribers.
func (o *ObjectBase) SetStatusFlag(flag bacnet.BACnetStatusFlag, set bool) {
	p, ok := o.GetProperty(bacnet.StatusFlags).(*BitStringProperty)
	if !ok {
		return
	}
	p.update(func(old *encoding.BitString) *encoding.BitString {
		updated := encoding.NewBitStringLen(statusFlagCount)
		for bit := range uint(statusFlagCount) {
			on := old.GetBit(bit)
			if bit == uint(flag) {
				on = set
			}
			if on {
				updated.SetBit(bit)
			}
		}
		return updated
	})
}

// StatusFlag reports whether a Status_Flags bit is set. It returns false if the
// object has no Status_Flags property.
func (o *ObjectBase) StatusFlag(flag bacnet.BACnetStatusFlag) bool {
	p, ok := o.GetProperty(bacnet.StatusFlags).(*BitStringProperty)
	if !ok {
		return false
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.value.GetBit(uint(flag))
}
