# Object Model

The `objectmodel` package holds the BACnet objects a device exposes. The
service layer reads and writes them to answer ReadProperty,
ReadPropertyMultiple, WriteProperty, WritePropertyMultiple, ReadRange and
SubscribeCOV requests; your application updates them, or supplies their values
through functions.

```
ObjectDatabase                one per stack (one per virtual device in a gateway)
 └── Device                   a local BACnet device
      ├── DeviceObject        Device,<instance>: identification, protocol properties, Object_List
      └── Object …            AnalogInput,1, AnalogValue,1, your own types …
           └── Property …     Present_Value, Units, Status_Flags …
```

## Contents

- [Setting up a device](#setting-up-a-device)
- [Built-in object types](#built-in-object-types)
- [Updating values and COV](#updating-values-and-cov)
- [Properties](#properties)
- [Function-backed properties](#function-backed-properties)
- [Slow and sleeping field devices](#slow-and-sleeping-field-devices)
- [Commandable objects](#commandable-objects)
- [Errors returned to clients](#errors-returned-to-clients)
- [Defining your own object types](#defining-your-own-object-types)
- [Database_Revision](#database_revision)
- [Concurrency](#concurrency)
- [Limitations](#limitations)

## Setting up a device

A device is a `DeviceObject` wrapped in a `Device`, registered in an
`ObjectDatabase`. The service handler answers requests from that database.

```go
id := bacnet.BACnetObjectIdentifier(uint32(bacnet.BacnetDevice)<<22 | 1234)
device := objectmodel.NewDevice(objectmodel.NewDeviceObject(
    id,
    "Boiler room",                     // Object_Name
    bacnet.DeviceStatusOperational,    // System_Status
    "ACME", 999,                       // Vendor_Name, Vendor_Identifier
    "Controller", "1.0", "1.0",        // Model_Name, Firmware_Revision, Application_Software_Version
    []bacnet.BACnetServicesSupported{  // Protocol_Services_Supported
        bacnet.ServicesSupportedReadProperty,
        bacnet.ServicesSupportedWriteProperty,
        bacnet.ServicesSupportedReadPropertyMultiple,
        bacnet.ServicesSupportedSubscribeCov,
    },
    []bacnet.BACnetObjectTypesSupported{ // Protocol_Object_Types_Supported
        bacnet.ObjectTypesSupportedDevice,
        bacnet.ObjectTypesSupportedAnalogInput,
        bacnet.ObjectTypesSupportedAnalogValue,
    },
    1476, bacnet.SegmentationSupportBoth, // Max_APDU_Length_Accepted, Segmentation_Supported
    3000, 3,                              // APDU_Timeout (ms), Number_Of_APDU_Retries
    0,                                    // Database_Revision
    16,                                   // Max_Segments_Accepted
))

db := objectmodel.NewObjectDatabase(ae.RemoteDeviceCache())
if err := db.AddDevice(device); err != nil { ... }

temp := objectmodel.NewAnalogInputObject(1, "Supply temperature", bacnet.DegreesCelsius)
if err := db.AddObject(device, temp); err != nil { ... }

sh := servicelayer.NewServiceHandler(ae, db)
sh.RegisterCOVServices() // only if the device supports COV
```

- `AddObject` adds the object's identifier to the device's Object_List. It
  fails if an object with the same type and instance is already in the
  database.
- The supported services and object types are declared, not derived: list the
  ones your device actually provides. Both are encoded with one bit per
  service or object type of the protocol revision, as the standard requires.
- The device object is built on `ObjectBase` like any other object: add
  optional properties (Description, Location, ...) with
  `device.DeviceObject().SetProperty`, and they appear in its Property_List.
- With the `gateway` package, each virtual device has its own database: use
  `VirtualDevice.AddObject(obj)` instead of `db.AddObject`.

See `main/complex_device` for a complete BACnet/IP device.

## Built-in object types

| Constructor | Object type | Properties besides the identification ones |
|---|---|---|
| `NewAnalogInputObject(instance, name, units)` | Analog Input | Present_Value (REAL), Status_Flags, Event_State, Out_Of_Service, Units, COV_Increment |
| `NewAnalogValueObject(instance, name, units)` | Analog Value | Present_Value (REAL), Status_Flags, Event_State, Out_Of_Service, Units |
| `NewIntegerValueObject(instance, name, initial, units)` | Integer Value | Present_Value (INTEGER), Status_Flags, Event_State, Out_Of_Service, Units |
| `NewCharacterStringValueObject(instance, name, initial)` | CharacterString Value | Present_Value (CharacterString), Status_Flags, Event_State, Out_Of_Service |
| `NewRangeListObject(type, instance, name)` | any (e.g. Trend Log) | Log_Buffer, readable with ReadRange |
| `NewStructuredViewObject(instance, name, nodeType, subordinates...)` | Structured View | Node_Type, Subordinate_List, Subordinate_Annotations, Subordinate_Node_Types; Node_Subtype with `SetNodeSubtype` |
| `NewNetworkPortObject(instance, name, cfg)` | Network Port | Status_Flags, Reliability, Out_Of_Service, Network_Type, Protocol_Level, Changes_Pending, Network_Number, Network_Number_Quality, MAC_Address, APDU_Length, Link_Speed |

Every object has Object_Identifier, Object_Name, Object_Type and Property_List.
The value objects publish COV for Present_Value and Status_Flags.

Typed accessors:

| Method | Available on |
|---|---|
| `GetPresentValue()`, `SetPresentValue(v)` | all four value objects |
| `IsOutOfService()`, `SetOutOfService(b)` | Analog Input |
| `SetStatusFlag(flag, set)`, `StatusFlag(flag)` | every object with Status_Flags |
| `AppendItem(itemBytes)` | RangeList (application-tagged bytes) |
| `SetIPv4(address, mask, udpPort, mode)` | Network Port: adds BACnet_IP_Mode, IP_Address, IP_Subnet_Mask, BACnet_IP_UDP_Port |

`SetStatusFlag` takes `bacnet.StatusFlagInAlarm`, `StatusFlagFault`,
`StatusFlagOverridden` or `StatusFlagOutOfService`, and sets or clears that bit.
`StatusFlag` reports whether it is set.

A Structured View organizes objects in a hierarchy (ASHRAE 135, 12.29), for
example the points of a gateway's own device by equipment (H.2.3.1).
`SubordinateOf(obj, annotation)` references an object of the same device; a
`Subordinate` with a `Device` references one in another device, and a
Structured View as subordinate makes a deeper level. The application sets the
members with `SetSubordinates`; clients cannot change them.

```go
boiler, err := objectmodel.NewStructuredViewObject(1, "Boiler", bacnet.NodeTypeEquipment,
    objectmodel.SubordinateOf(flowTemp, "flow temperature"),
    objectmodel.SubordinateOf(pressure, "pressure"))
```

Network Port properties are read-only: the network configuration cannot be
changed through BACnet. The `gateway` package creates them for virtual devices
and for the router device.

Object names are unique within a device, the device object included.
`AddObject` refuses an object whose name is taken, and renaming an object to
a taken name fails with `objectmodel.ErrDuplicateName`; a client gets
PropertyError/DuplicateName. Objects not yet in a device can be named freely.

Adding an object to a device also marks its type in the device's
Protocol_Object_Types_Supported, so the types listed always cover the objects
present. `ObjectDatabase.RemoveObject(type, instance)` removes an object from
the database and from Object_List; the device object cannot be removed.

Any other property can be added or replaced with `SetProperty`:

```go
_ = temp.SetProperty(bacnet.Description, objectmodel.NewCharacterStringProperty(true, "Primary loop supply"))
```

## Updating values and COV

The application updates stored values with the typed setters. Subscribers are
not notified automatically: call `CheckAndNotifyCOV` after the change.

```go
temp.SetPresentValue(64.5)
sh.CheckAndNotifyCOV(temp, bacnet.PresentValue)

temp.SetStatusFlag(bacnet.StatusFlagFault, true)
sh.CheckAndNotifyCOV(temp, bacnet.StatusFlags)
```

- `CheckAndNotifyCOV` does nothing if the property is not one of the object's
  COV properties.
- For a REAL value, a subscription with a COV increment is notified only when
  the value has moved by at least that increment since its last notification.
- Writes from clients (WriteProperty, WritePropertyMultiple) call
  `CheckAndNotifyCOV` themselves.
- With a function-backed Present_Value, the stack cannot know that the value
  changed in the field: call `CheckAndNotifyCOV` when your field poller sees a
  new value.

## Properties

A property implements `objectmodel.Property`. Stored properties keep their
value in the object:

| Constructor | BACnet type |
|---|---|
| `NewRealProperty(readOnly, float32)` | REAL |
| `NewBooleanProperty(readOnly, bool)` | BOOLEAN |
| `NewUnsignedProperty(readOnly, uint)` | Unsigned |
| `NewUnsigned16Property(readOnly, uint16)` | Unsigned16 |
| `NewIntegerProperty(readOnly, int32)` | INTEGER |
| `NewEnumeratedProperty(readOnly, uint32)` | ENUMERATED |
| `NewCharacterStringProperty(readOnly, string)` | CharacterString |
| `NewObjectIdentifierProperty(readOnly, type, instance)` | BACnetObjectIdentifier |
| `NewStatusFlagsProperty()` | BACnetStatusFlags (BIT STRING of 4 bits), read-only |

`readOnly` applies to clients: a WriteProperty on a read-only property is
rejected with `property/write-access-denied`. The application can still update
the value.

A write from a client is decoded as the property's type; a value of another
type is rejected with `property/invalid-data-type`.

The encoding types (`Real`, `Boolean`, ...) are in an internal package, so
outside this module `GetValue()` cannot be type-asserted to them. Use the
typed accessors of the built-in objects, or function-backed properties, which
take and return plain Go values.

## Function-backed properties

A function-backed property keeps no value: every read calls the getter and
every write calls the setter. Use it when the value lives elsewhere, typically
in a field device behind a gateway.

```go
sp := objectmodel.NewAnalogValueObject(1, "Room setpoint", bacnet.DegreesCelsius)
err := sp.SetProperty(bacnet.PresentValue, objectmodel.NewRealFuncProperty(
    func() (float32, error) {
        return field.ReadSetpoint()
    },
    func(v float32) error {
        if v < 5 || v > 30 {
            return objectmodel.NewAccessError(bacnet.PropertyError, bacnet.ValueOutOfRange, nil)
        }
        return field.WriteSetpoint(v)
    },
))
```

| Constructor | Go type | BACnet type |
|---|---|---|
| `NewRealFuncProperty(get, set)` | `float32` | REAL |
| `NewBooleanFuncProperty(get, set)` | `bool` | BOOLEAN |
| `NewUnsignedFuncProperty(get, set)` | `uint64` | Unsigned |
| `NewIntegerFuncProperty(get, set)` | `int32` | INTEGER |
| `NewEnumeratedFuncProperty(get, set)` | `uint32` | ENUMERATED (e.g. binary Present_Value) |
| `NewCharacterStringFuncProperty(get, set)` | `string` | CharacterString |

- The getter is required; pass `nil` as the setter for a read-only property.
- A value of the wrong BACnet type is rejected before the setter is called.
- `Get()` and `Set(v)` call the functions directly, for use from your own code.
- Getters and setters run on the service handler goroutines, one per request,
  possibly several at once: they must be safe for concurrent use.
- They must return within the client's APDU timeout, typically 3 to 10
  seconds. When the field network is slow (LoRaWAN, a busy Modbus RTU bus),
  return a cached value refreshed by a poller rather than querying the field
  device on each read.

The setpoint in `main/virtual_gateway` is a complete example.

## Slow and sleeping field devices

A field device that sleeps, or that takes longer than the client's APDU
timeout to accept a write, cannot be written through while the client
waits. ASHRAE 135 H.2.1.1 and H.2.1.5 let a gateway acknowledge the write
first and return the written value to later reads:

```go
sp := objectmodel.NewAnalogValueObject(1, "Setpoint", bacnet.DegreesCelsius)
_ = sp.SetProperty(bacnet.PresentValue,
    objectmodel.NewRealFuncProperty(field.CachedSetpoint, field.WriteSetpoint).
        WithWriteBehind(func() { field.MarkWritePending() }))

// When the field device wakes up:
err := vd.Device().FlushWrites()
```

- A client write succeeds at once and the value is kept as pending; the
  setter is not called. A newer write replaces it.
- Reads return the pending value, without calling the getter.
- The callback given to `WithWriteBehind` runs after each write kept, before
  the client gets its answer: it must not block. For a slow device that is
  always awake, it can start `go p.Flush()`.
- `Flush` (one property) and `Device.FlushWrites` (all the properties of a
  device) call the setter with the pending value. If the field device cannot
  be reached, the value stays pending for the next flush, and Reliability
  becomes COMMUNICATION_FAILURE. If the setter refuses the value with an
  `AccessError`, the value is dropped and reads return the getter's value
  again: send the COV notifications yourself.
- `Set` and `SetValue`, called by the application, still call the setter at
  once.
- For a sleeping device, the getter returns the values the device last
  reported, so that reads never wait for it (H.2.1.5).

The Present_Value of commandable objects (outputs, and values created with
`NewCommandable...`) needs none of this: a write changes the priority array
at once, and `OnPresentValueChange` tells the application, which commands
the field device when it can.

## Commandable objects

The outputs (Analog, Binary and Multi-state Output) are always commandable,
and the values (Analog, Binary, Multi-state, Integer and Positive Integer
Value) are commandable when created with `NewCommandable...`. They have a
Priority_Array, a Relinquish_Default and a Current_Command_Priority
(clause 19.2).

```go
valve := objectmodel.NewAnalogOutputObject(1, "Valve", bacnet.Percent, 0)
_ = valve.SetPresentValueLimits(0, 100)           // Min_Pres_Value, Max_Pres_Value
valve.SetWriteCheck(func(w objectmodel.ClientWrite) error {
    if !pilotingEnabled() {
        return objectmodel.NewAccessError(bacnet.PropertyError, bacnet.WriteAccessDenied, nil)
    }
    return nil
})
valve.OnPresentValueChange(func() { field.SetValve(valve.GetPresentValue()) })
```

- WriteProperty and WritePropertyMultiple command Present_Value at the
  request's priority, 16 if it has none. A NULL relinquishes that priority.
  Priority 6 is refused with WriteAccessDenied.
- `Command(v, priority)` and `Relinquish(priority)` command the object from
  the application. `SetPresentValue` commands at priority 16.
- `OnPresentValueChange` is called when the effective Present_Value changes:
  a command at the highest active priority, a relinquish, or a new
  Relinquish_Default. A command below the active priority does not call it. It
  runs on the goroutine that made the change, without locks held.
- `SetWriteCheck` registers a check of the writes of clients, Present_Value
  and Relinquish_Default, before anything changes. The `ClientWrite` it gets
  gives the property, the priority (0 for Relinquish_Default) and whether the
  write is a relinquish. An error refuses the write: the client gets the
  class and code of an `*AccessError`, and WriteAccessDenied for any other
  error. Application calls are not checked. The priority is checked first, so
  a write at priority 6 or out of 1..16 never reaches the check.
- `SetPresentValueLimits(lo, hi)` (Analog Output, commandable Analog Value)
  adds Min_Pres_Value and Max_Pres_Value, read-only for clients. A value out
  of range, NaN included, is refused with ValueOutOfRange, whether a client or
  the application commands it, and Relinquish_Default must be in range too. It
  fails, changing nothing, if Relinquish_Default or a commanded value is out
  of the new range.
- `PrioritySlots()` returns the 16 slots, nil where a priority is not
  commanded. `RelinquishDefault()` and `SetRelinquishDefault(v)` read and set
  Relinquish_Default. With `Command`, they let the application keep the
  priority array across restarts: restore the slots before registering
  `OnPresentValueChange`, so that the restore calls nothing.
- On the values, these methods return `ErrNotCommandable` when the object is
  not commandable.

## Errors returned to clients

The getter or setter of a function-backed property can return an
`*objectmodel.AccessError` to choose the error class and code sent to the
client. Wrapped errors are found with `errors.As`, so
`fmt.Errorf("...: %w", accessErr)` works too.

```go
return objectmodel.NewAccessError(bacnet.PropertyError, bacnet.ValueOutOfRange, err)
```

| Situation | Error sent |
|---|---|
| Object not found | `object/unknown-object` |
| Property not found | `property/unknown-property` |
| Write to a read-only property | `property/write-access-denied` |
| Written value of the wrong type | `property/invalid-data-type` |
| Getter or setter returns an `*AccessError` | its class and code |
| Getter or setter returns another error | `device/operational-problem`; on a virtual device, no answer |

Common choices for a gateway:

| Case | Class / code |
|---|---|
| Value outside the accepted range | `PropertyError` / `ValueOutOfRange` |
| Field device does not answer | a plain error, not an `AccessError` (see below) |
| Field device answers with an error | `DeviceError` / `OperationalProblem` |
| Value cannot be written in the current state | `PropertyError` / `WriteAccessDenied` |

In ReadPropertyMultiple, a getter error is reported for that property only;
the other properties of the request are still returned.

An error other than an `AccessError` means that the field device could not be
reached (`objectmodel.IsCommunicationFailure` is true for the error sent): the
object's Reliability becomes COMMUNICATION_FAILURE, and reads return the last
value read, or the initial value set with `WithInitialValue` if there is
none yet. A virtual device of the `gateway` package does not answer a
request that fails that way, ReadPropertyMultiple included, as ASHRAE 135
H.2.2.1 requires: to the client, the device looks offline. An `AccessError`
is the application's answer and is always sent.

Objects of the gateway's router device are a different case (H.2.3.2): they
must answer with a value even when the field device is offline. Give their
function-backed properties an initial value:

```go
_ = ai.SetProperty(bacnet.PresentValue,
    objectmodel.NewRealFuncProperty(field.ReadTemperature, nil).WithInitialValue(0))
```

## Defining your own object types

Embed `*objectmodel.ObjectBase` in a struct. This works in any package, and
the result can be added to a database like a built-in object.

```go
type Meter struct {
    *objectmodel.ObjectBase
}

func NewMeter(instance uint32, name string, read func() (uint64, error)) *Meter {
    m := &Meter{objectmodel.NewObjectBase(bacnet.Accumulator, instance, name)}
    _ = m.SetProperty(bacnet.PresentValue, objectmodel.NewUnsignedFuncProperty(read, nil))
    _ = m.SetProperty(bacnet.Units, objectmodel.NewEnumeratedProperty(true, uint32(bacnet.KilowattHours)))
    _ = m.SetProperty(bacnet.StatusFlags, objectmodel.NewStatusFlagsProperty())
    m.SetCOVProperties(bacnet.PresentValue, bacnet.StatusFlags)
    return m
}

// When the meter stops answering:
m.SetStatusFlag(bacnet.StatusFlagFault, true)
sh.CheckAndNotifyCOV(m, bacnet.StatusFlags)
```

`ObjectBase` provides:

- Object_Identifier, Object_Name and Object_Type, set by `NewObjectBase`;
- Property_List, computed on each read from the properties present. It leaves
  out Object_Identifier, Object_Name, Object_Type and Property_List itself, as
  the standard requires;
- `SetProperty(id, p)`, which adds or replaces a property. Object_Identifier,
  Object_Type and Property_List cannot be replaced; Object_Name can;
- `GetProperty(id)` and `AllPropertyIdentifiers()`, used by the service layer;
- `SetCOVProperties(ids...)` and `COVProperties()`: the properties that
  trigger COV notifications. An object with none does not support COV;
- `SetStatusFlag(flag, set)` and `StatusFlag(flag)`, for an object whose
  Status_Flags property was created with `NewStatusFlagsProperty()`. Without
  one, `SetStatusFlag` does nothing and `StatusFlag` returns false.

The required properties of the object type you implement (ASHRAE 135,
clause 12) are your responsibility.

Add typed accessors to your type as the built-in objects do, so the rest of
your application does not handle properties directly.

## Database_Revision

Database_Revision starts at the value passed to `NewDeviceObject`. Once
`Device.EnableDatabaseRevisionTracking()` has been called, it increases by one
for each change of the device's database:

- an object added with `AddObject` or removed with `RemoveObject`;
- a change of any Object_Name, the device's included, whether made by the
  application or written by a client.

Changes made before tracking is enabled are the device's initial database and
are not counted. Enable it once the device is set up and in service; the
`gateway` package does it when a device sends its I-Am.

Clients compare Database_Revision with the value they saw before to decide
whether to read the device again, so it must never go back, not even across a
restart. The stack does not store it: save it from a handler, and create the
device with the saved value next time, plus one if its configuration changed
while it was stopped.

```go
dev.SetDatabaseRevisionHandler(func(revision uint64) {
    saveRevision(instance, revision) // calls may overlap: keep the largest
})
```

The handler is called without any object model lock held. An Object_Name
replaced with a function-backed property is not tracked.

## Concurrency

Each incoming request is handled on its own goroutine, so service handlers
and the application can access the same object at the same time.

- Objects and stored properties are safe for concurrent use. A write replaces
  the stored value; it never modifies it in place, so a value already returned
  by `GetValue` stays unchanged.
- A typed setter such as `SetPresentValue` followed by `CheckAndNotifyCOV`
  may be called from any goroutine.
- Getters and setters of function-backed properties must be safe for
  concurrent use (see above).
- Devices and objects can be added while the stack is running
  (`ObjectDatabase.AddDevice`, `AddObject`, `VirtualDevice.AddObject`). A
  client reading Object_List at the same time sees the list either before or
  after the addition.
- `DeviceObject.SetProperty` is safe for concurrent use.

## Limitations

- WriteProperty ignores the priority, and objects have no Priority_Array or
  Relinquish_Default: the last write wins.
- WritePropertyMultiple applies its writes one by one and stops at the first
  failure; the writes made before it are not undone.
- The Present_Value of an Analog Input can be written even when
  Out_Of_Service is false.
- `RangeListObject.AppendItem` is not synchronized with ReadRange requests.
- Array properties (other than reading Object_List and Property_List) and
  list properties cannot be written by clients.
- Bit string properties other than Status_Flags, and array properties, cannot
  be created outside this module, because their encoding types are internal.
