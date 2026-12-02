package networklayer

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/linklayer"
	"github.com/REQUEA/bacnet/logger"
)

type RouterNetworkEntity struct {
	CommonNetworkEntity
	// portsMu guards ports and started. Ports can be added and removed while
	// the router runs (e.g. Annex H virtual networks), so readers iterate over
	// a snapshot from portsSnapshot.
	portsMu     sync.RWMutex
	ports       []*Port
	started     bool
	scheduler   Scheduler[*NPDU]
	routingCond sync.Cond
	// stopped, guarded by routingCond.L, ends the routing goroutine and
	// refuses new NPDUs; routeDone is closed when the goroutine returns.
	stopped   bool
	routeDone chan struct{}

	// now returns the current time; tests replace it. Set before Start.
	now func() time.Time

	// busyMu guards congested and busyHold. congested holds, for each port
	// whose datalink reported congestion, the last time it did.
	busyMu    sync.Mutex
	congested map[*Port]time.Time
	busyHold  time.Duration

	// probeMu guards probes: the channels of ProbeNetworks calls waiting
	// for an I-Am-Router-To-Network listing a network.
	probeMu sync.Mutex
	probes  map[bacnet.NetworkNumber][]chan<- bacnet.NetworkNumber

	// onNetworkNumber is called with the number a router reports for a port
	// whose number is unknown. Set before Start.
	onNetworkNumber NetworkNumberHandler
}

// NetworkNumberHandler receives the network number another router reports,
// with a Network-Number-Is flagged as configured, for port p, whose number is
// unknown (see Port.SetNetworkNumberQuality). It runs on the goroutine that
// receives the port's messages and must not block.
//
// The router does not change the port's number itself: Port.Dnet is the key
// of the port's routes. A caller that wants to use the number builds the
// router again with it.
type NetworkNumberHandler func(p *Port, n bacnet.NetworkNumber)

// SetNetworkNumberHandler sets the handler that receives the network numbers
// reported for the ports whose number is unknown. Call it before Start.
func (e *RouterNetworkEntity) SetNetworkNumberHandler(h NetworkNumberHandler) {
	e.onNetworkNumber = h
}

// RequestNetworkNumber broadcasts What-Is-Network-Number on port portID. The
// answers go to the NetworkNumberHandler.
func (e *RouterNetworkEntity) RequestNetworkNumber(portID int) error {
	for _, p := range e.portsSnapshot() {
		if p.ID == portID {
			return p.Broadcast(NewNPDU().SetNetworkMessageType(WhatIsNetworkNumber))
		}
	}
	return fmt.Errorf("%w: %d", ErrUnknownPort, portID)
}

// RouterBusyTimeout is how long a route stays unavailable after its next hop
// reports that it is busy, unless it reports earlier that it is available.
const RouterBusyTimeout = 30 * time.Second

// DefaultBusyHold is how long the router stays busy for the networks behind
// a port after the port's datalink last reported congestion.
const DefaultBusyHold = time.Second

var (
	ErrInvalidPortID   = errors.New("port ID must be 1 to 255")
	ErrDuplicatePortID = errors.New("port ID already in use")
	ErrDuplicateDNET   = errors.New("network number already directly connected")
	ErrUnknownPort     = errors.New("no such port")
	ErrRouterStopped   = errors.New("router stopped")
)

func NewRouterNetworkEntity() *RouterNetworkEntity {
	result := RouterNetworkEntity{
		CommonNetworkEntity: CommonNetworkEntity{
			routingTable: make(map[bacnet.NetworkNumber]RoutingTableEntry),
		},
		ports:     make([]*Port, 0),
		scheduler: NewWRRScheduler[*NPDU](1, 2, 4, 8),
		routingCond: sync.Cond{
			L: &sync.Mutex{},
		},
		now:       time.Now,
		congested: make(map[*Port]time.Time),
		busyHold:  DefaultBusyHold,
		probes:    make(map[bacnet.NetworkNumber][]chan<- bacnet.NetworkNumber),
	}
	return &result
}

// SetBusyHold sets how long the router stays busy for the networks behind a
// port after the port's datalink last reported congestion. Default:
// DefaultBusyHold.
func (e *RouterNetworkEntity) SetBusyHold(d time.Duration) {
	e.busyMu.Lock()
	defer e.busyMu.Unlock()
	e.busyHold = d
}

func (e *RouterNetworkEntity) NUnitDataRequest(
	dadr *bacnet.BACnetAddress,
	der bool,
	priority NPDUPriority,
	payload []byte,
) error {
	switch dadr.Network {
	case bacnet.LocalDNET:
		npdu := NewNPDU().SetIsExpectingReply(der).SetPriority(priority)
		npdu.data = payload
		if len(dadr.Mac.GetBytes()) == 0 {
			// local broadcast — send on all ports
			for _, p := range e.portsSnapshot() {
				if err := p.Broadcast(npdu); err != nil {
					logger.Error("local broadcast on port ", p.ID, " failed: ", err)
				}
			}
		} else {
			// local unicast — send on all ports; datalink discards if unreachable
			for _, p := range e.portsSnapshot() {
				if err := p.ToDataLink(npdu, dadr.Mac.GetBytes()); err != nil {
					logger.Error("local unicast on port ", p.ID, " failed: ", err)
				}
			}
		}
	case bacnet.BroadcastDNET:
		// global broadcast
		dadr.Mac = nil // make sure the adr field is empty
		npdu := NewNPDU().
			SetDest(dadr).
			SetIsExpectingReply(der).
			SetPriority(priority)
		npdu.data = payload
		err := e.schedule(int(priority), npdu)
		if err != nil {
			return fmt.Errorf("scheduling global broadcast npdu failed: %w", err)
		}
	default:
		// remote transmission
		npdu := NewNPDU()
		npdu.SetDest(dadr).
			SetIsExpectingReply(der).
			SetPriority(priority)
		npdu.data = payload
		// Schedule the NPDU for routing
		err := e.schedule(int(priority), npdu)
		if err != nil {
			return fmt.Errorf("scheduling npdu for network %d failed: %w", dadr.Network, err)
		}
	}
	return nil
}

