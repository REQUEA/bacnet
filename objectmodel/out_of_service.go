package objectmodel

import (
	"fmt"
	"sync"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
)

// While Out_Of_Service is TRUE, Present_Value and Reliability are decoupled
// from the physical input, and clients can write them to simulate fixed
// conditions (ASHRAE 135, Out_Of_Service of the input object types). The
// OUT_OF_SERVICE bit of Status_Flags follows Out_Of_Service.

// IsOutOfService returns the value of Out_Of_Service, false if the object
// has none.
func (o *ObjectBase) IsOutOfService() bool {
	p := o.GetProperty(bacnet.OutOfService)
	if p == nil {
		return false
	}
	b, ok := p.GetValue().(*encoding.Boolean)
	return ok && b.Value()
}

// SetOutOfService sets Out_Of_Service, as a client writing it would. It does
// nothing if the object has no writable Out_Of_Service property.
//
// Call CheckAndNotifyCOV(obj, bacnet.StatusFlags) on the service handler
// afterwards to notify COV subscribers.
func (o *ObjectBase) SetOutOfService(v bool) {
	if p := o.GetProperty(bacnet.OutOfService); p != nil {
		b := &encoding.Boolean{}
		b.SetValue(v)
		_ = p.SetValue(b)
	}
}

// outOfServiceProperty is the Out_Of_Service property of the input, output
// and value object types: changing it updates Status_Flags, and decouples
// an input's Present_Value and the object's Reliability.
type outOfServiceProperty struct {
	*BooleanProperty
	o *ObjectBase
}

func newOutOfServiceProperty(o *ObjectBase) *outOfServiceProperty {
	return &outOfServiceProperty{BooleanProperty: NewBooleanProperty(false, false), o: o}
}

func (p *outOfServiceProperty) SetValue(v any) error {
	if err := p.BooleanProperty.SetValue(v); err != nil {
		return err
	}
	p.o.outOfServiceChanged()
	return nil
}

func (p *outOfServiceProperty) UnmarshalValue(data []byte) error {
	if _, err := decodeValue[*encoding.Boolean](data); err != nil {
		return err
	}
	if err := p.BooleanProperty.UnmarshalValue(data); err != nil {
		return err
	}
	p.o.outOfServiceChanged()
	return nil
}

// outOfServiceChanged applies the current value of Out_Of_Service.
func (o *ObjectBase) outOfServiceChanged() {
	oos := o.IsOutOfService()
	o.SetStatusFlag(bacnet.StatusFlagOutOfService, oos)
	if pv, ok := o.GetProperty(bacnet.PresentValue).(*inputValue); ok {
		pv.setOutOfService(oos)
	}
	o.rel.mu.Lock()
	defer o.rel.mu.Unlock()
	if oos && !o.rel.outOfService {
		o.rel.simulated = o.rel.value() // starts from the value shown
	}
	o.rel.outOfService = oos
	o.applyReliability()
}

// inputValue is the Present_Value of an input object. The application, or a
// function-backed property, sets the value of the physical input (field).
// Clients cannot write it while the object is in service. While it is out of
// service, the object shows a local value, which clients can write, and
// changes of the physical input are not seen until it is back in service.
type inputValue struct {
	mu    sync.RWMutex
	field Property
	local Property // non-nil while out of service
	// newLocal returns a writable property holding v, with the checks of
	// the object type (a binary or multi-state value, for example).
	newLocal func(v any) Property
}

// localCopy returns the newLocal function of an inputValue holding values
// of type T, checked by check if it is not nil. Values of another data type
// are refused with PropertyError/InvalidDataType.
func localCopy[T encoding.Marshalable](check func(T) error) func(any) Property {
	if check == nil {
		check = func(T) error { return nil }
	}
	return func(v any) Property {
		t, ok := v.(T)
		if !ok {
			t = newEncodingValue[T]()
		}
		return newCheckedProperty(false, t, check)
	}
}

func newInputValue(field Property, newLocal func(any) Property) *inputValue {
	return &inputValue{field: field, newLocal: newLocal}
}

// shown returns the property whose value clients see.
func (p *inputValue) shown() Property {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.local != nil {
		return p.local
	}
	return p.field
}

func (p *inputValue) GetValue() any                 { return p.shown().GetValue() }
func (p *inputValue) MarshalValue() ([]byte, error) { return p.shown().MarshalValue() }

// SetValue sets the value of the physical input. While the object is out of
// service it is not shown.
func (p *inputValue) SetValue(v any) error {
	p.mu.RLock()
	field := p.field
	p.mu.RUnlock()
	return field.SetValue(v)
}

// IsWritable reports whether clients can write the value: only while the
// object is out of service.
func (p *inputValue) IsWritable() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.local != nil
}

func (p *inputValue) UnmarshalValue(data []byte) error {
	p.mu.RLock()
	local := p.local
	p.mu.RUnlock()
	if local == nil {
		return NewAccessError(bacnet.PropertyError, bacnet.WriteAccessDenied,
			fmt.Errorf("present value of an input in service"))
	}
	return local.UnmarshalValue(data)
}

// setField replaces the property holding the physical input's value.
func (p *inputValue) setField(f Property) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.field = f
}

// setOutOfService freezes the value shown when the object goes out of
// service, and shows the physical input again when it comes back.
func (p *inputValue) setOutOfService(oos bool) {
	if !oos {
		p.mu.Lock()
		p.local = nil
		p.mu.Unlock()
		return
	}
	p.mu.RLock()
	field, frozen := p.field, p.local != nil
	p.mu.RUnlock()
	if frozen {
		return
	}
	v := field.GetValue() // may call a getter: not under the lock
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.local == nil {
		p.local = p.newLocal(v)
	}
}

// reliabilityProperty is the Reliability property of the input, output and
// value object types. It shows ObjectBase.Reliability, and clients can write
// it while the object is out of service.
type reliabilityProperty struct {
	o *ObjectBase
}

func (p *reliabilityProperty) GetValue() any {
	return encoding.NewEnumerated(uint32(p.o.Reliability()))
}

func (p *reliabilityProperty) MarshalValue() ([]byte, error) {
	return encoding.MarshalEnumerated(uint32(p.o.Reliability())), nil
}

func (p *reliabilityProperty) IsWritable() bool { return p.o.IsOutOfService() }

// SetValue is refused: the application sets Reliability with
// ObjectBase.SetReliability.
func (p *reliabilityProperty) SetValue(any) error {
	return fmt.Errorf("set Reliability with SetReliability")
}

func (p *reliabilityProperty) UnmarshalValue(data []byte) error {
	v, err := decodeValue[*encoding.Enumerated](data)
	if err != nil {
		return err
	}
	p.o.rel.mu.Lock()
	defer p.o.rel.mu.Unlock()
	if !p.o.rel.outOfService {
		return NewAccessError(bacnet.PropertyError, bacnet.WriteAccessDenied,
			fmt.Errorf("reliability of an object in service"))
	}
	p.o.rel.simulated = bacnet.ReliabilityValue(v.Value())
	p.o.applyReliability()
	return nil
}
