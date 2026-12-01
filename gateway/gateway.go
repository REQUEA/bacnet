// Package gateway implements BACnet virtual networks (ASHRAE 135 Annex H):
// devices that exist only inside this process, presented to the rest of the
// internetwork as ordinary BACnet devices on a network behind the router.
//
// Each virtual network is an in-memory datalink attached to the router as one
// more port. Each virtual device is a complete, independent stack on that
// datalink (network entity, application entity, object database, service
// handler), so devices can share object identifiers and keep their own
// transactions, exactly like separate physical devices.
//
// The router's other ports can use any datalink (BACnet/IP, BACnet/SC, ...).
//
// Typical use:
//
//	router := networklayer.NewRouterNetworkEntity()
//	_ = router.AddPort(ipPort)                  // physical network(s)
//	gw := gateway.New(router)
//	vnet, _ := gw.AddVirtualNetwork(gateway.VirtualNetworkConfig{PortID: 2, Network: 1001})
//	vd, _ := vnet.AddDevice(gateway.VirtualDeviceConfig{Device: dev})
//	_ = vd.AddObject(ai)
//	_, _ = gw.SetRouterDevice(routerDev)        // optional, before Start
//	gw.SetProbe(2 * time.Second)                // optional: check numbers and instances
//	err := gw.Start()                           // instead of router.Start()
//
// Virtual networks and devices can be added and removed before or after Start.
//
// To shut the gateway down, or rebuild it: router.Stop(), then
// RemoveVirtualNetwork for each virtual network, then stop the datalinks of
// the physical ports.
//
// Each virtual device gets a Network_Port object (instance 1) describing its
// virtual network.
//
// A device's Database_Revision increases with each object added or removed,
// and each Object_Name changed, once the device is in service: from Start, or
// from AddDevice on a started gateway. Use
// objectmodel.Device.SetDatabaseRevisionHandler to save it. The router itself can be given a device with
// SetRouterDevice; it then answers BACnet requests on every port, and has one
// Network_Port object per router port.
package gateway

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/applicationlayer"
	"github.com/REQUEA/bacnet/internal/encoding"
	"github.com/REQUEA/bacnet/linklayer"
	"github.com/REQUEA/bacnet/logger"
	"github.com/REQUEA/bacnet/networklayer"
	"github.com/REQUEA/bacnet/objectmodel"
	"github.com/REQUEA/bacnet/servicelayer"
)

var (
	ErrDuplicateNetwork  = errors.New("virtual network already exists")
	ErrUnknownNetwork    = errors.New("no such virtual network")
	ErrDuplicateInstance = errors.New("device instance already in use in this gateway")
	ErrUnknownDevice     = errors.New("no such virtual device")
	ErrNetworkRemoved    = errors.New("virtual network has been removed")
	ErrMACTooShort       = errors.New("device instance does not fit in the virtual MAC")
	ErrStarted           = errors.New("gateway already started")
	ErrRouterDeviceSet   = errors.New("router device already set")
	ErrNetworkInUse      = errors.New("network number announced by another router")
	ErrInstanceInUse     = errors.New("device instance announced by another device")
)

// Gateway manages the virtual networks behind a router.
type Gateway struct {
	router      *networklayer.RouterNetworkEntity
	remoteCache *objectmodel.RemoteDeviceCache

	mu           sync.Mutex
	networks     map[bacnet.NetworkNumber]*VirtualNetwork
	instances    map[uint32]struct{}
	started      bool
	routerDevice *RouterDevice
	probeWait    time.Duration
	pacer        *pacer
}

// New creates a gateway around router. Physical ports are added to the
// router by the caller; virtual ones through AddVirtualNetwork.
func New(router *networklayer.RouterNetworkEntity) *Gateway {
	return &Gateway{
		router:      router,
		remoteCache: &objectmodel.RemoteDeviceCache{},
		networks:    make(map[bacnet.NetworkNumber]*VirtualNetwork),
		instances:   make(map[uint32]struct{}),
		pacer:       newPacer(),
	}
}

// SetAnnounceInterval spaces out the I-Am and I-Have messages of the
// gateway's devices, the router device's included, so that a gateway of
// many devices does not flood the network with them (ASHRAE 135 H.2.2.2):
// the I-Am of each device at Start, and the answers to a global Who-Is or
// Who-Has. The messages go out one at a time, interval apart, in the order
// they were made; a message still waiting is not queued again. A device
// that goes offline meanwhile sends nothing. 0, the default, sends them at
// once.
//
// A full round of N devices takes N times interval: keep it within the
// time clients wait for answers to a Who-Is, typically a few seconds.
func (g *Gateway) SetAnnounceInterval(interval time.Duration) {
	g.pacer.setInterval(interval)
}

