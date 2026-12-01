package applicationlayer

import (
	"context"
	"encoding/binary"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
	"github.com/REQUEA/bacnet/logger"
	"github.com/REQUEA/bacnet/networklayer"
	"github.com/REQUEA/bacnet/objectmodel"
)

const (
	// TODO define those as part of the entity and make them configurable
	Ndup = 10
)

const (
	pduTypeMask  uint8 = 0b11110000
	pduTypeShift       = 4
	segMask      uint8 = 0b00001000
	segShift     int   = 3
	morMask      uint8 = 0b00000100
	morShift           = 2
	saMask       uint8 = 0b00000010
	saShift            = 1
	maxSegsMask  uint8 = 0b01110000
	maxSegsShift       = 4
	maxRespMask  uint8 = 0b00001111
	nakMask      uint8 = 0b00000010
	nakShift           = 1
	srvMask      uint8 = 0b00000001
	allFlagsMask uint8 = 0b00001111
)

type APDUIndication struct {
	Source        *bacnet.BACnetAddress
	ExpectedReply bool
	InvokeID      uint
	Data          []byte
}

// ConfServResponseType tells how a confirmed request ended.
type ConfServResponseType uint

const (
	// ResponseConfirm: a SimpleAck or ComplexAck; Indication holds the ack.
	ResponseConfirm ConfServResponseType = 0
	// ResponseReject: the server sent a Reject PDU; Reason is the
	// bacnet.RejectReason.
	ResponseReject ConfServResponseType = 1
	// ResponseAbort: the transaction was aborted, by the server or, if
	// Local, by this device; Reason is the bacnet.AbortReason.
	ResponseAbort ConfServResponseType = 2
	// ResponseNetworkReject: a router rejected the request with
	// Reject-Message-To-Network; NetworkReject tells why.
	ResponseNetworkReject ConfServResponseType = 3
	// ResponseError: the server sent an Error PDU; Indication.Data holds the
	// error, starting with its class and code.
	ResponseError ConfServResponseType = 4
	// ResponseTimeout: no answer came after the retries.
	ResponseTimeout ConfServResponseType = 5
)

type ConfServResponse struct {
	Type          ConfServResponseType
	Indication    *APDUIndication
	NetworkReject *networklayer.NReportIndication
	Reason        uint8 // ResponseReject, ResponseAbort
	Local         bool  // ResponseAbort sent by this device
}

// localAbort is the response of a transaction this device aborts because a
// PDU came that the transaction's state does not allow.
var localAbort = &ConfServResponse{
	Type:   ResponseAbort,
	Reason: uint8(bacnet.AbortReasonInvalidApduInThisState),
	Local:  true,
}

type ConfServFuture struct {
	c chan *ConfServResponse
}

func (f *ConfServFuture) WaitResponse(ctx context.Context) *ConfServResponse {
	select {
	case result, ok := <-f.c:
		if !ok {
			return nil
		}
		return result
	case <-ctx.Done():
		return nil
	}
}

func (f *ConfServFuture) WaitResponseWithTimeout(d time.Duration) *ConfServResponse {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	return f.WaitResponse(ctx)
}

type ServiceHandler interface {
	GetDevice(bacnet.BACnetConfirmedServiceChoice, []byte) *objectmodel.Device
	HandleConfServIndication(*APDUIndication, bacnet.BACnetConfirmedServiceChoice)
	HandleConfServConfirm(*APDUIndication, bacnet.BACnetConfirmedServiceChoice)
	HandleUnconfServIndication(*APDUIndication, bacnet.BACnetUnconfirmedServiceChoice)
	HandleSegmentAckIndication(*APDUIndication, bacnet.BACnetConfirmedServiceChoice)
	HandleRejectIndication(*APDUIndication, bacnet.BACnetConfirmedServiceChoice)
	HandleAbortIndication(*APDUIndication, bacnet.BACnetConfirmedServiceChoice, uint8)
}

type ApplicationEntity struct {
	ServerTransactions      []*ServerTransaction
	ClientTransactions      []*ClientTransaction
	clientTransactionsMutex sync.Mutex
	serverTransactionsMutex sync.Mutex
	serviceLayer            ServiceHandler
	networkEntity           networklayer.NetworkEntity
	remoteDeviceCache       *objectmodel.RemoteDeviceCache
	clientInvokeID          uint       // last invoke ID given, guarded by clientTransactionsMutex
	clientIDFree            *sync.Cond // signaled when a client transaction ends
	// clientIndex locates the client transactions in ClientTransactions,
	// and clientPerPeer counts them by destination, so that matching a
	// response and choosing an invoke ID take constant time however many
	// requests are outstanding. Guarded by clientTransactionsMutex.
	clientIndex    map[clientKey]int
	clientPerPeer  map[string]int
	ignoreRequests atomic.Bool
}

// SetIgnoreRequests makes the entity drop the confirmed requests it receives,
// their segments included, without any answer: no Segment-ACK, no Abort at
// the end of APDU_Timeout. The requests already received are executed and
// answered, and the entity's own client transactions go on.
func (ae *ApplicationEntity) SetIgnoreRequests(ignore bool) {
	ae.ignoreRequests.Store(ignore)
}

// Compile-time check: ApplicationEntity must implement networklayer.APDUHandler.
var _ networklayer.APDUHandler = (*ApplicationEntity)(nil)

func NewApplicationEntity() *ApplicationEntity {
	return &ApplicationEntity{
		ServerTransactions: make([]*ServerTransaction, 0),
		ClientTransactions: make([]*ClientTransaction, 0),
		remoteDeviceCache:  &objectmodel.RemoteDeviceCache{},
	}
}

func (ae *ApplicationEntity) SetServiceLayer(sl ServiceHandler) {
	ae.serviceLayer = sl
}

func (ae *ApplicationEntity) SetNetworkEntity(ne networklayer.NetworkEntity) {
	ae.networkEntity = ne
}

func (ae *ApplicationEntity) getServerTransaction(id *TransactionID) *ServerTransaction {
	ae.serverTransactionsMutex.Lock()
	defer ae.serverTransactionsMutex.Unlock()
	for _, t := range ae.ServerTransactions {
		if t != nil && t.ID.Equal(id) {
			return t
		}
	}
	return nil
}

