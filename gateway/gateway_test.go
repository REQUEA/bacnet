package gateway

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/applicationlayer"
	"github.com/REQUEA/bacnet/internal/encoding"
	"github.com/REQUEA/bacnet/linklayer"
	"github.com/REQUEA/bacnet/networklayer"
	"github.com/REQUEA/bacnet/objectmodel"
	"github.com/REQUEA/bacnet/servicelayer"
)

const (
	physNet    = 10
	virtNet    = 1001
	routerPhys = 0xFE
	clientMAC  = 0x01
)

// fixture: a router with a simulated physical network (10) carrying a client
// station, and a gateway on top of the router.
type fixture struct {
	gw     *Gateway
	client *servicelayer.ServiceHandler
	db     *objectmodel.ObjectDatabase
	phys   *linklayer.VirtualNetwork
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	phys, err := linklayer.NewVirtualNetwork(linklayer.VirtualNetworkConfig{MACLength: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(phys.Close)

	router := networklayer.NewRouterNetworkEntity()
	rp, _ := phys.AddPort([]byte{routerPhys})
	port := networklayer.NewPort(1, physNet, rp)
	port.SetNetworkEntity(router)
	rp.SetNPDUHandler(port)
	rp.Start()
	if err := router.AddPort(port); err != nil {
		t.Fatal(err)
	}
	routerAE := applicationlayer.NewApplicationEntity()
	routerAE.SetNetworkEntity(router)
	router.SetAPDUHandler(routerAE)

	cp, _ := phys.AddPort([]byte{clientMAC})
	cport := networklayer.NewPort(1, physNet, cp)
	ne := networklayer.NewNonRouterNetworkEntity(cport)
	ne.SetDefaultRouter(&linklayer.VirtualMAC{routerPhys})
	cport.SetNetworkEntity(ne)
	cp.SetNPDUHandler(cport)
	ae := applicationlayer.NewApplicationEntity()
	ae.SetNetworkEntity(ne)
	ne.SetAPDUHandler(ae)
	db := objectmodel.NewObjectDatabase(ae.RemoteDeviceCache())
	sh := servicelayer.NewServiceHandler(ae, db)
	cp.Start()

	return &fixture{gw: New(router), client: sh, db: db, phys: phys}
}

func newDevice(instance uint32, name string) *objectmodel.Device {
	id := bacnet.BACnetObjectIdentifier(uint32(bacnet.BacnetDevice)<<22 | instance)
	return objectmodel.NewDevice(objectmodel.NewDeviceObject(
		id, name, bacnet.DeviceStatusOperational,
		"REQUEA", 0, name, "1.0", "1.0",
		[]bacnet.BACnetServicesSupported{
			bacnet.ServicesSupportedReadProperty,
			bacnet.ServicesSupportedReadPropertyMultiple,
		},
		[]bacnet.BACnetObjectTypesSupported{
			bacnet.ObjectTypesSupportedDevice,
			bacnet.ObjectTypesSupportedAnalogInput,
		},
		1476, bacnet.SegmentationSupportBoth,
		3000, 3, 0, 16,
	))
}

// addMeter adds a virtual device with AI,1 set to value.
func addMeter(t *testing.T, vn *VirtualNetwork, instance uint32, value float32) *VirtualDevice {
	t.Helper()
	vd, err := vn.AddDevice(VirtualDeviceConfig{Device: newDevice(instance, "Meter")})
	if err != nil {
		t.Fatalf("AddDevice(%d): %v", instance, err)
	}
	ai := objectmodel.NewAnalogInputObject(1, "Energy", bacnet.NoUnits)
	ai.SetPresentValue(value)
	if err := vd.AddObject(ai); err != nil {
		t.Fatal(err)
	}
	return vd
}

func (f *fixture) waitRemote(t *testing.T, instance uint32) *objectmodel.RemoteDevice {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if d := f.db.GetRemoteDeviceByInstance(instance); d != nil {
			return d
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("client never received I-Am from device %d", instance)
	return nil
}

func (f *fixture) readPV(t *testing.T, addr *bacnet.BACnetAddress, timeout time.Duration) (any, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return f.client.ReadProperty(ctx, addr, uint16(bacnet.AnalogInput), 1, bacnet.PresentValue, nil)
}

func TestGatewayDiscoveryAndRead(t *testing.T) {
	f := newFixture(t)
	vn, err := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 2, Network: virtNet})
	if err != nil {
		t.Fatal(err)
	}
	// Two devices with the same object identifiers, as is normal for a gateway.
	addMeter(t, vn, 1, 11.5)
	addMeter(t, vn, 2, 22.5)
	mustStart(t, f.gw)

	if err := f.client.WhoIs(nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		instance uint32
		mac      []byte
		value    float32
	}{{1, []byte{0, 0, 1}, 11.5}, {2, []byte{0, 0, 2}, 22.5}} {
		remote := f.waitRemote(t, tc.instance)
		addr := remote.Address()
		if addr.Network != virtNet || !bytes.Equal(addr.Mac.GetBytes(), tc.mac) {
			t.Errorf("device %d seen at %d/%v, want %d/%x", tc.instance, addr.Network, addr.Mac, virtNet, tc.mac)
		}
		v, err := f.readPV(t, addr, 2*time.Second)
		if err != nil {
			t.Fatalf("ReadProperty device %d: %v", tc.instance, err)
		}
		if v != tc.value {
			t.Errorf("device %d AI,1 = %v, want %v", tc.instance, v, tc.value)
		}
	}
}

func TestGatewayConcurrentReads(t *testing.T) {
	f := newFixture(t)
	vn, _ := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 2, Network: virtNet})
	var devices []*VirtualDevice
	for i := uint32(1); i <= 5; i++ {
		devices = append(devices, addMeter(t, vn, i, float32(i)*10))
	}
	mustStart(t, f.gw)

	var wg sync.WaitGroup
	for _, d := range devices {
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				v, err := f.readPV(t, d.Address(), 3*time.Second)
				if err != nil {
					t.Errorf("device %d: %v", d.Instance(), err)
					return
				}
				if v != float32(d.Instance())*10 {
					t.Errorf("device %d AI,1 = %v", d.Instance(), v)
				}
			}()
		}
	}
	wg.Wait()
}