// Router returns the router the gateway was created with.
func (g *Gateway) Router() *networklayer.RouterNetworkEntity { return g.router }

// RemoteDeviceCache returns the cache of remote devices shared by all the
// virtual devices of this gateway.
func (g *Gateway) RemoteDeviceCache() *objectmodel.RemoteDeviceCache { return g.remoteCache }

// SetProbe makes the gateway check that the network numbers and device
// instances it connects are not used elsewhere on the internetwork, as they
// must be unique there. Before a virtual network is connected, it broadcasts
// Who-Is-Router-To-Network for its number; before a virtual device announces
// itself, the device broadcasts a Who-Is for its instance. Each check waits
// up to wait for an answer from another router or device. 0, the default,
// disables the checks.
//
// The checks run in Start, and in AddVirtualNetwork and AddDevice on a
// started gateway, which fail with ErrNetworkInUse or ErrInstanceInUse.
// Whatever the setting, the router logs an I-Am-Router-To-Network that
// announces one of its networks.
func (g *Gateway) SetProbe(wait time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.probeWait = wait
}

func (g *Gateway) getProbeWait() time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.probeWait
}

// probeNetworks returns ErrNetworkInUse if another router announces one of
// dnets, when the probe is enabled.
func (g *Gateway) probeNetworks(dnets ...bacnet.NetworkNumber) error {
	wait := g.getProbeWait()
	if wait <= 0 || len(dnets) == 0 {
		return nil
	}
	if inUse := g.router.ProbeNetworks(wait, dnets...); len(inUse) > 0 {
		return fmt.Errorf("%w: %v", ErrNetworkInUse, inUse)
	}
	return nil
}

// probeDevices returns those of devices whose instance another device
// announces, when the probe is enabled. Each device sends a Who-Is for its
// instance; an I-Am for it received afterwards, from another address than
// the device's, is a conflict.
func (g *Gateway) probeDevices(devices []*VirtualDevice) []*VirtualDevice {
	wait := g.getProbeWait()
	if wait <= 0 || len(devices) == 0 {
		return nil
	}
	start := time.Now()
	for _, d := range devices {
		instance := d.instance
		if err := d.sh.WhoIs(&instance, &instance); err != nil {
			logger.Error("gateway: Who-Is for device ", instance, " failed: ", err)
		}
	}
	var conflicts []*VirtualDevice
	pending := slices.Clone(devices)
	deadline := start.Add(wait)
	for len(pending) > 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		pending = slices.DeleteFunc(pending, func(d *VirtualDevice) bool {
			if g.instanceSeenElsewhere(d, start) {
				conflicts = append(conflicts, d)
				return true
			}
			return false
		})
	}
	return conflicts
}

// instanceSeenElsewhere reports whether an I-Am for d's instance arrived
// since start from another device than d.
func (g *Gateway) instanceSeenElsewhere(d *VirtualDevice, start time.Time) bool {
	for _, r := range g.remoteCache.GetAll() {
		if uint32(r.DeviceObjectID())&0x3fffff != d.instance || r.AnnouncementTime().Before(start) {
			continue
		}
		addr := r.Address()
		own := addr != nil && addr.Mac != nil && bytes.Equal(addr.Mac.GetBytes(), d.mac) &&
			(addr.Network == bacnet.LocalDNET || addr.Network == d.network.number)
		if !own {
			logger.Error("gateway: device instance ", d.instance, " is also announced by ", addr)
			return true
		}
	}
	return false
}