func (ae *ApplicationEntity) removeServerTransaction(id *TransactionID) *ServerTransaction {
	ae.serverTransactionsMutex.Lock()
	defer ae.serverTransactionsMutex.Unlock()
	for i := range ae.ServerTransactions {
		if ae.ServerTransactions[i] != nil && ae.ServerTransactions[i].ID.Equal(id) {
			result := ae.ServerTransactions[i]
			ae.ServerTransactions[i] = nil
			result.finish()
			return result
		}
	}
	return nil
}

func (ae *ApplicationEntity) addServerTransaction(t *ServerTransaction) {
	ae.serverTransactionsMutex.Lock()
	defer ae.serverTransactionsMutex.Unlock()
	for i := range ae.ServerTransactions {
		if ae.ServerTransactions[i] == nil {
			ae.ServerTransactions[i] = t
			return
		}
	}
	ae.ServerTransactions = append(ae.ServerTransactions, t)
}

// clientKey identifies a client transaction: its destination and invoke ID.
type clientKey struct {
	peer     string
	invokeID uint
}

// peerKey returns the key of a destination address: its network number and
// MAC octets.
func peerKey(addr *bacnet.BACnetAddress) string {
	if addr == nil {
		return ""
	}
	var mac []byte
	if addr.Mac != nil {
		mac = addr.Mac.GetBytes()
	}
	return string(binary.BigEndian.AppendUint16(nil, uint16(addr.Network))) + string(mac)
}

func keyOf(id *TransactionID) clientKey {
	return clientKey{peer: peerKey(id.Address), invokeID: id.InvokeID}
}

func (ae *ApplicationEntity) getClientTransaction(id *TransactionID) *ClientTransaction {
	ae.clientTransactionsMutex.Lock()
	defer ae.clientTransactionsMutex.Unlock()
	if i, ok := ae.clientIndex[keyOf(id)]; ok {
		return ae.ClientTransactions[i]
	}
	return nil
}

// addClientTransaction gives t an invoke ID and registers it. The invoke ID
// is one octet, and must not be in use by another request to the same
// device (ASHRAE 135, 5.4): when all 256 are, addClientTransaction waits for
// one of those requests to end.
func (ae *ApplicationEntity) addClientTransaction(t *ClientTransaction) {
	ae.clientTransactionsMutex.Lock()
	defer ae.clientTransactionsMutex.Unlock()
	if ae.clientIDFree == nil {
		ae.clientIDFree = sync.NewCond(&ae.clientTransactionsMutex)
		ae.clientIndex = make(map[clientKey]int)
		ae.clientPerPeer = make(map[string]int)
	}
	for !ae.assignInvokeID(t) {
		ae.clientIDFree.Wait()
	}
	slot := slices.Index(ae.ClientTransactions, nil)
	if slot < 0 {
		slot = len(ae.ClientTransactions)
		ae.ClientTransactions = append(ae.ClientTransactions, t)
	} else {
		ae.ClientTransactions[slot] = t
	}
	key := keyOf(t.ID)
	ae.clientIndex[key] = slot
	ae.clientPerPeer[key.peer]++
}

// assignInvokeID gives t the next invoke ID not in use with its
// destination, and reports false if all are. clientTransactionsMutex must be
// held.
func (ae *ApplicationEntity) assignInvokeID(t *ClientTransaction) bool {
	peer := peerKey(t.ID.Address)
	if ae.clientPerPeer[peer] >= 256 {
		return false
	}
	for range 256 {
		ae.clientInvokeID = (ae.clientInvokeID + 1) % 256
		if _, inUse := ae.clientIndex[clientKey{peer, ae.clientInvokeID}]; !inUse {
			t.ID.InvokeID = ae.clientInvokeID
			return true
		}
	}
	return false
}

func (ae *ApplicationEntity) removeClientTransaction(id *TransactionID) *ClientTransaction {
	ae.clientTransactionsMutex.Lock()
	defer ae.clientTransactionsMutex.Unlock()
	key := keyOf(id)
	i, ok := ae.clientIndex[key]
	if !ok {
		return nil
	}
	result := ae.ClientTransactions[i]
	ae.ClientTransactions[i] = nil
	delete(ae.clientIndex, key)
	if ae.clientPerPeer[key.peer]--; ae.clientPerPeer[key.peer] == 0 {
		delete(ae.clientPerPeer, key.peer)
	}
	ae.clientIDFree.Broadcast()
	result.finish()
	return result
}

type ConfServFlags struct {
	SegmentedRequest          bool
	MoreSegments              bool
	SegmentedResponseAccepted bool
}

func (f *ConfServFlags) FromByte(b byte) {
	f.SegmentedRequest = (b & segMask) != 0
	f.MoreSegments = ((b & morMask) != 0)
	f.SegmentedResponseAccepted = (b & saMask) != 0
}

func (f *ConfServFlags) ToByte() byte {
	var result byte = 0
	if f.SegmentedRequest {
		result |= segMask
	}
	if f.MoreSegments {
		result |= morMask
	}
	if f.SegmentedResponseAccepted {
		result |= saMask
	}
	return result
}

type ComplexAckFlags struct {
	SegmentedRequest bool
	MoreSegments     bool
}

func (f *ComplexAckFlags) FromByte(b byte) {
	f.SegmentedRequest = (b & segMask) != 0
	f.MoreSegments = ((b & morMask) != 0)
}

func (f *ComplexAckFlags) ToByte() byte {
	var result byte = 0
	if f.SegmentedRequest {
		result |= segMask
	}
	if f.MoreSegments {
		result |= morMask
	}
	return result
}

type SegmentAckFlags struct {
	NegativeAck  bool
	SentByServer bool
}

func (f *SegmentAckFlags) FromByte(b byte) {
	f.NegativeAck = (b & nakMask) != 0
	f.SentByServer = (b & srvMask) != 0
}

func (f *SegmentAckFlags) ToByte() byte {
	var result uint8 = 0
	if f.NegativeAck {
		result |= nakMask
	}
	if f.SentByServer {
		result |= srvMask
	}
	return result
}

type AbortFlags struct {
	SentByServer bool
}

