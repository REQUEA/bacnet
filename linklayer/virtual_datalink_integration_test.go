package linklayer_test

import (
	"bytes"
	"testing"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/linklayer"
	"github.com/REQUEA/bacnet/networklayer"
)

type apduRecorder chan *networklayer.NPDUIndication

func (r apduRecorder) HandleNUnitDataIndication(i *networklayer.NPDUIndication)      { r <- i }
func (r apduRecorder) HandleNUnitReportIndication(_ *networklayer.NReportIndication) {}

func waitIndication(t *testing.T, r apduRecorder, d time.Duration) *networklayer.NPDUIndication {
	t.Helper()
	select {
	case i := <-r:
		return i
	case <-time.After(d):
		return nil
	}
}

// attachStation wires a non-router network entity to a new station on vnet.
func attachStation(t *testing.T, vnet *linklayer.VirtualNetwork, mac []byte, dnet int) (*networklayer.NonRouterNetworkEntity, apduRecorder) {
	t.Helper()
	vp, err := vnet.AddPort(mac)
	if err != nil {
		t.Fatal(err)
	}
	nlPort := networklayer.NewPort(1, dnet, vp)
	ne := networklayer.NewNonRouterNetworkEntity(nlPort)
	rec := make(apduRecorder, 8)
	ne.SetAPDUHandler(rec)
	nlPort.SetNetworkEntity(ne)
	vp.SetNPDUHandler(nlPort)
	vp.Start()
	return ne, rec
}

// Two non-router stations exchange APDUs over a virtual network.
func TestVirtualNetworkNonRouterStations(t *testing.T) {
	vnet, err := linklayer.NewVirtualNetwork(linklayer.VirtualNetworkConfig{MACLength: 3})
	if err != nil {
		t.Fatal(err)
	}
	defer vnet.Close()
	neA, recA := attachStation(t, vnet, []byte{0, 0, 1}, 1001)
	_, recB := attachStation(t, vnet, []byte{0, 0, 2}, 1001)

	apdu := []byte{0x10, 0x08} // Unconfirmed Who-Is
	dest := &bacnet.BACnetAddress{Network: bacnet.LocalDNET, Mac: &linklayer.VirtualMAC{0, 0, 2}}
	if err := neA.NUnitDataRequest(dest, false, networklayer.NormalPriority, apdu); err != nil {
		t.Fatal(err)
	}
	ind := waitIndication(t, recB, time.Second)
	if ind == nil {
		t.Fatal("station B received nothing")
	}
	if !bytes.Equal(ind.Apdu, apdu) {
		t.Errorf("APDU = %x, want %x", ind.Apdu, apdu)
	}
	if !bytes.Equal(ind.Source.Mac.GetBytes(), []byte{0, 0, 1}) {
		t.Errorf("source MAC = %v, want 000001", ind.Source.Mac)
	}
	if waitIndication(t, recA, 50*time.Millisecond) != nil {
		t.Error("sender received its own unicast")
	}
}

// A client on one network reaches a station on a virtual network through a
// router, and sees it at SNET/SADR = virtual network / virtual MAC (Annex H).
func TestVirtualNetworkBehindRouter(t *testing.T) {
	const physNet, virtNet = 10, 1001

	// The "physical" side is also simulated with a virtual datalink so the
	// test needs no sockets.
	phys, _ := linklayer.NewVirtualNetwork(linklayer.VirtualNetworkConfig{MACLength: 1})
	virt, _ := linklayer.NewVirtualNetwork(linklayer.VirtualNetworkConfig{MACLength: 3})
	defer phys.Close()
	defer virt.Close()

	router := networklayer.NewRouterNetworkEntity()
	for i, cfg := range []struct {
		vnet *linklayer.VirtualNetwork
		mac  []byte
		dnet int
	}{{phys, []byte{0xFE}, physNet}, {virt, []byte{0, 0, 0}, virtNet}} {
		vp, err := cfg.vnet.AddPort(cfg.mac)
		if err != nil {
			t.Fatal(err)
		}
		p := networklayer.NewPort(i+1, cfg.dnet, vp)
		p.SetNetworkEntity(router)
		vp.SetNPDUHandler(p)
		if err := router.AddPort(p); err != nil {
			t.Fatal(err)
		}
		vp.Start()
	}
	router.SetAPDUHandler(make(apduRecorder, 64))

	client, recClient := attachStation(t, phys, []byte{0x01}, physNet)
	device, recDev := attachStation(t, virt, []byte{0, 0, 7}, virtNet)

	// With a default router, neither side depends on the router's
	// I-Am-Router-To-Network having been received: the very first message
	// goes through.
	client.SetDefaultRouter(&linklayer.VirtualMAC{0xFE})
	device.SetDefaultRouter(&linklayer.VirtualMAC{0, 0, 0})
	router.Start()

	request := []byte{0x10, 0x08}
	dest := &bacnet.BACnetAddress{Network: virtNet, Mac: &bacnet.AbstractMAC{0, 0, 7}}
	if err := client.NUnitDataRequest(dest, false, networklayer.NormalPriority, request); err != nil {
		t.Fatal(err)
	}
	ind := waitIndication(t, recDev, time.Second)
	if ind == nil {
		t.Fatal("virtual device received nothing through the router")
	}
	if !bytes.Equal(ind.Apdu, request) {
		t.Errorf("APDU = %x, want %x", ind.Apdu, request)
	}
	if ind.Source.Network != physNet || !bytes.Equal(ind.Source.Mac.GetBytes(), []byte{0x01}) {
		t.Errorf("source = %d/%v, want %d/01", ind.Source.Network, ind.Source.Mac, physNet)
	}

	// The virtual device replies to the address it saw; the client sees the
	// reply coming from the virtual network and the device's virtual MAC.
	reply := []byte{0x10, 0x00}
	if err := device.NUnitDataRequest(ind.Source, false, networklayer.NormalPriority, reply); err != nil {
		t.Fatal(err)
	}
	ind = waitIndication(t, recClient, time.Second)
	if ind == nil {
		t.Fatal("client received no reply through the router")
	}
	if !bytes.Equal(ind.Apdu, reply) {
		t.Errorf("reply APDU = %x, want %x", ind.Apdu, reply)
	}
	if ind.Source.Network != virtNet || !bytes.Equal(ind.Source.Mac.GetBytes(), []byte{0, 0, 7}) {
		t.Errorf("reply source = %d/%v, want %d/000007", ind.Source.Network, ind.Source.Mac, virtNet)
	}
}
