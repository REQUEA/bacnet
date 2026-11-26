package networklayer_test

import (
	"context"
	"testing"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/applicationlayer"
	"github.com/REQUEA/bacnet/linklayer"
	"github.com/REQUEA/bacnet/networklayer"
	"github.com/REQUEA/bacnet/objectmodel"
	"github.com/REQUEA/bacnet/servicelayer"
)

const (
	lanNet     = 1
	virtualNet = 10
)

func newDevice(instance uint32, name string) *objectmodel.Device {
	id := bacnet.BACnetObjectIdentifier(uint32(bacnet.BacnetDevice)<<22 | instance)
	devObj := objectmodel.NewDeviceObject(
		id, name, bacnet.DeviceStatusOperational,
		"Test", 99, "Model", "1.0", "1.0",
		[]bacnet.BACnetServicesSupported{
			bacnet.ServicesSupportedReadProperty,
			bacnet.ServicesSupportedReadPropertyMultiple,
			bacnet.ServicesSupportedWhoIs,
		},
		[]bacnet.BACnetObjectTypesSupported{bacnet.ObjectTypesSupportedDevice, bacnet.ObjectTypesSupportedAnalogInput},
		1476, bacnet.SegmentationSupportNone,
		3000, 3, 0, 0,
	)
	return objectmodel.NewDevice(devObj)
}

// nodeStack is a non-router stack attached to a virtual network.
type nodeStack struct {
	sh   *servicelayer.ServiceHandler
	ae   *applicationlayer.ApplicationEntity
	port *linklayer.VirtualPort
}

func newNodeStack(t *testing.T, vn *linklayer.VirtualNetwork, node uint64, dnet int, device *objectmodel.Device, defaultRouter bacnet.MAC) *nodeStack {
	t.Helper()
	nlPort := networklayer.NewPort(1, dnet, nil)
	vp, err := vn.Attach(node, nlPort)
	if err != nil {
		t.Fatalf("attach node %d: %v", node, err)
	}
	nlPort.SetDatalinkPort(vp)
	ne := networklayer.NewNonRouterNetworkEntity(nlPort)
	if defaultRouter != nil {
		ne.SetDefaultRouter(defaultRouter)
	}
	nlPort.SetNetworkEntity(ne)
	ae := applicationlayer.NewApplicationEntity()
	ne.SetAPDUHandler(ae)
	ae.SetNetworkEntity(ne)
	db := objectmodel.NewObjectDatabase(ae.RemoteDeviceCache())
	if err := db.AddDevice(device); err != nil {
		t.Fatal(err)
	}
	return &nodeStack{sh: servicelayer.NewServiceHandler(ae, db), ae: ae, port: vp}
}

func addAI(t *testing.T, s *nodeStack, instance uint32, value float32) {
	t.Helper()
	ai := objectmodel.NewAnalogInputObject(instance, "temp", bacnet.Unit(62))
	ai.SetPresentValue(value)
	if err := s.sh.AddObject(s.sh.Device(), ai); err != nil {
		t.Fatal(err)
	}
}