// Start starts the router and makes every virtual device announce itself with
// I-Am. Devices added later announce themselves when added. Calling Start
// more than once has no effect.
//
// With SetProbe, Start first checks that no other router announces the
// virtual networks' numbers, and fails with ErrNetworkInUse, without
// starting, if one does. Once the router runs, it checks the device
// instances: a device whose instance is announced by another device is
// removed instead of announced, and Start returns ErrInstanceInUse, naming
// it, with the gateway started.
func (g *Gateway) Start() error {
	g.mu.Lock()
	if g.started {
		g.mu.Unlock()
		return nil
	}
	networks := g.networkList()
	g.mu.Unlock()
	dnets := make([]bacnet.NetworkNumber, 0, len(networks))
	for _, vn := range networks {
		dnets = append(dnets, vn.number)
	}
	if err := g.probeNetworks(dnets...); err != nil {
		return err
	}

	g.mu.Lock()
	if g.started {
		g.mu.Unlock()
		return nil
	}
	g.started = true
	networks = g.networkList()
	rd := g.routerDevice
	g.mu.Unlock()

	g.router.Start()
	var devices []*VirtualDevice
	for _, vn := range networks {
		devices = append(devices, vn.Devices()...)
	}
	var errs []error
	for _, d := range g.probeDevices(devices) {
		errs = append(errs, fmt.Errorf("%w: %d", ErrInstanceInUse, d.instance))
		if err := d.network.RemoveDevice(d.instance); err != nil {
			logger.Error("gateway: removing device ", d.instance, ": ", err)
		}
	}
	if rd != nil {
		rd.UpdateNetworkPorts()
		rd.announce()
	}
	for _, vn := range networks {
		for _, d := range vn.Devices() {
			d.announce()
		}
	}
	return errors.Join(errs...)
}

func (g *Gateway) isStarted() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.started
}

// VirtualNetworkConfig configures a virtual network. Zero values select defaults.
type VirtualNetworkConfig struct {
	// PortID is the router port ID for this network. Required, unique, != 0.
	PortID int
	// Network is the network number. Required; must be unique on the internetwork.
	Network bacnet.NetworkNumber
	// MACLength is the length of virtual MAC addresses, 1..6. Default 3,
	// which holds any device instance.
	MACLength int
	// MaxPDULength is the maximum NPDU length on this network. Default 1476.
	MaxPDULength uint
	// QueueLength is the receive queue capacity of each station. Default 64.
	QueueLength int
	// SendTimeout is how long a frame waits for room in a station's full
	// queue, such as the router's when many devices answer at once, before
	// it is dropped. Default 200 ms; negative drops it at once.
	SendTimeout time.Duration
	// RouterMAC is the router's address on this network. Default: all 0xFF,
	// which no instance-derived MAC can take with the default MAC length.
	RouterMAC []byte
}

// AddVirtualNetwork creates a virtual network and connects the router to it.
// On a started gateway with SetProbe, it fails with ErrNetworkInUse if
// another router announces the network number.
func (g *Gateway) AddVirtualNetwork(cfg VirtualNetworkConfig) (*VirtualNetwork, error) {
	if cfg.Network == bacnet.LocalDNET || cfg.Network == bacnet.BroadcastDNET {
		return nil, fmt.Errorf("invalid network number %d", cfg.Network)
	}
	if g.VirtualNetwork(cfg.Network) != nil {
		return nil, fmt.Errorf("%w: %d", ErrDuplicateNetwork, cfg.Network)
	}
	if g.isStarted() {
		if err := g.probeNetworks(cfg.Network); err != nil {
			return nil, err
		}
	}
	vnet, err := linklayer.NewVirtualNetwork(linklayer.VirtualNetworkConfig{
		MACLength:    cfg.MACLength,
		MaxPDULength: cfg.MaxPDULength,
		QueueLength:  cfg.QueueLength,
		SendTimeout:  cfg.SendTimeout,
	})
	if err != nil {
		return nil, err
	}
	routerMAC := cfg.RouterMAC
	if routerMAC == nil {
		routerMAC = bytes.Repeat([]byte{0xFF}, vnet.MACLength())
	}

	g.mu.Lock()
	defer g.mu.Unlock()
	if _, exists := g.networks[cfg.Network]; exists {
		return nil, fmt.Errorf("%w: %d", ErrDuplicateNetwork, cfg.Network)
	}
	vp, err := vnet.AddPort(routerMAC)
	if err != nil {
		return nil, fmt.Errorf("router MAC: %w", err)
	}
	port := networklayer.NewPort(cfg.PortID, int(cfg.Network), vp)
	port.SetNetworkEntity(g.router)
	vp.SetNPDUHandler(port)
	vp.Start()
	if err := g.router.AddPort(port); err != nil {
		vnet.Close()
		return nil, err
	}
	vn := &VirtualNetwork{
		gateway:   g,
		number:    cfg.Network,
		vnet:      vnet,
		portID:    cfg.PortID,
		routerMAC: linklayer.VirtualMAC(bytes.Clone(routerMAC)),
		devices:   make(map[uint32]*VirtualDevice),
	}
	g.networks[cfg.Network] = vn
	if g.routerDevice != nil {
		g.routerDevice.UpdateNetworkPorts()
	}
	return vn, nil
}

