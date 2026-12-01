package linklayer

import (
	"bytes"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/logger"
)

// Virtual datalink (ASHRAE 135 Annex H).
//
// A VirtualNetwork is an in-memory network segment. Every station on it (the
// router port facing the virtual network and each virtual device) owns a
// VirtualPort, which implements DatalinkPort and delivers received NPDUs to an
// NPDUHandler, the same way BACnetIPPort does.
//
// Delivery is asynchronous: each port has a bounded receive queue drained by
// its own goroutine, so a sender (typically the router's routing goroutine)
// never executes the receiver's handler on its own call stack and never
// blocks on a slow receiver.

const (
	// DefaultVirtualMACLength is the MAC length used when none is configured.
	DefaultVirtualMACLength = 3
	// MaxVirtualMACLength bounds the MAC length. Many BACnet clients store
	// addresses in fixed buffers sized for BACnet/IP (6 octets).
	MaxVirtualMACLength = 6
	// DefaultVirtualMaxPDULength matches BACnet/IP (Annex J).
	DefaultVirtualMaxPDULength uint = 1476
	// DefaultVirtualQueueLength is the per-port receive queue capacity.
	DefaultVirtualQueueLength = 64
	// DefaultVirtualSendTimeout is how long a unicast waits for room in the
	// receiver's queue.
	DefaultVirtualSendTimeout = 200 * time.Millisecond
)

var (
	ErrVirtualMACLength     = errors.New("virtual MAC has wrong length")
	ErrVirtualMACInUse      = errors.New("virtual MAC already in use")
	ErrVirtualPortClosed    = errors.New("virtual port is closed")
	ErrVirtualQueueFull     = fmt.Errorf("virtual port receive queue is full: %w", ErrDatalinkBusy)
	ErrVirtualNetworkClosed = errors.New("virtual network is closed")
)

// VirtualMAC is a MAC address on a virtual network. The empty address is the
// broadcast address, which matches the NPDU encoding of a broadcast (DLEN=0).
type VirtualMAC []byte

func (m VirtualMAC) GetBytes() []byte    { return []byte(m) }
func (m *VirtualMAC) FromBytes(b []byte) { *m = VirtualMAC(bytes.Clone(b)) }
func (m VirtualMAC) String() string      { return fmt.Sprintf("%x", []byte(m)) }
func (m VirtualMAC) IsBroadcast() bool   { return len(m) == 0 }
func (m VirtualMAC) Equal(o bacnet.MAC) bool {
	if o == nil {
		return false
	}
	return bytes.Equal(m, o.GetBytes())
}

// VirtualNetworkConfig configures a VirtualNetwork. Zero values select defaults.
type VirtualNetworkConfig struct {
	MACLength    int  // length of every station MAC on this network, 1..6
	MaxPDULength uint // largest APDU the network carries; the router rejects longer ones
	QueueLength  int  // receive queue capacity per port
	// SendTimeout is how long a unicast waits for room in a full receive
	// queue before it fails with ErrVirtualQueueFull. The network is in
	// memory: a full queue means a receiver busy for a moment, as the
	// router's port is when all the devices answer at once, not a lost
	// frame. Default DefaultVirtualSendTimeout; negative fails at once.
	SendTimeout time.Duration
}

// VirtualNetwork is an in-memory network segment connecting VirtualPorts.
type VirtualNetwork struct {
	macLength    int
	maxPDULength uint
	queueLength  int
	sendTimeout  time.Duration

	mu     sync.RWMutex
	ports  map[string]*VirtualPort
	closed bool
}

