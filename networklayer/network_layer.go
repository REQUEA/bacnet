package networklayer

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"runtime/debug"
	"sync"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/linklayer"
	"github.com/REQUEA/bacnet/logger"
)

type Port struct {
	ID   int // used for management, cannot be 0
	Dnet bacnet.NetworkNumber
	// dnetQuality tells whether Dnet is known to be the number the rest of
	// the internetwork uses for this network, see SetNetworkNumberQuality.
	dnetQuality   bacnet.NetworkNumberQualityValue
	portInfo      []byte
	networkEntity NetworkEntity
	datalinkPort  linklayer.DatalinkPort
}

// NewPort creates a port connected to network dnet. The network number is
// taken as configured; see SetNetworkNumberQuality for one that is not.
func NewPort(id, dnet int, dlPort linklayer.DatalinkPort) *Port {
	return &Port{
		ID:           id,
		Dnet:         bacnet.NetworkNumber(dnet), //nolint:gosec
		dnetQuality:  bacnet.NetworkNumberConfigured,
		datalinkPort: dlPort,
	}
}

// SetNetworkNumberQuality tells how the port's network number was obtained.
// A router needs a number for each port to route, so a port whose number
// nobody configured is created with a placeholder and marked
// NetworkNumberUnknown: the router then does not answer What-Is-Network-Number
// on it, which would hand the placeholder to devices learning their network
// number. A learned number is announced as not configured.
//
// Call it before the port is added to a router.
func (p *Port) SetNetworkNumberQuality(q bacnet.NetworkNumberQualityValue) {
	p.dnetQuality = q
}

// NetworkNumberQuality returns how the port's network number was obtained.
func (p *Port) NetworkNumberQuality() bacnet.NetworkNumberQualityValue {
	return p.dnetQuality
}

func (p *Port) SetDatalinkPort(e linklayer.DatalinkPort) {
	p.datalinkPort = e
}

// DatalinkPort returns the datalink the port sends and receives through.
func (p *Port) DatalinkPort() linklayer.DatalinkPort {
	return p.datalinkPort
}

func (p *Port) SetPortInfo(portInfo []byte) {
	p.portInfo = portInfo
}

func (p *Port) PortInfo() []byte {
	return p.portInfo
}

func (p *Port) SetNetworkEntity(e NetworkEntity) {
	p.networkEntity = e
}

// HandleNPDU passes an NPDU received by the datalink to the network entity.
// A panic while handling it, a bug triggered by a malformed message, is
// recovered and returned as an error: one bad message must not stop the
// datalink's receive loop, nor every device sharing the process.
func (p *Port) HandleNPDU(dadr bacnet.MAC, sadr bacnet.MAC, buf []byte) (err error) {
	// TODO: might have to place the incoming message in an input queue for
	// the network entity
	logger.Tracef("Port.HandleNPDU(dadr: %v, sadr: %v, ...)", dadr, sadr)
	defer func() {
		if r := recover(); r != nil {
			logger.Error(fmt.Sprintf("port %d: panic handling NPDU % x: %v\n%s", p.ID, buf, r, debug.Stack()))
			err = fmt.Errorf("%w: %v", ErrPanic, r)
		}
	}()
	return p.networkEntity.NUnitDataIndication(p, dadr, sadr, buf)
}

// ErrPanic is returned for a message whose handling panicked.
var ErrPanic = errors.New("panic while handling a message")

func (p *Port) ToDataLink(npdu *NPDU, destMAC []byte) error {
	data, err := npdu.MarshalBinary()
	if err != nil {
		return fmt.Errorf("could not marshal NPDU: %w", err)
	}
	if destMAC != nil {
		return p.datalinkPort.Send(data, destMAC)
	}
	return fmt.Errorf("dest MAC not specified")
}

func (p *Port) Broadcast(npdu *NPDU) error {
	data, err := npdu.MarshalBinary()
	if err != nil {
		return fmt.Errorf("could not marshal NPDU: %w", err)
	}
	return p.datalinkPort.Send(data, p.datalinkPort.BroadcastMac().GetBytes())
}

