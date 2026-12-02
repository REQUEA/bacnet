package gateway

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/linklayer"
	"github.com/REQUEA/bacnet/networklayer"
	"github.com/REQUEA/bacnet/objectmodel"
)

// addOwnNetworkPort gives dev a Network_Port before it joins a network.
func addOwnNetworkPort(dev *objectmodel.Device) error {
	db := objectmodel.NewObjectDatabase(&objectmodel.RemoteDeviceCache{})
	if err := db.AddDevice(dev); err != nil {
		return err
	}
	return db.AddObject(dev, objectmodel.NewNetworkPortObject(7, "Own", objectmodel.NetworkPortConfig{}))
}

func (f *fixture) read(t *testing.T, addr *bacnet.BACnetAddress, objType bacnet.ObjectType, instance uint32,
	prop bacnet.PropertyIdentifier) (any, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return f.client.ReadProperty(ctx, addr, uint16(objType), instance, prop, nil)
}

// expectProps reads Network_Port instance on addr and compares the values.
func (f *fixture) expectPort(t *testing.T, addr *bacnet.BACnetAddress, instance uint32, want map[bacnet.PropertyIdentifier]any) {
	t.Helper()
	for prop, w := range want {
		got, err := f.read(t, addr, bacnet.NetworkPort, instance, prop)
		if err != nil {
			t.Errorf("Network_Port %d %v: %v", instance, prop, err)
			continue
		}
		if gb, ok := got.([]byte); ok {
			if !bytes.Equal(gb, w.([]byte)) {
				t.Errorf("Network_Port %d %v = % x, want % x", instance, prop, gb, w)
			}
		} else if got != w {
			t.Errorf("Network_Port %d %v = %v (%T), want %v (%T)", instance, prop, got, got, w, w)
		}
	}
}

func TestGatewayNetworkPorts(t *testing.T) {
	f := newFixture(t)
	vn, err := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 2, Network: virtNet})
	if err != nil {
		t.Fatal(err)
	}
	dev42 := newDevice(42, "Meter")
	vd, err := vn.AddDevice(VirtualDeviceConfig{Device: dev42})
	if err != nil {
		t.Fatal(err)
	}
	rd, err := f.gw.SetRouterDevice(newDevice(100, "Router"))
	if err != nil {
		t.Fatal(err)
	}
	mustStart(t, f.gw)

	t.Run("virtual device", func(t *testing.T) {
		f.waitRemote(t, 42)
		f.expectPort(t, vd.Address(), 1, map[bacnet.PropertyIdentifier]any{
			bacnet.NetworkTypeProp:      uint32(bacnet.NetworkTypeVirtual),
			bacnet.NetworkNumberProp:    uint64(virtNet),
			bacnet.NetworkNumberQuality: uint32(bacnet.NetworkNumberConfigured),
			bacnet.MACAddress:           []byte{0x63, 0, 0, 42},
		})
	})

	t.Run("router device", func(t *testing.T) {
		router := f.waitRemote(t, 100).Address()
		name, err := f.read(t, router, bacnet.BacnetDevice, 100, bacnet.ObjectName)
		if err != nil || name != "Router" {
			t.Fatalf("router device name: %v, %v", name, err)
		}
		f.expectPort(t, router, 1, map[bacnet.PropertyIdentifier]any{
			bacnet.NetworkTypeProp:   uint32(bacnet.NetworkTypeVirtual), // the test's physical network is simulated
			bacnet.NetworkNumberProp: uint64(physNet),
			bacnet.MACAddress:        []byte{0x61, routerPhys},
		})
		f.expectPort(t, router, 2, map[bacnet.PropertyIdentifier]any{
			bacnet.NetworkTypeProp:   uint32(bacnet.NetworkTypeVirtual),
			bacnet.NetworkNumberProp: uint64(virtNet),
			bacnet.MACAddress:        []byte{0x63, 0xFF, 0xFF, 0xFF},
		})
	})

	t.Run("ports follow the virtual networks", func(t *testing.T) {
		if err := f.gw.RemoveVirtualNetwork(virtNet); err != nil {
			t.Fatal(err)
		}
		if rd.NetworkPort(2) != nil || rd.Objects().GetObject(bacnet.NetworkPort, 2) != nil {
			t.Error("Network_Port of a removed virtual network kept")
		}
		if _, err := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 3, Network: 1002}); err != nil {
			t.Fatal(err)
		}
		if rd.NetworkPort(3) == nil || rd.NetworkPort(1) == nil {
			t.Error("Network_Port objects not updated after adding a virtual network")
		}
		// The device of the removed network lost its Network_Port with
		// it, and can be added again.
		if dev42.GetObject(bacnet.NetworkPort, 1) != nil {
			t.Error("Network_Port of a device of a removed network kept")
		}
		vn3 := f.gw.VirtualNetwork(1002)
		vd, err := vn3.AddDevice(VirtualDeviceConfig{Device: dev42})
		if err != nil {
			t.Fatal(err)
		}
		if vd.NetworkPort() == nil {
			t.Error("no Network_Port for a re-added device")
		}
	})

	if _, err := f.gw.SetRouterDevice(newDevice(101, "Late")); !errors.Is(err, ErrStarted) {
		t.Errorf("SetRouterDevice after Start: got %v", err)
	}
}

