package gateway

import (
	"fmt"
	"slices"
	"sync"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/applicationlayer"
	"github.com/REQUEA/bacnet/linklayer"
	"github.com/REQUEA/bacnet/logger"
	"github.com/REQUEA/bacnet/networklayer"
	"github.com/REQUEA/bacnet/objectmodel"
	"github.com/REQUEA/bacnet/servicelayer"
)

// RouterDevice is the BACnet device of the router itself. It is reachable on
// every router port, at the router's address on that port, and has one
// Network_Port object per router port, whose instance is the port ID.
type RouterDevice struct {
	gateway *Gateway
	device  *objectmodel.Device
	ae      *applicationlayer.ApplicationEntity
	db      *objectmodel.ObjectDatabase
	sh      *servicelayer.ServiceHandler

	mu    sync.Mutex
	ports map[int]*objectmodel.NetworkPortObject // by port ID
}

// SetRouterDevice gives the router a device: an application entity, an object
// database and a service handler, attached to the router network entity. It
// must be called before Start. The device's instance must be unique in the
// gateway, like those of the virtual devices.
//
// Network_Port objects are created for the router's ports, and kept up to
// date as virtual networks are added and removed. Call
// RouterDevice.UpdateNetworkPorts after adding or removing other router ports
// directly on the router.
func (g *Gateway) SetRouterDevice(dev *objectmodel.Device) (*RouterDevice, error) {
	if dev == nil {
		return nil, fmt.Errorf("router device is nil")
	}
	instance, err := deviceInstance(dev)
	if err != nil {
		return nil, err
	}
	g.mu.Lock()
	switch {
	case g.started:
		g.mu.Unlock()
		return nil, ErrStarted
	case g.routerDevice != nil:
		g.mu.Unlock()
		return nil, ErrRouterDeviceSet
	}
	g.mu.Unlock()
	if err := g.reserveInstance(instance); err != nil {
		return nil, err
	}

	ae := applicationlayer.NewApplicationEntity()
	ae.SetRemoteDeviceCache(g.remoteCache)
	ae.SetNetworkEntity(g.router)
	db := objectmodel.NewObjectDatabase(g.remoteCache)
	if err := db.AddDevice(dev); err != nil {
		g.releaseInstance(instance)
		return nil, err
	}
	rd := &RouterDevice{
		gateway: g,
		device:  dev,
		ae:      ae,
		db:      db,
		sh:      servicelayer.NewServiceHandler(ae, db),
		ports:   make(map[int]*objectmodel.NetworkPortObject),
	}
	rd.sh.SetAnnouncementScheduler(g.pacer.schedule)

	g.mu.Lock()
	// Start or another SetRouterDevice may have run in the meantime.
	if g.started || g.routerDevice != nil {
		err := ErrStarted
		if g.routerDevice != nil {
			err = ErrRouterDeviceSet
		}
		g.mu.Unlock()
		g.releaseInstance(instance)
		return nil, err
	}
	g.routerDevice = rd
	g.mu.Unlock()

	g.router.SetAPDUHandler(ae)
	rd.UpdateNetworkPorts()
	return rd, nil
}

// RouterDevice returns the router's device, or nil if none was set.
func (g *Gateway) RouterDevice() *RouterDevice { return g.getRouterDevice() }

func (g *Gateway) getRouterDevice() *RouterDevice {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.routerDevice
}

// Device returns the device.
func (rd *RouterDevice) Device() *objectmodel.Device { return rd.device }

// Objects returns the router device's object database.
func (rd *RouterDevice) Objects() objectmodel.ObjectModel { return rd.db }

// AddObject adds an object to the router device. An object that maps data
// of a non-BACnet device must return a value, not an error, while that
// device is offline (ASHRAE 135 H.2.3.2): give its function-backed properties
// an initial value (objectmodel.FuncProperty.WithInitialValue).
func (rd *RouterDevice) AddObject(obj objectmodel.Object) error {
	return rd.db.AddObject(rd.device, obj)
}

// Services returns the router device's service handler.
func (rd *RouterDevice) Services() *servicelayer.ServiceHandler { return rd.sh }

// ApplicationEntity returns the router device's application entity.
func (rd *RouterDevice) ApplicationEntity() *applicationlayer.ApplicationEntity { return rd.ae }