func (p *Port) Mac() bacnet.MAC {
	return p.datalinkPort.Mac()
}

func (p *Port) BroadcastMac() bacnet.MAC {
	return p.datalinkPort.BroadcastMac()
}

type NPDUIndication struct {
	Source        *bacnet.BACnetAddress
	Dest          *bacnet.BACnetAddress
	Priority      NPDUPriority
	ExpectedReply bool
	Apdu          []byte
}

// NReportIndication is the N-REPORT.indication: the network layer reports to
// the application that messages for Network were rejected, with
// Reject-Message-To-Network.
type NReportIndication struct {
	// Source is the station that sent the reject, or nil when the rejecting
	// router is this one.
	Source  *bacnet.BACnetAddress
	Reason  RejectReason
	Network bacnet.NetworkNumber
}

type APDUHandler interface {
	HandleNUnitDataIndication(*NPDUIndication)
	HandleNUnitReportIndication(*NReportIndication)
}

type NetworkEntity interface {
	NUnitDataIndication(source *Port, dadr bacnet.MAC, sadr bacnet.MAC, buf []byte) error
	NUnitDataRequest(dadr *bacnet.BACnetAddress, der bool, priority NPDUPriority, payload []byte) error
	NReleaseRequest(dadr *bacnet.BACnetAddress) error
	GetMaxPDULength(dnet bacnet.NetworkNumber) uint
}

type CommonNetworkEntity struct {
	// routingMu guards routingTable: it is updated from the datalink receive
	// path and read from NUnitDataRequest callers and the routing goroutine.
	routingMu    sync.RWMutex
	routingTable map[bacnet.NetworkNumber]RoutingTableEntry
	apduHandler  APDUHandler
}

func (e *CommonNetworkEntity) SetAPDUHandler(h APDUHandler) {
	e.apduHandler = h
}

func (e *CommonNetworkEntity) NUnitDataIndication(_ *Port, _ bacnet.MAC, _ bacnet.MAC, _ []byte) error {
	return nil
}

func (e *CommonNetworkEntity) NUnitDataRequest(_ *bacnet.BACnetAddress, _ bool, _ NPDUPriority, _ []byte) error {
	return nil
}

func (e *CommonNetworkEntity) NReleaseRequest(_ *bacnet.BACnetAddress) error {
	return nil
}

func (e *CommonNetworkEntity) updateRoutingTable(net bacnet.NetworkNumber, nextHop bacnet.MAC, port *Port) {
	logger.Trace(
		"updating routing table with entry [", net, ", ", nextHop, ", ", port.ID, "]",
	)
	e.routingMu.Lock()
	defer e.routingMu.Unlock()
	entry, ok := e.routingTable[net]
	switch {
	case !ok || !entry.via(port, nextHop):
		// New route, or a different router: a busy mark on the old route
		// does not apply to it.
		entry = RoutingTableEntry{NextHop: nextHop, Port: port}
	case nextHop != nil && len(nextHop.GetBytes()) > 0:
		// The same route, whose next router was not known, as after
		// Initialize-Routing-Table.
		entry.NextHop = nextHop
	}
	e.routingTable[net] = entry
}

func (e *CommonNetworkEntity) lookupRoute(net bacnet.NetworkNumber) (RoutingTableEntry, bool) {
	e.routingMu.RLock()
	defer e.routingMu.RUnlock()
	entry, ok := e.routingTable[net]
	return entry, ok
}

func (e *CommonNetworkEntity) deleteRoute(net bacnet.NetworkNumber) {
	e.routingMu.Lock()
	defer e.routingMu.Unlock()
	delete(e.routingTable, net)
}

// routesSnapshot returns a copy of the routing table, safe to iterate.
func (e *CommonNetworkEntity) routesSnapshot() map[bacnet.NetworkNumber]RoutingTableEntry {
	e.routingMu.RLock()
	defer e.routingMu.RUnlock()
	return maps.Clone(e.routingTable)
}