// The Network_Port of a router port reports the quality of the port's network
// number, and 0 when the number is only a placeholder.
func TestRouterNetworkPortNumberQuality(t *testing.T) {
	vnet, err := linklayer.NewVirtualNetwork(linklayer.VirtualNetworkConfig{MACLength: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(vnet.Close)
	router := networklayer.NewRouterNetworkEntity()
	for _, c := range []struct {
		quality    bacnet.NetworkNumberQualityValue
		wantNumber []byte
	}{
		{bacnet.NetworkNumberUnknown, []byte{0x21, 0x00}},
		{bacnet.NetworkNumberLearned, []byte{0x21, 0x0b}},
		{bacnet.NetworkNumberConfigured, []byte{0x21, 0x0b}},
	} {
		vp, _ := vnet.AddPort([]byte{byte(c.quality) + 1})
		p := networklayer.NewPort(1, 11, vp)
		p.SetNetworkNumberQuality(c.quality)
		np, _, err := networkPortFor(router, p)
		if err != nil {
			t.Fatal(err)
		}
		if got := marshalProp(t, np, bacnet.NetworkNumberProp); !bytes.Equal(got, c.wantNumber) {
			t.Errorf("quality %d: Network_Number % x, want % x", c.quality, got, c.wantNumber)
		}
		if got := marshalProp(t, np, bacnet.NetworkNumberQuality); !bytes.Equal(got, []byte{0x91, byte(c.quality)}) {
			t.Errorf("quality %d: Network_Number_Quality % x", c.quality, got)
		}
	}
}

func marshalProp(t *testing.T, o objectmodel.Object, id bacnet.PropertyIdentifier) []byte {
	t.Helper()
	p := o.GetProperty(id)
	if p == nil {
		t.Fatalf("no property %v", id)
	}
	b, err := p.MarshalValue()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestGatewayRouterDeviceValidation(t *testing.T) {
	f := newFixture(t)
	vn, err := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 2, Network: virtNet})
	if err != nil {
		t.Fatal(err)
	}
	addMeter(t, vn, 42, 0)
	if _, err := f.gw.SetRouterDevice(newDevice(42, "Router")); !errors.Is(err, ErrDuplicateInstance) {
		t.Errorf("router device with a virtual device's instance: got %v", err)
	}
	if _, err := f.gw.SetRouterDevice(newDevice(100, "Router")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.gw.SetRouterDevice(newDevice(101, "Router")); !errors.Is(err, ErrRouterDeviceSet) {
		t.Errorf("second router device: got %v", err)
	}
	// The instance of a rejected router device is free.
	addMeter(t, vn, 101, 0)

	// A device that has its own Network_Port gets none from the gateway.
	dev := newDevice(50, "Own port")
	if err := addOwnNetworkPort(dev); err != nil {
		t.Fatal(err)
	}
	vd, err := vn.AddDevice(VirtualDeviceConfig{Device: dev})
	if err != nil {
		t.Fatal(err)
	}
	if vd.NetworkPort() != nil {
		t.Error("gateway added a Network_Port to a device that has one")
	}
}

// A request to a network with no route fails when the router rejects it,
// not at the timeout.
func TestGatewayRequestToUnknownNetworkFailsFast(t *testing.T) {
	f := newFixture(t)
	rd, err := f.gw.SetRouterDevice(newDevice(100, "Router"))
	if err != nil {
		t.Fatal(err)
	}
	mustStart(t, f.gw)

	for name, sh := range map[string]interface {
		ReadProperty(context.Context, *bacnet.BACnetAddress, uint16, uint32, bacnet.PropertyIdentifier, *uint) (any, error)
	}{
		"client behind the router": f.client,
		"router device":            rd.Services(),
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			start := time.Now()
			dest := &bacnet.BACnetAddress{Network: 777, Mac: &bacnet.AbstractMAC{0x01}}
			_, err := sh.ReadProperty(ctx, dest, uint16(bacnet.BacnetDevice), 1, bacnet.ObjectName, nil)
			if err == nil {
				t.Fatal("read from a network with no route succeeded")
			}
			if d := time.Since(start); d > time.Second {
				t.Errorf("failed after %v, want the router's reject well before the timeout", d)
			}
		})
	}
}

