package gateway

import (
	"context"
	"testing"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
	"github.com/REQUEA/bacnet/objectmodel"
)

func (f *fixture) revision(t *testing.T, addr *bacnet.BACnetAddress, instance uint32) any {
	t.Helper()
	v, err := f.read(t, addr, bacnet.BacnetDevice, instance, bacnet.DatabaseRevision)
	if err != nil {
		t.Fatalf("Database_Revision of device %d: %v", instance, err)
	}
	return v
}

func TestGatewayDatabaseRevision(t *testing.T) {
	f := newFixture(t)
	vn, err := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 2, Network: virtNet})
	if err != nil {
		t.Fatal(err)
	}
	vd := addMeter(t, vn, 42, 1) // device, Network_Port and AI,1 before Start
	rd, err := f.gw.SetRouterDevice(newDevice(100, "Router"))
	if err != nil {
		t.Fatal(err)
	}
	mustStart(t, f.gw)
	f.waitRemote(t, 42)
	router := f.waitRemote(t, 100).Address()

	if r := f.revision(t, vd.Address(), 42); r != uint64(0) {
		t.Errorf("revision %v after setup, want 0", r)
	}
	if err := vd.AddObject(objectmodel.NewAnalogValueObject(1, "Setpoint", bacnet.NoUnits)); err != nil {
		t.Fatal(err)
	}
	if r := f.revision(t, vd.Address(), 42); r != uint64(1) {
		t.Errorf("revision %v after adding an object in service, want 1", r)
	}

	// A client renames an object.
	name, _ := encoding.NewCharacterString("Main meter").MarshalPrimitive()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := f.client.WriteProperty(ctx, vd.Address(), uint16(bacnet.AnalogInput), 1, bacnet.ObjectName, nil, name, nil); err != nil {
		t.Fatal(err)
	}
	if r := f.revision(t, vd.Address(), 42); r != uint64(2) {
		t.Errorf("revision %v after a client renamed an object, want 2", r)
	}

	// A device added after Start is in service as soon as it is added: its
	// Network_Port is part of its initial database, but the AI that
	// addMeter adds afterwards is a change.
	late := addMeter(t, vn, 43, 1)
	f.waitRemote(t, 43)
	if r := f.revision(t, late.Address(), 43); r != uint64(1) {
		t.Errorf("revision %v of a device added after Start, want 1", r)
	}

	// The router device changes with the virtual networks.
	if r := f.revision(t, router, 100); r != uint64(0) {
		t.Errorf("router revision %v after setup, want 0", r)
	}
	if _, err := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 3, Network: 1002}); err != nil {
		t.Fatal(err)
	}
	if err := f.gw.RemoveVirtualNetwork(1002); err != nil {
		t.Fatal(err)
	}
	if r := rd.Device().DatabaseRevision(); r != 2 {
		t.Errorf("router revision %d after adding and removing a network, want 2", r)
	}
}