// NetworkPort returns the Network_Port object of router port id, or nil.
func (rd *RouterDevice) NetworkPort(id int) *objectmodel.NetworkPortObject {
	rd.mu.Lock()
	defer rd.mu.Unlock()
	return rd.ports[id]
}

// UpdateNetworkPorts makes the router device's Network_Port objects match the
// router's ports: one is created for each new port, and the ones of removed
// ports are deleted. Ports whose datalink does not report its network type
// (linklayer.NetworkTyper) get no Network_Port object.
func (rd *RouterDevice) UpdateNetworkPorts() {
	rd.mu.Lock()
	defer rd.mu.Unlock()
	ports := rd.gateway.router.Ports()
	for _, p := range ports {
		if _, ok := rd.ports[p.ID]; ok {
			continue
		}
		np, name, err := networkPortFor(rd.gateway.router, p)
		if err != nil {
			logger.Error("gateway: router port ", p.ID, ": ", err)
			continue
		}
		if err := addNetworkPort(rd.db, rd.device, np, name); err != nil {
			logger.Error("gateway: Network_Port for router port ", p.ID, ": ", err)
			continue
		}
		rd.ports[p.ID] = np
		// A device with a BACnet/SC port has Device_UUID (12.11.69): the
		// UUID of its BACnet/SC connections.
		if sc, ok := p.DatalinkPort().(*linklayer.BACnetSCPort); ok && rd.device.DeviceObject().GetProperty(bacnet.DeviceUUID) == nil {
			rd.device.DeviceObject().SetDeviceUUID(sc.DeviceUUID())
		}
	}
	for id := range rd.ports {
		if slices.ContainsFunc(ports, func(p *networklayer.Port) bool { return p.ID == id }) {
			continue
		}
		if err := rd.db.RemoveObject(bacnet.NetworkPort, uint32(id)); err != nil { //nolint:gosec // port IDs are positive
			logger.Error("gateway: removing Network_Port of router port ", id, ": ", err)
		}
		delete(rd.ports, id)
	}
}

func (rd *RouterDevice) announce() {
	rd.device.EnableDatabaseRevisionTracking()
	if err := rd.sh.IAmBroadcast(); err != nil {
		logger.Error("gateway: I-Am for the router device failed: ", err)
	}
}

// networkPortFor builds the Network_Port object of port p of router, and
// returns its name.
func networkPortFor(router *networklayer.RouterNetworkEntity, p *networklayer.Port) (*objectmodel.NetworkPortObject, string, error) {
	dl := p.DatalinkPort()
	typer, ok := dl.(linklayer.NetworkTyper)
	if !ok {
		return nil, "", fmt.Errorf("datalink %T does not report its network type", dl)
	}
	name := fmt.Sprintf("Port %d (network %d)", p.ID, p.Dnet)
	// Network_Number is 0 when the number is unknown: the port's own number is
	// then a placeholder only the router uses.
	number := p.Dnet
	if p.NetworkNumberQuality() == bacnet.NetworkNumberUnknown {
		number = 0
		name = fmt.Sprintf("Port %d", p.ID)
	}
	np := objectmodel.NewNetworkPortObject(
		uint32(p.ID), //nolint:gosec // port IDs are positive
		name,
		objectmodel.NetworkPortConfig{
			NetworkType:          typer.NetworkType(),
			NetworkNumber:        number,
			NetworkNumberQuality: p.NetworkNumberQuality(),
			MACAddress:           dl.Mac().GetBytes(),
			APDULength:           dl.MaxPDULength(),
		})
	if ip, ok := dl.(*linklayer.BACnetIPPort); ok {
		addr, udpPort := ip.Address()
		np.SetIPv4(addr, ip.SubnetMask(), uint16(udpPort), bacnet.IPModeNormal) //nolint:gosec // UDP port
	}
	np.SetRoutingTable(func() []objectmodel.RouterEntry {
		var entries []objectmodel.RouterEntry
		for _, r := range router.Routes() {
			if r.PortID != p.ID {
				continue
			}
			status := objectmodel.RouterAvailable
			if r.Busy {
				status = objectmodel.RouterBusy
			}
			entries = append(entries, objectmodel.RouterEntry{Network: r.Network, MAC: r.NextHop, Status: status})
		}
		return entries
	})
	return np, name, nil
}