// The Routing_Table of a router port lists the networks learned through
// other routers on it.
func TestGatewayRoutingTable(t *testing.T) {
	f := newFixture(t)
	if _, err := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 2, Network: virtNet}); err != nil {
		t.Fatal(err)
	}
	rd, err := f.gw.SetRouterDevice(newDevice(100, "Router"))
	if err != nil {
		t.Fatal(err)
	}
	mustStart(t, f.gw)

	// Another router on the physical network announces network 3000.
	other, err := f.phys.AddPort([]byte{0x02})
	if err != nil {
		t.Fatal(err)
	}
	other.Start()
	if err := other.Send([]byte{0x01, 0x80, 0x01, 0x0B, 0xB8}, nil); err != nil { // I-Am-Router-To-Network 3000
		t.Fatal(err)
	}
	want := []byte{0x0A, 0x0B, 0xB8, 0x19, 0x02, 0x29, 0x00} // 3000, MAC 02, available
	deadline := time.Now().Add(time.Second)
	for {
		got, err := rd.NetworkPort(1).GetProperty(bacnet.RoutingTable).MarshalValue()
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Equal(got, want) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Routing_Table of port 1 = % x, want % x", got, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got, err := rd.NetworkPort(2).GetProperty(bacnet.RoutingTable).MarshalValue(); err != nil || len(got) != 0 {
		t.Errorf("Routing_Table of port 2 = % x, %v, want empty", got, err)
	}
	// Readable by a client.
	if _, err := f.read(t, f.waitRemote(t, 100).Address(), bacnet.NetworkPort, 1, bacnet.RoutingTable); err != nil {
		t.Errorf("reading Routing_Table: %v", err)
	}
}

// A router device with a BACnet/SC port has Device_UUID, the UUID of the
// port's BACnet/SC connections; without one, it has none.
func TestGatewayRouterDeviceUUID(t *testing.T) {
	f := newFixture(t)
	plain, err := f.gw.SetRouterDevice(newDevice(100, "Router"))
	if err != nil {
		t.Fatal(err)
	}
	if plain.Device().DeviceObject().GetProperty(bacnet.DeviceUUID) != nil {
		t.Error("Device_UUID without a BACnet/SC port")
	}

	f = newFixture(t)
	dl, err := linklayer.NewBACnetSCDatalink(linklayer.BACnetSCConfig{})
	if err != nil {
		t.Fatal(err)
	}
	sc := networklayer.NewPort(3, 30, linklayer.NewBACnetSCPort(dl))
	sc.SetNetworkEntity(f.gw.Router())
	if err := f.gw.Router().AddPort(sc); err != nil {
		t.Fatal(err)
	}
	rd, err := f.gw.SetRouterDevice(newDevice(100, "Router"))
	if err != nil {
		t.Fatal(err)
	}
	uuid := dl.DeviceUUID()
	got, err := rd.Device().DeviceObject().GetProperty(bacnet.DeviceUUID).MarshalValue()
	if err != nil || !bytes.Equal(got, append([]byte{0x65, 0x10}, uuid[:]...)) {
		t.Errorf("Device_UUID = % x, %v, want the port's % x", got, err, uuid)
	}
}
