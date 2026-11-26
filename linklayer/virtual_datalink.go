package linklayer

import (
	"encoding/binary"
	"fmt"
	"sync"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/logger"
)

// VirtualNetwork is an in-process BACnet network. It lets one process host
// several BACnet devices behind a single IP address, the way ASHRAE 135
// Annex H describes virtual networks: a router owns the real BACnet/IP port
// and a port on the virtual network, and each hosted device sits on the
// virtual network as an ordinary non-router node with its own MAC address.
//
// A BMS reaches a hosted device through the router by network number and MAC
// (DNET/DADR), so every device keeps its own object namespace: device A's
// AI 1 and device B's AI 1 are distinct objects.
//
// Delivery is asynchronous and ordered per attached port, like a real link:
// Send never calls back into the sender's stack, which keeps request/response
// chains from re-entering the router or an application entity on the same
// goroutine.
type VirtualNetwork struct {
	mu        sync.RWMutex
	macLen    int
	ports     map[string]*VirtualPort
	maxPDU    uint
	queueSize int
	closed    bool

	// Hub mode (see WithVirtualHub).
	hasHub       bool
	hubNode      uint64
	hubKey       string
	hubQueueSize int
}

// VirtualNetworkOption configures a VirtualNetwork.
type VirtualNetworkOption func(*VirtualNetwork)

// WithVirtualMACLength sets the MAC length in bytes (1 to 6). The default, 2,
// addresses up to 65534 nodes.
func WithVirtualMACLength(n int) VirtualNetworkOption {
	return func(v *VirtualNetwork) { v.macLen = n }
}

// WithVirtualMaxPDU sets the largest NPDU the network carries. The default is
// 1497 bytes, the BACnet/IP limit, so APDUs forwarded from BACnet/IP fit
// unchanged.
func WithVirtualMaxPDU(n uint) VirtualNetworkOption {
	return func(v *VirtualNetwork) { v.maxPDU = n }
}

// WithVirtualQueueSize sets the per-port receive queue length. A frame
// arriving at a full queue is dropped, as a congested link would.
func WithVirtualQueueSize(n int) VirtualNetworkOption {
	return func(v *VirtualNetwork) { v.queueSize = n }
}

// WithVirtualHub makes node the network's hub, normally the router's node.
// A broadcast from any other node is then delivered to the hub only, while
// the hub's broadcasts still reach every node. On an Annex H virtual network
// the hosted devices only ever talk to the router, so this spares each of N
// devices the N-1 I-Ams the others send when a BMS issues a global Who-Is,
// which otherwise grows as N squared.
func WithVirtualHub(node uint64) VirtualNetworkOption {
	return func(v *VirtualNetwork) {
		v.hasHub = true
		v.hubNode = node
	}
}

// WithVirtualHubQueueSize sets the hub's receive queue length. Every hosted
// device answers a global Who-Is at once, so the hub needs room for at least
// one frame per device; size it from the device count. Defaults to the
// per-port queue size.
func WithVirtualHubQueueSize(n int) VirtualNetworkOption {
	return func(v *VirtualNetwork) { v.hubQueueSize = n }
}

// NewVirtualNetwork creates an empty virtual network.
func NewVirtualNetwork(opts ...VirtualNetworkOption) *VirtualNetwork {
	v := &VirtualNetwork{
		macLen:    2,
		ports:     make(map[string]*VirtualPort),
		maxPDU:    1497,
		queueSize: 256,
	}
	for _, o := range opts {
		o(v)
	}
	if v.macLen < 1 || v.macLen > 6 {
		v.macLen = 2
	}
	if v.queueSize < 1 {
		v.queueSize = 256
	}
	if v.hubQueueSize < v.queueSize {
		v.hubQueueSize = v.queueSize
	}
	if v.hasHub {
		v.hubKey = string(v.MAC(v.hubNode).addr)
	}
	return v
}

// MAC returns the virtual MAC address for a node number, encoded big-endian
// on the network's MAC length.
func (v *VirtualNetwork) MAC(node uint64) *VirtualMAC {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, node)
	return &VirtualMAC{addr: b[8-v.macLen:]}
}

// Attach adds a node with the given node number and returns its datalink
// port. The handler receives every frame addressed to the node or broadcast
// on the network. Node numbers must be unique on the network; node 0 is
// allowed (routers commonly take it).
func (v *VirtualNetwork) Attach(node uint64, handler NPDUHandler) (*VirtualPort, error) {
	mac := v.MAC(node)
	if node >= 1<<(8*uint(v.macLen)) {
		return nil, fmt.Errorf("node %d does not fit a %d-byte virtual MAC", node, v.macLen)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return nil, fmt.Errorf("virtual network is closed")
	}
	key := string(mac.addr)
	if _, taken := v.ports[key]; taken {
		return nil, fmt.Errorf("virtual MAC %s is already attached", mac)
	}
	size := v.queueSize
	if v.hasHub && key == v.hubKey {
		size = v.hubQueueSize
	}
	p := &VirtualPort{
		network: v,
		mac:     mac,
		handler: handler,
		queue:   make(chan virtualFrame, size),
		done:    make(chan struct{}),
	}
	v.ports[key] = p
	go p.run()
	return p, nil
}

