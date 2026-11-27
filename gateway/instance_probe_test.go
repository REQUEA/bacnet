package gateway

import (
	"errors"
	"testing"
	"time"

	"github.com/REQUEA/bacnet/applicationlayer"
	"github.com/REQUEA/bacnet/linklayer"
	"github.com/REQUEA/bacnet/networklayer"
	"github.com/REQUEA/bacnet/objectmodel"
	"github.com/REQUEA/bacnet/servicelayer"
)

// addForeignDevice puts a device with the given instance on the physical
// network, at MAC mac: another device of the internetwork.
func addForeignDevice(t *testing.T, f *fixture, instance uint32, mac byte) {
	t.Helper()
	p, err := f.phys.AddPort([]byte{mac})
	if err != nil {
		t.Fatal(err)
	}
	port := networklayer.NewPort(1, physNet, p)
	ne := networklayer.NewNonRouterNetworkEntity(port)
	ne.SetDefaultRouter(&linklayer.VirtualMAC{routerPhys})
	port.SetNetworkEntity(ne)
	p.SetNPDUHandler(port)
	ae := applicationlayer.NewApplicationEntity()
	ae.SetNetworkEntity(ne)
	ne.SetAPDUHandler(ae)
	db := objectmodel.NewObjectDatabase(ae.RemoteDeviceCache())
	if err := db.AddDevice(newDevice(instance, "Foreign")); err != nil {
		t.Fatal(err)
	}
	servicelayer.NewServiceHandler(ae, db)
	p.Start()
}

// With the probe, a virtual device whose instance another device announces
// is not announced: removed at Start, refused by AddDevice.
func TestGatewayInstanceProbe(t *testing.T) {
	const wait = 300 * time.Millisecond
	f := newFixture(t)
	addForeignDevice(t, f, 77, 0x03)
	f.gw.SetProbe(wait)
	vn, err := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 2, Network: virtNet})
	if err != nil {
		t.Fatal(err)
	}
	addMeter(t, vn, 77, 7.7)
	addMeter(t, vn, 78, 7.8)

	if err := f.gw.Start(); !errors.Is(err, ErrInstanceInUse) {
		t.Fatalf("Start: %v, want ErrInstanceInUse", err)
	}
	if vn.Device(77) != nil {
		t.Error("conflicting device 77 kept")
	}
	if remote := f.waitRemote(t, 78); remote.Address().Network != virtNet {
		t.Errorf("device 78 seen on network %d", remote.Address().Network)
	}

	if _, err := vn.AddDevice(VirtualDeviceConfig{Device: newDevice(77, "Again")}); !errors.Is(err, ErrInstanceInUse) {
		t.Errorf("AddDevice(77): %v, want ErrInstanceInUse", err)
	}
	if vn.Device(77) != nil {
		t.Error("refused device 77 left on the network")
	}
	start := time.Now()
	if _, err := vn.AddDevice(VirtualDeviceConfig{Device: newDevice(79, "Free")}); err != nil {
		t.Errorf("AddDevice(79): %v", err)
	}
	if d := time.Since(start); d < wait {
		t.Errorf("free instance accepted after %v, before the probe time", d)
	}
	f.waitRemote(t, 79)
}
