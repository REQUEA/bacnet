package objectmodel_test

import (
	"bytes"
	"net"
	"slices"
	"testing"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/objectmodel"
)

func marshal(t *testing.T, o objectmodel.Object, id bacnet.PropertyIdentifier) []byte {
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

func TestNetworkPortObject(t *testing.T) {
	np := objectmodel.NewNetworkPortObject(1, "Port", objectmodel.NetworkPortConfig{
		NetworkType:   bacnet.NetworkTypeVirtual,
		NetworkNumber: 1001,
		MACAddress:    []byte{0x00, 0x03, 0xe9},
		APDULength:    1476,
	})
	for _, c := range []struct {
		id   bacnet.PropertyIdentifier
		want []byte
	}{
		{bacnet.ObjectTypeProp, []byte{0x91, 56}},
		{bacnet.StatusFlags, []byte{0x82, 0x04, 0x00}},
		{bacnet.Reliability, []byte{0x91, 0x00}},
		{bacnet.OutOfService, []byte{0x10}},
		{bacnet.NetworkTypeProp, []byte{0x91, 0x07}},
		{bacnet.ProtocolLevel, []byte{0x91, 0x02}},
		{bacnet.ChangesPending, []byte{0x10}},
		{bacnet.NetworkNumberProp, []byte{0x22, 0x03, 0xe9}},
		{bacnet.NetworkNumberQuality, []byte{0x91, 0x03}}, // configured
		{bacnet.MACAddress, []byte{0x63, 0x00, 0x03, 0xe9}},
		{bacnet.ApduLength, []byte{0x22, 0x05, 0xc4}},
		{bacnet.LinkSpeed, []byte{0x44, 0, 0, 0, 0}},
	} {
		if got := marshal(t, np, c.id); !bytes.Equal(got, c.want) {
			t.Errorf("%v = % x, want % x", c.id, got, c.want)
		}
	}
	list := propertyList(t, np)
	for _, id := range []bacnet.PropertyIdentifier{bacnet.StatusFlags, bacnet.Reliability, bacnet.OutOfService,
		bacnet.NetworkTypeProp, bacnet.ProtocolLevel, bacnet.ChangesPending, bacnet.NetworkNumberProp,
		bacnet.NetworkNumberQuality, bacnet.MACAddress, bacnet.ApduLength, bacnet.LinkSpeed} {
		if !slices.Contains(list, id) {
			t.Errorf("Property_List %v lacks %v", list, id)
		}
	}
	if err := np.GetProperty(bacnet.NetworkNumberProp).SetValue(np.GetProperty(bacnet.NetworkNumberProp).GetValue()); err == nil {
		t.Error("Network_Number is writable")
	}

	unknown := objectmodel.NewNetworkPortObject(2, "Unknown", objectmodel.NetworkPortConfig{NetworkType: bacnet.NetworkTypeIPv4})
	if got := marshal(t, unknown, bacnet.NetworkNumberQuality); !bytes.Equal(got, []byte{0x91, 0x00}) {
		t.Errorf("quality without a network number = % x, want unknown", got)
	}
}

func TestNetworkPortIPv4(t *testing.T) {
	np := objectmodel.NewNetworkPortObject(1, "IP", objectmodel.NetworkPortConfig{NetworkType: bacnet.NetworkTypeIPv4, NetworkNumber: 10})
	np.SetIPv4(net.ParseIP("192.168.1.10"), net.CIDRMask(24, 32), 47808, bacnet.IPModeNormal)
	for _, c := range []struct {
		id   bacnet.PropertyIdentifier
		want []byte
	}{
		{bacnet.BACnetIPMode, []byte{0x91, 0x00}},
		{bacnet.IPAddress, []byte{0x64, 192, 168, 1, 10}},
		{bacnet.IPSubnetMask, []byte{0x64, 255, 255, 255, 0}},
		{bacnet.BACnetIPUDPPort, []byte{0x22, 0xba, 0xc0}},
	} {
		if got := marshal(t, np, c.id); !bytes.Equal(got, c.want) {
			t.Errorf("%v = % x, want % x", c.id, got, c.want)
		}
	}
}

// objectList returns the identifiers in the device's Object_List, as
// type<<22|instance.
func objectList(t *testing.T, dev *objectmodel.Device) []uint32 {
	t.Helper()
	arr := dev.DeviceObject().GetProperty(bacnet.ObjectList).(objectmodel.ArrayProperty)
	var ids []uint32
	for i := uint(1); ; i++ {
		elem, err := arr.GetAt(i)
		if err != nil {
			return ids
		}
		b, _ := elem.MarshalPrimitive()
		ids = append(ids, uint32(b[1])<<24|uint32(b[2])<<16|uint32(b[3])<<8|uint32(b[4]))
	}
}

func objectTypeSupported(t *testing.T, dev *objectmodel.Device, typ bacnet.ObjectType) bool {
	t.Helper()
	b := marshal(t, dev.DeviceObject(), bacnet.ProtocolObjectTypesSupported)
	octets := b[3:] // tag, extended length, unused bits
	n := uint(typ)
	return octets[n/8]&(0x80>>(n%8)) != 0
}

func TestDeviceAddRemoveObject(t *testing.T) {
	db, dev := newTestDevice(t)
	np := objectmodel.NewNetworkPortObject(1, "Port", objectmodel.NetworkPortConfig{NetworkType: bacnet.NetworkTypeVirtual})
	if objectTypeSupported(t, dev, bacnet.NetworkPort) {
		t.Fatal("Network_Port supported before any was added")
	}
	if err := db.AddObject(dev, np); err != nil {
		t.Fatal(err)
	}
	npID := uint32(bacnet.NetworkPort)<<22 | 1
	devID := uint32(bacnet.BacnetDevice)<<22 | 1
	if got := objectList(t, dev); !slices.Equal(got, []uint32{devID, npID}) {
		t.Errorf("Object_List = %x, want device and Network_Port", got)
	}
	if !objectTypeSupported(t, dev, bacnet.NetworkPort) {
		t.Error("Protocol_Object_Types_Supported does not list Network_Port after adding one")
	}
	if !objectTypeSupported(t, dev, bacnet.BacnetDevice) {
		t.Error("Device bit lost when Network_Port was marked")
	}

	if err := db.RemoveObject(bacnet.NetworkPort, 1); err != nil {
		t.Fatal(err)
	}
	if got := objectList(t, dev); !slices.Equal(got, []uint32{devID}) {
		t.Errorf("Object_List after removal = %x", got)
	}
	if db.GetObject(bacnet.NetworkPort, 1) != nil || len(dev.Objects()) != 0 || np.GetOwner() != nil {
		t.Error("removed object still in the database or the device")
	}
	if err := db.RemoveObject(bacnet.NetworkPort, 1); err == nil {
		t.Error("removing an unknown object succeeded")
	}
	if err := db.RemoveObject(bacnet.BacnetDevice, 1); err == nil {
		t.Error("removing the device object succeeded")
	}
	// The same object can be added again.
	if err := db.AddObject(dev, np); err != nil {
		t.Fatal(err)
	}
}

func TestNetworkPortIPv4Gateway(t *testing.T) {
	np := objectmodel.NewNetworkPortObject(1, "IP", objectmodel.NetworkPortConfig{NetworkType: bacnet.NetworkTypeIPv4, NetworkNumber: 10})
	np.SetIPv4(net.ParseIP("192.168.1.10"), net.CIDRMask(24, 32), 47808, bacnet.IPModeNormal)
	if got := marshal(t, np, bacnet.IPDefaultGateway); !bytes.Equal(got, []byte{0x64, 0, 0, 0, 0}) {
		t.Errorf("default IP_Default_Gateway = % x", got)
	}
	if got := marshal(t, np, bacnet.IPDNSServer); len(got) != 0 {
		t.Errorf("default IP_DNS_Server = % x, want empty", got)
	}

	np.SetIPv4Gateway(net.ParseIP("192.168.1.1"), net.ParseIP("192.168.1.2"), net.ParseIP("8.8.8.8"))
	np.SetIPv4(net.ParseIP("192.168.1.11"), net.CIDRMask(24, 32), 47808, bacnet.IPModeNormal) // keeps them
	if got := marshal(t, np, bacnet.IPDefaultGateway); !bytes.Equal(got, []byte{0x64, 192, 168, 1, 1}) {
		t.Errorf("IP_Default_Gateway = % x", got)
	}
	want := []byte{0x64, 192, 168, 1, 2, 0x64, 8, 8, 8, 8}
	if got := marshal(t, np, bacnet.IPDNSServer); !bytes.Equal(got, want) {
		t.Errorf("IP_DNS_Server = % x, want % x", got, want)
	}
	list := propertyList(t, np)
	for _, id := range []bacnet.PropertyIdentifier{bacnet.IPDefaultGateway, bacnet.IPDNSServer} {
		if !slices.Contains(list, id) {
			t.Errorf("Property_List lacks %v", id)
		}
	}
}

func TestNetworkPortRoutingTable(t *testing.T) {
	np := objectmodel.NewNetworkPortObject(1, "Port", objectmodel.NetworkPortConfig{NetworkType: bacnet.NetworkTypeIPv4, NetworkNumber: 10})
	var routes []objectmodel.RouterEntry
	np.SetRoutingTable(func() []objectmodel.RouterEntry { return routes })
	if got := marshal(t, np, bacnet.RoutingTable); len(got) != 0 {
		t.Errorf("empty Routing_Table = % x", got)
	}
	routes = []objectmodel.RouterEntry{
		{Network: 5, MAC: []byte{192, 168, 1, 20, 0xBA, 0xC0}, Status: objectmodel.RouterAvailable},
		{Network: 3000, MAC: nil, Status: objectmodel.RouterBusy},
	}
	want := []byte{
		0x09, 0x05, // [0] 5
		0x1D, 0x06, 192, 168, 1, 20, 0xBA, 0xC0, // [1] 6 octets (extended length)
		0x29, 0x00, // [2] available
		0x0A, 0x0B, 0xB8, // [0] 3000
		0x18,       // [1] empty
		0x29, 0x01, // [2] busy
	}
	if got := marshal(t, np, bacnet.RoutingTable); !bytes.Equal(got, want) {
		t.Errorf("Routing_Table = % x, want % x", got, want)
	}
	if np.GetProperty(bacnet.RoutingTable).IsWritable() {
		t.Error("Routing_Table is writable")
	}
}