// NewVirtualNetwork creates an empty virtual network.
func NewVirtualNetwork(cfg VirtualNetworkConfig) (*VirtualNetwork, error) {
	if cfg.MACLength == 0 {
		cfg.MACLength = DefaultVirtualMACLength
	}
	if cfg.MACLength < 1 || cfg.MACLength > MaxVirtualMACLength {
		return nil, fmt.Errorf("MAC length %d out of range 1..%d", cfg.MACLength, MaxVirtualMACLength)
	}
	if cfg.MaxPDULength == 0 {
		cfg.MaxPDULength = DefaultVirtualMaxPDULength
	}
	if cfg.QueueLength <= 0 {
		cfg.QueueLength = DefaultVirtualQueueLength
	}
	switch {
	case cfg.SendTimeout == 0:
		cfg.SendTimeout = DefaultVirtualSendTimeout
	case cfg.SendTimeout < 0:
		cfg.SendTimeout = 0
	}
	return &VirtualNetwork{
		macLength:    cfg.MACLength,
		maxPDULength: cfg.MaxPDULength,
		queueLength:  cfg.QueueLength,
		sendTimeout:  cfg.SendTimeout,
		ports:        make(map[string]*VirtualPort),
	}, nil
}

// MACLength returns the length of station MACs on this network.
func (n *VirtualNetwork) MACLength() int { return n.macLength }

// AddPort attaches a new station with the given MAC. The port queues frames
// from the moment it is added; they are handed to its NPDUHandler once Start
// is called.
func (n *VirtualNetwork) AddPort(mac []byte) (*VirtualPort, error) {
	if len(mac) != n.macLength {
		return nil, fmt.Errorf("%w: got %d octets, network uses %d", ErrVirtualMACLength, len(mac), n.macLength)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.closed {
		return nil, ErrVirtualNetworkClosed
	}
	key := string(mac)
	if _, exists := n.ports[key]; exists {
		return nil, fmt.Errorf("%w: %x", ErrVirtualMACInUse, mac)
	}
	p := &VirtualPort{
		network: n,
		mac:     VirtualMAC(bytes.Clone(mac)),
		frames:  make(chan virtualFrame, n.queueLength),
		done:    make(chan struct{}),
	}
	n.ports[key] = p
	return p, nil
}

// Port returns the port with the given MAC, or nil.
func (n *VirtualNetwork) Port(mac []byte) *VirtualPort {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.ports[string(mac)]
}

// Ports returns a snapshot of all attached ports.
func (n *VirtualNetwork) Ports() []*VirtualPort {
	n.mu.RLock()
	defer n.mu.RUnlock()
	result := make([]*VirtualPort, 0, len(n.ports))
	for _, p := range n.ports {
		result = append(result, p)
	}
	return result
}

// RemovePort detaches the station with the given MAC and stops its receive
// goroutine. Frames still queued for it are discarded. The MAC can be reused.
func (n *VirtualNetwork) RemovePort(mac []byte) {
	n.mu.Lock()
	p, ok := n.ports[string(mac)]
	if ok {
		delete(n.ports, string(mac))
	}
	n.mu.Unlock()
	if ok {
		p.close()
	}
}

// Close detaches every port. Later AddPort calls fail.
func (n *VirtualNetwork) Close() {
	n.mu.Lock()
	ports := n.ports
	n.ports = make(map[string]*VirtualPort)
	n.closed = true
	n.mu.Unlock()
	for _, p := range ports {
		p.close()
	}
}

// send delivers data from src to dest (broadcast when dest is empty).
// Unknown destinations are dropped silently, as on a physical datalink. A
// unicast waits up to the send timeout for room in the receiver's queue,
// without holding the network's lock; a broadcast never waits, and a
// receiver whose queue is full misses it.
func (n *VirtualNetwork) send(src *VirtualPort, data []byte, dest []byte) error {
	n.mu.RLock()
	if n.ports[string(src.mac)] != src {
		n.mu.RUnlock()
		return ErrVirtualPortClosed
	}
	if len(dest) == 0 {
		defer n.mu.RUnlock()
		for _, p := range n.ports {
			if p == src {
				continue
			}
			if err := p.enqueue(src.mac, VirtualMAC{}, data, 0); err != nil {
				logger.Error("virtual datalink: broadcast from ", src.mac, " to ", p.mac, " dropped: ", err)
			}
		}
		return nil
	}
	p, ok := n.ports[string(dest)]
	n.mu.RUnlock()
	if !ok || p == src {
		logger.Trace("virtual datalink: no station ", VirtualMAC(dest), ", dropping frame")
		return nil
	}
	return p.enqueue(src.mac, p.mac, data, n.sendTimeout)
}

type virtualFrame struct {
	sadr VirtualMAC
	dadr VirtualMAC
	data []byte
}

// VirtualPort is one station on a VirtualNetwork. It implements DatalinkPort.
type VirtualPort struct {
	network *VirtualNetwork
	mac     VirtualMAC
	frames  chan virtualFrame
	done    chan struct{}

	mu        sync.Mutex
	handler   NPDUHandler
	started   bool
	closeOnce sync.Once
}

var _ DatalinkPort = (*VirtualPort)(nil)

// SetNPDUHandler sets the receiver of incoming NPDUs (normally a networklayer.Port).
func (p *VirtualPort) SetNPDUHandler(h NPDUHandler) {
	p.mu.Lock()
	p.handler = h
	p.mu.Unlock()
}

// Start launches the receive goroutine. Calling it more than once has no effect.
func (p *VirtualPort) Start() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.started {
		return
	}
	p.started = true
	go p.receive()
}