// AddPort connects the router to a network. Port IDs, 1 to 255 (the one
// octet of Initialize-Routing-Table, where 0 removes a route), and network
// numbers must be unique. A port added after Start is announced right away: the new network
// is advertised on the other ports, and the networks reachable through the
// other ports are advertised on the new one.
func (e *RouterNetworkEntity) AddPort(p *Port) error {
	if p.ID < 1 || p.ID > 255 {
		return fmt.Errorf("%w: %d", ErrInvalidPortID, p.ID)
	}
	e.portsMu.Lock()
	for _, existing := range e.ports {
		if existing.ID == p.ID {
			e.portsMu.Unlock()
			return fmt.Errorf("%w: %d", ErrDuplicatePortID, p.ID)
		}
		if existing.Dnet == p.Dnet {
			e.portsMu.Unlock()
			return fmt.Errorf("%w: %d", ErrDuplicateDNET, p.Dnet)
		}
	}
	e.ports = append(e.ports, p)
	started := e.started
	e.portsMu.Unlock()

	// A learned route to this network is superseded by the direct connection.
	e.deleteRoute(p.Dnet)

	if started {
		for _, other := range e.portsSnapshot() {
			if other == p {
				continue
			}
			if err := e.sendIAmRouterToNetwork(other, p.Dnet); err != nil {
				logger.Error("I-Am-Router-To-Network for new network ", p.Dnet, " on port ", other.ID, " failed: ", err)
			}
		}
		if dnets := e.reachableNetworks(p); len(dnets) > 0 {
			if err := e.sendIAmRouterToNetwork(p, dnets...); err != nil {
				logger.Error("I-Am-Router-To-Network on new port ", p.ID, " failed: ", err)
			}
		}
	}
	return nil
}

// RemovePort disconnects the router from the network on port id, and drops
// the routes learned through it. Stopping the underlying datalink is the
// caller's responsibility.
func (e *RouterNetworkEntity) RemovePort(id int) error {
	e.portsMu.Lock()
	var removed *Port
	for i, p := range e.ports {
		if p.ID == id {
			removed = p
			e.ports = append(e.ports[:i:i], e.ports[i+1:]...)
			break
		}
	}
	e.portsMu.Unlock()
	if removed == nil {
		return fmt.Errorf("%w: %d", ErrUnknownPort, id)
	}
	e.routingMu.Lock()
	for dnet, entry := range e.routingTable {
		if entry.Port == removed {
			delete(e.routingTable, dnet)
		}
	}
	e.routingMu.Unlock()
	return nil
}

// Ports returns a snapshot of the router's ports.
func (e *RouterNetworkEntity) Ports() []*Port {
	return e.portsSnapshot()
}

func (e *RouterNetworkEntity) portsSnapshot() []*Port {
	e.portsMu.RLock()
	defer e.portsMu.RUnlock()
	return append([]*Port(nil), e.ports...)
}

// reachableNetworks lists the networks reachable through ports other than
// except: the directly connected ones and those in the routing table.
func (e *RouterNetworkEntity) reachableNetworks(except *Port) []bacnet.NetworkNumber {
	var dnets []bacnet.NetworkNumber
	for _, p := range e.portsSnapshot() {
		if p != except {
			dnets = append(dnets, p.Dnet)
		}
	}
	for dnet, entry := range e.routesSnapshot() {
		if entry.Port != except {
			dnets = append(dnets, dnet)
		}
	}
	return dnets
}

func (e *RouterNetworkEntity) GetMaxPDULength(dnet bacnet.NetworkNumber) uint {
	for _, p := range e.portsSnapshot() {
		if p.Dnet == dnet {
			return p.datalinkPort.MaxPDULength()
		}
	}
	if entry, ok := e.lookupRoute(dnet); ok {
		return entry.Port.datalinkPort.MaxPDULength()
	}
	return 480 // safe minimum per ASHRAE 135
}

func (e *RouterNetworkEntity) NReleaseRequest(_ *bacnet.BACnetAddress) error {
	// BACnet/IP is connectionless; nothing to release.
	return nil
}

// Start launches the routing goroutine and announces the router. Calling it
// again before Stop has no effect; after Stop, it starts the router again.
func (e *RouterNetworkEntity) Start() {
	e.portsMu.Lock()
	if e.started {
		e.portsMu.Unlock()
		return
	}
	e.started = true
	done := make(chan struct{})
	e.routeDone = done
	e.routingCond.L.Lock()
	e.stopped = false
	e.routingCond.L.Unlock()
	e.portsMu.Unlock()

	go e.route(done)
	// Per BACnet §6.4.1 a router shall broadcast I-Am-Router-To-Network on each
	// port at power-up, advertising the networks reachable through the others.
	for _, p := range e.portsSnapshot() {
		if dnets := e.reachableNetworks(p); len(dnets) > 0 {
			if err := e.sendIAmRouterToNetwork(p, dnets...); err != nil {
				logger.Error("startup I-Am-Router-To-Network on port ", p.ID, " failed: ", err)
			}
		}
	}
}

// Stop ends the routing goroutine and returns once it has exited. An NPDU
// being routed is finished; the NPDUs still queued are dropped, and those
// sent or received afterwards are refused with ErrRouterStopped. The ports
// stay attached, and their datalinks running: stopping them is the caller's
// responsibility. Calling Stop on a router that is not running has no effect.
func (e *RouterNetworkEntity) Stop() {
	e.portsMu.Lock()
	if !e.started {
		e.portsMu.Unlock()
		return
	}
	e.started = false
	done := e.routeDone
	e.routingCond.L.Lock()
	e.stopped = true
	for {
		if _, ok := e.scheduler.GetNext(); !ok {
			break
		}
	}
	e.routingCond.Broadcast()
	e.routingCond.L.Unlock()
	e.portsMu.Unlock()
	<-done
}

func (e *RouterNetworkEntity) route(done chan<- struct{}) {
	defer close(done)
	for {
		var npdu *NPDU
		e.routingCond.L.Lock()
		for {
			if e.stopped {
				e.routingCond.L.Unlock()
				return
			}
			var ok bool
			if npdu, ok = e.scheduler.GetNext(); ok {
				break
			}
			e.routingCond.Wait()
		}
		e.routingCond.L.Unlock()
		e.routeNPDU(npdu)
	}
}

