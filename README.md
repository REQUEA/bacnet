# BACnet

[![Go Reference](https://pkg.go.dev/badge/github.com/REQUEA/bacnet.svg)](https://pkg.go.dev/github.com/REQUEA/bacnet)

Pure Go BACnet/IP and BACnet/SC (Secure Connect) implementation with minimal dependencies.

# Status
This library is still experimental. No API compatibility promise is made.

# Features

### Confirmed Services
- [x] ReadProperty
- [x] WriteProperty
- [x] ReadPropertyMultiple
- [x] WritePropertyMultiple (atomic, all-or-nothing)
- [x] ReadRange (ByPosition, BySequenceNumber, ByTime)
- [x] SubscribeCOV / SubscribeCOVProperty
- [x] ConfirmedCOVNotification

### Unconfirmed Services
- [x] WhoIs / IAm (device discovery)
- [x] UnconfirmedCOVNotification

### Protocol Features
- [x] Segmentation (request and response, with windowing and retransmission)
- [x] APDU attribute consistency checks (BACnet 135-2024 Clause 13)
- [x] Change-of-Value (COV) subscriptions with configurable increment and expiry
- [x] Multi-network routing (NPDU forwarding across subnets)
- [x] BACnet/SC (Secure Connect) over WebSocket with optional TLS
- [x] BACnet/SC Hub Function (broadcast/unicast forwarding per ASHRAE 135 Annex AB.5.3)
- [x] BACnet/SC Node Switch (hub-connected and direct peer topologies)
- [x] BACnet/SC gateway bridging BACnet/IP and BACnet/SC networks
- [x] Virtual networks and virtual devices behind a router (ASHRAE 135 Annex H)

# Architecture

Layered stack from bottom to top:

| Layer | Package | Description |
|-------|---------|-------------|
| Gateway | `gateway/` | Virtual networks and virtual devices behind a router (Annex H) |
| Link | `linklayer/` | BACnet/IP (UDP), BACnet/SC (WebSocket) and in-memory virtual transports |
| Network | `networklayer/` | NPDU routing, multi-network forwarding |
| Application | `applicationlayer/` | APDU state machines, segmentation, transaction management |
| Service | `servicelayer/` | Service handlers and high-level client API |
| Object Model | `objectmodel/` | Device and object type definitions with self-marshaling properties |
| Encoding | `internal/encoding/` | BACnet TLV encoding for all primitive and complex types |

# Virtual Networks (Annex H)

The `gateway` package presents devices that exist only inside your process
(for example, field devices read over Modbus or LoRaWAN) as ordinary BACnet
devices on a network behind a router. BACnet clients discover and talk to
them exactly as they would to physical devices on a remote network.

Each virtual network is an in-memory datalink attached to the router as one
more port. Each virtual device is a complete, independent stack on that
datalink, so devices can use the same object identifiers (every device can
have its own `AnalogInput,1`) and keep their own transactions. The router's
other ports can use any datalink (BACnet/IP, BACnet/SC).

```go
// Router with its physical network(s), wired as usual.
router := networklayer.NewRouterNetworkEntity()
if err := router.AddPort(ipNetworkPort); err != nil { ... }

gw := gateway.New(router)
vnet, err := gw.AddVirtualNetwork(gateway.VirtualNetworkConfig{
    PortID:  2,    // router port ID, unique, 1 to 255
    Network: 1001, // network number, unique on the internetwork
})

vd, err := vnet.AddDevice(gateway.VirtualDeviceConfig{
    Device:    device,  // *objectmodel.Device with its device object
    EnableCOV: true,
})
ai := objectmodel.NewAnalogInputObject(1, "Energy", bacnet.KilowattHours)
err = vd.AddObject(ai)

// Optional: a device for the router itself, reachable on every port.
// Must be set before Start.
rd, err := gw.SetRouterDevice(routerDevice)

// Optional: check that no other router or device on the internetwork uses
// the virtual networks' numbers or the devices' instances (Start then fails
// with ErrNetworkInUse or ErrInstanceInUse).
gw.SetProbe(2 * time.Second)

err = gw.Start() // starts the router and sends I-Am for every device

// Later, when the field value changes:
ai.SetPresentValue(v)
vd.Services().CheckAndNotifyCOV(ai, bacnet.PresentValue)
```

- Virtual networks and devices can be added and removed before or after
  `Start`. A network added later is announced by the router with
  I-Am-Router-To-Network; a device added later sends its I-Am immediately.
- Device instances must be unique across all the virtual networks of a gateway.
- To shut a gateway down, or rebuild it after a configuration change, call
  `router.Stop()`, which ends the routing goroutine, then
  `gw.RemoveVirtualNetwork` for each virtual network, then stop the datalinks
  of the physical ports.
- A device's virtual MAC defaults to its device instance on 3 octets
  (`VirtualNetworkConfig.MACLength`), so device 2001 is at `1001/0007D1`.
  Set `VirtualDeviceConfig.MAC` to choose it yourself.
- `vd.Services()` is the device's own service handler: use it for COV, or to
  act as a client on behalf of the device.
- Each virtual device gets a Network_Port object (instance 1) describing its
  virtual network, unless it already has one.
- The router device has one Network_Port object per router port, whose
  instance is the port ID; BACnet/IP ports also get their IP properties. They
  follow the virtual networks as they are added and removed. After adding or
  removing other ports directly on the router, call `rd.UpdateNetworkPorts()`.
- The router and the virtual devices answer What-Is-Network-Number with
  Network-Number-Is.
- When a router rejects a request with Reject-Message-To-Network (no route,
  router busy, ...), the requests waiting for an answer from that network
  fail at once with `applicationlayer.ResponseNetworkReject` instead of
  waiting for their timeout.
- A device's Database_Revision increases when objects are added or removed,
  or renamed, once the device is in service. Save it with
  `Device.SetDatabaseRevisionHandler` (see the
  [object model documentation](docs/object-model.md#database_revision)).
- When the application finds that the non-BACnet device behind a virtual
  device is offline, it calls `vd.SetOnline(false)`: the device then answers
  nothing, not even with an error, and sends no I-Am or I-Have (ASHRAE 135
  H.2.2.1). `vd.SetOnline(true)` puts it back and sends its I-Am.
  `VirtualDeviceConfig.Offline` adds a device offline, for one not reached yet.
- `gw.SetAnnounceInterval(d)` spaces out the I-Am and I-Have of the
  gateway's devices, at `Start` and in answer to a global Who-Is or Who-Has,
  one every `d`, so that a gateway of many devices does not flood the
  network (ASHRAE 135 H.2.2.2). The default, 0, sends them at once.
- For a non-BACnet device that reports on a schedule, such as one that
  sleeps, `vd.SetReportTimeout(d)` takes the virtual device offline when it
  goes `d` without a report; call `vd.Reported()` on each report, which also
  brings an offline device back (ASHRAE 135 H.2.1.5).
- Clients must use a **global** (or directed) Who-Is to discover virtual
  devices. A local broadcast Who-Is on the BACnet/IP network is, correctly,
  not forwarded by the router to the virtual network.

## Live values and custom object types

A property can be backed by functions instead of a stored value, so reads and
writes from BACnet clients go straight to the field device:

```go
sp := objectmodel.NewAnalogValueObject(1, "Setpoint", bacnet.DegreesCelsius)
err := sp.SetProperty(bacnet.PresentValue, objectmodel.NewRealFuncProperty(
    func() (float32, error) { return field.ReadSetpoint() },
    func(v float32) error  { return field.WriteSetpoint(v) }, // nil for read-only
))
```

- Constructors exist for REAL, BOOLEAN, Unsigned, ENUMERATED, INTEGER and
  CharacterString values.
- Getters and setters run on the service handler goroutines, possibly
  concurrently, and must return within the client's APDU timeout. For a slow
  field network, return a cached value refreshed elsewhere.
- An error from a getter or setter means that the field device could not be
  reached: it sets the object's Reliability to COMMUNICATION_FAILURE and is
  reported to the client as `device/operational-problem`, except by a virtual
  device, which does not answer (ASHRAE 135 H.2.2.1). Reads return the last
  value read meanwhile, or the initial value set with
  `.WithInitialValue(v)` if the getter never succeeded: the objects of the
  router device must do so, as they must answer with a value (H.2.3.2). Return an `*objectmodel.AccessError` to choose
  the error class and code, e.g.
  `objectmodel.NewAccessError(bacnet.PropertyError, bacnet.ValueOutOfRange, err)`.
- A value of the wrong data type is rejected with `property/invalid-data-type`
  before the setter is called.
- For a field device that sleeps or is slow to accept writes,
  `.WithWriteBehind(onPending)` acknowledges client writes at once and keeps
  them until `Flush` or `Device.FlushWrites` passes them to the setter, when
  the device can take them (ASHRAE 135 H.2.1.1, H.2.1.5). See
  [slow and sleeping field devices](docs/object-model.md#slow-and-sleeping-field-devices).
- A commandable object (an output, or a value created with
  `NewCommandable...`) tells the application of each change of its effective
  Present_Value with `OnPresentValueChange`. `SetWriteCheck` lets the
  application refuse the writes of clients, `SetPresentValueLimits` bounds an
  analog one, and `PrioritySlots` / `SetRelinquishDefault` let it save and
  restore the priority array. See
  [commandable objects](docs/object-model.md#commandable-objects).

To define an object type of your own, embed `*objectmodel.ObjectBase`:

```go
type Meter struct{ *objectmodel.ObjectBase }

func NewMeter(instance uint32, name string, read func() (uint64, error)) *Meter {
    m := &Meter{objectmodel.NewObjectBase(bacnet.Accumulator, instance, name)}
    _ = m.SetProperty(bacnet.PresentValue, objectmodel.NewUnsignedFuncProperty(read, nil))
    _ = m.SetProperty(bacnet.Units, objectmodel.NewEnumeratedProperty(true, uint32(bacnet.KilowattHours)))
    m.SetCOVProperties(bacnet.PresentValue)
    return m
}
```

`ObjectBase` provides Object_Identifier, Object_Name and Object_Type, computes
Property_List from the properties present, and is safe for concurrent use.

## Trend logs

A Trend Log keeps a history of a property of another object of the device,
which clients read with ReadRange:

```go
trend, err := objectmodel.NewTrendLog(1, "Temperature log", objectmodel.TrendLogConfig{
    BufferSize:  1000,
    LoggingType: bacnet.LoggingCOV, // or LoggingPolled with LogInterval, then trend.Start()
    Object:      temp,
    Property:    bacnet.PresentValue,
    Enable:      true,
})
```

- A COV log records each change reported with `CheckAndNotifyCOV`, or made
  by a client's WriteProperty. A numeric Present_Value is recorded once it
  has moved by the object's COV_Increment.
- Without `Object`, the application adds the records itself, for example
  history read from the field device:
  `trend.Append(at, objectmodel.RealDatum(v))`.
- `StartTime` and `StopTime` (Start_Time and Stop_Time, writable by
  clients) limit logging to a period; the log records when it starts and
  stops logging.
- With `Object`, a client writing Log_Interval switches between polled and
  COV logging: 0 makes a polled log a COV one, a non-zero value a COV log a
  polled one, which then polls without `Start`.

## Alarms and events

An object gets intrinsic reporting, and its notifications go to the
recipients of a Notification Class of the same device:

```go
alarms := objectmodel.NewNotificationClass(1, "Alarms",
    [3]uint8{100, 100, 200}, // priorities: to-offnormal, to-fault, to-normal
    [3]bool{true, true, false}) // acknowledgment required
d := objectmodel.AllWeek()
d.Device = &workstation // or d.Address; clients can also write Recipient_List
_ = alarms.AddRecipient(d)

err := objectmodel.EnableIntrinsicReporting(temp, objectmodel.EventConfig{
    NotificationClass: 1,
    EventEnable:       [3]bool{true, true, true},
    HighLimit: 26, LowLimit: 16, Deadband: 0.5,
    HighLimitEnable: true, LowLimitEnable: true,
    TimeDelay: 30, // seconds
})
```

- Analog objects use OUT_OF_RANGE; binary and multi-state inputs and values
  CHANGE_OF_STATE with `AlarmValues`; binary and multi-state outputs
  COMMAND_FAILURE, comparing Present_Value with the Feedback_Value the
  application reports with `SetFeedbackValue`. A Reliability other than
  NO_FAULT_DETECTED puts any of them in FAULT.
- The value is evaluated when it changes through `CheckAndNotifyCOV` or a
  client's WriteProperty, and when Reliability changes.
- `RegisterEventServices` (`EnableEvents` for a virtual device) adds
  AcknowledgeAlarm and GetEventInformation. A client receives notifications
  with `SetEventNotificationCallback`, and calls `AcknowledgeAlarm` and
  `GetEventInformation`.

See [docs/object-model.md](docs/object-model.md) for the complete object model
documentation.

# Building

```sh
# Build all binaries to bin/
make build

# Run tests
make test

# Lint
make lint
```

# Examples

## BACnet/IP Device

A minimal BACnet/IP device that responds to WhoIs, ReadProperty, and WriteProperty:

```sh
go run ./main/basic_device -ip 192.168.1.10 -instance 1234 -name "MyDevice"
```

Flags: `-ip`, `-port`, `-prefix`, `-instance`, `-name`

## BACnet/IP Router

Routes NPDU traffic between two BACnet/IP networks:

```sh
go run ./main/basic_router
```

## BACnet/SC Device

A BACnet/SC device connecting to a hub over WebSocket:

```sh
go run ./main/basic_sc_device -hub ws://hub.example.com:9001 -instance 1234 -name "SCDevice"
```

Flags: `-hub`, `-failover-hub`, `-listen`, `-instance`, `-name`, `-insecure` (skip TLS verification)

## BACnet/SC Hub

A standalone BACnet/SC Hub that forwards messages between connected devices:

```sh
# Plain WebSocket
go run ./main/basic_sc_hub -listen :9001

# With TLS (wss://)
go run ./main/basic_sc_hub -listen :9001 -cert cert.pem -key key.pem
```

## BACnet/SC Gateway

Bridges BACnet/IP and BACnet/SC networks:

```sh
go run ./main/sc_hub_gateway
```

## Virtual Network Gateway

A BACnet/IP router with a virtual network behind it, holding simulated
devices. Each device has an Analog Input whose value changes every 5 seconds
and is published with COV notifications:

```sh
go run ./main/virtual_gateway -ip 192.168.1.10 -prefix 24 -vnet 1001 -devices 3
```

The devices appear on the BACnet/IP network as instances 2001, 2002 and 2003 on
network 1001, behind this router. The router itself is device 2000, on the
BACnet/IP network.

Flags: `-ip`, `-port`, `-prefix`, `-net` (BACnet/IP network number), `-vnet`
(virtual network number), `-devices`, `-first-instance`, `-router-instance`

## Complex Device

A more complete BACnet/IP device with multiple object types, COV support, ReadRange, and WritePropertyMultiple:

```sh
go run ./main/complex_device eth0
```

## COV Subscriber

Demonstrates client-side COV subscription and notification handling:

```sh
go run ./main/cov_subscriber
```

# License

This library is heavily based on the gobacnet library from @alextran
which is itself based on the BACnet-Stack library originally written
by Steve Karg and therefore is released under the same license as his
project. This includes the exception which allows for this library to
be linked by proprietary code without that code becoming GPL. This
exception was taken from the original BACnet stack.

The exception is as follows:
```
    "As a special exception, if other files instantiate
     templates or use macros or inline functions from
     this file, or you compile this file and link it
     with other works to produce a work based on this file,
     this file does not by itself cause the resulting work
     to be covered by the GNU General Public License.
     However the source code for this file must still be
     made available in accordance with section (3) of the
     GNU General Public License."
```
