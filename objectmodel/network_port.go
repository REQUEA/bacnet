package objectmodel

import (
	"net"

	"github.com/REQUEA/bacnet"
)

// NetworkPortConfig describes the network a Network_Port object represents.
type NetworkPortConfig struct {
	// NetworkType is the kind of datalink (BACnet/IP, MS/TP, virtual, ...).
	NetworkType bacnet.NetworkType
	// NetworkNumber is the number of the network the port is connected to,
	// or 0 if it is not known.
	NetworkNumber bacnet.NetworkNumber
	// NetworkNumberQuality tells how the network number was obtained.
	// Default: Configured if NetworkNumber is not 0, Unknown otherwise.
	NetworkNumberQuality bacnet.NetworkNumberQualityValue
	// MACAddress is the port's address on the network.
	MACAddress []byte
	// APDULength is the largest APDU the port can carry.
	APDULength uint
	// LinkSpeed is the speed of the link in bits per second, 0 if unknown.
	LinkSpeed float32
}

// NetworkPortObject implements the BACnet Network_Port object type. A device
// has one per network it is connected to: one for an ordinary device, one per
// port for a router.
//
// The properties are read-only: the stack does not support changing the
// network configuration through BACnet, so Changes_Pending is always false.
type NetworkPortObject struct {
	*ObjectBase
}

// NewNetworkPortObject creates a Network_Port object with the required
// properties. Use SetIPv4 to add the BACnet/IP properties.
func NewNetworkPortObject(instance uint32, name string, cfg NetworkPortConfig) *NetworkPortObject {
	quality := cfg.NetworkNumberQuality
	if quality == bacnet.NetworkNumberUnknown && cfg.NetworkNumber != 0 {
		quality = bacnet.NetworkNumberConfigured
	}
	np := &NetworkPortObject{ObjectBase: NewObjectBase(bacnet.NetworkPort, instance, name)}
	p := np.properties
	p[bacnet.StatusFlags] = NewStatusFlagsProperty()
	p[bacnet.Reliability] = NewEnumeratedProperty(true, uint32(bacnet.ReliabilityNoFaultDetected))
	p[bacnet.OutOfService] = NewBooleanProperty(true, false)
	p[bacnet.NetworkTypeProp] = NewEnumeratedProperty(true, uint32(cfg.NetworkType))
	p[bacnet.ProtocolLevel] = NewEnumeratedProperty(true, uint32(bacnet.ProtocolLevelBACnetApplication))
	p[bacnet.ChangesPending] = NewBooleanProperty(true, false)
	p[bacnet.NetworkNumberProp] = NewUnsigned16Property(true, uint16(cfg.NetworkNumber))
	p[bacnet.NetworkNumberQuality] = NewEnumeratedProperty(true, uint32(quality))
	p[bacnet.MACAddress] = NewOctetStringProperty(true, cfg.MACAddress)
	p[bacnet.ApduLength] = NewUnsignedProperty(true, cfg.APDULength)
	p[bacnet.LinkSpeed] = NewRealProperty(true, cfg.LinkSpeed)
	return np
}

// SetIPv4 adds the BACnet/IP properties of a port whose Network_Type is IPv4:
// BACnet_IP_Mode, IP_Address, IP_Subnet_Mask and BACnet_IP_UDP_Port.
func (np *NetworkPortObject) SetIPv4(address net.IP, mask net.IPMask, udpPort uint16, mode bacnet.IPMode) {
	ip4 := address.To4()
	if ip4 == nil {
		ip4 = net.IPv4zero.To4()
	}
	if len(mask) != net.IPv4len {
		mask = net.CIDRMask(0, 8*net.IPv4len)
	}
	np.mu.Lock()
	defer np.mu.Unlock()
	np.properties[bacnet.BACnetIPMode] = NewEnumeratedProperty(true, uint32(mode))
	np.properties[bacnet.IPAddress] = NewOctetStringProperty(true, ip4)
	np.properties[bacnet.IPSubnetMask] = NewOctetStringProperty(true, mask)
	np.properties[bacnet.BACnetIPUDPPort] = NewUnsigned16Property(true, udpPort)
}