// routeNPDU sends an NPDU on toward its destination. A panic, a bug
// triggered by a malformed message, is recovered so that the routing
// goroutine keeps running.
func (e *RouterNetworkEntity) routeNPDU(npdu *NPDU) {
	defer func() {
		if r := recover(); r != nil {
			logger.Error(fmt.Sprintf("panic routing NPDU %v: %v\n%s", npdu, r, debug.Stack()))
		}
	}()
	logger.Trace("routing NPDU ", npdu)
	if npdu.HopCount == 0 {
		// The previous router should have discarded it (ASHRAE 135,
		// 6.2.2); decrementing would wrap to 255 and let it loop.
		logger.Trace("discarding NPDU with a hop count of 0")
		return
	}
	if npdu.Destination.Network == bacnet.BroadcastDNET {
		logger.Trace("npdu for broadcast DNET")
		npdu.HopCount--
		if npdu.HopCount > 0 {
			// Broadcast on all ports except the one the NPDU arrived on
			// (none for a locally originated NPDU). SNET cannot be used to
			// tell: it names the originator's network, which may be
			// further away.
			for _, p := range e.portsSnapshot() {
				if p != npdu.arrivalPort {
					logger.Trace("passing npdu to port ", p.Dnet)
					e.broadcast(npdu, p)
				}
			}
		}
	} else {
		logger.Trace("npdu for network ", npdu.Destination.Network)
		dnet := npdu.Destination.Network
		for _, p := range e.portsSnapshot() {
			if p.Dnet == dnet {
				logger.Trace("routing to directly connected network ", npdu.Destination.Network)
				var mac []byte // DLEN 0: a broadcast on network DNET (ASHRAE 135, 6.2.2)
				if dstMac := npdu.Destination.Mac; dstMac != nil {
					mac = dstMac.GetBytes()
				}
				npdu.SetIsDestPresent(false)
				e.forward(npdu, p, mac, dnet)
				return
			}
		}
		dest, ok := e.lookupRoute(dnet)
		if ok && dest.Busy(e.now()) {
			logger.Trace("route to DNET ", dnet, " is busy")
			e.reject(npdu, RejectReasonRouterBusy, dnet)
		} else if ok {
			npdu.HopCount--
			if npdu.HopCount > 0 {
				logger.Trace("routing to next router for network ", dest.Port.Dnet)
				e.forward(npdu, dest.Port, dest.NextHop.GetBytes(), dnet)
			}
		} else {
			logger.Trace("no route for DNET ", npdu.Destination.Network)
			e.rejectNoRoute(npdu)
		}
	}
}

// forward sends npdu on port p to mac, or broadcasts it there if mac is
// empty; p is the way to network dnet. The originator gets a
// Reject-Message-To-Network if the NPDU is longer than p's datalink carries
// (reason 4), or if the datalink is congested (reason 2), in which case the
// router also announces that it is busy.
func (e *RouterNetworkEntity) forward(npdu *NPDU, p *Port, mac []byte, dnet bacnet.NetworkNumber) {
	if tooLong(npdu, p) {
		logger.Trace("NPDU for network ", dnet, " too long for port ", p.ID)
		e.reject(npdu, RejectReasonMessageTooLong, dnet)
		return
	}
	var err error
	if len(mac) == 0 {
		err = p.Broadcast(npdu)
	} else {
		err = p.ToDataLink(npdu, mac)
	}
	switch {
	case err == nil:
	case errors.Is(err, linklayer.ErrDatalinkBusy):
		logger.Trace("port ", p.ID, " busy: ", err)
		e.reject(npdu, RejectReasonRouterBusy, dnet)
		e.congestion(p)
	default:
		logger.Error("sending to port ", p.ID, " failed: ", err)
	}
}

// broadcast forwards a global broadcast on port p. A broadcast gets no
// Reject-Message-To-Network: one too long for p is not sent there.
func (e *RouterNetworkEntity) broadcast(npdu *NPDU, p *Port) {
	if tooLong(npdu, p) {
		logger.Trace("global broadcast too long for port ", p.ID)
		return
	}
	err := p.Broadcast(npdu)
	switch {
	case err == nil:
	case errors.Is(err, linklayer.ErrDatalinkBusy):
		e.congestion(p)
	default:
		logger.Error("broadcast on port ", p.ID, " failed: ", err)
	}
}

// tooLong reports whether the NPDU carries more than p's datalink can.
func tooLong(npdu *NPDU, p *Port) bool {
	return uint(len(npdu.data)) > p.DatalinkPort().MaxPDULength()
}

// congestion records that port p's datalink is congested. The first time,
// the router broadcasts Router-Busy-To-Network on its other ports for the
// networks reached through p, and Router-Available-To-Network once p has
// stayed clear for the busy hold time.
func (e *RouterNetworkEntity) congestion(p *Port) {
	e.busyMu.Lock()
	_, busy := e.congested[p]
	e.congested[p] = e.now()
	hold := e.busyHold
	e.busyMu.Unlock()
	if busy {
		return
	}
	e.announceBusy(p, RouterBusyToNewtork)
	time.AfterFunc(hold, func() { e.checkAvailable(p) })
}

// checkAvailable ends the busy state of port p if it has had no congestion
// for the busy hold time, and checks again later otherwise.
func (e *RouterNetworkEntity) checkAvailable(p *Port) {
	e.busyMu.Lock()
	last, ok := e.congested[p]
	if !ok {
		e.busyMu.Unlock()
		return
	}
	if wait := last.Add(e.busyHold).Sub(e.now()); wait > 0 {
		e.busyMu.Unlock()
		time.AfterFunc(wait, func() { e.checkAvailable(p) })
		return
	}
	delete(e.congested, p)
	e.busyMu.Unlock()
	e.announceBusy(p, RouterAvailableToNetwork)
}

