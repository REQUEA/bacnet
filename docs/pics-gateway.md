# Gateway PICS (draft)

The PICS of the gateway itself: the router (clause 6, Annex H) and the
router's own device. The virtual devices behind it have their own PICS,
[pics-virtual-devices.md](pics-virtual-devices.md), as Annex A requires. See
[pics.md](pics.md).

## General information

| | |
|---|---|
| Vendor name / Vendor_Identifier | set by the product. The examples use 0 (ASHRAE), which a product must not ship with. |
| Product name, model, firmware and software versions | set by the product (Device object of the router device). |
| Protocol_Version / Protocol_Revision | 1 / 30 (`objectmodel.ProtocolRevision`): 135-2024, per its History of Revisions |
| Standardized device profiles | B-GW (L.7.2), of the type that represents non-BACnet devices as a network of virtual BACnet devices, and B-RTR (L.7.1). Both are in the Miscellaneous family, so they can be claimed together. |

Both profiles require the router to have a device (DS-RP-B, DM-DDB-B, …), and
K.7.1 requires the gateway to meet the minimum device requirements of
22.1.5: the product must call `Gateway.SetRouterDevice`. Without it, the
router answers network layer messages only and claims neither profile.

## Gateway options

The non-BACnet equipment and networks the gateway connects: *to be filled in
by the product* (Annex A). The stack provides the virtual networks and
devices; the application maps them to the non-BACnet devices.

## BIBBs supported

| BIBB | Provided by |
|---|---|
| GW-VN-B | virtual networks behind the router (Annex H), virtual devices (`Gateway.AddVirtualNetwork`, `VirtualNetwork.AddDevice`). K.7.1 requires NM-RC-B and DS-RP-B, and that the gateway and every virtual device meet 22.1.5. |
| NM-RC-B | the router: Who-Is-Router-To-Network, I-Am-Router-To-Network, Initialize-Routing-Table(-Ack), Router-Busy/Available, Reject-Message-To-Network, What-Is-Network-Number / Network-Number-Is |
| DS-RP-B | ReadProperty |
| DS-RPM-B | ReadPropertyMultiple |
| DS-WP-B | WriteProperty |
| DS-WPM-B | WritePropertyMultiple, applied in order |
| DM-DDB-B | Who-Is / I-Am |
| DM-DOB-B | Who-Has / I-Have |
| DM-DCC-B | DeviceCommunicationControl, with an optional password |
| DM-RD-B | ReinitializeDevice, with an optional password and an application handler |

B-GW requires DS-RP-B, DS-WP-B, DM-DDB-B, DM-DOB-B, DM-DCC-B, NM-RC-B and
GW-VN-B (or GW-EO-B); B-RTR the same without the gateway BIBB.

The router device's service handler (`RouterDevice.Services`) can register
more services, the COV and event services included; the product then lists
the matching BIBBs here. The client side of the stack is the same as for the
virtual devices (see their PICS).

## Services

| Service | Executes | Initiates |
|---|---|---|
| ReadProperty | yes | yes |
| ReadPropertyMultiple | yes | yes |
| WriteProperty | yes | yes |
| WritePropertyMultiple | yes | yes |
| ReadRange | yes | yes |
| DeviceCommunicationControl | yes | yes |
| ReinitializeDevice | yes | yes |
| Who-Is | yes | yes |
| I-Am | yes | yes |
| Who-Has | yes | yes |
| I-Have | yes | yes |

Protocol_Services_Supported lists exactly the services the device executes.

## Object types

`(W)` marks the properties writable with WriteProperty. Object_Identifier,
Object_Name, Object_Type and Property_List are present in every object.