type RoutingTableEntry struct {
	// NextHop can be nil (after receiving Initialize-Routing-Table"), maybe
	// put this information in the port structure
	NextHop bacnet.MAC
	Port    *Port
	// BusyUntil is set when the next hop reports that it is congested
	// (Router-Busy-To-Network, or Reject-Message-To-Network with reason 2).
	// The route is unavailable until then, or until the next hop sends
	// Router-Available-To-Network.
	BusyUntil time.Time
}

// Busy reports whether the route is marked busy at time now.
func (r RoutingTableEntry) Busy(now time.Time) bool {
	return now.Before(r.BusyUntil)
}

// via reports whether the route goes through the station nextHop on port.
// A route without a next hop (set by Initialize-Routing-Table) matches any
// station on its port.
func (r RoutingTableEntry) via(port *Port, nextHop bacnet.MAC) bool {
	if r.Port != port {
		return false
	}
	if r.NextHop == nil || len(r.NextHop.GetBytes()) == 0 {
		return true
	}
	return nextHop != nil && bytes.Equal(r.NextHop.GetBytes(), nextHop.GetBytes())
}

type Version byte

const Version1 Version = 1

//go:generate stringer -type=NetworkMessageType
type NetworkMessageType uint8

const (
	WhoIsRouterToNetwork          NetworkMessageType = 0x00
	IAmRouterToNetwork            NetworkMessageType = 0x01
	ICouldBeRouterToNetwork       NetworkMessageType = 0x02
	RejectMessageToNetwork        NetworkMessageType = 0x03
	RouterBusyToNewtork           NetworkMessageType = 0x04
	RouterAvailableToNetwork      NetworkMessageType = 0x05
	InitializeRoutingTable        NetworkMessageType = 0x06
	InitializeRoutingTableAck     NetworkMessageType = 0x07
	EstablishConnectionToNetwork  NetworkMessageType = 0x08
	DisconnectConnectionToNetwork NetworkMessageType = 0x09
	ChallengeRequest              NetworkMessageType = 0x0A
	SecurityPayload               NetworkMessageType = 0x0B
	SecurityResponse              NetworkMessageType = 0x0C
	RequestKeyUpdate              NetworkMessageType = 0x0D
	UpdateKeySet                  NetworkMessageType = 0x0E
	UpdateDistributionKey         NetworkMessageType = 0x0F
	RequestMasterKey              NetworkMessageType = 0x10
	SetMasterKey                  NetworkMessageType = 0x11
	WhatIsNetworkNumber           NetworkMessageType = 0x12
	NetworkNumberIs               NetworkMessageType = 0x13
)

//go:generate stringer -type=NPDUPriority
type NPDUPriority uint8

const (
	LifeSafety        NPDUPriority = 3
	CriticalEquipment NPDUPriority = 2
	UrgentPriority    NPDUPriority = 1
	NormalPriority    NPDUPriority = 0
)

type NPDU struct {
	Version Version //Always one
	Control uint8

	Destination *bacnet.BACnetAddress
	Source      *bacnet.BACnetAddress
	HopCount    byte
	//The two are only significant if IsNetworkLayerMessage is true
	NetworkMessageType NetworkMessageType
	VendorID           uint16

	data []byte

	// Where a received NPDU came from, for the router: the port and the MAC
	// of the previous hop. Not encoded; nil for locally originated NPDUs.
	arrivalPort *Port
	arrivalMAC  bacnet.MAC
}

func NewNPDU() *NPDU {
	return &NPDU{
		Version:  Version1,
		HopCount: 255,
	}
}

func NewWhoIsRouterToNetworkNPDU(net bacnet.NetworkNumber) *NPDU {
	result := NewNPDU().SetNetworkMessageType(WhoIsRouterToNetwork)
	result.data = []byte{byte(net >> 8), byte(net & 0xff)}
	return result
}

// RejectReason is the reason carried by Reject-Message-To-Network (ASHRAE 135, 6.4.4).
type RejectReason uint8

const (
	RejectReasonOther              RejectReason = 0
	RejectReasonNoRoute            RejectReason = 1 // no route to DNET, even after Who-Is-Router-To-Network
	RejectReasonRouterBusy         RejectReason = 2
	RejectReasonUnknownMessageType RejectReason = 3
	RejectReasonMessageTooLong     RejectReason = 4
	RejectReasonSecurityError      RejectReason = 5
	RejectReasonAddressingError    RejectReason = 6
)

