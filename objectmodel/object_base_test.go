package objectmodel_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/objectmodel"
)

// meter is an object type defined outside the objectmodel package.
type meter struct {
	*objectmodel.ObjectBase
	reading uint64
}

func newMeter(instance uint32) *meter {
	m := &meter{ObjectBase: objectmodel.NewObjectBase(bacnet.Accumulator, instance, "Meter")}
	_ = m.SetProperty(bacnet.PresentValue, objectmodel.NewUnsignedFuncProperty(
		func() (uint64, error) { return m.reading, nil }, nil))
	_ = m.SetProperty(bacnet.Units, objectmodel.NewEnumeratedProperty(true, uint32(bacnet.KilowattHours)))
	m.SetCOVProperties(bacnet.PresentValue)
	return m
}

func newTestDevice(t *testing.T) (*objectmodel.ObjectDatabase, *objectmodel.Device) {
	t.Helper()
	dev := objectmodel.NewDevice(objectmodel.NewDeviceObject(
		bacnet.BACnetObjectIdentifier(uint32(bacnet.BacnetDevice)<<22|1),
		"Dev", bacnet.DeviceStatusOperational, "V", 1, "M", "1", "1",
		nil, nil, 1476, bacnet.SegmentationSupportNone, 3000, 3, 0, 1,
	))
	db := objectmodel.NewObjectDatabase(&objectmodel.RemoteDeviceCache{})
	if err := db.AddDevice(dev); err != nil {
		t.Fatal(err)
	}
	return db, dev
}

// propertyList decodes Property_List through the array interface.
func propertyList(t *testing.T, o objectmodel.Object) []bacnet.PropertyIdentifier {
	t.Helper()
	arr, ok := o.GetProperty(bacnet.PropertyList).(objectmodel.ArrayProperty)
	if !ok {
		t.Fatal("Property_List is not an array property")
	}
	var ids []bacnet.PropertyIdentifier
	for i := uint(1); ; i++ {
		elem, err := arr.GetAt(i)
		if err != nil {
			break
		}
		b, err := elem.MarshalPrimitive()
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, bacnet.PropertyIdentifier(decodeEnumerated(t, b)))
	}
	return ids
}

func decodeEnumerated(t *testing.T, b []byte) uint32 {
	t.Helper()
	if len(b) < 2 || b[0]>>4 != 9 {
		t.Fatalf("not an enumerated: % x", b)
	}
	var v uint32
	for _, x := range b[1:] {
		v = v<<8 | uint32(x)
	}
	return v
}

func TestObjectDefinedOutsidePackage(t *testing.T) {
	db, dev := newTestDevice(t)
	m := newMeter(3)
	m.reading = 1234

	if err := db.AddObject(dev, m); err != nil {
		t.Fatalf("AddObject: %v", err)
	}
	if m.GetOwner() != dev {
		t.Error("owner not set")
	}
	if db.GetObject(bacnet.Accumulator, 3) != objectmodel.Object(m) {
		t.Error("object not found in database")
	}
	b, err := m.GetProperty(bacnet.PresentValue).MarshalValue()
	if err != nil || len(b) != 3 || b[0] != 0x22 || b[1] != 0x04 || b[2] != 0xD2 {
		t.Errorf("Present_Value = % x, %v; want 22 04 d2", b, err)
	}
	if got := m.COVProperties(); !slices.Equal(got, []bacnet.PropertyIdentifier{bacnet.PresentValue}) {
		t.Errorf("COVProperties = %v", got)
	}
}