func (f *AbortFlags) FromByte(b byte) {
	f.SentByServer = (b & srvMask) != 0
}

func (f *AbortFlags) ToByte() byte {
	// TODO: there is a logic error here
	result := srvMask
	if f.SentByServer {
		result |= srvMask
	}
	return result
}

type ServerNetworkTransactionEvent struct {
	indication     *networklayer.NPDUIndication
	transaction    *ServerTransaction
	header         PDUHeader
	serviceRequest []byte
}

func (e *ServerNetworkTransactionEvent) Exec() {
	switch e.header.GetType() {
	case ConfirmedServiceRequest:
		header, ok := e.header.(*ConfirmedServiceRequestHeader)
		if !ok {
			logger.Error("wrong header type for ConfirmedServiceRequest")
			return
		}
		e.transaction.HandleConfirmedServiceRequestPdu(e.indication, header, e.serviceRequest)
	case SegmentAck:
		header, ok := e.header.(*SegmentAckHeader)
		if !ok {
			logger.Error("wrong header type for SegmentAck")
			return
		}
		e.transaction.HandleSegmentAckPdu(header)
	case Abort:
		header, ok := e.header.(*AbortHeader)
		if !ok {
			logger.Error("wrong header type for Abort")
			return
		}
		e.transaction.HandleAbortPdu(int(header.AbortReason))
	default:
		logger.Trace("Invalid PDU received for a server transaction: ", e.header.GetType().String())
	}
}

type ClientNetworkTransactionEvent struct {
	indication  *networklayer.NPDUIndication
	transaction *ClientTransaction
	header      PDUHeader
	payload     []byte
}

func (e *ClientNetworkTransactionEvent) Exec() {
	switch e.header.GetType() {
	case SimpleAck:
		header, ok := e.header.(*SimpleAckHeader)
		if !ok {
			logger.Error("wrong header type for SimpleAck")
			return
		}
		e.transaction.HandleSimpleAckPdu(e.indication, header)
	case ComplexAck:
		header, ok := e.header.(*ComplexAckHeader)
		if !ok {
			logger.Error("wrong header type for ComplexAck")
			return
		}
		e.transaction.HandleComplexAckPdu(e.indication, header, e.payload)
	case Error:
		header, ok := e.header.(*ErrorHeader)
		if !ok {
			logger.Error("wrong header type for Error")
			return
		}
		e.transaction.HandleErrorPdu(e.indication, header, e.payload)
	case Reject:
		header, ok := e.header.(*RejectHeader)
		if !ok {
			logger.Error("wrong header type for Reject")
			return
		}
		e.transaction.HandleRejectPdu(e.indication, int(header.RejectReason))
	case SegmentAck:
		header, ok := e.header.(*SegmentAckHeader)
		if !ok {
			logger.Error("wrong header type for SegmentAck")
			return
		}
		e.transaction.HandleSegmentAckPdu(e.indication, header)
	case Abort:
		header, ok := e.header.(*AbortHeader)
		if !ok {
			logger.Error("wrong header type for Abort")
			return
		}
		e.transaction.HandleAbortPdu(int(header.AbortReason))
	default:
		logger.Trace("Invalid PDU received for a client transaction: ", e.header.GetType().String())
	}
}

func (ae *ApplicationEntity) HandleNUnitDataIndication(indication *networklayer.NPDUIndication) {
	if len(indication.Apdu) < 1 {
		logger.Error("N-UNITDATA.indication handling: empty APDU")
		return
	}
	pduType := PDUType((indication.Apdu[0] & pduTypeMask) >> pduTypeShift)
	var err error
	switch pduType {
	case SimpleAck:
		// client
		err = ae.handleSimpleAckPDU(indication)
	case ComplexAck:
		// client
		err = ae.handleComplexAckPDU(indication)
	case Error:
		// client
		err = ae.handleErrorPDU(indication)
	case Reject:
		// client
		err = ae.handleRejectPDU(indication)
	case ConfirmedServiceRequest:
		// server
		err = ae.handleConfirmedServiceRequestPDU(indication)
	case UnconfirmedServiceRequest:
		// server
		err = ae.handleUnconfirmedServiceRequestPDU(indication)
	case SegmentAck:
		// client and server
		err = ae.handleSegmentAckPDU(indication)
	case Abort:
		// client and server
		err = ae.handleAbortPDU(indication)
	default:
		logger.Error("unsupported PDU type: ", pduType)
	}
	if err != nil {
		logger.Error("N-UNITDATA.indication handling error: ", err)
	}
}

// HandleNUnitReportIndication handles a Reject-Message-To-Network reported by
// the network layer: the confirmed requests waiting for an answer from a
// device on the rejected network fail now, with ResponseNetworkReject, rather
// than at their timeout. The reject does not tell which request it is about,
// so all the requests to that network fail.
func (ae *ApplicationEntity) HandleNUnitReportIndication(ind *networklayer.NReportIndication) {
	ae.clientTransactionsMutex.Lock()
	var rejected []*ClientTransaction
	for _, t := range ae.ClientTransactions {
		if t != nil && t.ID.Address != nil && t.ID.Address.Network == ind.Network {
			rejected = append(rejected, t)
		}
	}
	ae.clientTransactionsMutex.Unlock()
	for _, t := range rejected {
		t.PushEvent(&clientNetworkRejectEvent{transaction: t, report: ind})
	}
}

// clientTiming returns the APDU timeout, the segment timeout and the number
// of retries of this device's requests: the APDU_Timeout,
// APDU_Segment_Timeout and Number_Of_APDU_Retries of the local device, or
// defaults for those the service layer does not give.
func (ae *ApplicationEntity) clientTiming() (apdu, segment time.Duration, retries uint) {
	apdu, segment, retries = defaultClientApduTimeout, defaultClientSegmentTimeout, defaultClientApduRetries
	sl, ok := ae.serviceLayer.(interface{ Device() *objectmodel.Device })
	if !ok {
		return apdu, segment, retries
	}
	dev := sl.Device()
	if dev == nil {
		return apdu, segment, retries
	}
	devObj := dev.DeviceObject()
	if v, ok := unsignedProperty(devObj, bacnet.ApduTimeout); ok && v > 0 {
		apdu = time.Duration(v) * time.Millisecond //nolint:gosec // milliseconds
	}
	if v, ok := unsignedProperty(devObj, bacnet.ApduSegmentTimeout); ok && v > 0 {
		segment = time.Duration(v) * time.Millisecond //nolint:gosec // milliseconds
	}
	if v, ok := unsignedProperty(devObj, bacnet.NumberOfApduRetries); ok {
		retries = uint(v)
	}
	return apdu, segment, retries
}