var networkRejectReasonNames = [...]string{
	"other", "no route", "router busy", "unknown network message type",
	"message too long", "security error", "addressing error",
}

func (r RejectReason) String() string {
	if int(r) < len(networkRejectReasonNames) {
		return networkRejectReasonNames[r]
	}
	return fmt.Sprintf("reject reason %d", uint8(r))
}

// NewRejectMessageToNetworkNPDU builds a Reject-Message-To-Network for dnet.
func NewRejectMessageToNetworkNPDU(reason RejectReason, dnet bacnet.NetworkNumber) *NPDU {
	result := NewNPDU().SetNetworkMessageType(RejectMessageToNetwork)
	result.data = []byte{byte(reason), byte(dnet >> 8), byte(dnet & 0xff)}
	return result
}

// NewNetworkNumberIsNPDU builds a Network-Number-Is for network n. configured
// tells whether the number was configured, rather than learned from another
// Network-Number-Is.
func NewNetworkNumberIsNPDU(n bacnet.NetworkNumber, configured bool) *NPDU {
	result := NewNPDU().SetNetworkMessageType(NetworkNumberIs)
	var flag byte
	if configured {
		flag = 1
	}
	result.data = []byte{byte(n >> 8), byte(n & 0xff), flag}
	return result
}

// parseRejectMessageToNetwork returns the reason and the network of a
// Reject-Message-To-Network.
func parseRejectMessageToNetwork(npdu *NPDU) (RejectReason, bacnet.NetworkNumber, error) {
	if len(npdu.data) < 3 {
		return 0, 0, fmt.Errorf("malformed Reject-Message-To-Network: % x", npdu.data)
	}
	return RejectReason(npdu.data[0]), bacnet.NetworkNumber(binary.BigEndian.Uint16(npdu.data[1:3])), nil
}

// parseNetworkNumberIs returns the network number and the configured flag of
// a Network-Number-Is.
func parseNetworkNumberIs(npdu *NPDU) (bacnet.NetworkNumber, bool, error) {
	if len(npdu.data) < 3 {
		return 0, false, fmt.Errorf("malformed Network-Number-Is payload: % x", npdu.data)
	}
	return bacnet.NetworkNumber(binary.BigEndian.Uint16(npdu.data[:2])), npdu.data[2] == 1, nil
}

// isLocalOnly reports whether npdu is a network message that is only valid on
// the local network: What-Is-Network-Number and Network-Number-Is are sent
// with a local broadcast, never routed, and ignored when they carry SNET or
// DNET.
func isLocalOnly(npdu *NPDU) bool {
	return npdu.IsNetworkMessage() &&
		(npdu.NetworkMessageType == WhatIsNetworkNumber || npdu.NetworkMessageType == NetworkNumberIs)
}

func (npdu *NPDU) String() string {
	result := fmt.Sprintf(
		"Version: %d | CTRL: %08b (NL: %v, Dst: %v, Src: %v, DER: %v, Pri: %d)",
		npdu.Version,
		npdu.Control,
		npdu.IsNetworkMessage(),
		npdu.IsDestPresent(),
		npdu.IsSourcePresent(),
		npdu.IsExpectingReply(),
		npdu.GetPriority(),
	)
	if npdu.IsDestPresent() {
		dlen := 0
		if npdu.Destination.Mac != nil {
			dlen = len(npdu.Destination.Mac.GetBytes())
		}
		result = fmt.Sprintf("%s | DNET: %d, DLEN: %d", result, npdu.Destination.Network, dlen)
	}
	if npdu.IsSourcePresent() {
		slen := 0
		if npdu.Source.Mac != nil {
			slen = len(npdu.Source.Mac.GetBytes())
		}
		result = fmt.Sprintf("%s | SNET: %d, SLEN: %d", result, npdu.Source.Network, slen)
	}
	if npdu.IsDestPresent() {
		result = fmt.Sprintf("%s | HopCount: %d",
			result,
			npdu.HopCount,
		)

	}
	if npdu.IsNetworkMessage() {
		result = fmt.Sprintf("%s | Type: %v",
			result,
			npdu.NetworkMessageType,
		)
		if npdu.NetworkMessageType >= 0x80 {
			result = fmt.Sprintf("%s | VendorID: %v",
				result,
				npdu.VendorID,
			)
		}
	}
	return result
}