func TestObjectBaseProperties(t *testing.T) {
	m := newMeter(1)

	want := []bacnet.PropertyIdentifier{bacnet.ObjectIdentifier, bacnet.ObjectName, bacnet.ObjectTypeProp,
		bacnet.PresentValue, bacnet.Units, bacnet.PropertyList}
	slices.Sort(want)
	if got := m.AllPropertyIdentifiers(); !slices.Equal(got, want) {
		t.Errorf("AllPropertyIdentifiers = %v, want %v", got, want)
	}

	// Property_List leaves out the identification properties and itself, and
	// follows properties added later.
	wantList := make([]bacnet.PropertyIdentifier, 0, 3)
	wantList = append(wantList, bacnet.PresentValue, bacnet.Units)
	slices.Sort(wantList)
	if got := propertyList(t, m); !slices.Equal(got, wantList) {
		t.Errorf("Property_List = %v, want %v", got, wantList)
	}
	if err := m.SetProperty(bacnet.Description, objectmodel.NewCharacterStringProperty(false, "main meter")); err != nil {
		t.Fatal(err)
	}
	wantList = append(wantList, bacnet.Description)
	slices.Sort(wantList)
	if got := propertyList(t, m); !slices.Equal(got, wantList) {
		t.Errorf("Property_List after SetProperty = %v, want %v", got, wantList)
	}

	for _, id := range []bacnet.PropertyIdentifier{bacnet.ObjectIdentifier, bacnet.ObjectTypeProp, bacnet.PropertyList} {
		if err := m.SetProperty(id, objectmodel.NewUnsignedProperty(true, 0)); err == nil {
			t.Errorf("replacing %v accepted", id)
		}
	}
	if err := m.SetProperty(bacnet.Description, nil); err == nil {
		t.Error("nil property accepted")
	}
	if err := m.SetProperty(bacnet.ObjectName, objectmodel.NewCharacterStringProperty(false, "renamed")); err != nil {
		t.Errorf("renaming: %v", err)
	}
}

func TestBuiltInObjectsPropertyList(t *testing.T) {
	ai := objectmodel.NewAnalogInputObject(1, "Temp", bacnet.DegreesCelsius)
	want := []bacnet.PropertyIdentifier{bacnet.PresentValue, bacnet.StatusFlags, bacnet.EventState,
		bacnet.Reliability, bacnet.OutOfService, bacnet.Units, bacnet.CovIncrement}
	slices.Sort(want)
	if got := propertyList(t, ai); !slices.Equal(got, want) {
		t.Errorf("Analog Input Property_List = %v, want %v", got, want)
	}
}

