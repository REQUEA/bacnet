package objectmodel_test

import (
	"testing"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/objectmodel"
)

func remoteAt(instance uint32, net bacnet.NetworkNumber, mac byte) objectmodel.RemoteDevice {
	m := bacnet.AbstractMAC{mac}
	return objectmodel.NewRemoteDevice(
		bacnet.BACnetObjectIdentifier(uint32(bacnet.BacnetDevice)<<22|instance),
		&bacnet.BACnetAddress{Network: net, Mac: &m}, 1476, true, 0, time.Now())
}

func TestRemoteDeviceCache(t *testing.T) {
	var c objectmodel.RemoteDeviceCache
	c.Add(remoteAt(1, 10, 1))
	c.Add(remoteAt(2, 10, 2))
	c.Add(remoteAt(1, 20, 1)) // same instance at another address: a conflict
	addr := func(net bacnet.NetworkNumber, mac byte) *bacnet.BACnetAddress {
		m := bacnet.AbstractMAC{mac}
		return &bacnet.BACnetAddress{Network: net, Mac: &m}
	}
	instance := func(d *objectmodel.RemoteDevice) uint32 { return uint32(d.DeviceObjectID()) & 0x3fffff }

	if d := c.Get(addr(10, 2)); d == nil || instance(d) != 2 {
		t.Errorf("Get(10/02) = %v", d)
	}
	if d := c.Get(addr(30, 1)); d != nil {
		t.Errorf("Get of an unknown address = %v", d)
	}
	if d := c.GetByInstance(1); d == nil || d.Address().Network != 10 {
		t.Errorf("GetByInstance(1) = %v, want the first seen, on network 10", d)
	}
	if n := len(c.GetAll()); n != 3 {
		t.Errorf("%d devices, want 3", n)
	}

	// A new I-Am from an address replaces the device there.
	c.Add(remoteAt(3, 10, 1))
	if n := len(c.GetAll()); n != 3 {
		t.Errorf("%d devices after a replacement, want 3", n)
	}
	if d := c.GetByInstance(1); d == nil || d.Address().Network != 20 {
		t.Errorf("GetByInstance(1) = %v, want the one left, on network 20", d)
	}
	if d := c.GetByInstance(3); d == nil || d.Address().Network != 10 {
		t.Errorf("GetByInstance(3) = %v", d)
	}
	if d := c.GetAll()[0]; instance(d) != 3 {
		t.Errorf("first device %d, want the replaced one to keep its place", instance(d))
	}
}