// RemoveVirtualNetwork disconnects the router from a virtual network and
// removes all its devices.
func (g *Gateway) RemoveVirtualNetwork(n bacnet.NetworkNumber) error {
	g.mu.Lock()
	vn, ok := g.networks[n]
	if ok {
		delete(g.networks, n)
	}
	g.mu.Unlock()
	if !ok {
		return fmt.Errorf("%w: %d", ErrUnknownNetwork, n)
	}

	vn.mu.Lock()
	vn.removed = true
	devices := vn.devices
	vn.devices = make(map[uint32]*VirtualDevice)
	vn.mu.Unlock()
	for instance, d := range devices {
		d.stopWatchdog()
		d.removeNetworkPort()
		g.releaseInstance(instance)
	}
	if err := g.router.RemovePort(vn.portID); err != nil {
		logger.Error("gateway: removing router port ", vn.portID, ": ", err)
	}
	vn.vnet.Close()
	if rd := g.getRouterDevice(); rd != nil {
		rd.UpdateNetworkPorts()
	}
	return nil
}

// VirtualNetwork returns the virtual network with the given number, or nil.
func (g *Gateway) VirtualNetwork(n bacnet.NetworkNumber) *VirtualNetwork {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.networks[n]
}

// VirtualNetworks returns the virtual networks, ordered by network number.
func (g *Gateway) VirtualNetworks() []*VirtualNetwork {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.networkList()
}

// networkList must be called with g.mu held.
func (g *Gateway) networkList() []*VirtualNetwork {
	result := make([]*VirtualNetwork, 0, len(g.networks))
	for _, vn := range g.networks {
		result = append(result, vn)
	}
	slices.SortFunc(result, func(a, b *VirtualNetwork) int { return int(a.number) - int(b.number) })
	return result
}

// Device instances must be unique on the internetwork; the gateway enforces
// it across all its virtual networks.
func (g *Gateway) reserveInstance(instance uint32) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, exists := g.instances[instance]; exists {
		return fmt.Errorf("%w: %d", ErrDuplicateInstance, instance)
	}
	g.instances[instance] = struct{}{}
	return nil
}

func (g *Gateway) releaseInstance(instance uint32) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.instances, instance)
}

// VirtualNetwork is a network of virtual devices behind the gateway's router.
type VirtualNetwork struct {
	gateway   *Gateway
	number    bacnet.NetworkNumber
	vnet      *linklayer.VirtualNetwork
	portID    int
	routerMAC linklayer.VirtualMAC

	mu      sync.Mutex
	devices map[uint32]*VirtualDevice
	removed bool
}

// Network returns the network number.
func (vn *VirtualNetwork) Network() bacnet.NetworkNumber { return vn.number }

// RouterMAC returns the router's address on this network.
func (vn *VirtualNetwork) RouterMAC() bacnet.MAC {
	m := linklayer.VirtualMAC(bytes.Clone(vn.routerMAC))
	return &m
}

// VirtualDeviceConfig configures a virtual device.
type VirtualDeviceConfig struct {
	// Device is the device, with its device object. Required. Objects can be
	// added here beforehand or later with VirtualDevice.AddObject.
	Device *objectmodel.Device
	// MAC is the device's address on the virtual network. Default: the device
	// instance, big-endian, on the network's MAC length.
	MAC []byte
	// EnableCOV registers the COV services (SubscribeCOV, notifications).
	EnableCOV bool
	// EnableEvents registers AcknowledgeAlarm and GetEventInformation, for
	// a device whose objects have intrinsic reporting
	// (objectmodel.EnableIntrinsicReporting).
	EnableEvents bool
	// Offline adds the device offline, for a non-BACnet device not reached
	// yet: see VirtualDevice.SetOnline.
	Offline bool
}