// TestVirtualNetworkBehindRouter hosts two devices on a virtual network behind
// a router and checks that a BMS on the LAN discovers both and reads each
// one's AI 1 separately: the per-device object namespace a single shared
// object database cannot give.
func TestVirtualNetworkBehindRouter(t *testing.T) {
	lan := linklayer.NewVirtualNetwork()
	vnet := linklayer.NewVirtualNetwork()
	defer lan.Close()
	defer vnet.Close()

	// Router: LAN port (net 1) and virtual port (net 10), plus its own device.
	router := networklayer.NewRouterNetworkEntity()
	lanPort := networklayer.NewPort(1, lanNet, nil)
	lanVP, err := lan.Attach(100, lanPort)
	if err != nil {
		t.Fatal(err)
	}
	lanPort.SetDatalinkPort(lanVP)
	lanPort.SetNetworkEntity(router)
	vPort := networklayer.NewPort(2, virtualNet, nil)
	vVP, err := vnet.Attach(0, vPort)
	if err != nil {
		t.Fatal(err)
	}
	vPort.SetDatalinkPort(vVP)
	vPort.SetNetworkEntity(router)
	router.AddPort(lanPort).AddPort(vPort)
	rae := applicationlayer.NewApplicationEntity()
	rae.SetNetworkEntity(router)
	router.SetAPDUHandler(rae)
	rdb := objectmodel.NewObjectDatabase(rae.RemoteDeviceCache())
	if err := rdb.AddDevice(newDevice(260000, "gateway")); err != nil {
		t.Fatal(err)
	}
	servicelayer.NewServiceHandler(rae, rdb)

	// Two hosted devices, each with its own AI 1.
	d1 := newNodeStack(t, vnet, 1, virtualNet, newDevice(260001, "sensor-1"), vVP.Mac())
	d2 := newNodeStack(t, vnet, 2, virtualNet, newDevice(260002, "sensor-2"), vVP.Mac())
	addAI(t, d1, 1, 21.5)
	addAI(t, d2, 1, 18.25)

	router.Start()
	defer router.Stop()

	// A BMS on the LAN.
	bms := newNodeStack(t, lan, 200, lanNet, newDevice(9999, "bms"), nil)

	for _, inst := range []uint32{260000, 260001, 260002} {
		dev, err := bms.sh.FindDevice(inst, 300*time.Millisecond)
		if err != nil {
			t.Fatalf("device %d not discovered: %v", inst, err)
		}
		addr := dev.Address()
		switch inst {
		case 260000:
			if addr.Network != 0 && addr.Network != lanNet {
				t.Errorf("gateway device should be on the LAN, got network %d", addr.Network)
			}
		default:
			if addr.Network != virtualNet {
				t.Errorf("device %d should be on network %d, got %d", inst, virtualNet, addr.Network)
			}
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for inst, want := range map[uint32]float32{260001: 21.5, 260002: 18.25} {
		dev, _ := bms.sh.FindDevice(inst, 300*time.Millisecond)
		v, err := bms.sh.ReadProperty(ctx, dev.Address(), uint16(bacnet.AnalogInput), 1, bacnet.PresentValue, nil)
		if err != nil {
			t.Fatalf("read AI 1 on device %d: %v", inst, err)
		}
		got, ok := v.(float32)
		if !ok {
			t.Fatalf("device %d: unexpected value type %T", inst, v)
		}
		if got != want {
			t.Errorf("device %d AI 1 = %v, want %v", inst, got, want)
		}
	}

	// A value change on one device is seen through the router.
	ai := d2.sh.Device().GetObject(bacnet.AnalogInput, 1).(*objectmodel.AnalogInputObject)
	ai.SetPresentValue(30)
	dev, _ := bms.sh.FindDevice(260002, 300*time.Millisecond)
	v, err := bms.sh.ReadProperty(ctx, dev.Address(), uint16(bacnet.AnalogInput), 1, bacnet.PresentValue, nil)
	if err != nil || v.(float32) != 30 {
		t.Errorf("updated AI 1 on device 260002 = %v (%v), want 30", v, err)
	}
}

// TestVirtualNetworkDirectedBroadcast checks a Who-Is sent to the virtual
// network only (DNET 10, DLEN 0) reaches the hosted devices.
func TestVirtualNetworkDirectedBroadcast(t *testing.T) {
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
	rae := applicationlayer.NewApplicationEntity()
	rae.SetNetworkEntity(router)
	router.SetAPDUHandler(rae)

	newNodeStack(t, vnet, 7, virtualNet, newDevice(260007, "sensor-7"), vVP.Mac())
	router.Start()
	defer router.Stop()

	bms := newNodeStack(t, lan, 200, lanNet, newDevice(9999, "bms"), lanVP.Mac())
	lo, hi := uint32(260007), uint32(260007)
	req := servicelayer.NewWhoIsRequest(&lo, &hi)
	data, err := req.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	// Directed broadcast: DNET 10 with an empty DADR.
	dest := &bacnet.BACnetAddress{Network: virtualNet, Mac: &bacnet.AbstractMAC{}}
	if err := bms.ae.SendWhoIsRequest(dest, networklayer.NormalPriority, data); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if bms.sh.GetRemoteDevice(260007) != nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("device 260007 did not answer a Who-Is directed to its network")
}

// TestRouterStop checks Stop ends the routing goroutine and refuses new work.
func TestRouterStop(t *testing.T) {
	router := networklayer.NewRouterNetworkEntity()
	router.Start()
	router.Stop()
	err := router.NUnitDataRequest(&bacnet.BACnetAddress{Network: 5, Mac: &bacnet.AbstractMAC{1}}, false, networklayer.NormalPriority, []byte{0})
	if err == nil {
		t.Error("a stopped router must refuse to schedule")
	}
}
