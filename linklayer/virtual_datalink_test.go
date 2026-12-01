package linklayer

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/REQUEA/bacnet"
)

type receivedFrame struct {
	dadr bacnet.MAC
	sadr bacnet.MAC
	data []byte
}

type chanHandler chan receivedFrame

func (c chanHandler) HandleNPDU(dadr bacnet.MAC, sadr bacnet.MAC, buf []byte) error {
	c <- receivedFrame{dadr: dadr, sadr: sadr, data: buf}
	return nil
}

func newStartedPort(t *testing.T, n *VirtualNetwork, mac []byte) (*VirtualPort, chanHandler) {
	t.Helper()
	p, err := n.AddPort(mac)
	if err != nil {
		t.Fatalf("AddPort(%x): %v", mac, err)
	}
	h := make(chanHandler, 16)
	p.SetNPDUHandler(h)
	p.Start()
	return p, h
}

func expectFrame(t *testing.T, h chanHandler) receivedFrame {
	t.Helper()
	select {
	case f := <-h:
		return f
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for frame")
		return receivedFrame{}
	}
}

func expectNoFrame(t *testing.T, h chanHandler) {
	t.Helper()
	select {
	case f := <-h:
		t.Fatalf("unexpected frame from %v: %x", f.sadr, f.data)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestNewVirtualNetworkConfig(t *testing.T) {
	n, err := NewVirtualNetwork(VirtualNetworkConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if n.MACLength() != DefaultVirtualMACLength {
		t.Errorf("default MAC length = %d, want %d", n.MACLength(), DefaultVirtualMACLength)
	}
	for _, l := range []int{-1, 7} {
		if _, err := NewVirtualNetwork(VirtualNetworkConfig{MACLength: l}); err == nil {
			t.Errorf("MAC length %d accepted", l)
		}
	}
	n, _ = NewVirtualNetwork(VirtualNetworkConfig{MACLength: 1, MaxPDULength: 480})
	p, _ := n.AddPort([]byte{1})
	if p.MaxPDULength() != 480 {
		t.Errorf("MaxPDULength = %d, want 480", p.MaxPDULength())
	}
}

func TestAddPortValidation(t *testing.T) {
	n, _ := NewVirtualNetwork(VirtualNetworkConfig{MACLength: 2})
	if _, err := n.AddPort([]byte{1}); !errors.Is(err, ErrVirtualMACLength) {
		t.Errorf("short MAC: got %v", err)
	}
	if _, err := n.AddPort(nil); !errors.Is(err, ErrVirtualMACLength) {
		t.Errorf("broadcast MAC: got %v", err)
	}
	if _, err := n.AddPort([]byte{0, 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := n.AddPort([]byte{0, 1}); !errors.Is(err, ErrVirtualMACInUse) {
		t.Errorf("duplicate MAC: got %v", err)
	}
	n.Close()
	if _, err := n.AddPort([]byte{0, 2}); !errors.Is(err, ErrVirtualNetworkClosed) {
		t.Errorf("closed network: got %v", err)
	}
}

func TestVirtualUnicast(t *testing.T) {
	n, _ := NewVirtualNetwork(VirtualNetworkConfig{MACLength: 1})
	a, ha := newStartedPort(t, n, []byte{1})
	_, hb := newStartedPort(t, n, []byte{2})
	_, hc := newStartedPort(t, n, []byte{3})

	if err := a.Send([]byte{0xAA, 0xBB}, []byte{2}); err != nil {
		t.Fatal(err)
	}
	f := expectFrame(t, hb)
	if !bytes.Equal(f.data, []byte{0xAA, 0xBB}) {
		t.Errorf("data = %x", f.data)
	}
	if !bytes.Equal(f.sadr.GetBytes(), []byte{1}) {
		t.Errorf("sadr = %v, want 01", f.sadr)
	}
	if !bytes.Equal(f.dadr.GetBytes(), []byte{2}) || f.dadr.IsBroadcast() {
		t.Errorf("dadr = %v, want 02", f.dadr)
	}
	expectNoFrame(t, ha)
	expectNoFrame(t, hc)
}

func TestVirtualBroadcast(t *testing.T) {
	n, _ := NewVirtualNetwork(VirtualNetworkConfig{MACLength: 1})
	a, ha := newStartedPort(t, n, []byte{1})
	_, hb := newStartedPort(t, n, []byte{2})
	_, hc := newStartedPort(t, n, []byte{3})

	if err := a.Send([]byte{0x01}, a.BroadcastMac().GetBytes()); err != nil {
		t.Fatal(err)
	}
	for _, h := range []chanHandler{hb, hc} {
		f := expectFrame(t, h)
		if !f.dadr.IsBroadcast() {
			t.Errorf("dadr %v is not broadcast", f.dadr)
		}
		if !bytes.Equal(f.sadr.GetBytes(), []byte{1}) {
			t.Errorf("sadr = %v, want 01", f.sadr)
		}
	}
	expectNoFrame(t, ha) // sender does not receive its own broadcast
}

func TestVirtualUnknownAndSelfDestinationDropped(t *testing.T) {
	n, _ := NewVirtualNetwork(VirtualNetworkConfig{MACLength: 1})
	a, ha := newStartedPort(t, n, []byte{1})
	_, hb := newStartedPort(t, n, []byte{2})

	if err := a.Send([]byte{0x01}, []byte{9}); err != nil {
		t.Errorf("unknown destination returned %v, want nil", err)
	}
	if err := a.Send([]byte{0x01}, []byte{1}); err != nil {
		t.Errorf("self destination returned %v, want nil", err)
	}
	expectNoFrame(t, ha)
	expectNoFrame(t, hb)
}

func TestVirtualBroadcastCopiesData(t *testing.T) {
	n, _ := NewVirtualNetwork(VirtualNetworkConfig{MACLength: 1})
	a, _ := newStartedPort(t, n, []byte{1})
	_, hb := newStartedPort(t, n, []byte{2})
	_, hc := newStartedPort(t, n, []byte{3})

	data := []byte{0x10, 0x20}
	if err := a.Send(data, nil); err != nil {
		t.Fatal(err)
	}
	data[0] = 0xFF
	fb := expectFrame(t, hb)
	fc := expectFrame(t, hc)
	fb.data[1] = 0xEE
	if fc.data[0] != 0x10 || fc.data[1] != 0x20 {
		t.Errorf("receivers share a buffer with sender or each other: %x", fc.data)
	}
}

func TestVirtualFramesQueuedBeforeStart(t *testing.T) {
	n, _ := NewVirtualNetwork(VirtualNetworkConfig{MACLength: 1})
	a, _ := newStartedPort(t, n, []byte{1})
	b, err := n.AddPort([]byte{2})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Send([]byte{0x42}, []byte{2}); err != nil {
		t.Fatal(err)
	}
	h := make(chanHandler, 1)
	b.SetNPDUHandler(h)
	b.Start()
	b.Start() // idempotent
	if f := expectFrame(t, h); f.data[0] != 0x42 {
		t.Errorf("data = %x", f.data)
	}
}

func TestVirtualQueueFull(t *testing.T) {
	n, _ := NewVirtualNetwork(VirtualNetworkConfig{MACLength: 1, QueueLength: 2})
	a, _ := newStartedPort(t, n, []byte{1})
	if _, err := n.AddPort([]byte{2}); err != nil { // never started
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := a.Send([]byte{byte(i)}, []byte{2}); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}
	if err := a.Send([]byte{2}, []byte{2}); !errors.Is(err, ErrVirtualQueueFull) {
		t.Errorf("third send: got %v, want ErrVirtualQueueFull", err)
	}
	if err := a.Send([]byte{2}, nil); err != nil {
		t.Errorf("broadcast to full queue returned %v, want nil", err)
	}
}

func TestVirtualRemovePort(t *testing.T) {
	n, _ := NewVirtualNetwork(VirtualNetworkConfig{MACLength: 1})
	a, _ := newStartedPort(t, n, []byte{1})
	b, hb := newStartedPort(t, n, []byte{2})

	n.RemovePort([]byte{2})
	if n.Port([]byte{2}) != nil {
		t.Error("removed port still listed")
	}
	if err := a.Send([]byte{0x01}, []byte{2}); err != nil {
		t.Errorf("send to removed station returned %v, want nil", err)
	}
	expectNoFrame(t, hb)
	if err := b.Send([]byte{0x01}, []byte{1}); !errors.Is(err, ErrVirtualPortClosed) {
		t.Errorf("send from removed port: got %v", err)
	}

	// The MAC can be reused by a new station.
	_, hb2 := newStartedPort(t, n, []byte{2})
	if err := a.Send([]byte{0x02}, []byte{2}); err != nil {
		t.Fatal(err)
	}
	if f := expectFrame(t, hb2); f.data[0] != 0x02 {
		t.Errorf("data = %x", f.data)
	}
}

func TestVirtualMAC(t *testing.T) {
	m := VirtualMAC{1, 2, 3}
	var other VirtualMAC
	other.FromBytes([]byte{1, 2, 3})
	if !m.Equal(&other) || m.Equal(&VirtualMAC{1, 2}) || m.Equal(nil) {
		t.Error("Equal mismatch")
	}
	if m.String() != "010203" || m.IsBroadcast() || !(VirtualMAC{}).IsBroadcast() {
		t.Error("String/IsBroadcast mismatch")
	}
}

// A unicast to a full queue waits for room: the network is in memory, and a
// full queue is a receiver busy for a moment.
func TestVirtualUnicastWaitsForRoom(t *testing.T) {
	n, _ := NewVirtualNetwork(VirtualNetworkConfig{MACLength: 1, QueueLength: 2, SendTimeout: 2 * time.Second})
	a, _ := newStartedPort(t, n, []byte{1})
	b, err := n.AddPort([]byte{2}) // started later
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		if err := a.Send([]byte{byte(i)}, []byte{2}); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}
	h := make(chanHandler, 16)
	b.SetNPDUHandler(h)
	time.AfterFunc(50*time.Millisecond, b.Start)
	start := time.Now()
	if err := a.Send([]byte{2}, []byte{2}); err != nil {
		t.Fatalf("send to a queue that drains: %v", err)
	}
	if waited := time.Since(start); waited < 40*time.Millisecond {
		t.Errorf("send returned after %v, before the queue had room", waited)
	}
	for i := range 3 {
		if f := expectFrame(t, h); f.data[0] != byte(i) {
			t.Errorf("frame %d = %x", i, f.data)
		}
	}
}

func TestVirtualUnicastWaitEnds(t *testing.T) {
	n, _ := NewVirtualNetwork(VirtualNetworkConfig{MACLength: 1, QueueLength: 1, SendTimeout: -1})
	a, _ := newStartedPort(t, n, []byte{1})
	if _, err := n.AddPort([]byte{2}); err != nil {
		t.Fatal(err)
	}
	_ = a.Send([]byte{0}, []byte{2})
	start := time.Now()
	if err := a.Send([]byte{1}, []byte{2}); !errors.Is(err, ErrVirtualQueueFull) {
		t.Errorf("send with no wait: got %v, want ErrVirtualQueueFull", err)
	}
	if time.Since(start) > 50*time.Millisecond {
		t.Errorf("send with a negative timeout waited %v", time.Since(start))
	}

	// A removed receiver ends the wait.
	n2, _ := NewVirtualNetwork(VirtualNetworkConfig{MACLength: 1, QueueLength: 1, SendTimeout: 5 * time.Second})
	c, _ := newStartedPort(t, n2, []byte{1})
	if _, err := n2.AddPort([]byte{2}); err != nil {
		t.Fatal(err)
	}
	_ = c.Send([]byte{0}, []byte{2})
	time.AfterFunc(50*time.Millisecond, func() { n2.RemovePort([]byte{2}) })
	if err := c.Send([]byte{1}, []byte{2}); !errors.Is(err, ErrVirtualPortClosed) {
		t.Errorf("send to a removed station: got %v, want ErrVirtualPortClosed", err)
	}
}