// AddDevice creates a virtual device on this network. If the gateway is
// started, the device announces itself with I-Am right away; with SetProbe,
// it first checks that no other device announces its instance, and fails
// with ErrInstanceInUse if one does.
func (vn *VirtualNetwork) AddDevice(cfg VirtualDeviceConfig) (*VirtualDevice, error) {
	if cfg.Device == nil {
		return nil, errors.New("VirtualDeviceConfig.Device is required")
	}
	instance, err := deviceInstance(cfg.Device)
	if err != nil {
		return nil, err
	}
	mac := cfg.MAC
	if mac == nil {
		if mac, err = macFromInstance(instance, vn.vnet.MACLength()); err != nil {
			return nil, err
		}
	}
	if err := vn.gateway.reserveInstance(instance); err != nil {
		return nil, err
	}
	d, err := vn.addDevice(cfg, instance, mac)
	if err != nil {
		vn.gateway.releaseInstance(instance)
		return nil, err
	}
	if vn.gateway.isStarted() {
		if len(vn.gateway.probeDevices([]*VirtualDevice{d})) > 0 {
			if err := vn.RemoveDevice(instance); err != nil {
				logger.Error("gateway: removing device ", instance, ": ", err)
			}
			return nil, fmt.Errorf("%w: %d", ErrInstanceInUse, instance)
		}
		d.announce()
	}
	return d, nil
}

func (vn *VirtualNetwork) addDevice(cfg VirtualDeviceConfig, instance uint32, mac []byte) (*VirtualDevice, error) {
	vn.mu.Lock()
	defer vn.mu.Unlock()
	if vn.removed {
		return nil, ErrNetworkRemoved
	}
	vp, err := vn.vnet.AddPort(mac)
	if err != nil {
		return nil, err
	}

	nlPort := networklayer.NewPort(1, int(vn.number), vp)
	ne := networklayer.NewNonRouterNetworkEntity(nlPort)
	ne.SetDefaultRouter(vn.RouterMAC())
	ne.SetNetworkNumber(vn.number)
	nlPort.SetNetworkEntity(ne)
	vp.SetNPDUHandler(nlPort)

	remoteCache := vn.gateway.remoteCache
	ae := applicationlayer.NewApplicationEntity()
	ae.SetRemoteDeviceCache(remoteCache)
	ae.SetNetworkEntity(ne)
	ne.SetAPDUHandler(ae)

	db := objectmodel.NewObjectDatabase(remoteCache)
	if err := db.AddDevice(cfg.Device); err != nil {
		vn.vnet.RemovePort(mac)
		return nil, err
	}
	var np *objectmodel.NetworkPortObject
	if !hasNetworkPort(cfg.Device) {
		name := fmt.Sprintf("Virtual network %d", vn.number)
		np = objectmodel.NewNetworkPortObject(1, name, objectmodel.NetworkPortConfig{
			NetworkType:   bacnet.NetworkTypeVirtual,
			NetworkNumber: vn.number,
			MACAddress:    mac,
			APDULength:    vp.MaxPDULength(),
		})
		if err := addNetworkPort(db, cfg.Device, np, name); err != nil {
			vn.vnet.RemovePort(mac)
			return nil, fmt.Errorf("network port object: %w", err)
		}
	}
	sh := servicelayer.NewServiceHandler(ae, db)
	sh.SetAnnouncementScheduler(vn.gateway.pacer.schedule)
	sh.SetSilentOnCommunicationFailure(true)
	sh.SetOffline(cfg.Offline)
	if cfg.EnableCOV {
		sh.RegisterCOVServices()
	}
	if cfg.EnableEvents {
		sh.RegisterEventServices()
	}

	d := &VirtualDevice{
		network:  vn,
		instance: instance,
		mac:      linklayer.VirtualMAC(bytes.Clone(mac)),
		device:   cfg.Device,
		ne:       ne,
		ae:       ae,
		db:       db,
		sh:       sh,
		port:     np,
	}
	vn.devices[instance] = d
	vp.Start()
	return d, nil
}

// RemoveDevice detaches a virtual device from the network. Transactions it
// still has in progress fail. The instance and MAC can be reused.
func (vn *VirtualNetwork) RemoveDevice(instance uint32) error {
	vn.mu.Lock()
	d, ok := vn.devices[instance]
	if ok {
		delete(vn.devices, instance)
		vn.vnet.RemovePort(d.mac)
	}
	vn.mu.Unlock()
	if !ok {
		return fmt.Errorf("%w: %d", ErrUnknownDevice, instance)
	}
	d.stopWatchdog()
	d.removeNetworkPort()
	vn.gateway.releaseInstance(instance)
	return nil
}

