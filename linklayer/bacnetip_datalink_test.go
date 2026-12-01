package linklayer

import (
	"bytes"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/REQUEA/bacnet"
)

// recordingHandler keeps the NPDUs a port hands up.
type recordingHandler struct {
	mu    sync.Mutex
	npdus [][]byte
	got   chan struct{}
}

func (h *recordingHandler) HandleNPDU(_ bacnet.MAC, _ bacnet.MAC, buf []byte) error {
	h.mu.Lock()
	h.npdus = append(h.npdus, bytes.Clone(buf))
	h.mu.Unlock()
	h.got <- struct{}{}
	return nil
}

// sendUnicast sends an Original-Unicast-NPDU carrying npdu to port on
// loopback.
func sendUnicast(t *testing.T, port int, npdu []byte) {
	t.Helper()
	c, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	frame := append([]byte{0x81, byte(BacFuncUnicast), 0, byte(4 + len(npdu))}, npdu...)
	if _, err := c.Write(frame); err != nil {
		t.Fatal(err)
	}
}

// A datagram that reaches the socket before Start is dropped, not a crash of
// the receiving goroutine, and what comes after is received.
func TestBACnetIPDatalinkDatagramBeforeStart(t *testing.T) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	port := conn.LocalAddr().(*net.UDPAddr).Port

	datalink := &BACnetIPDatalink{Conn: conn}
	ipPort := NewBACnetIPPort(net.IPv4(127, 0, 0, 1), 8, port)
	ipPort.SetDatalink(datalink)
	datalink.AddPort(ipPort)
	h := &recordingHandler{got: make(chan struct{}, 4)}
	ipPort.SetNPDUHandler(h)

	early := []byte{0x01, 0x00, 0xAA}
	sendUnicast(t, port, early)
	// Let it reach the socket's queue before Start.
	time.Sleep(50 * time.Millisecond)

	if err := datalink.Start(); err != nil {
		t.Fatal(err)
	}
	late := []byte{0x01, 0x00, 0xBB}
	sendUnicast(t, port, late)

	select {
	case <-h.got:
	case <-time.After(2 * time.Second):
		t.Fatal("the datagram sent after Start was not received")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.npdus) != 1 || !bytes.Equal(h.npdus[0], late) {
		t.Errorf("NPDUs handed up = %x, want only %x", h.npdus, late)
	}
}
