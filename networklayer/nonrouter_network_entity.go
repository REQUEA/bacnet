package networklayer

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/logger"
)

type NonRouterNetworkEntity struct {
	CommonNetworkEntity
	port *Port
	// defaultRouter, networkNumber and networkNumberQuality are guarded by
	// CommonNetworkEntity.routingMu.
	defaultRouter        bacnet.MAC
	networkNumber        bacnet.NetworkNumber
	networkNumberQuality bacnet.NetworkNumberQualityValue
}

func NewNonRouterNetworkEntity(p *Port) *NonRouterNetworkEntity {
	return &NonRouterNetworkEntity{
		CommonNetworkEntity: CommonNetworkEntity{
			routingTable: make(map[bacnet.NetworkNumber]RoutingTableEntry),
		},
		port: p,
	}
}

func (ne *NonRouterNetworkEntity) NUnitDataIndication(sport *Port, _ bacnet.MAC, sadr bacnet.MAC, buf []byte) error {
	if buf[0] != uint8(Version1) {
		return fmt.Errorf("incorrect bacnet version: %d", buf[0])
	}
	npdu := &NPDU{}
	err := npdu.UnmarshalBinary(buf)
	if err != nil {
		return err
	}
	logger.Trace("Handle(", sport.ID, ", ", npdu, ")")
	if isLocalOnly(npdu) && (npdu.IsDestPresent() || npdu.IsSourcePresent()) {
		logger.Trace("ignoring routed ", npdu.NetworkMessageType)
		return nil
	}
	if !npdu.IsDestPresent() || npdu.Destination.Network == bacnet.BroadcastDNET {
		if npdu.IsNetworkMessage() {
			logger.Trace("Handle: network message payload")
			return ne.handleNetworkLayerMessage(sport, sadr, npdu)
		}
		logger.Trace("Handle: application message payload")
		indication := NPDUIndication{Apdu: npdu.data}
		if npdu.IsSourcePresent() {
			indication.Source = npdu.Source
		} else {
			indication.Source = &bacnet.BACnetAddress{Mac: sadr}
		}
		if npdu.IsDestPresent() {
			indication.Dest = npdu.Destination
		} else {
			indication.Dest = &bacnet.BACnetAddress{Mac: sadr}
		}
		ne.apduHandler.HandleNUnitDataIndication(&indication)
	}
	// In other cases a node that is not a router must discard the message
	return nil
}

func (ne *NonRouterNetworkEntity) handleNetworkLayerMessage(sport *Port, sadr bacnet.MAC, npdu *NPDU) error {
	switch npdu.NetworkMessageType {
	case IAmRouterToNetwork:
		return ne.handleIAmRouterToNetwork(sport, sadr, npdu)
	case WhatIsNetworkNumber:
		n, quality := ne.NetworkNumber()
		if quality == bacnet.NetworkNumberUnknown {
			return nil // a device that does not know the number stays silent
		}
		return ne.port.Broadcast(NewNetworkNumberIsNPDU(n, quality == bacnet.NetworkNumberConfigured))
	case NetworkNumberIs:
		return ne.handleNetworkNumberIs(sadr, npdu)
	case RejectMessageToNetwork:
		return ne.handleReject(sadr, npdu)
	default:
		logger.Trace(npdu.NetworkMessageType, " is not supported")
	}
	return nil
}

func (ne *NonRouterNetworkEntity) handleIAmRouterToNetwork(sport *Port, sadr bacnet.MAC, npdu *NPDU) error {
	logger.Trace("hanlde I-Am-Router-To-Network")
	if len(npdu.data)%2 != 0 {
		return fmt.Errorf("malformed I-Am-Router-To-Network payload")
	}
	data := bytes.NewBuffer(npdu.data)
	for {
		var net bacnet.NetworkNumber
		err := binary.Read(data, binary.BigEndian, &net)
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return fmt.Errorf("error while parsing I-Am-Router-To-Network payload: %w", err)
		}
		ne.updateRoutingTable(net, sadr, sport)
	}
	return nil
}

func (ne *NonRouterNetworkEntity) NUnitDataRequest(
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
			// local broadcast
			err := ne.port.Broadcast(npdu)
			if err != nil {
				return fmt.Errorf("passing local unicast NPDU to datalink failed: %w", err)
			}
		} else {
			// transmission to a specific host on the network
			err := ne.port.ToDataLink(npdu, dadr.Mac.GetBytes())
			if err != nil {
				return fmt.Errorf("passing local unicast NPDU to datalink failed: %w", err)
			}
		}
	case bacnet.BroadcastDNET:
		dadr.Mac = nil // make sure the adr field is empty
		npdu := NewNPDU().
			SetDest(dadr).
			SetIsExpectingReply(der).
			SetPriority(priority)
		npdu.data = payload
		err := ne.port.Broadcast(npdu)
		if err != nil {
			return fmt.Errorf("passing global broadcast NPDU to datalink failed: %w", err)
		}
	default:
		// transmission to remote network
		nextHop, ok := ne.nextHop(dadr.Network)
		if !ok {
			// TODO: drop or queue the message?
			npdu := NewWhoIsRouterToNetworkNPDU(dadr.Network)
			err := ne.port.Broadcast(npdu)
			if err != nil {
				return fmt.Errorf("sending Who-Is-Router-To-Network %d failed: %w",
					dadr.Network, err)
			}
		} else {
			npdu := NewNPDU().
				SetDest(dadr).
				SetIsExpectingReply(der).
				SetPriority(priority)
			npdu.data = payload
			err := ne.port.ToDataLink(npdu, nextHop.GetBytes())
			if err != nil {
				return fmt.Errorf("passing remote unicast NPDU to datalink failed: %w", err)
			}
		}
	}
	return nil
}