// Detach removes a port from the network and stops its delivery goroutine.
// Frames still queued for it are discarded.
func (v *VirtualNetwork) Detach(p *VirtualPort) {
	v.mu.Lock()
	key := string(p.mac.addr)
	if cur, ok := v.ports[key]; ok && cur == p {
		delete(v.ports, key)
		close(p.done)
	}
	v.mu.Unlock()
}

// Close detaches every port. The network cannot be reused afterwards.
func (v *VirtualNetwork) Close() {
	v.mu.Lock()
	defer v.mu.Unlock()
	for key, p := range v.ports {
		delete(v.ports, key)
		close(p.done)
	}
	v.closed = true
}

// send delivers a frame from src to destMAC. An empty destMAC is a broadcast
// to every other port. A unicast to an address nobody holds is discarded
// silently, as on a real link: a router sends local unicasts on all its
// ports and relies on that.
func (v *VirtualNetwork) send(src *VirtualPort, data []byte, destMAC []byte) error {
	if uint(len(data)) > v.maxPDU {
		return fmt.Errorf("NPDU of %d bytes exceeds the virtual network limit of %d", len(data), v.maxPDU)
	}
	v.mu.RLock()
	defer v.mu.RUnlock()
	if len(destMAC) == 0 {
		if v.hasHub && string(src.mac.addr) != v.hubKey {
			if hub, ok := v.ports[v.hubKey]; ok {
				hub.enqueue(src.mac, true, data)
			}
			return nil
		}
		for _, p := range v.ports {
			if p != src {
				p.enqueue(src.mac, true, data)
			}
		}
		return nil
	}
	if len(destMAC) != v.macLen {
		// Not an address of this network (for instance an IP MAC sent on
		// every port by a router): nobody here can hold it.
		return nil
	}
	if p, ok := v.ports[string(destMAC)]; ok && p != src {
		p.enqueue(src.mac, false, data)
	}
	return nil
}

type virtualFrame struct {
	sadr      *VirtualMAC
	broadcast bool
	data      []byte
}

// VirtualPort is one node's attachment to a VirtualNetwork. It implements
// DatalinkPort.
type VirtualPort struct {
	network *VirtualNetwork
	mac     *VirtualMAC
	handler NPDUHandler
	queue   chan virtualFrame
	done    chan struct{}
}

var _ DatalinkPort = (*VirtualPort)(nil)

func (p *VirtualPort) Mac() bacnet.MAC          { return p.mac }
func (p *VirtualPort) BroadcastMac() bacnet.MAC { return &VirtualMAC{broadcast: true} }
func (p *VirtualPort) MaxPDULength() uint       { return p.network.maxPDU }

// Send transmits an NPDU. destMAC empty (or the broadcast MAC's bytes) means
// a local broadcast.
func (p *VirtualPort) Send(data []byte, destMAC []byte) error {
	return p.network.send(p, data, destMAC)
}

// SetNPDUHandler replaces the handler frames are delivered to. Set it before
// any traffic can reach the port.
func (p *VirtualPort) SetNPDUHandler(h NPDUHandler) { p.handler = h }

func (p *VirtualPort) enqueue(sadr *VirtualMAC, broadcast bool, data []byte) {
	cp := make([]byte, len(data))
	copy(cp, data)
	select {
	case <-p.done:
	case p.queue <- virtualFrame{sadr: sadr, broadcast: broadcast, data: cp}:
	default:
		logger.Error("virtual network: receive queue full on ", p.mac, ", frame dropped")
	}
}

func (p *VirtualPort) run() {
	for {
		select {
		case <-p.done:
			return
		case f := <-p.queue:
			if p.handler == nil {
				continue
			}
			var dadr bacnet.MAC = p.mac
			if f.broadcast {
				dadr = &VirtualMAC{broadcast: true}
			}
			if err := p.handler.HandleNPDU(dadr, f.sadr, f.data); err != nil {
				logger.Error("virtual network: node ", p.mac, " rejected a frame: ", err)
			}
		}
	}
}

// VirtualMAC is a MAC address on a VirtualNetwork.
type VirtualMAC struct {
	addr      []byte
	broadcast bool
}

var _ bacnet.MAC = (*VirtualMAC)(nil)

func (m *VirtualMAC) GetBytes() []byte   { return m.addr }
func (m *VirtualMAC) FromBytes(b []byte) { m.addr = b; m.broadcast = len(b) == 0 }
func (m *VirtualMAC) String() string {
	if m.broadcast {
		return "virtual-broadcast"
	}
	return fmt.Sprintf("%x", m.addr)
}
func (m *VirtualMAC) IsBroadcast() bool { return m.broadcast }
func (m *VirtualMAC) Equal(o bacnet.MAC) bool {
	if o == nil {
		return false
	}
	ob := o.GetBytes()
	if len(ob) != len(m.addr) {
		return false
	}
	for i := range ob {
		if ob[i] != m.addr[i] {
			return false
		}
	}
	return true
}