// maxMACLength is the largest MAC address DLEN/SLEN can describe.
const maxMACLength = 255

func (npdu *NPDU) MarshalBinary() ([]byte, error) {
	b := &bytes.Buffer{}
	b.WriteByte(byte(npdu.Version))
	b.WriteByte(npdu.Control)
	if npdu.IsDestPresent() {
		_ = binary.Write(b, binary.BigEndian, npdu.Destination.Network)
		if npdu.Destination.Mac != nil {
			macBytes := npdu.Destination.Mac.GetBytes()
			macLen := len(macBytes)
			if macLen > maxMACLength {
				return nil, fmt.Errorf("destination MAC address too long: %d octets", macLen)
			}
			b.WriteByte(byte(macLen))
			b.Write(macBytes)
		} else {
			b.WriteByte(0) // DLEN=0 for global broadcast (DNET=0xFFFF, no DADR)
		}
	}
	if npdu.IsSourcePresent() {
		_ = binary.Write(b, binary.BigEndian, npdu.Source.Network)
		if npdu.Source.Mac != nil {
			macBytes := npdu.Source.Mac.GetBytes()
			macLen := len(macBytes)
			if macLen > maxMACLength {
				return nil, fmt.Errorf("source MAC address too long: %d octets", macLen)
			}
			b.WriteByte(byte(macLen))
			b.Write(macBytes)
		} else {
			b.WriteByte(0)
		}
	}
	if npdu.IsDestPresent() {
		b.WriteByte(npdu.HopCount)
	}
	if npdu.IsNetworkMessage() {
		b.WriteByte(byte(npdu.NetworkMessageType))
		if npdu.NetworkMessageType >= 0x80 {
			_ = binary.Write(b, binary.BigEndian, npdu.VendorID)
		}
	}
	// TODO verify if bytes is needed
	bytes := b.Bytes()
	bytes = append(bytes, npdu.data...)
	return bytes, nil
}

const (
	// bits 6 and 4 are reserved for future use
	CtrlNLMask       = uint8(0b10000000)
	CtrlDestMask     = uint8(0b00100000)
	CtrlSrcMask      = uint8(0b00001000)
	CtrlDERMask      = uint8(0b00000100)
	CtrlPriorityMask = uint8(0b00000011)
)

func (npdu *NPDU) IsNetworkMessage() bool {
	return (npdu.Control & CtrlNLMask) > 0
}

func (npdu *NPDU) SetIsNetworkMessage(v bool) *NPDU {
	if v {
		npdu.Control |= CtrlNLMask
	} else {
		npdu.Control &= ^CtrlNLMask
	}
	return npdu
}

func (npdu *NPDU) SetNetworkMessageType(t NetworkMessageType) *NPDU {
	npdu.SetIsNetworkMessage(true)
	npdu.NetworkMessageType = t
	return npdu
}

func (npdu *NPDU) IsDestPresent() bool {
	return (npdu.Control & CtrlDestMask) > 0
}

func (npdu *NPDU) SetDest(addr *bacnet.BACnetAddress) *NPDU {
	npdu.Destination = addr
	npdu.SetIsDestPresent(addr != nil)
	return npdu
}

func (npdu *NPDU) SetIsDestPresent(v bool) *NPDU {
	if v {
		npdu.Control |= CtrlDestMask
	} else {
		npdu.Control &= ^CtrlDestMask
	}
	return npdu
}

func (npdu *NPDU) IsSourcePresent() bool {
	return (npdu.Control & CtrlSrcMask) > 0
}

func (npdu *NPDU) SetSource(addr *bacnet.BACnetAddress) *NPDU {
	npdu.Source = addr
	npdu.SetIsSourcePresent(addr != nil)
	return npdu
}