// unsignedProperty returns the value of an Unsigned property of obj.
func unsignedProperty(obj interface {
	GetProperty(bacnet.PropertyIdentifier) objectmodel.Property
}, id bacnet.PropertyIdentifier,
) (uint64, bool) {
	p := obj.GetProperty(id)
	if p == nil {
		return 0, false
	}
	u, ok := p.GetValue().(*encoding.Unsigned)
	if !ok {
		return 0, false
	}
	return u.Value(), true
}

func (ae *ApplicationEntity) SendConfServRequest(
	serviceChoice bacnet.BACnetConfirmedServiceChoice,
	dest *bacnet.BACnetAddress,
	expectedReply bool,
	priority networklayer.NPDUPriority,
	data []byte,
) *ConfServFuture {
	id := NewTransactionID(dest, 0) // the invoke ID is given by addClientTransaction
	transaction := NewClientTransaction(&id)
	transaction.applicationEntity = ae
	transaction.serviceLayer = ae.serviceLayer

	device := ae.remoteDeviceCache.Get(dest)
	if device != nil {
		transaction.maxPduLength = int(device.MaxAPDULength()) - confReqSegHeaderLen
		transaction.segmentationSupported = device.SegmentationSupported()
	} else {
		transaction.maxPduLength = defaultMaxApduLength - confReqSegHeaderLen
	}
	transaction.MaxSegmentsAccepted = 16

	transaction.serviceChoice = serviceChoice
	transaction.requestPdu = data
	apduTimeout, segmentTimeout, retries := ae.clientTiming()
	transaction.RequestTimer = NewTransactionTimer(apduTimeout, transaction.OnRequestTimerFired)
	transaction.SegmentTimer = NewTransactionTimer(segmentTimeout, transaction.OnSegmentTimerFired)
	transaction.segmentTimeout = segmentTimeout
	transaction.NumberOfApduRetries = retries

	future := &ConfServFuture{c: make(chan *ConfServResponse, 1)}
	transaction.future = future

	ae.addClientTransaction(transaction)
	logger.Tracef("send confirmed-service-request service=%v invokeID=%d to %s", serviceChoice, id.InvokeID, dest)
	transaction.HandleConfServRequest(dest, expectedReply, priority)
	transaction.Start()
	return future
}

type PDUHeader interface {
	GetType() PDUType
}

type ConfirmedServiceRequestHeader struct {
	Flags              ConfServFlags
	MaxSegs            int
	MaxResp            int
	InvokeID           uint
	SequenceNumber     uint
	ProposedWindowSize uint
	ServiceChoice      bacnet.BACnetConfirmedServiceChoice
}

func (h *ConfirmedServiceRequestHeader) GetType() PDUType {
	return ConfirmedServiceRequest
}

func (h *ConfirmedServiceRequestHeader) Marshal() ([]byte, error) {
	typeFlag := uint8(ConfirmedServiceRequest<<4) | h.Flags.ToByte()
	segsResp := uint8((h.MaxSegs&0x7)<<4 | (h.MaxResp & 0xf)) //nolint:gosec
	var result []byte
	if h.Flags.SegmentedRequest {
		result = []byte{
			typeFlag, segsResp,
			uint8(h.InvokeID),           //nolint:gosec
			uint8(h.SequenceNumber),     //nolint:gosec
			uint8(h.ProposedWindowSize), //nolint:gosec
			uint8(h.ServiceChoice),      //nolint:gosec
		}
	} else {
		result = []byte{
			typeFlag, segsResp,
			uint8(h.InvokeID),      //nolint:gosec
			uint8(h.ServiceChoice), //nolint:gosec
		}
	}
	return result, nil
}

