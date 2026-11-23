package networklayer

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/REQUEA/bacnet"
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
}

var (
	ErrInvalidPortID   = errors.New("port ID must not be 0")
	ErrDuplicatePortID = errors.New("port ID already in use")
	ErrDuplicateDNET   = errors.New("network number already directly connected")
	ErrUnknownPort     = errors.New("no such port")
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
	}
	return &result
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

// AddPort connects the router to a network. Port IDs and network numbers must
// be unique. A port added after Start is announced right away: the new network
// is advertised on the other ports, and the networks reachable through the
// other ports are advertised on the new one.
func (e *RouterNetworkEntity) AddPort(p *Port) error {
	if p.ID == 0 {
		return ErrInvalidPortID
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
// more than once has no effect.
func (e *RouterNetworkEntity) Start() {
	e.portsMu.Lock()
	if e.started {
		e.portsMu.Unlock()
		return
	}
	e.started = true
	e.portsMu.Unlock()

	go e.route()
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

func (e *RouterNetworkEntity) route() {
routeloop:
	for {
		var npdu *NPDU
		var ok bool
		e.routingCond.L.Lock()
		for {
			npdu, ok = e.scheduler.GetNext()
			if !ok {
				e.routingCond.Wait()
				//time.Sleep(10 * time.Millisecond)
			} else {
				break
			}
		}
		e.routingCond.L.Unlock()
		logger.Trace("routing NPDU ", npdu)
		if npdu.Destination.Network == bacnet.BroadcastDNET {
			logger.Trace("npdu for broadcast DNET")
			// TODO: need to add SNET to the npdu header before scheduling
			npdu.HopCount--
			if npdu.HopCount > 0 {
				// broadcast on all ports except the one the NPDU arrived on.
				// Source is nil for locally-originated packets; broadcast to all ports in that case.
				var sourceNet bacnet.NetworkNumber
				hasSource := npdu.Source != nil
				if hasSource {
					sourceNet = npdu.Source.Network
					logger.Trace("broadcasting on all ports except port ", sourceNet)
				} else {
					logger.Trace("broadcasting on all ports (local origin)")
				}
				for _, p := range e.portsSnapshot() {
					if !hasSource || p.Dnet != sourceNet {
						logger.Trace("passing npdu to port ", p.Dnet)
						err := p.Broadcast(npdu)
						if err != nil {
							logger.Error("error sending to datalink: ", err)
						}
					}
				}
			}
		} else {
			logger.Trace("npdu for network ", npdu.Destination.Network)
			dnet := npdu.Destination.Network
			for _, p := range e.portsSnapshot() {
				if p.Dnet == dnet {
					logger.Trace("routing to directly connected network ", npdu.Destination.Network)
					dstMac := npdu.Destination.Mac
					npdu.SetIsDestPresent(false)
					err := p.ToDataLink(npdu, dstMac.GetBytes())
					if err != nil {
						logger.Error("error sending to datalink: ", err)
					}
					continue routeloop
				}
			}
			dest, ok := e.lookupRoute(dnet)
			if ok {
				npdu.HopCount--
				if npdu.HopCount > 0 {
					logger.Trace("routing to next router for network ", dest.Port.Dnet)
					err := dest.Port.ToDataLink(npdu, dest.NextHop.GetBytes())
					if err != nil {
						logger.Error("error sending to datalink: ", err)
					}
				}
			} else {
				logger.Trace("no route for DNET ", npdu.Destination.Network)
				newNpdu := NewWhoIsRouterToNetworkNPDU(dnet)
				for _, p := range e.portsSnapshot() {
					err := p.Broadcast(newNpdu)
					if err != nil {
						logger.Error("error sending to datalink: ", err)
					}
				}
			}
		}
	}
}

func (e *RouterNetworkEntity) schedule(priority int, npdu *NPDU) error {
	e.routingCond.L.Lock()
	defer e.routingCond.L.Unlock()
	err := e.scheduler.Schedule(priority, npdu)
	if err != nil {
		return err
	}
	// wake up routing goroutine
	e.routingCond.Broadcast()
	return nil
}

func (e *RouterNetworkEntity) NUnitDataIndication(sport *Port, dadr bacnet.MAC, sadr bacnet.MAC, buf []byte) error {
	if buf[0] != uint8(Version1) {
		return fmt.Errorf("incorrect bacnet version: %d", buf[0])
	}
	npdu := &NPDU{}
	err := npdu.UnmarshalBinary(buf)
	if err != nil {
		return err
	}
	logger.Trace("Handle(", sport.ID, ", ", npdu, ")")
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
			err = e.schedule(int(npdu.GetPriority()), npdu)
			if err != nil {
				logger.Error("error scheduling global broadcast network message: ", err)
				return err
			}
			return nil
		}
		if npdu.NetworkMessageType == RejectMessageToNetwork { //nolint:staticcheck // TODO: handle RejectMessageToNetwork
		}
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
		source := &bacnet.BACnetAddress{
			Network: sport.Dnet,
			Mac:     sadr,
		}
		npdu.SetSource(source)
		err := e.schedule(int(npdu.GetPriority()), npdu)
		if err != nil {
			logger.Error("error scheduling global broadcast application message")
			return err
		}
	} else {
		logger.Trace("Handle: npdu for DNET ", npdu.Destination.Network)
		source := &bacnet.BACnetAddress{
			Network: sport.Dnet,
			Mac:     sadr,
		}
		npdu.SetSource(source)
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
	case ICouldBeRouterToNetwork:
		logger.Trace(npdu.NetworkMessageType, " is not supported")
	case RejectMessageToNetwork:
		logger.Trace(npdu.NetworkMessageType, " is not supported")
	case RouterBusyToNewtork:
		logger.Trace(npdu.NetworkMessageType, " is not supported")
	case RouterAvailableToNetwork:
		logger.Trace(npdu.NetworkMessageType, " is not supported")
	case InitializeRoutingTable:
		return e.handleInitializeRoutingTable(source, sadr, npdu)
	case InitializeRoutingTableAck:
		logger.Trace(npdu.NetworkMessageType, " is not supported")
	case EstablishConnectionToNetwork:
		logger.Trace(npdu.NetworkMessageType, " is not supported")
	case DisconnectConnectionToNetwork:
		logger.Trace(npdu.NetworkMessageType, " is not supported")
	case ChallengeRequest:
		logger.Trace(npdu.NetworkMessageType, " is not supported")
	case SecurityPayload:
		logger.Trace(npdu.NetworkMessageType, " is not supported")
	case SecurityResponse:
		logger.Trace(npdu.NetworkMessageType, " is not supported")
	case RequestKeyUpdate:
		logger.Trace(npdu.NetworkMessageType, " is not supported")
	case UpdateKeySet:
		logger.Trace(npdu.NetworkMessageType, " is not supported")
	case UpdateDistributionKey:
		logger.Trace(npdu.NetworkMessageType, " is not supported")
	case RequestMasterKey:
		logger.Trace(npdu.NetworkMessageType, " is not supported")
	case SetMasterKey:
		logger.Trace(npdu.NetworkMessageType, " is not supported")
	case WhatIsNetworkNumber:
		logger.Trace(npdu.NetworkMessageType, " is not supported")
	case NetworkNumberIs:
		logger.Trace(npdu.NetworkMessageType, " is not supported")
	default:
		logger.Trace(npdu.NetworkMessageType, " is not supported")
	}
	return nil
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
	logger.Trace("hanlde I-Am-Router-To-Network")
	if len(npdu.data)%2 != 0 {
		return fmt.Errorf("malformed I-Am-Router-To-Network payload")
	}
	data := bytes.NewBuffer(npdu.data)
	dnets := make([]bacnet.NetworkNumber, 0)
	for {
		var net bacnet.NetworkNumber
		err := binary.Read(data, binary.BigEndian, &net)
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return fmt.Errorf("error while parsing I-Am-Router-To-Network payload: %w", err)
		}
		e.updateRoutingTable(net, sadr, source)
		dnets = append(dnets, net)
	}
	var err error
	for _, p := range e.portsSnapshot() {
		if p.Dnet != source.Dnet {
			err = e.sendIAmRouterToNetwork(p, dnets...)
			if err != nil { //nolint:staticcheck // TODO: log error
			}
		}
	}
	if err != nil {
		return fmt.Errorf("could not relay I-Am-Router-To-Network on some ports")
	}
	return nil
}