// announceBusy broadcasts a Router-Busy-To-Network or
// Router-Available-To-Network message, listing the networks reached through
// port p, on the router's other ports. Nothing is sent once p is removed.
func (e *RouterNetworkEntity) announceBusy(p *Port, typ NetworkMessageType) {
	ports := e.portsSnapshot()
	if !slices.Contains(ports, p) {
		return
	}
	dnets := []bacnet.NetworkNumber{p.Dnet}
	e.routingMu.RLock()
	for dnet, entry := range e.routingTable {
		if entry.Port == p {
			dnets = append(dnets, dnet)
		}
	}
	e.routingMu.RUnlock()
	slices.Sort(dnets[1:])
	msg := NewNPDU().SetNetworkMessageType(typ)
	data := make([]byte, 0, 2*len(dnets))
	for _, dnet := range dnets {
		data = binary.BigEndian.AppendUint16(data, uint16(dnet))
	}
	msg.data = data
	for _, other := range ports {
		if other == p {
			continue
		}
		if err := other.Broadcast(msg); err != nil {
			logger.Error(typ, " on port ", other.ID, " failed: ", err)
		}
	}
}

func (e *RouterNetworkEntity) schedule(priority int, npdu *NPDU) error {
	e.routingCond.L.Lock()
	defer e.routingCond.L.Unlock()
	if e.stopped {
		return ErrRouterStopped
	}
	err := e.scheduler.Schedule(priority, npdu)
	if err != nil {
		return err
	}
	// wake up routing goroutine
	e.routingCond.Broadcast()
	return nil
}

func (e *RouterNetworkEntity) NUnitDataIndication(sport *Port, dadr bacnet.MAC, sadr bacnet.MAC, buf []byte) error {
	// UnmarshalBinary rejects an empty NPDU or a wrong version.
	npdu := &NPDU{}
	err := npdu.UnmarshalBinary(buf)
	if err != nil {
		return err
	}
	logger.Trace("Handle(", sport.ID, ", ", npdu, ")")
	npdu.arrivalPort = sport
	npdu.arrivalMAC = sadr
	if isLocalOnly(npdu) && (npdu.IsDestPresent() || npdu.IsSourcePresent()) {
		logger.Trace("dropping routed ", npdu.NetworkMessageType)
		return nil
	}
	if npdu.IsNetworkMessage() {
		if !npdu.IsDestPresent() {
			logger.Trace("Network message for local network entity")
			return e.handleNetworkLayerMessage(sport, sadr, npdu)
		} else if npdu.Destination.Network == bacnet.BroadcastDNET { // DNET present and broadcast
			err := e.handleNetworkLayerMessage(sport, sadr, npdu)
			if err != nil {
				logger.Error("error handling network message: ", err)
				return err
			}
			addSource(npdu, sport, sadr)
			err = e.schedule(int(npdu.GetPriority()), npdu)
			if err != nil {
				logger.Error("error scheduling global broadcast network message: ", err)
				return err
			}
			return nil
		}
		if npdu.NetworkMessageType == RejectMessageToNetwork {
			// Relayed towards its originator. It also tells this router
			// about a route it may use.
			e.handleReject(sport, sadr, npdu)
		}
		addSource(npdu, sport, sadr)
		err := e.schedule(int(npdu.GetPriority()), npdu)
		if err != nil {
			logger.Error("error scheduling message for dnet ", npdu.Destination.Network, ": ", err)
			return err
		}
		return nil
	}
	if !npdu.IsDestPresent() {
		logger.Trace("Handle: npdu for local application layer")
		if e.apduHandler != nil {
			indication := buildNPDUIndication(npdu, sport, sadr, dadr)
			e.apduHandler.HandleNUnitDataIndication(indication)
		}
	} else if npdu.Destination.Network == bacnet.BroadcastDNET { // DNET present and broadcast
		logger.Trace("Handle: npdu for broadcast DNET")
		if e.apduHandler != nil {
			indication := buildNPDUIndication(npdu, sport, sadr, dadr)
			e.apduHandler.HandleNUnitDataIndication(indication)
		}
		addSource(npdu, sport, sadr)
		err := e.schedule(int(npdu.GetPriority()), npdu)
		if err != nil {
			logger.Error("error scheduling global broadcast application message")
			return err
		}
	} else {
		logger.Trace("Handle: npdu for DNET ", npdu.Destination.Network)
		addSource(npdu, sport, sadr)
		err := e.schedule(int(npdu.GetPriority()), npdu)
		if err != nil {
			logger.Error("error scheduling application message for network ", npdu.Destination.Network, ": ", err)
			return err
		}
	}
	return nil
}

func buildNPDUIndication(npdu *NPDU, sport *Port, sadr bacnet.MAC, dadr bacnet.MAC) *NPDUIndication {
	indication := &NPDUIndication{
		Apdu:          npdu.data,
		Priority:      npdu.GetPriority(),
		ExpectedReply: npdu.IsExpectingReply(),
	}
	if npdu.IsSourcePresent() {
		indication.Source = npdu.Source
	} else {
		indication.Source = &bacnet.BACnetAddress{Network: sport.Dnet, Mac: sadr}
	}
	if npdu.IsDestPresent() {
		indication.Dest = npdu.Destination
	} else {
		indication.Dest = &bacnet.BACnetAddress{Network: sport.Dnet, Mac: dadr}
	}
	return indication
}

