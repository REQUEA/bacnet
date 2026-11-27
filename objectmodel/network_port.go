package objectmodel

import (
	"fmt"
	"net"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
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
// BACnet_IP_Mode, IP_Address, IP_Subnet_Mask and BACnet_IP_UDP_Port, and,
// unless SetIPv4Gateway set them, IP_Default_Gateway (0.0.0.0: none) and
// IP_DNS_Server (empty).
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
	if _, ok := np.properties[bacnet.IPDefaultGateway]; !ok {
		np.setIPv4Gateway(nil, nil)
	}
}

// SetIPv4Gateway sets IP_Default_Gateway and IP_DNS_Server, the addresses of
// the IP router and DNS servers of a BACnet/IP port. A nil gateway is
// 0.0.0.0: none.
func (np *NetworkPortObject) SetIPv4Gateway(gateway net.IP, dns ...net.IP) {
	np.mu.Lock()
	defer np.mu.Unlock()
	np.setIPv4Gateway(gateway, dns)
}

func (np *NetworkPortObject) setIPv4Gateway(gateway net.IP, dns []net.IP) {
	ip4 := func(ip net.IP) []byte {
		if v4 := ip.To4(); v4 != nil {
			return v4
		}
		return net.IPv4zero.To4()
	}
	np.properties[bacnet.IPDefaultGateway] = NewOctetStringProperty(true, ip4(gateway))
	servers := NewBACnetArrayProperty[*encoding.OctetString](true)
	for _, s := range dns {
		servers.value.Append(encoding.NewOctetString(ip4(s)))
	}
	np.properties[bacnet.IPDNSServer] = servers
}

// RouterStatus is the status of a BACnetRouterEntry.
type RouterStatus uint32

const (
	RouterAvailable    RouterStatus = 0
	RouterBusy         RouterStatus = 1
	RouterDisconnected RouterStatus = 2
)

// RouterEntry is a BACnetRouterEntry of the Routing_Table property: a
// network reached through the router at MAC on the port.
type RouterEntry struct {
	Network bacnet.NetworkNumber
	MAC     []byte
	Status  RouterStatus
}

// SetRoutingTable adds the Routing_Table property of a router's port. Each
// read calls routes, which returns the networks reached through other
// routers on the port; directly connected networks are not listed.
func (np *NetworkPortObject) SetRoutingTable(routes func() []RouterEntry) {
	np.mu.Lock()
	defer np.mu.Unlock()
	np.properties[bacnet.RoutingTable] = &RoutingTableProperty{routes: routes}
}

// RoutingTableProperty is the Routing_Table property, a BACnetLIST of
// BACnetRouterEntry read from the router each time.
type RoutingTableProperty struct {
	routes func() []RouterEntry
}

// GetValue returns the entries, a []RouterEntry.
func (p *RoutingTableProperty) GetValue() any      { return p.routes() }
func (p *RoutingTableProperty) SetValue(any) error { return fmt.Errorf("read-only") }
func (p *RoutingTableProperty) IsWritable() bool   { return false }

func (p *RoutingTableProperty) UnmarshalValue([]byte) error {
	return NewAccessError(bacnet.PropertyError, bacnet.WriteAccessDenied, nil)
}

// MarshalValue encodes the entries, each
//
//	BACnetRouterEntry ::= SEQUENCE {
//	    network-number    [0] Unsigned16,
//	    mac-address       [1] OCTET STRING,
//	    status            [2] ENUMERATED { available, busy, disconnected },
//	    performance-index [3] Unsigned8 OPTIONAL }
//
// without the performance index.
func (p *RoutingTableProperty) MarshalValue() ([]byte, error) {
	var b []byte
	for _, r := range p.routes() {
		network := &encoding.Unsigned16{}
		network.SetValue(uint16(r.Network))
		n, err := network.MarshalTagged(0)
		if err != nil {
			return nil, err
		}
		n[0] |= contextClass
		mac, err := encoding.NewOctetString(r.MAC).MarshalTagged(1)
		if err != nil {
			return nil, err
		}
		status, err := encoding.NewEnumerated(uint32(r.Status)).MarshalTagged(2)
		if err != nil {
			return nil, err
		}
		b = append(b, n...)
		b = append(b, mac...)
		b = append(b, status...)
	}
	return b, nil
}

// contextClass is the class bit of a BACnet tag that marks a context tag.
const contextClass = 0x08