func (e *RouterNetworkEntity) handleInitializeRoutingTable(source *Port, sadr bacnet.MAC, npdu *NPDU) error {
	data := bytes.NewBuffer(npdu.data)
	numberOfPorts, err := data.ReadByte()
	if err != nil {
		return fmt.Errorf("could not read number of ports in Initialize-Routing-Table: %w", err)
	}
	if numberOfPorts == 0 {
		// send Ack with full routing table
		ackNpdu := NewNPDU().SetNetworkMessageType(InitializeRoutingTableAck)
		ackNpdu.data = e.prepareInitializeRoutingTableContent()
		return source.ToDataLink(ackNpdu, sadr.GetBytes())
	}
	for i := 0; i < int(numberOfPorts); i++ {
		var dnet bacnet.NetworkNumber
		err := binary.Read(data, binary.BigEndian, &dnet)
		if err != nil {
			return fmt.Errorf("malformed Initialize-Routing-Table payload: %w", err)
		}
		portID, err := data.ReadByte()
		if err != nil {
			return fmt.Errorf("malformed Initialize-Routing-Table payload: %w", err)
		}
		portInfoLen, err := data.ReadByte()
		if err != nil {
			return fmt.Errorf("malformed Initialize-Routing-Table payload: %w", err)
		}
		var portInfo []byte
		if portInfoLen != 0 {
			portInfo = make([]byte, portInfoLen)
			n, err := data.Read(portInfo)
			if err != nil {
				return fmt.Errorf("malformed Initialize-Routing-Table payload: %w", err)
			}
			if n < int(portInfoLen) {
				return fmt.Errorf("short read of portInfo for entry %d in Initialize-Routing-Table payload", i)
			}
		}
		if portID == 0 {
			e.deleteRoute(dnet)
		} else {
			newPort := e.getPort(int(portID))
			if newPort == nil {
				// TODO: log something
				continue
			}
			newPort.SetPortInfo(portInfo)
			e.updateRoutingTable(dnet, nil, newPort)
		}
	}
	ackNpdu := NewNPDU().SetNetworkMessageType(InitializeRoutingTableAck)
	return source.ToDataLink(ackNpdu, sadr.GetBytes())
}

func (e *RouterNetworkEntity) prepareInitializeRoutingTableContent() []byte {
	result := &bytes.Buffer{}
	routes := e.routesSnapshot()
	numberOfPorts := len(routes)
	if numberOfPorts == 0 {
		return nil
	}
	err := result.WriteByte(uint8(numberOfPorts)) //nolint:gosec
	if err != nil {
		// TODO log message
		return nil
	}
	for dnet, entry := range routes {
		err = binary.Write(result, binary.BigEndian, dnet)
		if err != nil {
			// TODO log message
			return nil
		}
		err = result.WriteByte(uint8(entry.Port.ID)) //nolint:gosec
		if err != nil {
			// TODO log message
			return nil
		}
		portInfo := entry.Port.PortInfo()
		err = result.WriteByte(uint8(len(portInfo))) //nolint:gosec
		if err != nil {
			// TODO log message
			return nil
		}
		_, err = result.Write(portInfo)
		if err != nil {
			// TODO log message
			return nil
		}
	}
	return result.Bytes()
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