func (e *RouterNetworkEntity) handleNetworkLayerMessage(source *Port, sadr bacnet.MAC, npdu *NPDU) error {
	switch npdu.NetworkMessageType {
	case WhoIsRouterToNetwork:
		return e.handleWhoIsRouterToNetwork(source, sadr, npdu)
	case IAmRouterToNetwork:
		return e.handleIAmRouterToNetwork(source, sadr, npdu)
	case ICouldBeRouterToNetwork, InitializeRoutingTableAck:
		// Answers to requests this router does not send.
		logger.Trace("ignoring ", npdu.NetworkMessageType)
	case RejectMessageToNetwork:
		e.handleReject(source, sadr, npdu)
		// Addressed to this router: a reply to a request of its own device.
		if reason, dnet, err := parseRejectMessageToNetwork(npdu); err == nil {
			srcAddr := &bacnet.BACnetAddress{Network: source.Dnet, Mac: sadr}
			if npdu.IsSourcePresent() {
				srcAddr = npdu.Source
			}
			e.report(&NReportIndication{Source: srcAddr, Reason: reason, Network: dnet})
		}
	case RouterBusyToNewtork:
		return e.handleRouterBusy(source, sadr, npdu, true)
	case RouterAvailableToNetwork:
		return e.handleRouterBusy(source, sadr, npdu, false)
	case InitializeRoutingTable:
		return e.handleInitializeRoutingTable(source, sadr, npdu)
	case EstablishConnectionToNetwork, DisconnectConnectionToNetwork,
		ChallengeRequest, SecurityPayload, SecurityResponse, RequestKeyUpdate,
		UpdateKeySet, UpdateDistributionKey, RequestMasterKey, SetMasterKey:
		// Known, but not implemented: PTP half-routers and the network
		// security of 135-2008 to 135-2016 (clause 24, removed since).
		e.rejectUnknownMessage(source, sadr, npdu)
	case WhatIsNetworkNumber:
		// A port whose number is a placeholder stays silent, as a device that
		// does not know its network number does.
		quality := source.NetworkNumberQuality()
		if quality == bacnet.NetworkNumberUnknown {
			return nil
		}
		return source.Broadcast(NewNetworkNumberIsNPDU(source.Dnet, quality == bacnet.NetworkNumberConfigured))
	case NetworkNumberIs:
		n, configured, err := parseNetworkNumberIs(npdu)
		if err != nil {
			return err
		}
		switch source.NetworkNumberQuality() {
		case bacnet.NetworkNumberConfigured:
			if n != source.Dnet {
				logger.Error("Network-Number-Is ", n, " from ", sadr, " on port ", source.ID,
					", whose network number is configured as ", source.Dnet)
			}
		case bacnet.NetworkNumberUnknown:
			// Only a configured number is passed on: a number another
			// device learned may itself come from a placeholder.
			if configured && e.onNetworkNumber != nil {
				e.onNetworkNumber(source, n)
			}
		}
	default:
		e.rejectUnknownMessage(source, sadr, npdu)
	}
	return nil
}

// rejectUnknownMessage answers a network message of a type this router does
// not implement with Reject-Message-To-Network, reason 3 (ASHRAE 135,
// 6.4.4). The DNET field is 0: the message had none. A global broadcast is
// not answered: every router would reject it.
func (e *RouterNetworkEntity) rejectUnknownMessage(source *Port, sadr bacnet.MAC, npdu *NPDU) {
	logger.Trace(npdu.NetworkMessageType, " is not supported")
	if npdu.IsDestPresent() {
		return
	}
	addSource(npdu, source, sadr)
	e.reject(npdu, RejectReasonUnknownMessageType, 0)
}

func (e *RouterNetworkEntity) handleWhoIsRouterToNetwork(source *Port, sadr bacnet.MAC, npdu *NPDU) error {
	logger.Trace("handling Who-Is-Router-To-Network")
	if len(npdu.data) == 2 {
		// a DNET was passed
		dnet := bacnet.NetworkNumber(((uint16(npdu.data[0]) << 8) & 0xff00) | (uint16(npdu.data[1]) & 0xff))
		logger.Trace("got query for DNET ", dnet)
		// Per §6.6.3.2 only answer for networks reachable through a port
		// other than the one the request arrived on.
		logger.Trace("checking directly connected networks")
		for _, p := range e.portsSnapshot() {
			if p.Dnet == dnet {
				if p == source {
					logger.Trace("DNET ", dnet, " is the requester's own network, not answering")
					return nil
				}
				logger.Trace("DNET ", dnet, " is directly connected. Replying to source")
				return e.sendIAmRouterToNetwork(source, dnet)
			}
		}
		logger.Trace("checking routing table")
		if entry, ok := e.lookupRoute(dnet); ok {
			if entry.Port == source {
				logger.Trace("DNET ", dnet, " is reached through the requester's port, not answering")
				return nil
			}
			logger.Trace("DNET ", dnet, " found in routing table. Replying to source")
			// TODO: check for availability of the link
			return e.sendIAmRouterToNetwork(source, dnet)
		}
		logger.Trace("DNET not in routing table. Forwarding Who-Is-Router-To-Network")
		// Forward the query on all the other ports, adding SNET/SADR of the
		// requester if they are not already present.
		newNpdu := NewWhoIsRouterToNetworkNPDU(dnet)
		if npdu.IsSourcePresent() {
			newNpdu.SetSource(npdu.Source)
		} else {
			newNpdu.SetSource(&bacnet.BACnetAddress{Network: source.Dnet, Mac: sadr})
		}
		var errs []error
		for _, p := range e.portsSnapshot() {
			if p == source {
				continue
			}
			if err := p.Broadcast(newNpdu); err != nil {
				logger.Error("transmitting Who-Is-Router-To-Network on port ", p.ID, " failed: ", err)
				errs = append(errs, err)
			}
		}
		if err := errors.Join(errs...); err != nil {
			return fmt.Errorf("forwarding Who-Is-Router-To-Network %d: %w", dnet, err)
		}
		return nil
	} else if len(npdu.data) == 0 {
		logger.Trace(("handle Who-Is-Router-To-Network: empty payload. Building full list"))
		// list all the networks not reachable via source and send an
		// I-Am-Router-To-Network using broadcast MAC on the source port
		dnets := e.reachableNetworks(source)
		if len(dnets) == 0 {
			return nil
		}
		return e.sendIAmRouterToNetwork(source, dnets...)
	}
	logger.Error("Handle Who-Is-Router-To-Network: payload len unexpeced: ", len(npdu.data))
	return nil
}

