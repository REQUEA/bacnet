package servicelayer

import (
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/applicationlayer"
	"github.com/REQUEA/bacnet/internal/encoding"
	"github.com/REQUEA/bacnet/logger"
	"github.com/REQUEA/bacnet/networklayer"
)

// IHave is a received I-Have: device Device has an object, identified by
// Object and named ObjectName.
type IHave struct {
	Device     bacnet.BACnetObjectIdentifier
	Object     bacnet.BACnetObjectIdentifier
	ObjectName string
	// Source is the address of the device that sent the I-Have.
	Source *bacnet.BACnetAddress
}

// Unmarshal decodes the I-Have service request.
func (r *IHave) Unmarshal(buf []byte) ([]byte, error) {
	var dev, obj encoding.BACnetObjectIdentifier
	var name encoding.CharacterString
	remaining, err := dev.Unmarshal(buf)
	if err != nil {
		return remaining, fmt.Errorf("device identifier: %w", err)
	}
	if remaining, err = obj.Unmarshal(remaining); err != nil {
		return remaining, fmt.Errorf("object identifier: %w", err)
	}
	if remaining, err = name.Unmarshal(remaining); err != nil {
		return remaining, fmt.Errorf("object name: %w", err)
	}
	r.Device = rawObjectID(&dev)
	r.Object = rawObjectID(&obj)
	r.ObjectName = name.Value()
	return remaining, nil
}

func rawObjectID(id *encoding.BACnetObjectIdentifier) bacnet.BACnetObjectIdentifier {
	return bacnet.BACnetObjectIdentifier(uint32(id.ObjType())<<22 | id.Instance()&0x3fffff)
}

// NewWhoHasRequestByName returns a Who-Has asking for the object named name.
func NewWhoHasRequestByName(name string) *WhoHasRequest {
	return &WhoHasRequest{ObjectName: name}
}

// NewWhoHasRequestByID returns a Who-Has asking for an object by identifier.
func NewWhoHasRequestByID(t bacnet.ObjectType, instance uint32) *WhoHasRequest {
	id := &encoding.BACnetObjectIdentifier{}
	id.SetFromValues(uint16(t), instance)
	return &WhoHasRequest{ObjectID: id}
}

// InRange limits the request to the devices whose instance is within low
// and high, inclusive, and returns it.
func (r *WhoHasRequest) InRange(low, high uint32) *WhoHasRequest {
	r.HasRange, r.Low, r.High = true, low, high
	return r
}

// matches reports whether the I-Have answers the request.
func (r *WhoHasRequest) matches(ih *IHave) bool {
	if r.HasRange {
		if i := uint32(ih.Device) & 0x3fffff; i < r.Low || i > r.High {
			return false
		}
	}
	if r.ObjectID == nil {
		return ih.ObjectName == r.ObjectName
	}
	return ih.Object == rawObjectID(r.ObjectID)
}

// ihaveState holds what received I-Have are passed to.
type ihaveState struct {
	mu       sync.Mutex
	callback func(IHave)
	searches []*objectSearch
}

// objectSearch collects the I-Have answering a FindObject.
type objectSearch struct {
	req     *WhoHasRequest
	results []IHave
}

// SetIHaveCallback registers cb, called with each I-Have received, from the
// goroutine that handles incoming messages. Pass nil to remove it.
func (sh *ServiceHandler) SetIHaveCallback(cb func(IHave)) {
	sh.ihave.mu.Lock()
	defer sh.ihave.mu.Unlock()
	sh.ihave.callback = cb
}

// WhoHas broadcasts a Who-Has. The I-Have answers are passed to the
// callback set with SetIHaveCallback; FindObject also collects them.
func (sh *ServiceHandler) WhoHas(req *WhoHasRequest) error {
	if err := sh.mayInitiate(); err != nil {
		return err
	}
	data, err := req.Marshal()
	if err != nil {
		return fmt.Errorf("could not marshal Who-Has request: %w", err)
	}
	dest := &bacnet.BACnetAddress{Network: bacnet.BroadcastDNET}
	return sh.applicationEntity.SendUnconfirmedService(
		bacnet.UnconfirmedServiceChoiceWhoHas, dest, networklayer.NormalPriority, data,
	)
}

// FindObject broadcasts a Who-Has and returns the I-Have that answer it,
// received within timeout. Several devices can hold an object with the same
// name, so there can be more than one. It returns an empty slice, not an
// error, if no device answers.
func (sh *ServiceHandler) FindObject(req *WhoHasRequest, timeout time.Duration) ([]IHave, error) {
	search := &objectSearch{req: req}
	sh.ihave.mu.Lock()
	sh.ihave.searches = append(sh.ihave.searches, search)
	sh.ihave.mu.Unlock()
	defer func() {
		sh.ihave.mu.Lock()
		sh.ihave.searches = slices.DeleteFunc(sh.ihave.searches, func(s *objectSearch) bool { return s == search })
		sh.ihave.mu.Unlock()
	}()

	if err := sh.WhoHas(req); err != nil {
		return nil, err
	}
	time.Sleep(timeout)
	sh.ihave.mu.Lock()
	defer sh.ihave.mu.Unlock()
	return slices.Clone(search.results), nil
}

// IHaveService handles received I-Have: it passes them to the I-Have
// callback and to the running FindObject calls they answer.
type IHaveService struct {
	serviceHandler *ServiceHandler
}

func (s *IHaveService) HandleUnconfServIndication(indication *applicationlayer.APDUIndication) {
	var ih IHave
	if _, err := ih.Unmarshal(indication.Data); err != nil {
		logger.Error("could not unmarshal I-Have: ", err)
		return
	}
	ih.Source = indication.Source
	st := &s.serviceHandler.ihave
	st.mu.Lock()
	for _, search := range st.searches {
		if search.req.matches(&ih) {
			search.results = append(search.results, ih)
		}
	}
	cb := st.callback
	st.mu.Unlock()
	if cb != nil {
		cb(ih)
	}
}