// Device returns the virtual device with the given instance, or nil.
func (vn *VirtualNetwork) Device(instance uint32) *VirtualDevice {
	vn.mu.Lock()
	defer vn.mu.Unlock()
	return vn.devices[instance]
}

// Devices returns the virtual devices, ordered by instance.
func (vn *VirtualNetwork) Devices() []*VirtualDevice {
	vn.mu.Lock()
	defer vn.mu.Unlock()
	result := make([]*VirtualDevice, 0, len(vn.devices))
	for _, d := range vn.devices {
		result = append(result, d)
	}
	slices.SortFunc(result, func(a, b *VirtualDevice) int { return int(a.instance) - int(b.instance) })
	return result
}

// VirtualDevice is one device on a virtual network, with its own stack.
type VirtualDevice struct {
	network  *VirtualNetwork
	instance uint32
	mac      linklayer.VirtualMAC
	device   *objectmodel.Device
	ne       *networklayer.NonRouterNetworkEntity
	ae       *applicationlayer.ApplicationEntity
	db       *objectmodel.ObjectDatabase
	sh       *servicelayer.ServiceHandler
	port     *objectmodel.NetworkPortObject // created by the gateway, or nil

	watchdog reportWatchdog
}

// reportWatchdog takes a device offline when it does not report in time.
type reportWatchdog struct {
	mu      sync.Mutex
	timeout time.Duration
	timer   *time.Timer
	gen     uint64 // invalidates the timer of an earlier deadline
	stopped bool   // the device was removed
}

// Instance returns the device object instance.
func (d *VirtualDevice) Instance() uint32 { return d.instance }

// Address returns the device's BACnet address: the virtual network number
// and the device's virtual MAC.
func (d *VirtualDevice) Address() *bacnet.BACnetAddress {
	m := linklayer.VirtualMAC(bytes.Clone(d.mac))
	return &bacnet.BACnetAddress{Network: d.network.number, Mac: &m}
}

// Device returns the device.
func (d *VirtualDevice) Device() *objectmodel.Device { return d.device }

// Objects returns the device's own object database.
func (d *VirtualDevice) Objects() objectmodel.ObjectModel { return d.db }

// AddObject adds an object to the device.
func (d *VirtualDevice) AddObject(obj objectmodel.Object) error {
	return d.db.AddObject(d.device, obj)
}

// NetworkPort returns the Network_Port object the gateway created for the
// device, or nil if the device already had one.
func (d *VirtualDevice) NetworkPort() *objectmodel.NetworkPortObject { return d.port }

// removeNetworkPort removes the Network_Port the gateway added, so that the
// device can be added again, to this or another virtual network.
func (d *VirtualDevice) removeNetworkPort() {
	if d.port == nil {
		return
	}
	if err := d.db.RemoveObject(bacnet.NetworkPort, 1); err != nil {
		logger.Error("gateway: removing the Network_Port of device ", d.instance, ": ", err)
	}
}

// addNetworkPort adds np, named name, to dev. If another object of dev has
// that name, np gets the first free one of "name (2)", "name (3)"...: object
// names are unique in a device, and the application's objects keep theirs.
func addNetworkPort(db *objectmodel.ObjectDatabase, dev *objectmodel.Device, np *objectmodel.NetworkPortObject, name string) error {
	err := db.AddObject(dev, np)
	for i := 2; errors.Is(err, objectmodel.ErrDuplicateName) && i <= 100; i++ {
		if err := np.GetProperty(bacnet.ObjectName).SetValue(encoding.NewCharacterString(fmt.Sprintf("%s (%d)", name, i))); err != nil {
			return err
		}
		err = db.AddObject(dev, np)
	}
	return err
}

// hasNetworkPort reports whether dev already has a Network_Port object.
func hasNetworkPort(dev *objectmodel.Device) bool {
	for _, obj := range dev.Objects() {
		if p := obj.GetProperty(bacnet.ObjectTypeProp); p != nil {
			if e, ok := p.GetValue().(*encoding.Enumerated); ok && e.Value() == uint32(bacnet.NetworkPort) {
				return true
			}
		}
	}
	return false
}

// Services returns the device's service handler, for client requests
// (ReadProperty, WhoIs, ...), COV notifications and callbacks.
func (d *VirtualDevice) Services() *servicelayer.ServiceHandler { return d.sh }

// ApplicationEntity returns the device's application entity.
func (d *VirtualDevice) ApplicationEntity() *applicationlayer.ApplicationEntity { return d.ae }