func TestGatewaySegmentedResponse(t *testing.T) {
	f := newFixture(t)
	vn, _ := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 2, Network: virtNet})
	vd, err := vn.AddDevice(VirtualDeviceConfig{Device: newDevice(7, "Big")})
	if err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("0123456789", 200)
	if err := vd.AddObject(objectmodel.NewCharacterStringValueObject(1, "Long", long)); err != nil {
		t.Fatal(err)
	}
	mustStart(t, f.gw)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	v, err := f.client.ReadProperty(ctx, vd.Address(), uint16(bacnet.CharacterstringValue), 1, bacnet.PresentValue, nil)
	if err != nil {
		t.Fatal(err)
	}
	if v != long {
		t.Errorf("got %d characters, want %d", len(v.(string)), len(long))
	}
}

func TestGatewayAddAndRemoveAfterStart(t *testing.T) {
	f := newFixture(t)
	mustStart(t, f.gw)

	// A virtual network added after start is announced by the router, and a
	// device added after start announces itself without a Who-Is.
	vn, err := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 2, Network: virtNet})
	if err != nil {
		t.Fatal(err)
	}
	vd := addMeter(t, vn, 42, 4.2)
	if remote := f.waitRemote(t, 42); remote.Address().Network != virtNet {
		t.Errorf("device 42 seen on network %d", remote.Address().Network)
	}
	if _, err := f.readPV(t, vd.Address(), 2*time.Second); err != nil {
		t.Fatal(err)
	}

	if err := vn.RemoveDevice(42); err != nil {
		t.Fatal(err)
	}
	if vn.Device(42) != nil || len(vn.Devices()) != 0 {
		t.Error("removed device still listed")
	}
	if _, err := f.readPV(t, vd.Address(), 300*time.Millisecond); err == nil {
		t.Error("removed device still answers")
	}
	if err := vn.RemoveDevice(42); !errors.Is(err, ErrUnknownDevice) {
		t.Errorf("second RemoveDevice: got %v", err)
	}

	// Instance and MAC can be reused.
	vd = addMeter(t, vn, 42, 8.4)
	if v, err := f.readPV(t, vd.Address(), 2*time.Second); err != nil || v != float32(8.4) {
		t.Errorf("re-added device: %v, %v", v, err)
	}

	if err := f.gw.RemoveVirtualNetwork(virtNet); err != nil {
		t.Fatal(err)
	}
	if f.gw.VirtualNetwork(virtNet) != nil || len(f.gw.Router().Ports()) != 1 {
		t.Error("virtual network not removed from gateway or router")
	}
	if _, err := vn.AddDevice(VirtualDeviceConfig{Device: newDevice(43, "x")}); !errors.Is(err, ErrNetworkRemoved) {
		t.Errorf("AddDevice on removed network: got %v", err)
	}
	// The instances of the removed network's devices are free again.
	vn2, err := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 3, Network: 1002})
	if err != nil {
		t.Fatal(err)
	}
	addMeter(t, vn2, 42, 1)
}