func (ae *ApplicationEntity) handleConfirmedServiceRequestPDU(indication *networklayer.NPDUIndication) error {
	if ae.ignoreRequests.Load() {
		logger.Trace("confirmed request from ", indication.Source, " ignored")
		return nil
	}
	if indication.Dest.Mac.IsBroadcast() || indication.Dest.Network == bacnet.BroadcastDNET {
		// Drop
		// TODO: Log?
		return nil
	}
	apdu := indication.Apdu
	var header ConfirmedServiceRequestHeader
	header.Flags.FromByte(apdu[0])
	if header.Flags.SegmentedRequest && len(apdu) < 6 {
		return fmt.Errorf("segmented Confirmed-Service-Request too short")
	} else if !header.Flags.SegmentedRequest && len(apdu) < 4 {
		return fmt.Errorf("Confirmed-Service-Request too short")
	}
	var serviceRequest []byte
	header.MaxSegs = int((apdu[1] & maxSegsMask) >> maxSegsShift)
	header.MaxResp = int(apdu[1] & maxRespMask)
	header.InvokeID = uint(apdu[2])
	if header.Flags.SegmentedRequest {
		header.SequenceNumber = uint(apdu[3])
		header.ProposedWindowSize = uint(apdu[4])
		header.ServiceChoice = bacnet.BACnetConfirmedServiceChoice(apdu[5])
		serviceRequest = apdu[6:]
	} else {
		header.SequenceNumber = 0
		header.ProposedWindowSize = 0
		header.ServiceChoice = bacnet.BACnetConfirmedServiceChoice(apdu[3])
		serviceRequest = apdu[4:]
	}
	transactionID := NewTransactionID(indication.Source, header.InvokeID)
	transaction := ae.getServerTransaction(&transactionID)
	if transaction != nil {
		// Follow-up segment of an in-progress segmented request: route to the existing
		// server transaction rather than creating a duplicate.
		event := &ServerNetworkTransactionEvent{
			indication:     indication,
			header:         &header,
			transaction:    transaction,
			serviceRequest: serviceRequest,
		}
		transaction.PushEvent(event)
		return nil
	}
	tr := NewServerTransaction(&transactionID)
	tr.applicationEntity = ae
	tr.serviceLayer = ae.serviceLayer
	tr.Source = indication.Source
	tr.Dest = indication.Dest

	// Find device from service to populate transaction timers
	device := ae.serviceLayer.GetDevice(header.ServiceChoice, serviceRequest)
	if device == nil {
		if sendErr := ae.SendErrorResponse(
			header.InvokeID, indication.Source,
			header.ServiceChoice,
			bacnet.ObjectError, bacnet.UnknownObject,
		); sendErr != nil {
			logger.Error("could not send error response: ", sendErr)
		}
		return nil
	}
	tr.Device = device

	deviceObject := device.DeviceObject()
	maxSegmentsAcceptedProp := deviceObject.GetProperty(bacnet.MaxSegmentsAccepted)
	if maxSegmentsAcceptedProp == nil {
		return fmt.Errorf("device object without max-segments-accepted property")
	}
	maxSegmentsAcceptedUnsigned, ok := maxSegmentsAcceptedProp.GetValue().(*encoding.Unsigned)
	if !ok {
		return fmt.Errorf("max-segments-accepted value is not an unsigned int")
	}
	tr.MaxSegmentsAccepted = uint(maxSegmentsAcceptedUnsigned.Value())

	apduTimeoutProp := deviceObject.GetProperty(bacnet.ApduTimeout)
	if apduTimeoutProp == nil {
		return fmt.Errorf("device object without apdu-timeout property")
	}
	apduTimeoutUnsigned, ok := apduTimeoutProp.GetValue().(*encoding.Unsigned)
	if !ok {
		return fmt.Errorf("apdu-timeout value is not an unsigned int")
	}
	tr.RequestTimer = NewTransactionTimer(
		serverReplyTimeout(time.Duration(apduTimeoutUnsigned.Value())*time.Millisecond), //nolint:gosec
		tr.OnRequestTimerFired,
	)

	apduSegmentTimeoutProp := deviceObject.GetProperty(bacnet.ApduSegmentTimeout)
	if apduSegmentTimeoutProp == nil {
		return fmt.Errorf("device object without apdu-segment-timeout property")
	}
	apduSegmentTimeoutUnsigned, ok := apduSegmentTimeoutProp.GetValue().(*encoding.Unsigned)
	if !ok {
		return fmt.Errorf("apdu-segment-timeout value is not an unsigned int")
	}
	tr.SegmentTimer = NewTransactionTimer(
		time.Duration(apduSegmentTimeoutUnsigned.Value()*4)*time.Millisecond, //nolint:gosec
		tr.OnSegmentTimerFired,
	)

	numberOfApduRetriesProp := deviceObject.GetProperty(bacnet.NumberOfApduRetries)
	if numberOfApduRetriesProp == nil {
		return fmt.Errorf("device object without number-of-apdu-retries property")
	}
	numberOfApduRetriesUnsigned, ok := numberOfApduRetriesProp.GetValue().(*encoding.Unsigned)
	if !ok {
		return fmt.Errorf("number-of-apdu-retries value is not an unsigned int")
	}
	tr.NumberOfApduRetries = uint(numberOfApduRetriesUnsigned.Value())

	ae.addServerTransaction(tr)
	tr.Start() // tr is in IDLE state and can start processing events
	event := &ServerNetworkTransactionEvent{
		indication:     indication,
		header:         &header,
		transaction:    tr,
		serviceRequest: serviceRequest,
	}
	tr.PushEvent(event)
	return nil
}

func (ae *ApplicationEntity) handleUnconfirmedServiceRequestPDU(indication *networklayer.NPDUIndication) error {
	apdu := indication.Apdu
	if len(apdu) < 2 {
		logger.Error("Unconfirmed-Service-Request-PDU too short (len: ", len(apdu), ")")
		return nil
	}
	if ae.serviceLayer == nil {
		logger.Error("no service layer configured, dropping unconfirmed request")
		return nil
	}
	serviceChoice := bacnet.BACnetUnconfirmedServiceChoice(apdu[1])
	apduIndication := &APDUIndication{
		Source:        indication.Source,
		ExpectedReply: indication.ExpectedReply,
		Data:          apdu[2:],
	}
	ae.serviceLayer.HandleUnconfServIndication(apduIndication, serviceChoice)
	return nil
}

func (ae *ApplicationEntity) RemoteDeviceCache() *objectmodel.RemoteDeviceCache {
	return ae.remoteDeviceCache
}

// SetRemoteDeviceCache replaces the remote device cache, so that several
// application entities (e.g. the virtual devices of a gateway) can share one.
// Call it before the entity handles any traffic.
func (ae *ApplicationEntity) SetRemoteDeviceCache(c *objectmodel.RemoteDeviceCache) {
	ae.remoteDeviceCache = c
}

// SendIAmRequest sends an unconfirmed IAm service request PDU. data is the pre-encoded IAmRequest payload.
func (ae *ApplicationEntity) SendIAmRequest(dest *bacnet.BACnetAddress, priority networklayer.NPDUPriority, data []byte) error {
	apdu := make([]byte, 0, 2+len(data))
	apdu = append(apdu, byte(UnconfirmedServiceRequest<<pduTypeShift))
	apdu = append(apdu, byte(bacnet.UnconfirmedServiceChoiceIAm))
	apdu = append(apdu, data...)
	return ae.networkEntity.NUnitDataRequest(dest, false, priority, apdu)
}

const (
	// defaultMaxApduLength is the safe fallback when the remote device's max APDU length is unknown.
	defaultMaxApduLength = 480

	// serverAbortMargin is the most by which the server's reply timeout is
	// shorter than APDU_Timeout.
	serverAbortMargin = 500 * time.Millisecond
	// defaultClientApduTimeout is the default timeout for client confirmed-service requests.
	defaultClientApduTimeout = 3 * time.Second

	// defaultClientSegmentTimeout is the default segment timer for client segmented transactions.
	defaultClientSegmentTimeout = 5 * time.Second
	// defaultClientApduRetries is the default number of times a request is
	// sent again when no answer comes.
	defaultClientApduRetries = 3

	complexAckUnsegHeaderLen = 3 // type+flags, invoke-id, service-ack-choice
	complexAckSegHeaderLen   = 5 // type+flags, invoke-id, seq-no, window-size, service-ack-choice
	confReqSegHeaderLen      = 6 // type+flags, maxsegs/maxresp, invoke-id, seq-no, window-size, service-choice
)