func TestStatusFlagsSetAndClear(t *testing.T) {
	ai := objectmodel.NewAnalogInputObject(1, "Temp", bacnet.NoUnits)
	flags := func() []byte {
		b, err := ai.GetProperty(bacnet.StatusFlags).MarshalValue()
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	ai.SetStatusFlag(bacnet.StatusFlagFault, true)
	ai.SetStatusFlag(bacnet.StatusFlagOutOfService, true)
	withFault := flags()
	ai.SetStatusFlag(bacnet.StatusFlagFault, false)
	withoutFault := flags()
	if slices.Equal(withFault, withoutFault) {
		t.Errorf("clearing fault did not change Status_Flags (% x)", withFault)
	}
	ai.SetStatusFlag(bacnet.StatusFlagFault, true)
	if got := flags(); !slices.Equal(got, withFault) {
		t.Errorf("Status_Flags = % x, want % x", got, withFault)
	}
}

func TestFuncProperty(t *testing.T) {
	value := float32(20)
	var setCalls []float32
	setErr := error(nil)
	p := objectmodel.NewRealFuncProperty(
		func() (float32, error) { return value, nil },
		func(v float32) error { setCalls = append(setCalls, v); return setErr },
	)

	b, err := p.MarshalValue()
	if err != nil || !slices.Equal(b, []byte{0x44, 0x41, 0xA0, 0, 0}) {
		t.Errorf("MarshalValue = % x, %v", b, err)
	}
	value = 21.5
	if v, _ := p.Get(); v != 21.5 {
		t.Errorf("Get = %v: the getter must be called on every read", v)
	}

	// A write from a client goes to the setter.
	written, _ := objectmodel.NewRealProperty(false, 18).MarshalValue()
	if err := p.UnmarshalValue(written); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(setCalls, []float32{18}) {
		t.Errorf("setter calls = %v, want [18]", setCalls)
	}

	// A value of the wrong type is rejected before reaching the setter.
	wrong, _ := objectmodel.NewBooleanProperty(false, true).MarshalValue()
	err = p.UnmarshalValue(wrong)
	if class, code := objectmodel.ErrorClassAndCode(err, 0, 0); class != bacnet.PropertyError || code != bacnet.InvalidDataType {
		t.Errorf("wrong type: %v/%v (%v)", class, code, err)
	}
	if len(setCalls) != 1 {
		t.Errorf("setter called for a value of the wrong type")
	}

	// Setter errors: plain errors become DeviceError/OperationalProblem, an
	// AccessError is kept as is.
	setErr = errors.New("field device offline")
	err = p.UnmarshalValue(written)
	if class, code := objectmodel.ErrorClassAndCode(err, 0, 0); class != bacnet.DeviceError || code != bacnet.OperationalProblem {
		t.Errorf("plain setter error: %v/%v", class, code)
	}
	if !errors.Is(err, setErr) {
		t.Error("setter error not wrapped")
	}
	setErr = objectmodel.NewAccessError(bacnet.PropertyError, bacnet.ValueOutOfRange, nil)
	err = p.UnmarshalValue(written)
	if class, code := objectmodel.ErrorClassAndCode(err, 0, 0); class != bacnet.PropertyError || code != bacnet.ValueOutOfRange {
		t.Errorf("AccessError from setter: %v/%v", class, code)
	}

	// SetValue accepts the encoding type, as PropertyBase does, or a plain value.
	setErr = nil
	if err := p.SetValue(float32(5)); err != nil {
		t.Error(err)
	}
	if err := p.SetValue("x"); err == nil {
		t.Error("SetValue accepted a string")
	}
	if !p.IsWritable() {
		t.Error("property with setter is not writable")
	}
}

func TestFuncPropertyReadOnlyAndGetterError(t *testing.T) {
	getErr := objectmodel.NewAccessError(bacnet.CommunicationError, bacnet.Timeout, errors.New("no answer"))
	p := objectmodel.NewBooleanFuncProperty(func() (bool, error) { return true, getErr }, nil)

	if p.IsWritable() {
		t.Error("property without setter is writable")
	}
	written, _ := objectmodel.NewBooleanProperty(false, false).MarshalValue()
	err := p.UnmarshalValue(written)
	if class, code := objectmodel.ErrorClassAndCode(err, 0, 0); class != bacnet.PropertyError || code != bacnet.WriteAccessDenied {
		t.Errorf("write to read-only: %v/%v", class, code)
	}

	_, err = p.MarshalValue()
	if class, code := objectmodel.ErrorClassAndCode(err, 0, 0); class != bacnet.CommunicationError || code != bacnet.Timeout {
		t.Errorf("getter error: %v/%v", class, code)
	}
	if b, _ := p.GetValue().(interface{ Value() bool }); b == nil || b.Value() {
		t.Error("GetValue must return the zero value when the getter fails")
	}

	defer func() {
		if recover() == nil {
			t.Error("nil getter accepted")
		}
	}()
	objectmodel.NewRealFuncProperty(nil, nil)
}

// sensor is a custom object type with Status_Flags.
type sensor struct{ *objectmodel.ObjectBase }

func TestCustomObjectStatusFlags(t *testing.T) {
	s := sensor{objectmodel.NewObjectBase(bacnet.Accumulator, 1, "Sensor")}
	if err := s.SetProperty(bacnet.StatusFlags, objectmodel.NewStatusFlagsProperty()); err != nil {
		t.Fatal(err)
	}
	encoded := func() []byte {
		b, err := s.GetProperty(bacnet.StatusFlags).MarshalValue()
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	// BIT STRING of 4 bits, even with no flag set.
	if got := encoded(); !slices.Equal(got, []byte{0x82, 0x04, 0x00}) {
		t.Errorf("Status_Flags = % x, want 82 04 00", got)
	}
	s.SetStatusFlag(bacnet.StatusFlagFault, true)
	s.SetStatusFlag(bacnet.StatusFlagOutOfService, true)
	if got := encoded(); !slices.Equal(got, []byte{0x82, 0x04, 0x50}) {
		t.Errorf("Status_Flags = % x, want 82 04 50", got)
	}
	if !s.StatusFlag(bacnet.StatusFlagFault) || s.StatusFlag(bacnet.StatusFlagInAlarm) {
		t.Error("StatusFlag does not match the flags set")
	}
	s.SetStatusFlag(bacnet.StatusFlagFault, false)
	if got := encoded(); !slices.Equal(got, []byte{0x82, 0x04, 0x10}) {
		t.Errorf("Status_Flags = % x, want 82 04 10", got)
	}
	if p := s.GetProperty(bacnet.StatusFlags); p.IsWritable() {
		t.Error("Status_Flags writable by clients")
	}

	// Without a Status_Flags property, SetStatusFlag does nothing.
	m := newMeter(2)
	m.SetStatusFlag(bacnet.StatusFlagFault, true)
	if m.StatusFlag(bacnet.StatusFlagFault) || m.GetProperty(bacnet.StatusFlags) != nil {
		t.Error("SetStatusFlag on an object without Status_Flags")
	}
}

func TestDevicePropertyList(t *testing.T) {
	_, dev := newTestDevice(t)
	devObj := dev.DeviceObject()

	list := propertyList(t, devObj)
	for _, id := range []bacnet.PropertyIdentifier{bacnet.SystemStatus, bacnet.ObjectList,
		bacnet.ProtocolServicesSupported, bacnet.MaxApduLengthAccepted, bacnet.ApduSegmentTimeout} {
		if !slices.Contains(list, id) {
			t.Errorf("Property_List %v lacks %v", list, id)
		}
	}
	for _, id := range []bacnet.PropertyIdentifier{bacnet.ObjectIdentifier, bacnet.ObjectName,
		bacnet.ObjectTypeProp, bacnet.PropertyList, bacnet.Description} {
		if slices.Contains(list, id) {
			t.Errorf("Property_List %v contains %v", list, id)
		}
	}

	// An optional property added later is listed.
	if err := devObj.SetProperty(bacnet.Description, objectmodel.NewCharacterStringProperty(false, "d")); err != nil {
		t.Fatal(err)
	}
	if list := propertyList(t, devObj); !slices.Contains(list, bacnet.Description) {
		t.Errorf("Property_List %v lacks Description added with SetProperty", list)
	}
	if err := devObj.SetProperty(bacnet.PropertyList, objectmodel.NewUnsignedProperty(true, 0)); err == nil {
		t.Error("Property_List of the device object replaced")
	}
}

// Protocol_Services_Supported and Protocol_Object_Types_Supported have one bit
// per service or object type of the protocol revision, set or not.
func TestSupportedBitStringSizes(t *testing.T) {
	services, _ := objectmodel.NewServiceSupportedProperty(true,
		bacnet.ServicesSupportedReadProperty, bacnet.ServicesSupportedSubscribeCov).MarshalValue()
	// 50 bits: tag 8 with extended length 8, 6 unused bits, 7 octets.
	want := []byte{0x85, 0x08, 0x06, 0x04, 0x08, 0, 0, 0, 0, 0}
	if !slices.Equal(services, want) {
		t.Errorf("Protocol_Services_Supported = % x, want % x", services, want)
	}

	types, _ := objectmodel.NewObjectTypesSupportedProperty(true,
		bacnet.ObjectTypesSupportedDevice, bacnet.ObjectTypesSupportedAnalogInput).MarshalValue()
	// 65 bits: tag 8 with extended length 10, 7 unused bits, 9 octets;
	// Analog Input is bit 0, Device bit 8.
	want = []byte{0x85, 0x0A, 0x07, 0x80, 0x80, 0, 0, 0, 0, 0, 0, 0}
	if !slices.Equal(types, want) {
		t.Errorf("Protocol_Object_Types_Supported = % x, want % x", types, want)
	}
}