// SetDefaultRouter sets the router used for remote networks that have no
// routing table entry, instead of sending Who-Is-Router-To-Network and
// dropping the message. Routes learned from I-Am-Router-To-Network still take
// precedence. Pass nil to remove the default router.
//
// This is meant for stations whose only way off the local network is a known
// router, such as virtual devices on an Annex H virtual network.
func (ne *NonRouterNetworkEntity) SetDefaultRouter(mac bacnet.MAC) {
	ne.routingMu.Lock()
	defer ne.routingMu.Unlock()
	ne.defaultRouter = mac
}

// SetNetworkNumber configures the number of the local network. The device
// then answers What-Is-Network-Number with it.
func (ne *NonRouterNetworkEntity) SetNetworkNumber(n bacnet.NetworkNumber) {
	ne.routingMu.Lock()
	defer ne.routingMu.Unlock()
	ne.networkNumber = n
	ne.networkNumberQuality = bacnet.NetworkNumberConfigured
}

// NetworkNumber returns the number of the local network and how it was
// obtained: configured with SetNetworkNumber, learned from a
// Network-Number-Is, or unknown.
func (ne *NonRouterNetworkEntity) NetworkNumber() (bacnet.NetworkNumber, bacnet.NetworkNumberQualityValue) {
	ne.routingMu.RLock()
	defer ne.routingMu.RUnlock()
	return ne.networkNumber, ne.networkNumberQuality
}

// handleReject reports a Reject-Message-To-Network to the application, so
// that requests waiting for an answer from the rejected network fail now
// rather than at their timeout.
func (ne *NonRouterNetworkEntity) handleReject(sadr bacnet.MAC, npdu *NPDU) error {
	reason, dnet, err := parseRejectMessageToNetwork(npdu)
	if err != nil {
		return err
	}
	logger.Trace("Reject-Message-To-Network for network ", dnet, ", reason ", reason)
	if ne.apduHandler == nil {
		return nil
	}
	source := &bacnet.BACnetAddress{Mac: sadr}
	if npdu.IsSourcePresent() {
		source = npdu.Source
	}
	ne.apduHandler.HandleNUnitReportIndication(&NReportIndication{Source: source, Reason: reason, Network: dnet})
	return nil
}

// handleNetworkNumberIs learns the local network number, unless it was
// configured.
func (ne *NonRouterNetworkEntity) handleNetworkNumberIs(sadr bacnet.MAC, npdu *NPDU) error {
	n, _, err := parseNetworkNumberIs(npdu)
	if err != nil {
		return err
	}
	ne.routingMu.Lock()
	defer ne.routingMu.Unlock()
	if ne.networkNumberQuality == bacnet.NetworkNumberConfigured {
		if n != ne.networkNumber {
			logger.Error("Network-Number-Is ", n, " from ", sadr,
				", the local network number is configured as ", ne.networkNumber)
		}
		return nil
	}
	ne.networkNumber = n
	ne.networkNumberQuality = bacnet.NetworkNumberLearned
	return nil
}

// DefaultRouter returns the default router MAC, or nil if none is set.
func (ne *NonRouterNetworkEntity) DefaultRouter() bacnet.MAC {
	ne.routingMu.RLock()
	defer ne.routingMu.RUnlock()
	return ne.defaultRouter
}

// nextHop returns the MAC to send a message for dnet to: the learned route if
// there is one, otherwise the default router.
func (ne *NonRouterNetworkEntity) nextHop(dnet bacnet.NetworkNumber) (bacnet.MAC, bool) {
	ne.routingMu.RLock()
	defer ne.routingMu.RUnlock()
	if entry, ok := ne.routingTable[dnet]; ok && entry.NextHop != nil {
		return entry.NextHop, true
	}
	if ne.defaultRouter != nil {
		return ne.defaultRouter, true
	}
	return nil, false
}

func (ne *NonRouterNetworkEntity) GetMaxPDULength(_ bacnet.NetworkNumber) uint {
	return ne.port.datalinkPort.MaxPDULength()
}

func (ne *NonRouterNetworkEntity) NReleaseRequest(_ *bacnet.BACnetAddress) error {
	// BACnet/IP is connectionless; nothing to release.
	return nil
}