// SetOnline sets whether the non-BACnet device that d represents can be
// reached, as the application determines it. An offline device stays silent
// (ASHRAE 135 H.2.2.1): it answers no request, not even with an error, and
// sends no I-Am or I-Have, so that clients see it as offline. When it comes
// back online on a started gateway, it announces itself with I-Am.
//
// Whatever the state, a request that fails because a function-backed
// property cannot reach the field device (objectmodel.FuncProperty) gets no
// answer either.
func (d *VirtualDevice) SetOnline(online bool) {
	if d.sh.SetOffline(!online) && online && d.network.gateway.isStarted() {
		d.sendIAm()
	}
}

// Online reports whether the device is online (SetOnline).
func (d *VirtualDevice) Online() bool { return !d.sh.Offline() }

// SetReportTimeout sets how long the non-BACnet device may go without
// reporting, for one that reports on a schedule, such as a device that
// sleeps: a device that does not report in time is taken offline
// (SetOnline(false)), as ASHRAE 135 H.2.1.5 requires. The application calls
// Reported each time the device reports; the first deadline is timeout from
// now. Choose timeout longer than the reporting interval, to allow for a
// late or lost report. 0 disables the check.
func (d *VirtualDevice) SetReportTimeout(timeout time.Duration) {
	w := &d.watchdog
	w.mu.Lock()
	defer w.mu.Unlock()
	w.timeout = timeout
	d.armWatchdog()
}

// Reported tells that the non-BACnet device has just reported. A device
// that is offline is put back online, and announces itself with I-Am on a
// started gateway; with SetReportTimeout, the deadline of the next report
// starts again.
func (d *VirtualDevice) Reported() {
	w := &d.watchdog
	w.mu.Lock()
	d.armWatchdog()
	cameOnline := d.sh.SetOffline(false)
	w.mu.Unlock()
	if cameOnline && d.network.gateway.isStarted() {
		d.sendIAm()
	}
}

// armWatchdog starts the deadline of the next report, stopping the previous
// one. d.watchdog.mu must be held.
func (d *VirtualDevice) armWatchdog() {
	w := &d.watchdog
	if w.timer != nil {
		w.timer.Stop()
		w.timer = nil
	}
	w.gen++
	if w.timeout <= 0 || w.stopped {
		return
	}
	gen := w.gen
	w.timer = time.AfterFunc(w.timeout, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.gen == gen && d.sh.SetOffline(true) {
			logger.Info("gateway: device ", d.instance, " did not report in time: offline")
		}
	})
}

// stopWatchdog stops the report deadline of a removed device.
func (d *VirtualDevice) stopWatchdog() {
	w := &d.watchdog
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stopped = true
	d.armWatchdog()
}

// announce puts the device in service: from now on, changes to its database
// increase Database_Revision. Then it sends I-Am, if it is online.
func (d *VirtualDevice) announce() {
	d.device.EnableDatabaseRevisionTracking()
	if d.Online() {
		d.sendIAm()
	}
}

func (d *VirtualDevice) sendIAm() {
	if err := d.sh.IAmBroadcast(); err != nil && !errors.Is(err, servicelayer.ErrOffline) {
		logger.Error("gateway: I-Am for device ", d.instance, " failed: ", err)
	}
}

func deviceInstance(dev *objectmodel.Device) (uint32, error) {
	devObj := dev.DeviceObject()
	if devObj == nil {
		return 0, errors.New("device has no device object")
	}
	p := devObj.GetProperty(bacnet.ObjectIdentifier)
	if p == nil {
		return 0, errors.New("device object has no ObjectIdentifier property")
	}
	oid, ok := p.GetValue().(*encoding.BACnetObjectIdentifier)
	if !ok {
		return 0, errors.New("ObjectIdentifier property has wrong type")
	}
	return oid.Instance(), nil
}

// macFromInstance encodes instance big-endian on length octets.
func macFromInstance(instance uint32, length int) ([]byte, error) {
	if length < 4 && instance >= 1<<(8*length) {
		return nil, fmt.Errorf("%w: instance %d, MAC length %d; set VirtualDeviceConfig.MAC", ErrMACTooShort, instance, length)
	}
	mac := make([]byte, length)
	v := uint64(instance)
	for i := length - 1; i >= 0; i-- {
		mac[i] = byte(v)
		v >>= 8
	}
	return mac, nil
}