// DropConfServRequest ends the server transaction of a confirmed request
// the service layer does not answer, such as one received while
// communication is disabled by DeviceCommunicationControl. Nothing is sent:
// without it the request timer would abort the transaction.
func (ae *ApplicationEntity) DropConfServRequest(invokeID uint, source *bacnet.BACnetAddress) {
	transactionID := NewTransactionID(source, invokeID)
	tr := ae.getServerTransaction(&transactionID)
	if tr == nil || !tr.claimReply() {
		return
	}
	ae.removeServerTransaction(&transactionID)
}

// SendConfServResponse sends a confirmed-service response for an in-progress server transaction.
// data is the service-ack payload (empty for SimpleAck, non-empty for ComplexAck).
func (ae *ApplicationEntity) SendConfServResponse(
	invokeID uint,
	source *bacnet.BACnetAddress,
	serviceChoice bacnet.BACnetConfirmedServiceChoice,
	data []byte,
) error {
	transactionID := NewTransactionID(source, invokeID)
	tr := ae.getServerTransaction(&transactionID)
	if tr == nil {
		return fmt.Errorf("SendConfServResponse: no server transaction for invokeID=%d source=%s", invokeID, source)
	}
	if !tr.claimReply() {
		return fmt.Errorf("SendConfServResponse invokeID=%d source=%s: %w", invokeID, source, ErrReplyTimedOut)
	}
	logger.Tracef("send confirmed-service-response service=%v invokeID=%d to %s len=%d", serviceChoice, invokeID, source, len(data))
	tr.RequestTimer.Stop()

	maxApduLength := defaultMaxApduLength
	device := ae.remoteDeviceCache.Get(source)
	if device != nil && device.MaxAPDULength() > 0 {
		maxApduLength = int(device.MaxAPDULength())
	}

	if len(data) == 0 {
		// SimpleAck
		ack := SimpleAckHeader{
			InvokeID:      invokeID,
			ServiceChoice: int(serviceChoice),
		}
		ackBytes, err := ack.Marshal()
		if err != nil {
			return fmt.Errorf("SendConfServResponse: could not marshal SimpleAck: %w", err)
		}
		err = ae.networkEntity.NUnitDataRequest(source, false, networklayer.NormalPriority, ackBytes)
		ae.removeServerTransaction(&transactionID)
		return err
	}

	if complexAckUnsegHeaderLen+len(data) <= maxApduLength {
		// Unsegmented ComplexAck
		header := ComplexAckHeader{
			Flags:            ComplexAckFlags{SegmentedRequest: false},
			InvokeID:         invokeID,
			ServiceAckChoice: int(serviceChoice),
		}
		headerBytes, err := header.Marshal()
		if err != nil {
			return fmt.Errorf("SendConfServResponse: could not marshal ComplexAck header: %w", err)
		}
		pdu := append(headerBytes, data...)
		err = ae.networkEntity.NUnitDataRequest(source, false, networklayer.NormalPriority, pdu)
		ae.removeServerTransaction(&transactionID)
		return err
	}

	// Segmented ComplexAck
	tr.responsePdu = data
	tr.requestOffset = 0
	tr.maxPduLength = maxApduLength - complexAckSegHeaderLen
	tr.serviceChoice = serviceChoice
	tr.SentAllSegments = false
	tr.InitialSequenceNumber = 0
	tr.SegmentRetryCount = 0
	tr.ActualWindowSize = 1
	segState := &ServerTransactionSegmentedResponseState{transaction: tr}
	tr.state = segState
	segState.sendNextSegments()
	return nil
}

// SendErrorResponse sends a BACnet Error PDU in response to a confirmed-service request.
func (ae *ApplicationEntity) SendErrorResponse(
	invokeID uint,
	source *bacnet.BACnetAddress,
	serviceChoice bacnet.BACnetConfirmedServiceChoice,
	errClass bacnet.ErrorClass,
	errCode bacnet.ErrorCode,
) error {
	logger.Tracef("send error-response service=%v invokeID=%d to %s class=%v code=%v", serviceChoice, invokeID, source, errClass, errCode)
	return ae.SendErrorPayload(invokeID, source, serviceChoice, slices.Concat(
		encoding.MarshalEnumerated(uint32(errClass)),
		encoding.MarshalEnumerated(uint32(errCode)),
	))
}

// SendErrorPayload sends an Error PDU whose service-specific part is
// payload, for the services whose error is more than a class and a code
// (WritePropertyMultiple-Error, for example).
func (ae *ApplicationEntity) SendErrorPayload(
	invokeID uint,
	source *bacnet.BACnetAddress,
	serviceChoice bacnet.BACnetConfirmedServiceChoice,
	payload []byte,
) error {
	if err := ae.endServerTransaction(invokeID, source); err != nil {
		return fmt.Errorf("SendErrorResponse: %w", err)
	}
	// Error PDU: type|flags, invoke-id, service-choice, then the error.
	pdu := slices.Concat(
		[]byte{
			uint8(Error << 4),
			uint8(invokeID),      //nolint:gosec // invoke IDs are one octet
			uint8(serviceChoice), //nolint:gosec // service choices are < 256
		},
		payload,
	)
	return ae.networkEntity.NUnitDataRequest(source, false, networklayer.NormalPriority, pdu)
}

// SendRejectResponse rejects a confirmed-service request that is malformed
// or names a service this device does not execute (ASHRAE 135, 18.8).
func (ae *ApplicationEntity) SendRejectResponse(
	invokeID uint,
	source *bacnet.BACnetAddress,
	reason bacnet.RejectReason,
) error {
	logger.Tracef("send reject invokeID=%d to %s reason=%v", invokeID, source, reason)
	if err := ae.endServerTransaction(invokeID, source); err != nil {
		return fmt.Errorf("SendRejectResponse: %w", err)
	}
	pdu, _ := (&RejectHeader{InvokeID: uint8(invokeID), RejectReason: uint8(reason)}).Marshal() //nolint:gosec // invoke IDs are one octet
	return ae.networkEntity.NUnitDataRequest(source, false, networklayer.NormalPriority, pdu)
}