func TestGatewayValidation(t *testing.T) {
	f := newFixture(t)
	vn, err := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 2, Network: virtNet})
	if err != nil {
		t.Fatal(err)
	}

	t.Run("network", func(t *testing.T) {
		if _, err := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 3, Network: virtNet}); !errors.Is(err, ErrDuplicateNetwork) {
			t.Errorf("duplicate virtual network: got %v", err)
		}
		if _, err := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 3, Network: physNet}); !errors.Is(err, networklayer.ErrDuplicateDNET) {
			t.Errorf("physical network number: got %v", err)
		}
		if _, err := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 2, Network: 1002}); !errors.Is(err, networklayer.ErrDuplicatePortID) {
			t.Errorf("duplicate port ID: got %v", err)
		}
		for _, n := range []bacnet.NetworkNumber{bacnet.LocalDNET, bacnet.BroadcastDNET} {
			if _, err := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 9, Network: n}); err == nil {
				t.Errorf("network %d accepted", n)
			}
		}
		if err := f.gw.RemoveVirtualNetwork(4444); !errors.Is(err, ErrUnknownNetwork) {
			t.Errorf("unknown network: got %v", err)
		}
	})

	t.Run("device", func(t *testing.T) {
		addMeter(t, vn, 5, 0)
		if _, err := vn.AddDevice(VirtualDeviceConfig{Device: newDevice(5, "dup")}); !errors.Is(err, ErrDuplicateInstance) {
			t.Errorf("duplicate instance: got %v", err)
		}
		other, _ := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 4, Network: 2002})
		if _, err := other.AddDevice(VirtualDeviceConfig{Device: newDevice(5, "dup")}); !errors.Is(err, ErrDuplicateInstance) {
			t.Errorf("duplicate instance on another network: got %v", err)
		}
		if _, err := vn.AddDevice(VirtualDeviceConfig{Device: newDevice(6, "mac"), MAC: []byte{0, 0, 5}}); !errors.Is(err, linklayer.ErrVirtualMACInUse) {
			t.Errorf("duplicate MAC: got %v", err)
		}
		// The instance of a rejected device is not kept.
		if _, err := vn.AddDevice(VirtualDeviceConfig{Device: newDevice(6, "ok")}); err != nil {
			t.Errorf("instance 6 after rejected add: %v", err)
		}
		if _, err := vn.AddDevice(VirtualDeviceConfig{}); err == nil {
			t.Error("nil device accepted")
		}
	})

	t.Run("short MAC", func(t *testing.T) {
		short, err := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 5, Network: 3003, MACLength: 1})
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(short.RouterMAC().GetBytes(), []byte{0xFF}) {
			t.Errorf("default router MAC = %v", short.RouterMAC())
		}
		if _, err := short.AddDevice(VirtualDeviceConfig{Device: newDevice(300, "big")}); !errors.Is(err, ErrMACTooShort) {
			t.Errorf("instance 300 on 1-octet MAC: got %v", err)
		}
		vd, err := short.AddDevice(VirtualDeviceConfig{Device: newDevice(300, "big"), MAC: []byte{0x07}})
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(vd.Address().Mac.GetBytes(), []byte{0x07}) {
			t.Errorf("explicit MAC not used: %v", vd.Address().Mac)
		}
	})
}

func TestMACFromInstance(t *testing.T) {
	for _, tc := range []struct {
		instance uint32
		length   int
		want     []byte
	}{
		{1, 3, []byte{0, 0, 1}},
		{0x3FFFFF, 3, []byte{0x3F, 0xFF, 0xFF}},
		{255, 1, []byte{0xFF}},
		{0x1234, 6, []byte{0, 0, 0, 0, 0x12, 0x34}},
	} {
		got, err := macFromInstance(tc.instance, tc.length)
		if err != nil || !bytes.Equal(got, tc.want) {
			t.Errorf("macFromInstance(%d, %d) = %x, %v; want %x", tc.instance, tc.length, got, err, tc.want)
		}
	}
	if _, err := macFromInstance(256, 1); !errors.Is(err, ErrMACTooShort) {
		t.Errorf("256 on 1 octet: got %v", err)
	}
}

