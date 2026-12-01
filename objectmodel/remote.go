package objectmodel

import (
	"encoding/binary"
	"sync"
	"time"

	"github.com/REQUEA/bacnet"
)

type RemoteDevice struct {
	deviceObjectID        bacnet.BACnetObjectIdentifier
	address               *bacnet.BACnetAddress
	maxAPDULength         uint
	segmentationSupported bool
	vendorID              uint16
	announcementTime      time.Time
}

func (d *RemoteDevice) DeviceObjectID() bacnet.BACnetObjectIdentifier {
	return d.deviceObjectID
}

func (d *RemoteDevice) Address() *bacnet.BACnetAddress {
	return d.address
}

func (d *RemoteDevice) MaxAPDULength() uint {
	return d.maxAPDULength
}

func (d *RemoteDevice) SegmentationSupported() bool {
	return d.segmentationSupported
}

func (d *RemoteDevice) VendorID() uint16 {
	return d.vendorID
}

func (d *RemoteDevice) AnnouncementTime() time.Time {
	return d.announcementTime
}

func NewRemoteDevice(
	deviceObjectID bacnet.BACnetObjectIdentifier,
	address *bacnet.BACnetAddress,
	maxAPDULength uint,
	segmentationSupported bool,
	vendorID uint16,
	announcementTime time.Time,
) RemoteDevice {
	return RemoteDevice{
		deviceObjectID:        deviceObjectID,
		address:               address,
		maxAPDULength:         maxAPDULength,
		segmentationSupported: segmentationSupported,
		vendorID:              vendorID,
		announcementTime:      announcementTime,
	}
}

// RemoteDeviceCache holds the devices learned from I-Am, one per address.
// Lookups by address and by instance take constant time: a gateway's cache
// holds every device of the internetwork, and is read for each response its
// devices send.
type RemoteDeviceCache struct {
	mu            sync.RWMutex
	remoteDevices []*RemoteDevice          // in the order first seen
	byAddress     map[string]int           // index in remoteDevices
	byInstance    map[uint32]*RemoteDevice // the first device seen with the instance
}

// addressKey returns the key of addr in the cache: its network number and
// MAC octets.
func addressKey(addr *bacnet.BACnetAddress) string {
	if addr == nil {
		return ""
	}
	var mac []byte
	if addr.Mac != nil {
		mac = addr.Mac.GetBytes()
	}
	return string(binary.BigEndian.AppendUint16(nil, uint16(addr.Network))) + string(mac)
}

func instanceOf(d *RemoteDevice) uint32 { return uint32(d.deviceObjectID) & 0x3fffff }

// Add records device, replacing the one known at the same address.
func (c *RemoteDeviceCache) Add(device RemoteDevice) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byAddress == nil {
		c.byAddress = make(map[string]int)
		c.byInstance = make(map[uint32]*RemoteDevice)
	}
	key := addressKey(device.address)
	if i, ok := c.byAddress[key]; ok {
		old := c.remoteDevices[i]
		c.remoteDevices[i] = &device
		if instanceOf(old) != instanceOf(&device) {
			c.reindexInstances()
		} else if c.byInstance[instanceOf(old)] == old {
			c.byInstance[instanceOf(old)] = &device
		}
		return
	}
	c.byAddress[key] = len(c.remoteDevices)
	c.remoteDevices = append(c.remoteDevices, &device)
	if _, ok := c.byInstance[instanceOf(&device)]; !ok {
		c.byInstance[instanceOf(&device)] = &device
	}
}

// reindexInstances rebuilds byInstance. c.mu must be held.
func (c *RemoteDeviceCache) reindexInstances() {
	clear(c.byInstance)
	for _, d := range c.remoteDevices {
		if _, ok := c.byInstance[instanceOf(d)]; !ok {
			c.byInstance[instanceOf(d)] = d
		}
	}
}

func (c *RemoteDeviceCache) Get(addr *bacnet.BACnetAddress) *RemoteDevice {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if i, ok := c.byAddress[addressKey(addr)]; ok {
		return c.remoteDevices[i]
	}
	return nil
}

// GetByInstance returns the first remote device with the given device instance number, or nil.
func (c *RemoteDeviceCache) GetByInstance(instance uint32) *RemoteDevice {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.byInstance[instance]
}

// GetAll returns a snapshot of all known remote devices.
func (c *RemoteDeviceCache) GetAll() []*RemoteDevice {
	c.mu.RLock()
	defer c.mu.RUnlock()
	result := make([]*RemoteDevice, len(c.remoteDevices))
	copy(result, c.remoteDevices)
	return result
}