func (p *VirtualPort) Mac() bacnet.MAC {
	m := VirtualMAC(bytes.Clone(p.mac))
	return &m
}
func (p *VirtualPort) BroadcastMac() bacnet.MAC { return &VirtualMAC{} }
func (p *VirtualPort) MaxPDULength() uint       { return p.network.maxPDULength }

// NetworkType implements NetworkTyper: an Annex H virtual network.
func (p *VirtualPort) NetworkType() bacnet.NetworkType { return bacnet.NetworkTypeVirtual }

// Send transmits data to destMAC, or to every other station when destMAC is
// empty. A unicast to a full receive queue waits for room up to the
// network's send timeout, then returns ErrVirtualQueueFull; a broadcast
// never waits, and a full queue is logged.
func (p *VirtualPort) Send(data []byte, destMAC []byte) error {
	return p.network.send(p, data, destMAC)
}

// enqueue queues a frame for p, waiting up to wait for room.
func (p *VirtualPort) enqueue(sadr, dadr VirtualMAC, data []byte, wait time.Duration) error {
	select {
	case <-p.done:
		return ErrVirtualPortClosed
	default:
	}
	// Each receiver gets its own copy: the network layer keeps slices into
	// the buffer, and a broadcast reaches several receivers.
	f := virtualFrame{sadr: sadr, dadr: dadr, data: bytes.Clone(data)}
	select {
	case p.frames <- f:
		return nil
	default:
	}
	if wait <= 0 {
		return ErrVirtualQueueFull
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case p.frames <- f:
		return nil
	case <-p.done:
		return ErrVirtualPortClosed
	case <-timer.C:
		return ErrVirtualQueueFull
	}
}

func (p *VirtualPort) receive() {
	for {
		select {
		case <-p.done:
			return
		case f := <-p.frames:
			p.mu.Lock()
			h := p.handler
			p.mu.Unlock()
			if h == nil {
				logger.Trace("virtual datalink: no NPDU handler on ", p.mac, ", dropping frame")
				continue
			}
			sadr := VirtualMAC(bytes.Clone(f.sadr))
			dadr := VirtualMAC(bytes.Clone(f.dadr))
			if err := h.HandleNPDU(&dadr, &sadr, f.data); err != nil {
				logger.Error("virtual datalink: handling NPDU on ", p.mac, " failed: ", err)
			}
		}
	}
}

func (p *VirtualPort) close() {
	p.closeOnce.Do(func() { close(p.done) })
}
