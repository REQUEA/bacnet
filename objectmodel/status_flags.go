package objectmodel

import (
	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
)

// statusFlagCount is the number of bits of Status_Flags: in-alarm, fault,
// overridden, out-of-service.
const statusFlagCount = 4

func newStatusFlagsProperty() *BitStringProperty {
	return &BitStringProperty{value: encoding.NewBitString(), readOnly: true}
}

// setStatusFlag sets or clears one bit of the object's Status_Flags. The flags
// are replaced by an updated copy, so concurrent readers never see a partial
// change.
func setStatusFlag(o *ObjectBase, flag bacnet.BACnetStatusFlag, set bool) {
	p, ok := o.GetProperty(bacnet.StatusFlags).(*BitStringProperty)
	if !ok {
		return
	}
	p.update(func(old *encoding.BitString) *encoding.BitString {
		updated := encoding.NewBitString()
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