func (npdu *NPDU) SetIsSourcePresent(v bool) *NPDU {
	if v {
		npdu.Control |= CtrlSrcMask
	} else {
		npdu.Control &= ^CtrlSrcMask
	}
	return npdu
}

func (npdu *NPDU) IsExpectingReply() bool {
	return (npdu.Control & CtrlDERMask) > 0
}

func (npdu *NPDU) SetIsExpectingReply(v bool) *NPDU {
	if v {
		npdu.Control |= CtrlDERMask
	} else {
		npdu.Control &= ^CtrlDERMask
	}
	return npdu
}

func (npdu *NPDU) GetPriority() NPDUPriority {
	return NPDUPriority(npdu.Control & CtrlPriorityMask)
}

func (npdu *NPDU) SetPriority(p NPDUPriority) *NPDU {
	npdu.Control &= ^CtrlPriorityMask
	npdu.Control |= uint8(p) & CtrlPriorityMask
	return npdu
}

func (npdu *NPDU) UnmarshalBinary(data []byte) error {
	buf := bytes.NewBuffer(data)
	err := binary.Read(buf, binary.BigEndian, &npdu.Version)
	if err != nil {
		return fmt.Errorf("read NPDU version: %w", err)
	}
	if npdu.Version != Version1 {
		return fmt.Errorf("invalid NPDU version %d", npdu.Version)
	}
	control, err := buf.ReadByte()
	if err != nil {
		return fmt.Errorf("read NPDU control byte:  %w", err)
	}
	npdu.Control = control

	if npdu.IsDestPresent() {
		npdu.Destination = &bacnet.BACnetAddress{}
		err := binary.Read(buf, binary.BigEndian, &npdu.Destination.Network)
		if err != nil {
			return fmt.Errorf("read NPDU dest Address.Net: %w", err)
		}
		var length byte
		err = binary.Read(buf, binary.BigEndian, &length)
		if err != nil {
			return fmt.Errorf("read NPDU dest Address.Len: %w", err)
		}
		destBytes := make([]byte, int(length))
		err = binary.Read(buf, binary.BigEndian, destBytes)
		if err != nil {
			return fmt.Errorf("read NPDU dest Address.MAC: %w", err)
		}
		destMac := bacnet.AbstractMAC{}
		destMac.FromBytes(destBytes)
		npdu.Destination.Mac = &destMac
	}

	if npdu.IsSourcePresent() {
		npdu.Source = &bacnet.BACnetAddress{}
		err := binary.Read(buf, binary.BigEndian, &npdu.Source.Network)
		if err != nil {
			return fmt.Errorf("read NPDU src Address.Net: %w", err)
		}
		var length byte
		err = binary.Read(buf, binary.BigEndian, &length)
		if err != nil {
			return fmt.Errorf("read NPDU src Address.Len: %w", err)
		}
		sourceBytes := make([]byte, int(length))
		err = binary.Read(buf, binary.BigEndian, sourceBytes)
		if err != nil {
			return fmt.Errorf("read NPDU src Address.Net: %w", err)
		}
		sourceMac := bacnet.AbstractMAC{}
		sourceMac.FromBytes(sourceBytes)
		npdu.Source.Mac = &sourceMac
	}

	if npdu.IsDestPresent() {
		err := binary.Read(buf, binary.BigEndian, &npdu.HopCount)
		if err != nil {
			return fmt.Errorf("read NPDU HopCount: %w", err)
		}
	}

	if npdu.IsNetworkMessage() {
		err := binary.Read(buf, binary.BigEndian, &npdu.NetworkMessageType)
		if err != nil {
			return fmt.Errorf("read NPDU NetworkMessageType: %w", err)
		}
		if npdu.NetworkMessageType >= 0x80 {
			err := binary.Read(buf, binary.BigEndian, &npdu.VendorID)
			if err != nil {
				return fmt.Errorf("read NPDU VendorID: %w", err)
			}
		}
	}
	npdu.data = buf.Bytes()
	return nil
}