func (e *RouterNetworkEntity) handleIAmRouterToNetwork(source *Port, sadr bacnet.MAC, npdu *NPDU) error {
	logger.Trace("handle I-Am-Router-To-Network")
	if len(npdu.data)%2 != 0 {
		return fmt.Errorf("malformed I-Am-Router-To-Network payload")
	}
	direct := make(map[bacnet.NetworkNumber]bool)
	for _, p := range e.portsSnapshot() {
		direct[p.Dnet] = true
	}
	dnets := make([]bacnet.NetworkNumber, 0, len(npdu.data)/2)
	for i := 0; i < len(npdu.data); i += 2 {
		dnet := bacnet.NetworkNumber(binary.BigEndian.Uint16(npdu.data[i:]))
		e.probeAnswered(dnet)
		if direct[dnet] {
			// Network numbers must be unique on the internetwork: another
			// router claims a network this one is connected to.
			logger.Error("network number conflict: ", sadr, " on port ", source.ID,
				" announces network ", dnet, ", which is directly connected")
			continue
		}
		e.updateRoutingTable(dnet, sadr, source)
		dnets = append(dnets, dnet)
	}
	if len(dnets) == 0 {
		return nil
	}
	var errs []error
	for _, p := range e.portsSnapshot() {
		if p.Dnet != source.Dnet {
			if err := e.sendIAmRouterToNetwork(p, dnets...); err != nil {
				errs = append(errs, fmt.Errorf("port %d: %w", p.ID, err))
			}
		}
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("relaying I-Am-Router-To-Network: %w", err)
	}
	return nil
}

// ProbeNetworks returns those of dnets that another router announces: a
// route to them is already known, or an I-Am-Router-To-Network listing them
// arrives within wait of the Who-Is-Router-To-Network the router broadcasts
// for each on all its ports, except the one connected to it. Network numbers
// must be unique on the internetwork; probing a network before connecting
// it detects a conflict that would otherwise split its traffic.
func (e *RouterNetworkEntity) ProbeNetworks(wait time.Duration, dnets ...bacnet.NetworkNumber) []bacnet.NetworkNumber {
	found := make(chan bacnet.NetworkNumber, len(dnets))
	e.probeMu.Lock()
	for _, dnet := range dnets {
		e.probes[dnet] = append(e.probes[dnet], found)
	}
	e.probeMu.Unlock()
	defer func() {
		e.probeMu.Lock()
		defer e.probeMu.Unlock()
		for _, dnet := range dnets {
			e.probes[dnet] = slices.DeleteFunc(e.probes[dnet], func(c chan<- bacnet.NetworkNumber) bool { return c == found })
			if len(e.probes[dnet]) == 0 {
				delete(e.probes, dnet)
			}
		}
	}()

	inUse := make(map[bacnet.NetworkNumber]bool)
	for _, dnet := range dnets {
		if _, ok := e.lookupRoute(dnet); ok {
			inUse[dnet] = true
			continue
		}
		query := NewWhoIsRouterToNetworkNPDU(dnet)
		for _, p := range e.portsSnapshot() {
			if p.Dnet == dnet {
				continue
			}
			if err := p.Broadcast(query); err != nil {
				logger.Error("Who-Is-Router-To-Network ", dnet, " on port ", p.ID, " failed: ", err)
			}
		}
	}
	timeout := time.After(wait)
	for len(inUse) < len(dnets) {
		select {
		case dnet := <-found:
			inUse[dnet] = true
		case <-timeout:
			return slices.Sorted(maps.Keys(inUse))
		}
	}
	return slices.Sorted(maps.Keys(inUse))
}

// probeAnswered tells the ProbeNetworks calls waiting for dnet that another
// router announces it.
func (e *RouterNetworkEntity) probeAnswered(dnet bacnet.NetworkNumber) {
	e.probeMu.Lock()
	defer e.probeMu.Unlock()
	for _, c := range e.probes[dnet] {
		select {
		case c <- dnet:
		default: // already told, the buffer holds one per network
		}
	}
}

// handleInitializeRoutingTable answers Initialize-Routing-Table (ASHRAE 135,
// 6.4.7). With no entries it is a query, answered with the whole routing
// table. Otherwise, each entry with a port ID of 0 removes the route to its
// network, and each other one makes the network reachable through that port;
// the routes to directly connected networks cannot be changed.
//
// An entry names a port, not the next router on it. A route already known
// through that port keeps its next router; otherwise the router asks for it
// with Who-Is-Router-To-Network on that port, and until an
// I-Am-Router-To-Network answers, NPDUs for the network are broadcast there
// with DNET, for the router to that network to forward.
func (e *RouterNetworkEntity) handleInitializeRoutingTable(source *Port, sadr bacnet.MAC, npdu *NPDU) error {
	data := bytes.NewBuffer(npdu.data)
	numberOfPorts, err := data.ReadByte()
	if err != nil {
		return fmt.Errorf("could not read number of ports in Initialize-Routing-Table: %w", err)
	}
	ack := NewNPDU().SetNetworkMessageType(InitializeRoutingTableAck)
	if numberOfPorts == 0 {
		ack.data = e.routingTableContent()
		return e.reply(source, sadr, npdu, ack)
	}
	type update struct {
		dnet     bacnet.NetworkNumber
		portID   uint8
		portInfo []byte
	}
	updates := make([]update, 0, numberOfPorts)
	for i := range int(numberOfPorts) {
		var u update
		if err := binary.Read(data, binary.BigEndian, &u.dnet); err != nil {
			return fmt.Errorf("malformed Initialize-Routing-Table entry %d: %w", i, err)
		}
		portID, err := data.ReadByte()
		if err != nil {
			return fmt.Errorf("malformed Initialize-Routing-Table entry %d: %w", i, err)
		}
		u.portID = portID
		infoLen, err := data.ReadByte()
		if err != nil {
			return fmt.Errorf("malformed Initialize-Routing-Table entry %d: %w", i, err)
		}
		u.portInfo = data.Next(int(infoLen))
		if len(u.portInfo) < int(infoLen) {
			return fmt.Errorf("malformed Initialize-Routing-Table entry %d: short port info", i)
		}
		updates = append(updates, u)
	}
	for _, u := range updates {
		if e.isDirect(u.dnet) {
			logger.Error("Initialize-Routing-Table: network ", u.dnet, " is directly connected, entry ignored")
			continue
		}
		if u.portID == 0 {
			e.deleteRoute(u.dnet)
			continue
		}
		p := e.getPort(int(u.portID))
		if p == nil {
			logger.Error("Initialize-Routing-Table: no port ", u.portID, " for network ", u.dnet, ", entry ignored")
			continue
		}
		p.SetPortInfo(bytes.Clone(u.portInfo))
		if r, ok := e.lookupRoute(u.dnet); ok && r.Port == p && r.NextHop != nil && len(r.NextHop.GetBytes()) > 0 {
			continue // already routed through p, next router known
		}
		e.updateRoutingTable(u.dnet, nil, p)
		if err := p.Broadcast(NewWhoIsRouterToNetworkNPDU(u.dnet)); err != nil {
			logger.Error("Who-Is-Router-To-Network ", u.dnet, " on port ", p.ID, " failed: ", err)
		}
	}
	return e.reply(source, sadr, npdu, ack)
}