| Object type | Properties |
|---|---|
| Device | System_Status (W), Vendor_Name (W), Vendor_Identifier, Model_Name, Firmware_Revision (W), Application_Software_Version, Protocol_Version, Protocol_Revision, Protocol_Services_Supported, Protocol_Object_Types_Supported, Object_List, Max_APDU_Length_Accepted, Segmentation_Supported, Max_Segments_Accepted, APDU_Timeout, APDU_Segment_Timeout (W), Number_Of_APDU_Retries, Device_Address_Binding, Database_Revision, Local_Date, Local_Time (the host clock); with a BACnet/SC port: Device_UUID (the UUID of its BACnet/SC connections); with COV services: Active_COV_Subscriptions |
| Network Port | Status_Flags, Reliability, Out_Of_Service, Network_Type, Protocol_Level, Network_Number, Network_Number_Quality, MAC_Address, APDU_Length, Link_Speed, Changes_Pending, Routing_Table; BACnet/IP ports: BACnet_IP_Mode (NORMAL), IP_Address, IP_Subnet_Mask, BACnet_IP_UDP_Port, IP_Default_Gateway, IP_DNS_Server |

The router device has one Network Port per router port, whose instance is
the port ID, kept up to date as virtual networks are added and removed. The
application can add other objects (`RouterDevice.AddObject`); their types are
described in the virtual devices PICS; Structured Views organize them
(H.2.3.1). An object that maps data of an offline
non-BACnet device returns its last value, or its initial value
(`FuncProperty.WithInitialValue`), with Reliability COMMUNICATION_FAILURE
and the FAULT flag (H.2.3.2).

## Data link layers

- BACnet/IP (Annex J), normal mode. No BBMD, no foreign device registration.
- BACnet/SC (Annex AB): node with hub connection, failover hub and direct
  connections; hub function.
- Virtual networks (Annex H): in-memory, MAC length 1 to 6 octets (default 3,
  the device instance), maximum APDU 1476 octets by default. A station whose
  receive queue is full makes a unicast wait for room (200 ms by default,
  `VirtualNetworkConfig.SendTimeout`) rather than drop it, so that the
  answers of many devices at once are not lost (H.2.2.3): 1,500 simultaneous
  requests to 50 devices, or 400 to one, are all answered.

## Networking options

- Router (clause 6), with any number of ports (IDs 1 to 255), added and
  removed while running.
- Annex H virtual networks and devices; device instances unique within the
  gateway and, with `Gateway.SetProbe`, checked on the internetwork, like the
  virtual network numbers. Virtual devices of offline non-BACnet devices stay
  silent (H.2.2.1); objects of the router device answer with their last or
  initial value, flagged FAULT (H.2.3.2). The I-Am and I-Have of the
  gateway's devices can be spaced out (`Gateway.SetAnnounceInterval`,
  H.2.2.2).
- Network messages: Who-Is-Router-To-Network, I-Am-Router-To-Network,
  Reject-Message-To-Network (reasons 1 to 4 sent),
  Router-Busy-To-Network / Router-Available-To-Network (sent and received),
  Initialize-Routing-Table / -Ack, What-Is-Network-Number /
  Network-Number-Is. A route set by Initialize-Routing-Table names a port,
  not the next router: the router asks for it with
  Who-Is-Router-To-Network on that port and, until it is known, broadcasts
  the NPDUs for that network there. I-Could-Be-Router-To-Network and
  Establish/Disconnect-Connection-To-Network (half routers) are not
  supported.
- Security: 135-2024 removed the network security of clause 24. A BACnet/SC
  port (Annex AB) secures its connections with TLS; BACnet/IP ports are not
  secured. Authentication and authorization (clause 17) are not supported.

## Reply time

A confirmed request the device cannot answer in time is aborted with
APPLICATION_EXCEEDED_REPLY_TIME (H.2.1.4), a tenth before APDU_Timeout and
at most 500 ms before it, so that a client with the same APDU_Timeout gets
the Abort before it sends the request again.

## Segmentation

Segmented requests and responses, both directions. Max_Segments_Accepted is
configured per device (16 in the examples); the window size is negotiated as
`min(Max_Segments_Accepted, proposed window size)`.

## Device address binding

Static binding is not supported: Device_Address_Binding is always empty.
Addresses are learned from I-Am.

## Character sets

ISO 10646 (UTF-8), which includes ANSI X3.4.
