package gateway

import (
	"encoding/binary"
	"errors"
	"testing"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/networklayer"
)

// foreignRouter answers Who-Is-Router-To-Network for its networks on the
// physical network, as another router of the internetwork would.
type foreignRouter struct {
	t     *testing.T
	send  func(data, dest []byte) error
	dnets map[bacnet.NetworkNumber]bool
}

func (r *foreignRouter) HandleNPDU(_ bacnet.MAC, _ bacnet.MAC, buf []byte) error {
	// version, control (network message, no DNET/SNET), type, DNET
	if len(buf) != 5 || buf[1] != 0x80 || buf[2] != byte(networklayer.WhoIsRouterToNetwork) {
		return nil
	}
	dnet := bacnet.NetworkNumber(binary.BigEndian.Uint16(buf[3:]))
	if !r.dnets[dnet] {
		return nil
	}
	iam := []byte{0x01, 0x80, byte(networklayer.IAmRouterToNetwork), buf[3], buf[4]}
	if err := r.send(iam, nil); err != nil {
		r.t.Error(err)
	}
	return nil
}

func addForeignRouter(t *testing.T, f *fixture, dnets ...bacnet.NetworkNumber) {
	t.Helper()
	p, err := f.phys.AddPort([]byte{0x02})
	if err != nil {
		t.Fatal(err)
	}
	r := &foreignRouter{t: t, send: p.Send, dnets: make(map[bacnet.NetworkNumber]bool)}
	for _, d := range dnets {
		r.dnets[d] = true
	}
	p.SetNPDUHandler(r)
	p.Start()
}

// With the network probe, a virtual network whose number another router
// announces is refused, at Start or when added later.
func TestGatewayNetworkProbe(t *testing.T) {
	f := newFixture(t)
	addForeignRouter(t, f, virtNet, virtNet+1)
	f.gw.SetNetworkProbe(200 * time.Millisecond)
	if _, err := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 2, Network: virtNet}); err != nil {
		t.Fatal(err) // not started: checked by Start
	}
	if err := f.gw.Start(); !errors.Is(err, ErrNetworkInUse) {
		t.Fatalf("Start: %v, want ErrNetworkInUse", err)
	}
	if err := f.gw.RemoveVirtualNetwork(virtNet); err != nil {
		t.Fatal(err)
	}
	mustStart(t, f.gw)

	if _, err := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 3, Network: virtNet + 1}); !errors.Is(err, ErrNetworkInUse) {
		t.Errorf("AddVirtualNetwork(%d): %v, want ErrNetworkInUse", virtNet+1, err)
	}
	start := time.Now()
	if _, err := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 3, Network: virtNet + 2}); err != nil {
		t.Errorf("AddVirtualNetwork(%d): %v", virtNet+2, err)
	}
	if d := time.Since(start); d < 200*time.Millisecond {
		t.Errorf("free network accepted after %v, before the probe time", d)
	}
}