// endServerTransaction claims the reply of the server transaction for
// invokeID, if there is one, and removes it.
func (ae *ApplicationEntity) endServerTransaction(invokeID uint, source *bacnet.BACnetAddress) error {
	transactionID := NewTransactionID(source, invokeID)
	tr := ae.getServerTransaction(&transactionID)
	if tr == nil {
		return nil
	}
	if !tr.claimReply() {
		return fmt.Errorf("invokeID=%d source=%s: %w", invokeID, source, ErrReplyTimedOut)
	}
	tr.RequestTimer.Stop()
	ae.removeServerTransaction(&transactionID)
	return nil
}

// SendUnconfirmedService sends a generic unconfirmed service request PDU.
// data is the pre-encoded service payload.
func (ae *ApplicationEntity) SendUnconfirmedService(
	serviceChoice bacnet.BACnetUnconfirmedServiceChoice,
	dest *bacnet.BACnetAddress,
	priority networklayer.NPDUPriority,
	data []byte,
) error {
	apdu := make([]byte, 0, 2+len(data))
	apdu = append(apdu, byte(UnconfirmedServiceRequest<<pduTypeShift))
	apdu = append(apdu, byte(serviceChoice)) //nolint:gosec // service choices are < 256
	apdu = append(apdu, data...)
	return ae.networkEntity.NUnitDataRequest(dest, false, priority, apdu)
}

// SendWhoIsRequest sends an unconfirmed WhoIs service request PDU. data is the pre-encoded WhoIsRequest payload.
func (ae *ApplicationEntity) SendWhoIsRequest(dest *bacnet.BACnetAddress, priority networklayer.NPDUPriority, data []byte) error {
	apdu := make([]byte, 0, 2+len(data))
	apdu = append(apdu, byte(UnconfirmedServiceRequest<<pduTypeShift))
	apdu = append(apdu, byte(bacnet.UnconfirmedServiceChoiceWhoIs))
	apdu = append(apdu, data...)
	return ae.networkEntity.NUnitDataRequest(dest, false, priority, apdu)
}

type SimpleAckHeader struct {
	InvokeID      uint
	ServiceChoice int
}

func (h *SimpleAckHeader) GetType() PDUType {
	return SimpleAck
}

func (h *SimpleAckHeader) Marshal() ([]byte, error) {
	return []byte{
		uint8(SimpleAck << 4),
		uint8(h.InvokeID),      //nolint:gosec
		uint8(h.ServiceChoice), //nolint:gosec
	}, nil
}

func (ae *ApplicationEntity) handleSimpleAckPDU(indication *networklayer.NPDUIndication) error {
	apdu := indication.Apdu
	if len(apdu) < 3 {
		return fmt.Errorf("SimpleACK-PDU too short (len: %d)", len(apdu))
	}
	header := SimpleAckHeader{
		InvokeID:      uint(apdu[1]),
		ServiceChoice: int(apdu[2]),
	}

	transactionID := NewTransactionID(indication.Source, header.InvokeID)
	transaction := ae.getClientTransaction(&transactionID)
	if transaction == nil {
		// client state machine IDLE state UnexpectedPDU_Received
		// Drop message
		return nil
	}
	event := &ClientNetworkTransactionEvent{
		indication:  indication,
		header:      &header,
		transaction: transaction,
		payload:     nil,
	}
	transaction.PushEvent(event)
	return nil
}

type ComplexAckHeader struct {
	Flags              ComplexAckFlags
	InvokeID           uint
	SequenceNumber     uint
	ProposedWindowSize uint
	ServiceAckChoice   int // TODO: define a type and accepted values
}

func (h *ComplexAckHeader) GetType() PDUType {
	return ComplexAck
}

func (h *ComplexAckHeader) Marshal() ([]byte, error) {
	typeFlag := uint8(ComplexAck<<4) | h.Flags.ToByte()
	var result []byte
	if h.Flags.SegmentedRequest {
		result = []byte{
			typeFlag,
			uint8(h.InvokeID),           //nolint:gosec
			uint8(h.SequenceNumber),     //nolint:gosec
			uint8(h.ProposedWindowSize), //nolint:gosec
			uint8(h.ServiceAckChoice),   //nolint:gosec
		}
	} else {
		result = []byte{
			typeFlag,
			uint8(h.InvokeID),         //nolint:gosec
			uint8(h.ServiceAckChoice), //nolint:gosec
		}
	}
	return result, nil
}

func (ae *ApplicationEntity) handleComplexAckPDU(indication *networklayer.NPDUIndication) error {
	// TODO: check apdu length
	var serviceAck []byte
	apdu := indication.Apdu
	header := ComplexAckHeader{}
	header.Flags.FromByte(apdu[0])
	header.InvokeID = uint(apdu[1])
	if header.Flags.SegmentedRequest {
		header.SequenceNumber = uint(apdu[2])
		header.ProposedWindowSize = uint(apdu[3])
		header.ServiceAckChoice = int(apdu[4])
		serviceAck = apdu[5:]
	} else {
		header.ServiceAckChoice = int(apdu[2])
		serviceAck = apdu[3:]
	}
	transactionID := NewTransactionID(indication.Source, header.InvokeID)
	transaction := ae.getClientTransaction(&transactionID)
	if transaction == nil {
		// UnexpectedPDU_Received
		// Drop message
		return nil
	}
	event := &ClientNetworkTransactionEvent{
		indication:  indication,
		header:      &header,
		transaction: transaction,
		payload:     serviceAck,
	}
	transaction.PushEvent(event)
	return nil
}

type SegmentAckHeader struct {
	Flags            SegmentAckFlags
	InvokeID         uint
	SequenceNumber   uint
	ActualWindowSize uint
}

func (h *SegmentAckHeader) GetType() PDUType {
	return SegmentAck
}

