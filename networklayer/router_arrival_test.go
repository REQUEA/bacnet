package networklayer_test

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/linklayer"
	"github.com/REQUEA/bacnet/networklayer"
)

type countingHandler struct{ n atomic.Int32 }

func (c *countingHandler) HandleNPDU(_, _ bacnet.MAC, _ []byte) error {
	c.n.Add(1)
	return nil
}

// TestRouterDropsNPDUForArrivalNetwork checks that a router does not send an
// NPDU back onto the network it came from when its DNET names that network.
func TestRouterDropsNPDUForArrivalNetwork(t *testing.T) {
	lan := linklayer.NewVirtualNetwork()
	vnet := linklayer.NewVirtualNetwork()
	defer lan.Close()
	defer vnet.Close()

	router := networklayer.NewRouterNetworkEntity()
	lanPort := networklayer.NewPort(1, lanNet, nil)
	lanVP, _ := lan.Attach(100, lanPort)
	lanPort.SetDatalinkPort(lanVP)
	lanPort.SetNetworkEntity(router)
	vPort := networklayer.NewPort(2, virtualNet, nil)
	vVP, _ := vnet.Attach(0, vPort)
	vPort.SetDatalinkPort(vVP)
	vPort.SetNetworkEntity(router)
	router.AddPort(lanPort).AddPort(vPort)
	router.Start()
	defer router.Stop()

	sender, _ := lan.Attach(1, nil)
	target := &countingHandler{}
	if _, err := lan.Attach(2, target); err != nil {
		t.Fatal(err)
	}

	// Confirmed ReadProperty with DNET = the LAN (1) and DADR = node 2.
	npdu := []byte{0x01, 0x24, 0x00, lanNet, 0x02, 0x00, 0x02, 0xFF,
		0x00, 0x05, 0x01, 0x0C, 0x0C, 0x02, 0x03, 0xF7, 0xA1, 0x19, 0x55}
	if err := sender.Send(npdu, lanVP.Mac().GetBytes()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if got := target.n.Load(); got != 0 {
		t.Fatalf("router echoed the NPDU back onto its arrival network %d time(s)", got)
	}
}