// reply sends msg to the originator of npdu, received from sadr on source:
// through sadr, with DNET/DADR if the originator is behind another router.
func (e *RouterNetworkEntity) reply(source *Port, sadr bacnet.MAC, npdu *NPDU, msg *NPDU) error {
	if npdu.IsSourcePresent() && npdu.Source.Network != source.Dnet {
		msg.SetDest(npdu.Source)
	}
	return source.ToDataLink(msg, sadr.GetBytes())
}

func (e *RouterNetworkEntity) isDirect(dnet bacnet.NetworkNumber) bool {
	return slices.ContainsFunc(e.portsSnapshot(), func(p *Port) bool { return p.Dnet == dnet })
}

// routingTableContent returns the routing table as the payload of
// Initialize-Routing-Table-Ack: the directly connected networks, then the
// learned routes, each in network number order, at most 255 entries.
func (e *RouterNetworkEntity) routingTableContent() []byte {
	type entry struct {
		dnet bacnet.NetworkNumber
		port *Port
	}
	var entries []entry
	ports := e.portsSnapshot()
	slices.SortFunc(ports, func(a, b *Port) int { return int(a.Dnet) - int(b.Dnet) })
	for _, p := range ports {
		entries = append(entries, entry{p.Dnet, p})
	}
	routes := e.routesSnapshot()
	for _, dnet := range slices.Sorted(maps.Keys(routes)) {
		entries = append(entries, entry{dnet, routes[dnet].Port})
	}
	if len(entries) > 255 {
		logger.Error("Initialize-Routing-Table-Ack: ", len(entries), " networks, only 255 listed")
		entries = entries[:255]
	}
	result := []byte{byte(len(entries))} //nolint:gosec // at most 255
	for _, en := range entries {
		info := en.port.PortInfo()
		if len(info) > 255 {
			info = info[:255]
		}
		result = binary.BigEndian.AppendUint16(result, uint16(en.dnet))
		result = append(result, byte(en.port.ID), byte(len(info))) //nolint:gosec // port IDs are 1..255
		result = append(result, info...)
	}
	return result
}

func (e *RouterNetworkEntity) getPort(id int) *Port {
	for _, p := range e.portsSnapshot() {
		if p.ID == id {
			return p
		}
	}
	return nil
}

func (e *RouterNetworkEntity) sendIAmRouterToNetwork(dest *Port, dnets ...bacnet.NetworkNumber) error {
	logger.Trace("sending I-Am-Router-To-Network with dnets: ", dnets)
	npdu := NewNPDU().SetNetworkMessageType(IAmRouterToNetwork)
	data := &bytes.Buffer{}
	for _, dnet := range dnets {
		_ = binary.Write(data, binary.BigEndian, dnet)
	}
	npdu.data = data.Bytes()
	return dest.Broadcast(npdu)
}

// addSource adds SNET/SADR to an NPDU the router forwards, unless they are
// already there: a router only adds the address of a sender on a network it
// is directly connected to (ASHRAE 135, 6.5.2.1). Replacing an existing SNET
// would send replies to the previous router instead of the originator.
func addSource(npdu *NPDU, sport *Port, sadr bacnet.MAC) {
	if !npdu.IsSourcePresent() {
		npdu.SetSource(&bacnet.BACnetAddress{Network: sport.Dnet, Mac: sadr})
	}
}

// rejectNoRoute handles an NPDU for a network with no known route: the NPDU
// is dropped and its originator gets a Reject-Message-To-Network with reason
// "no route". The router also looks for a route with Who-Is-Router-To-Network
// on its other ports, so that a retry can be forwarded once one is learned.
func (e *RouterNetworkEntity) rejectNoRoute(npdu *NPDU) {
	dnet := npdu.Destination.Network
	e.reject(npdu, RejectReasonNoRoute, dnet)
	query := NewWhoIsRouterToNetworkNPDU(dnet)
	for _, p := range e.portsSnapshot() {
		if p == npdu.arrivalPort {
			continue
		}
		if err := p.Broadcast(query); err != nil {
			logger.Error("Who-Is-Router-To-Network ", dnet, " on port ", p.ID, " failed: ", err)
		}
	}
}

// reject sends a Reject-Message-To-Network about npdu to its originator,
// through the port and previous hop it arrived from. NPDUs the router
// originated itself, and rejects, are dropped without a reply.
func (e *RouterNetworkEntity) reject(npdu *NPDU, reason RejectReason, dnet bacnet.NetworkNumber) {
	if npdu.arrivalPort == nil {
		// Sent by this router's own device: tell it directly.
		logger.Trace("dropping locally originated NPDU for network ", dnet, ": reject reason ", reason)
		e.report(&NReportIndication{Reason: reason, Network: dnet})
		return
	}
	if !npdu.IsSourcePresent() {
		logger.Error("dropping NPDU for network ", dnet, " without source: reject reason ", reason)
		return
	}
	if npdu.IsNetworkMessage() && npdu.NetworkMessageType == RejectMessageToNetwork {
		logger.Trace("dropping Reject-Message-To-Network for network ", dnet)
		return
	}
	msg := NewRejectMessageToNetworkNPDU(reason, dnet).SetPriority(npdu.GetPriority())
	if npdu.Source.Network != npdu.arrivalPort.Dnet {
		// The originator is behind the previous hop: address it with
		// DNET/DADR and let that router forward the reject.
		msg.SetDest(npdu.Source)
	}
	next := npdu.arrivalMAC
	if !msg.IsDestPresent() {
		next = npdu.Source.Mac
	}
	if next == nil || len(next.GetBytes()) == 0 {
		logger.Error("cannot reject NPDU for network ", dnet, ": no originator address")
		return
	}
	if err := npdu.arrivalPort.ToDataLink(msg, next.GetBytes()); err != nil {
		logger.Error("sending Reject-Message-To-Network for network ", dnet, " failed: ", err)
	}
}