func (h *SegmentAckHeader) Marshal() ([]byte, error) {
	typeFlag := uint8(SegmentAck<<4) | h.Flags.ToByte()
	result := []byte{
		typeFlag, uint8(h.InvokeID), uint8(h.SequenceNumber), uint8(h.ActualWindowSize), //nolint:gosec
	}
	return result, nil
}

func (ae *ApplicationEntity) handleSegmentAckPDU(indication *networklayer.NPDUIndication) error {
	apdu := indication.Apdu
	if len(apdu) != 4 {
		return fmt.Errorf("Segment-Ack-PDU too short")
	}
	header := SegmentAckHeader{}
	header.Flags.FromByte(apdu[0])
	header.InvokeID = uint(apdu[1])
	header.SequenceNumber = uint(apdu[2])
	header.ActualWindowSize = uint(apdu[3])
	transactionID := NewTransactionID(indication.Source, header.InvokeID)
	if header.Flags.SentByServer {
		transaction := ae.getClientTransaction(&transactionID)
		if transaction == nil {
			return nil
		}
		event := &ClientNetworkTransactionEvent{
			indication:  indication,
			header:      &header,
			transaction: transaction,
			payload:     nil,
		}
		transaction.PushEvent(event)
	} else {
		transaction := ae.getServerTransaction(&transactionID)
		if transaction == nil {
			// TODO log error and drop message
			return nil
		}
		event := &ServerNetworkTransactionEvent{
			indication:     indication,
			header:         &header,
			transaction:    transaction,
			serviceRequest: nil,
		}
		transaction.PushEvent(event)
	}
	return nil
}

type ErrorHeader struct {
	InvokeID    uint
	ErrorChoice int
}

func (h *ErrorHeader) GetType() PDUType {
	return Error
}

func (h *ErrorHeader) Marshal() ([]byte, error) {
	return []byte{uint8(Error << 4), uint8(h.InvokeID), uint8(h.ErrorChoice)}, nil //nolint:gosec
}

func (ae *ApplicationEntity) handleErrorPDU(indication *networklayer.NPDUIndication) error {
	apdu := indication.Apdu
	header := ErrorHeader{
		InvokeID:    uint(apdu[1]),
		ErrorChoice: int(apdu[2]),
	}
	errorData := apdu[3:]
	transactionID := NewTransactionID(indication.Source, header.InvokeID)
	transaction := ae.getClientTransaction(&transactionID)
	if transaction == nil {
		// client state machine IDLE state UnexpectedPDU_Received
		// Drop message
		return nil
	}

	event := &ClientNetworkTransactionEvent{
		indication:  indication,
		header:      &header,
		transaction: transaction,
		payload:     errorData,
	}
	transaction.PushEvent(event)
	return nil
}

type RejectHeader struct {
	InvokeID     uint8
	RejectReason uint8
}

func (h *RejectHeader) GetType() PDUType {
	return Reject
}

func (h *RejectHeader) Marshal() ([]byte, error) {
	return []byte{uint8(Reject << 4), h.InvokeID, h.RejectReason}, nil
}

func (ae *ApplicationEntity) handleRejectPDU(indication *networklayer.NPDUIndication) error {
	apdu := indication.Apdu
	if len(apdu) != 3 {
		return fmt.Errorf("wrong Reject-PDU size")
	}

	invokeID := uint(apdu[1])
	rejectReason := int(apdu[2])

	transactionID := NewTransactionID(indication.Source, invokeID)
	transaction := ae.getClientTransaction(&transactionID)
	if transaction == nil {
		// client state machine IDLE state UnexpectedPDU_Received
		// Drop message
		return nil
	}

	event := &ClientNetworkTransactionEvent{
		indication:  indication,
		header:      &RejectHeader{InvokeID: uint8(invokeID), RejectReason: uint8(rejectReason)}, //nolint:gosec
		transaction: transaction,
		payload:     nil,
	}
	transaction.PushEvent(event)

	return nil
}

type AbortHeader struct {
	SentByServer bool
	InvokeID     uint8
	AbortReason  uint8
}

func (h *AbortHeader) GetType() PDUType {
	return Abort
}

func (h *AbortHeader) Marshal() ([]byte, error) {
	var flags uint8 = 0
	if h.SentByServer {
		flags = 1
	}
	return []byte{uint8(Abort<<4) | flags, h.InvokeID, h.AbortReason}, nil
}

func (ae *ApplicationEntity) handleAbortPDU(indication *networklayer.NPDUIndication) error {
	apdu := indication.Apdu
	if len(apdu) != 3 {
		return fmt.Errorf("wrong Abort-PDU size")
	}

	sentByServer := (apdu[0] & srvMask) != 0
	invokeID := uint(apdu[1])
	reason := int(apdu[2])
	transactionID := NewTransactionID(indication.Source, invokeID)
	if sentByServer {
		transaction := ae.getClientTransaction(&transactionID)
		if transaction == nil {
			// client state machine IDLE state UnexpectedPDU_Received
			// Drop message
			return nil
		}
		event := &ClientNetworkTransactionEvent{
			indication: indication,
			header: &AbortHeader{
				SentByServer: sentByServer,
				InvokeID:     uint8(invokeID), //nolint:gosec
				AbortReason:  uint8(reason),   //nolint:gosec
			},
			transaction: transaction,
			payload:     nil,
		}
		transaction.PushEvent(event)
		return nil
	}
	transaction := ae.getServerTransaction(&transactionID)
	if transaction == nil {
		// TODO log error and drop message
		return nil
	}
	header := AbortHeader{
		AbortReason: uint8(reason), //nolint:gosec
	}
	event := &ServerNetworkTransactionEvent{
		indication:     indication,
		header:         &header,
		transaction:    transaction,
		serviceRequest: nil,
	}
	transaction.PushEvent(event)

	return nil
}

// serverReplyTimeout returns how long a service may take to reply before the
// server aborts the request with APPLICATION_EXCEEDED_REPLY_TIME (ASHRAE 135
// H.2.1.4): a tenth less than APDU_Timeout, and at most serverAbortMargin
// less. A client whose APDU_Timeout is the server's then gets the Abort
// before it times out and sends the request again, instead of both
// happening at the same moment.
func serverReplyTimeout(apduTimeout time.Duration) time.Duration {
	return apduTimeout - min(apduTimeout/10, serverAbortMargin)
}
