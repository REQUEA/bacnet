package linklayer

import (
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/REQUEA/bacnet"
)

type recorder struct {
	mu     sync.Mutex
	frames []recorded
}

type recorded struct {
	dadr, sadr bacnet.MAC
	data       []byte
}

func (r *recorder) HandleNPDU(dadr, sadr bacnet.MAC, buf []byte) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.frames = append(r.frames, recorded{dadr, sadr, buf})
	return nil
}

func (r *recorder) wait(t *testing.T, n int) []recorded {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		r.mu.Lock()
		if len(r.frames) >= n {
			out := append([]recorded(nil), r.frames...)
			r.mu.Unlock()
			return out
		}
		r.mu.Unlock()
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("expected %d frame(s)", n)
	return nil
}

func (r *recorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.frames)
}

func TestVirtualNetworkUnicastAndBroadcast(t *testing.T) {
	vn := NewVirtualNetwork()
	defer vn.Close()
	var a, b, c recorder
	pa, err := vn.Attach(1, &a)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := vn.Attach(2, &b); err != nil {
		t.Fatal(err)
	}
	if _, err := vn.Attach(3, &c); err != nil {
		t.Fatal(err)
	}

	if err := pa.Send([]byte{1, 0, 42}, vn.MAC(2).GetBytes()); err != nil {
		t.Fatal(err)
	}
	got := b.wait(t, 1)
	if got[0].data[2] != 42 || !got[0].sadr.Equal(vn.MAC(1)) || got[0].dadr.IsBroadcast() {
		t.Errorf("unexpected unicast delivery: %+v", got[0])
	}

	if err := pa.Send([]byte{1, 0, 7}, pa.BroadcastMac().GetBytes()); err != nil {
		t.Fatal(err)
	}
	b.wait(t, 2)
	gc := c.wait(t, 1)
	if !gc[0].dadr.IsBroadcast() {
		t.Error("broadcast frame not marked as broadcast")
	}
	time.Sleep(20 * time.Millisecond)
	if a.count() != 0 {
		t.Error("a sender must not receive its own frames")
	}
}

func TestVirtualNetworkDiscardsForeignAndUnknownMAC(t *testing.T) {
	vn := NewVirtualNetwork()
	defer vn.Close()
	var a, b recorder
	pa, _ := vn.Attach(1, &a)
	_, _ = vn.Attach(2, &b)
	// An IP MAC (6 bytes) and an unattached virtual MAC: both silently dropped.
	if err := pa.Send([]byte{1, 0}, []byte{192, 168, 0, 1, 0xba, 0xc0}); err != nil {
		t.Fatal(err)
	}
	if err := pa.Send([]byte{1, 0}, vn.MAC(9).GetBytes()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	if b.count() != 0 {
		t.Error("frames for other addresses must not be delivered")
	}
}

func TestVirtualNetworkAttachRules(t *testing.T) {
	vn := NewVirtualNetwork(WithVirtualMACLength(1))
	defer vn.Close()
	if _, err := vn.Attach(5, &recorder{}); err != nil {
		t.Fatal(err)
	}
	if _, err := vn.Attach(5, &recorder{}); err == nil {
		t.Error("duplicate node must be refused")
	}
	if _, err := vn.Attach(256, &recorder{}); err == nil {
		t.Error("node 256 does not fit a 1-byte MAC")
	}
	p, _ := vn.Attach(6, &recorder{})
	vn.Detach(p)
	if _, err := vn.Attach(6, &recorder{}); err != nil {
		t.Errorf("a detached node number must be reusable: %v", err)
	}
	if err := p.Send(make([]byte, 2000), nil); err == nil {
		t.Error("an NPDU over the max PDU length must be refused")
	}
}

// TestBACnetIPSendRejectsShortMAC checks a non-IP DADR is refused instead of
// panicking in BACnetIPMAC.FromBytes.
func TestBACnetIPSendRejectsShortMAC(t *testing.T) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	dl := &BACnetIPDatalink{Conn: conn}
	dl.AddPort(NewBACnetIPPort(net.IPv4(127, 0, 0, 1), 8, conn.LocalAddr().(*net.UDPAddr).Port))
	for _, mac := range [][]byte{nil, {}, {5}, {1, 2, 3}} {
		if err := dl.Send([]byte{0x01, 0x00}, mac); err == nil {
			t.Errorf("Send with a %d-byte MAC should fail", len(mac))
		}
	}
	ok := append(net.IPv4(127, 0, 0, 1).To4(), byte(conn.LocalAddr().(*net.UDPAddr).Port>>8), byte(conn.LocalAddr().(*net.UDPAddr).Port))
	if err := dl.Send([]byte{0x01, 0x00}, ok); err != nil {
		t.Errorf("Send with a valid MAC: %v", err)
	}
}

// TestVirtualHubBroadcasts checks that in hub mode a spoke's broadcast reaches
// the hub only, while the hub's broadcast still reaches every spoke.
func TestVirtualHubBroadcasts(t *testing.T) {
	vn := NewVirtualNetwork(WithVirtualHub(0))
	defer vn.Close()
	hub, spoke1, spoke2 := &recorder{}, &recorder{}, &recorder{}
	hp, _ := vn.Attach(0, hub)
	p1, _ := vn.Attach(1, spoke1)
	if _, err := vn.Attach(2, spoke2); err != nil {
		t.Fatal(err)
	}

	if err := p1.Send([]byte{1}, p1.BroadcastMac().GetBytes()); err != nil {
		t.Fatal(err)
	}
	hub.wait(t, 1)
	time.Sleep(50 * time.Millisecond)
	if spoke2.count() != 0 {
		t.Error("a spoke's broadcast must not reach the other spokes")
	}

	if err := hp.Send([]byte{2}, hp.BroadcastMac().GetBytes()); err != nil {
		t.Fatal(err)
	}
	spoke1.wait(t, 1)
	spoke2.wait(t, 1)
}

// TestVirtualHubQueueSize checks the hub's queue holds a burst larger than
// the per-port queue, as when every hosted device answers one Who-Is.
func TestVirtualHubQueueSize(t *testing.T) {
	const burst = 1000
	vn := NewVirtualNetwork(WithVirtualHub(0), WithVirtualHubQueueSize(burst), WithVirtualMACLength(3))
	defer vn.Close()
	block := make(chan struct{})
	hub := &blockingRecorder{release: block}
	if _, err := vn.Attach(0, hub); err != nil {
		t.Fatal(err)
	}
	var ports []*VirtualPort
	for i := uint64(1); i <= burst; i++ {
		p, err := vn.Attach(i, nil)
		if err != nil {
			t.Fatal(err)
		}
		ports = append(ports, p)
	}
	// The hub is stuck until every device has sent: nothing may be dropped.
	for _, p := range ports {
		if err := p.Send([]byte{3}, nil); err != nil {
			t.Fatal(err)
		}
	}
	close(block)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && hub.n.Load() < burst {
		time.Sleep(10 * time.Millisecond)
	}
	// One frame may already be in the handler when the burst starts.
	if got := hub.n.Load(); got < burst {
		t.Fatalf("hub received %d of %d broadcasts", got, burst)
	}
}

type blockingRecorder struct {
	release chan struct{}
	n       atomic.Int32
}

func (b *blockingRecorder) HandleNPDU(_, _ bacnet.MAC, _ []byte) error {
	<-b.release
	b.n.Add(1)
	return nil
}