// report passes an N-REPORT.indication to the router's own application
// entity, if it has one.
func (e *RouterNetworkEntity) report(ind *NReportIndication) {
	if e.apduHandler != nil {
		e.apduHandler.HandleNUnitReportIndication(ind)
	}
}

// handleReject handles a Reject-Message-To-Network received from sadr on
// port, whether addressed to this router or relayed by it. When the sender is
// the next hop of the route to the rejected network:
//   - reason 1 (no route): the route is permanently unavailable and is
//     dropped. The next NPDU for that network starts a new route search.
//   - reason 2 (router busy): the route is unavailable for RouterBusyTimeout.
//
// Other reasons do not change the routing table.
func (e *RouterNetworkEntity) handleReject(port *Port, sadr bacnet.MAC, npdu *NPDU) {
	reason, dnet, err := parseRejectMessageToNetwork(npdu)
	if err != nil {
		logger.Error(err)
		return
	}
	logger.Trace("Reject-Message-To-Network for network ", dnet, ", reason ", reason)
	switch reason {
	case RejectReasonNoRoute:
		e.routingMu.Lock()
		defer e.routingMu.Unlock()
		if entry, ok := e.routingTable[dnet]; ok && entry.via(port, sadr) {
			logger.Trace("dropping route to network ", dnet, " through ", sadr)
			delete(e.routingTable, dnet)
		}
	case RejectReasonRouterBusy:
		e.setBusy(port, sadr, []bacnet.NetworkNumber{dnet}, true)
	default:
	}
}

// handleRouterBusy handles Router-Busy-To-Network (busy true) and
// Router-Available-To-Network (busy false) from sadr on port. The payload
// lists the networks concerned; an empty list means all the networks reached
// through that router.
//
// The message is relayed on all the other ports, listing the networks whose
// routes changed. An empty list is not relayed as is: on the other ports it
// would mean all the networks reached through this router.
func (e *RouterNetworkEntity) handleRouterBusy(port *Port, sadr bacnet.MAC, npdu *NPDU, busy bool) error {
	if len(npdu.data)%2 != 0 {
		return fmt.Errorf("malformed %v payload: % x", npdu.NetworkMessageType, npdu.data)
	}
	var dnets []bacnet.NetworkNumber
	for i := 0; i < len(npdu.data); i += 2 {
		dnets = append(dnets, bacnet.NetworkNumber(binary.BigEndian.Uint16(npdu.data[i:i+2])))
	}
	changed := e.setBusy(port, sadr, dnets, busy)
	if len(changed) == 0 || npdu.IsDestPresent() {
		// Nothing routed through the sender, or a global broadcast that
		// the routing goroutine already forwards.
		return nil
	}
	slices.Sort(changed)
	relay := NewNPDU().SetNetworkMessageType(npdu.NetworkMessageType).SetPriority(npdu.GetPriority())
	data := make([]byte, 0, 2*len(changed))
	for _, dnet := range changed {
		data = binary.BigEndian.AppendUint16(data, uint16(dnet))
	}
	relay.data = data
	var errs []error
	for _, p := range e.portsSnapshot() {
		if p == port {
			continue
		}
		if err := p.Broadcast(relay); err != nil {
			errs = append(errs, fmt.Errorf("port %d: %w", p.ID, err))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("relaying %v: %w", npdu.NetworkMessageType, err)
	}
	return nil
}

// setBusy marks the routes to dnets that go through sadr on port as busy for
// RouterBusyTimeout, or clears the mark. With no dnets, it applies to all the
// routes through sadr. It returns the networks whose routes were updated.
func (e *RouterNetworkEntity) setBusy(
	port *Port, sadr bacnet.MAC, dnets []bacnet.NetworkNumber, busy bool,
) []bacnet.NetworkNumber {
	var until time.Time
	if busy {
		until = e.now().Add(RouterBusyTimeout)
	}
	e.routingMu.Lock()
	defer e.routingMu.Unlock()
	var changed []bacnet.NetworkNumber
	mark := func(dnet bacnet.NetworkNumber, entry RoutingTableEntry) {
		logger.Trace("route to network ", dnet, " through ", sadr, " busy: ", busy)
		entry.BusyUntil = until
		e.routingTable[dnet] = entry
		changed = append(changed, dnet)
	}
	if len(dnets) == 0 {
		for dnet, entry := range e.routingTable {
			if entry.via(port, sadr) {
				mark(dnet, entry)
			}
		}
		return changed
	}
	for _, dnet := range dnets {
		if entry, ok := e.routingTable[dnet]; ok && entry.via(port, sadr) {
			mark(dnet, entry)
		}
	}
	return changed
}

// Route is a network the router reaches through another router.
type Route struct {
	Network bacnet.NetworkNumber
	// PortID is the port the next router is on.
	PortID int
	// NextHop is the next router's MAC address, empty if not known (a route
	// set by Initialize-Routing-Table).
	NextHop []byte
	// Busy is set while the next router reports that it is congested.
	Busy bool
}

// Routes returns the routes the router has learned, in network number
// order. Directly connected networks are not listed.
func (e *RouterNetworkEntity) Routes() []Route {
	table := e.routesSnapshot()
	now := e.now()
	routes := make([]Route, 0, len(table))
	for _, dnet := range slices.Sorted(maps.Keys(table)) {
		entry := table[dnet]
		r := Route{Network: dnet, PortID: entry.Port.ID, Busy: entry.Busy(now)}
		if entry.NextHop != nil {
			r.NextHop = bytes.Clone(entry.NextHop.GetBytes())
		}
		routes = append(routes, r)
	}
	return routes
}