// A client on the BACnet/IP side reads and writes a virtual device's
// setpoint; the values come from and go to the field through
// function-backed properties.
func TestGatewayFieldReadWrite(t *testing.T) {
	f := newFixture(t)
	vn, _ := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 2, Network: virtNet})
	vd, err := vn.AddDevice(VirtualDeviceConfig{Device: newDevice(9, "Thermostat")})
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	setpoint := float32(21)
	sp := objectmodel.NewAnalogValueObject(1, "Setpoint", bacnet.DegreesCelsius)
	_ = sp.SetProperty(bacnet.PresentValue, objectmodel.NewRealFuncProperty(
		func() (float32, error) { mu.Lock(); defer mu.Unlock(); return setpoint, nil },
		func(v float32) error {
			if v < 5 || v > 30 {
				return objectmodel.NewAccessError(bacnet.PropertyError, bacnet.ValueOutOfRange, nil)
			}
			mu.Lock()
			defer mu.Unlock()
			setpoint = v
			return nil
		},
	))
	if err := vd.AddObject(sp); err != nil {
		t.Fatal(err)
	}
	mustStart(t, f.gw)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	read := func() any {
		v, err := f.client.ReadProperty(ctx, vd.Address(), uint16(bacnet.AnalogValue), 1, bacnet.PresentValue, nil)
		if err != nil {
			t.Fatalf("ReadProperty: %v", err)
		}
		return v
	}
	write := func(v float32) error {
		r := &encoding.Real{}
		r.SetValue(v)
		b, _ := r.MarshalPrimitive()
		return f.client.WriteProperty(ctx, vd.Address(), uint16(bacnet.AnalogValue), 1, bacnet.PresentValue, nil, b, nil)
	}

	if v := read(); v != float32(21) {
		t.Errorf("initial setpoint = %v", v)
	}
	if err := write(23.5); err != nil {
		t.Fatalf("WriteProperty: %v", err)
	}
	mu.Lock()
	got := setpoint
	mu.Unlock()
	if got != 23.5 {
		t.Errorf("field setpoint = %v after write, want 23.5", got)
	}
	if v := read(); v != float32(23.5) {
		t.Errorf("setpoint read back = %v", v)
	}
	if err := write(80); err == nil {
		t.Error("out-of-range write accepted")
	}
	if v := read(); v != float32(23.5) {
		t.Errorf("setpoint = %v after rejected write", v)
	}
}

// A device keeps its objects when it is removed and added again, to the same
// or another virtual network.
func TestGatewayDeviceReAdded(t *testing.T) {
	f := newFixture(t)
	mustStart(t, f.gw)
	vn, err := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 2, Network: virtNet})
	if err != nil {
		t.Fatal(err)
	}
	vd := addMeter(t, vn, 42, 4.2)
	dev := vd.Device()
	if err := vn.RemoveDevice(42); err != nil {
		t.Fatal(err)
	}

	vd, err = vn.AddDevice(VirtualDeviceConfig{Device: dev})
	if err != nil {
		t.Fatal(err)
	}
	if v, err := f.readPV(t, vd.Address(), 2*time.Second); err != nil || v != float32(4.2) {
		t.Errorf("AI,1 of the re-added device: %v, %v", v, err)
	}

	if err := vn.RemoveDevice(42); err != nil {
		t.Fatal(err)
	}
	other, err := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 3, Network: 1002})
	if err != nil {
		t.Fatal(err)
	}
	vd, err = other.AddDevice(VirtualDeviceConfig{Device: dev})
	if err != nil {
		t.Fatal(err)
	}
	if v, err := f.readPV(t, vd.Address(), 2*time.Second); err != nil || v != float32(4.2) {
		t.Errorf("AI,1 of the device moved to network 1002: %v, %v", v, err)
	}
	np, err := f.read(t, vd.Address(), bacnet.NetworkPort, 1, bacnet.NetworkNumberProp)
	if err != nil || np != uint64(1002) {
		t.Errorf("Network_Port of the moved device: %v, %v", np, err)
	}
}

// An application object with the name the gateway gives the Network_Port
// keeps it: the port takes the next free name.
func TestNetworkPortNameTaken(t *testing.T) {
	f := newFixture(t)
	vn, err := f.gw.AddVirtualNetwork(VirtualNetworkConfig{PortID: 2, Network: virtNet})
	if err != nil {
		t.Fatal(err)
	}
	dev := newDevice(1, "Meter 1")
	db := objectmodel.NewObjectDatabase(&objectmodel.RemoteDeviceCache{})
	if err := db.AddDevice(dev); err != nil {
		t.Fatal(err)
	}
	taken := fmt.Sprintf("Virtual network %d", virtNet)
	for _, name := range []string{taken, taken + " (2)"} {
		if err := db.AddObject(dev, objectmodel.NewAnalogValueObject(uint32(len(dev.Objects())+1), name, bacnet.NoUnits)); err != nil {
			t.Fatal(err)
		}
	}

	vd, err := vn.AddDevice(VirtualDeviceConfig{Device: dev})
	if err != nil {
		t.Fatal(err)
	}
	name := vd.NetworkPort().GetProperty(bacnet.ObjectName).GetValue().(*encoding.CharacterString).Value()
	if want := taken + " (3)"; name != want {
		t.Errorf("Network_Port named %q, want %q", name, want)
	}
}

func mustStart(t *testing.T, gw *Gateway) {
	t.Helper()
	if err := gw.Start(); err != nil {
		t.Fatal(err)
	}
}
