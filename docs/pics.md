# Protocol Implementation Conformance Statement (draft)

This is the PICS of the stack as used by the Annex H gateway
(`gateway` package, example in `main/virtual_gateway`): a BACnet router whose
ports are a BACnet/IP or BACnet/SC network and one or more virtual networks,
each holding virtual devices. A product built on the stack fills in the
general information, and removes what its application does not use (objects,
COV, router device).

Clause numbers refer to ASHRAE 135-2024. Items marked *to confirm* were
written without the text of the standard at hand.

## General information

| | |
|---|---|
| Vendor name / Vendor_Identifier | set by the product. The examples use 0 (ASHRAE), which a product must not ship with. |
| Product name, model, firmware and software versions | set by the product (Device object). |
| Protocol_Version / Protocol_Revision | 1 / 30 (`objectmodel.ProtocolRevision`) *to confirm against 135-2024* |
| Standardized device profile | B-ASC for each virtual device; the gateway as a whole as B-GW *to confirm that 135-2024 Annex L defines B-GW and what it requires* |

## BIBBs supported

Server side, by every virtual device and the router device:

| BIBB | Provided by |
|---|---|
| DS-RP-B | ReadProperty |
| DS-RPM-B | ReadPropertyMultiple |
| DS-WP-B | WriteProperty, with the command prioritization of 19.2 |
| DS-WPM-B | WritePropertyMultiple, applied in order |
| DS-COV-B | SubscribeCOV, confirmed and unconfirmed notifications (`EnableCOV`) |
| DS-COVP-B | SubscribeCOVProperty (`EnableCOV`) |
| DM-DDB-B | Who-Is / I-Am |
| DM-DOB-B | Who-Has / I-Have |
| DM-DCC-B | DeviceCommunicationControl, with an optional password |
| DM-RD-B | ReinitializeDevice, with an optional password and an application handler |
| NM-RC-B | the router: Who-Is-Router-To-Network, I-Am-Router-To-Network, Initialize-Routing-Table(-Ack), Router-Busy/Available, Reject-Message-To-Network, What-Is-Network-Number / Network-Number-Is |
| GW-VN-B (*to confirm the name and requirements in Annex K*) | virtual networks behind the router, virtual devices, Network_Port objects |
| T-VMT-I-B (*to confirm*) | Trend Log objects (`objectmodel.TrendLog`), read with ReadRange |
| AE-N-I-B | intrinsic reporting (`objectmodel.EnableIntrinsicReporting`): OUT_OF_RANGE, CHANGE_OF_STATE, CHANGE_OF_RELIABILITY; Notification Class objects; Confirmed and Unconfirmed EventNotification |
| AE-ACK-B | AcknowledgeAlarm (`EnableEvents`) |
| AE-INFO-B | GetEventInformation (`EnableEvents`) |

Client side (the `servicelayer` client API): DS-RP-A, DS-RPM-A, DS-WP-A,
DS-WPM-A, DS-COV-A, DS-COVP-A, DM-DDB-A, DM-DOB-A, DM-DCC-A, DM-RD-A,
AE-N-A (receiving event notifications), AE-ACK-A, AE-INFO-A, and ReadRange.
`ReadProperty`
decodes primitive values, a whole array or list included; values of a
constructed type are returned undecoded.

Not supported: algorithmic reporting (Event Enrollment objects), alarm and
enrollment summaries (AE-ASUM-*, AE-ESUM-*), scheduling (SCHED-*), automated
trend retrieval (T-ATR-*, which needs BUFFER_READY reporting by the Trend
Log), time synchronization (DM-TS-*,
DM-UTC-*), object creation and deletion (DM-OCD-*), backup and restore
(DM-BR-*), file access, private transfer, virtual terminal.

## Services

| Service | Executes | Initiates |
|---|---|---|
| ReadProperty | yes | yes |
| ReadPropertyMultiple | yes | yes |
| WriteProperty | yes | yes |
| WritePropertyMultiple | yes | yes |
| ReadRange | yes | yes |
| SubscribeCOV | yes (`EnableCOV`) | yes |
| SubscribeCOVProperty | yes (`EnableCOV`) | yes |
| ConfirmedCOVNotification | yes | yes |
| UnconfirmedCOVNotification | yes | yes |
| DeviceCommunicationControl | yes | yes |
| ReinitializeDevice | yes | yes |
| AcknowledgeAlarm | yes (`EnableEvents`) | yes |
| GetEventInformation | yes (`EnableEvents`) | yes |
| ConfirmedEventNotification | yes (`SetEventNotificationCallback`) | yes |
| UnconfirmedEventNotification | yes (`SetEventNotificationCallback`) | yes |
| Who-Is | yes | yes |
| I-Am | yes | yes |
| Who-Has | yes | yes |
| I-Have | yes | yes |

Protocol_Services_Supported lists exactly the services a device executes.

## Object types

`(W)` marks the properties writable with WriteProperty. Object_Identifier,
Object_Name, Object_Type and Property_List are present in every object.
Every type listed below, except Device, Network Port, Notification Class
and Trend Log, supports COV on Present_Value and Status_Flags. Where an
object has COV_Increment, a change of Present_Value smaller than it since
the last notification is not reported. With intrinsic reporting,
Event_State follows the event algorithm, and the IN_ALARM flag of
Status_Flags is set while it is not NORMAL.

| Object type | Properties |
|---|---|
| Device | System_Status (W), Vendor_Name (W), Vendor_Identifier, Model_Name, Firmware_Revision (W), Application_Software_Version, Protocol_Version, Protocol_Revision, Protocol_Services_Supported, Protocol_Object_Types_Supported, Object_List, Max_APDU_Length_Accepted, Segmentation_Supported, Max_Segments_Accepted, APDU_Timeout, APDU_Segment_Timeout (W), Number_Of_APDU_Retries, Device_Address_Binding, Database_Revision |
| Analog Input | Present_Value, Status_Flags, Event_State, Reliability, Out_Of_Service (W), Units (W), COV_Increment (W); intrinsic reporting: Event_Detection_Enable (W), Notification_Class (W), Event_Enable (W), Notify_Type (W), Time_Delay (W), Acked_Transitions, Event_Time_Stamps, High_Limit (W), Low_Limit (W), Deadband (W), Limit_Enable (W) |
| Analog Output | Present_Value (W), Status_Flags, Event_State, Reliability, Out_Of_Service (W), Units (W), Priority_Array, Relinquish_Default (W), Current_Command_Priority, COV_Increment (W); intrinsic reporting: Event_Detection_Enable (W), Notification_Class (W), Event_Enable (W), Notify_Type (W), Time_Delay (W), Acked_Transitions, Event_Time_Stamps, High_Limit (W), Low_Limit (W), Deadband (W), Limit_Enable (W) |
| Analog Value | Present_Value (W), Status_Flags, Event_State, Reliability, Out_Of_Service (W), Units (W), COV_Increment (W); commandable: Priority_Array, Relinquish_Default (W), Current_Command_Priority; intrinsic reporting: Event_Detection_Enable (W), Notification_Class (W), Event_Enable (W), Notify_Type (W), Time_Delay (W), Acked_Transitions, Event_Time_Stamps, High_Limit (W), Low_Limit (W), Deadband (W), Limit_Enable (W) |
| Binary Input | Present_Value, Status_Flags, Event_State, Reliability, Out_Of_Service (W), Polarity (W); intrinsic reporting: Event_Detection_Enable (W), Notification_Class (W), Event_Enable (W), Notify_Type (W), Time_Delay (W), Acked_Transitions, Event_Time_Stamps, Alarm_Value (W) |
| Binary Output | Present_Value (W), Status_Flags, Event_State, Reliability, Out_Of_Service (W), Polarity (W), Priority_Array, Relinquish_Default (W), Current_Command_Priority |
| Binary Value | Present_Value (W), Status_Flags, Event_State, Reliability, Out_Of_Service (W); commandable: Priority_Array, Relinquish_Default (W), Current_Command_Priority; intrinsic reporting: Event_Detection_Enable (W), Notification_Class (W), Event_Enable (W), Notify_Type (W), Time_Delay (W), Acked_Transitions, Event_Time_Stamps, Alarm_Value (W) |
| Multi-state Input | Present_Value, Status_Flags, Event_State, Reliability, Out_Of_Service (W), Number_Of_States, State_Text; intrinsic reporting: Event_Detection_Enable (W), Notification_Class (W), Event_Enable (W), Notify_Type (W), Time_Delay (W), Acked_Transitions, Event_Time_Stamps, Alarm_Values (W) |
| Multi-state Output | Present_Value (W), Status_Flags, Event_State, Reliability, Out_Of_Service (W), Number_Of_States, State_Text, Priority_Array, Relinquish_Default (W), Current_Command_Priority |
| Multi-state Value | Present_Value (W), Status_Flags, Event_State, Reliability, Out_Of_Service (W), Number_Of_States, State_Text; commandable: Priority_Array, Relinquish_Default (W), Current_Command_Priority; intrinsic reporting: Event_Detection_Enable (W), Notification_Class (W), Event_Enable (W), Notify_Type (W), Time_Delay (W), Acked_Transitions, Event_Time_Stamps, Alarm_Values (W) |
| Integer Value | Present_Value (W), Status_Flags, Event_State, Reliability, Out_Of_Service (W), Units (W), COV_Increment (W) |
| CharacterString Value | Present_Value (W), Status_Flags, Event_State, Reliability, Out_Of_Service (W) |
| Notification Class | Notification_Class, Priority (W), Ack_Required (W), Recipient_List (W) |
| Trend Log | Enable (W), Stop_When_Full (W), Buffer_Size, Log_Buffer (ReadRange only), Record_Count (W, 0 only), Total_Record_Count, Logging_Type, Status_Flags, Event_State, Reliability; polled: Log_Interval (W); triggered: Trigger (W); monitoring a property of its device: Log_DeviceObjectProperty |
| Network Port | Status_Flags, Reliability, Out_Of_Service, Network_Type, Protocol_Level, Network_Number, Network_Number_Quality, MAC_Address, APDU_Length, Link_Speed, Changes_Pending; BACnet/IP ports: BACnet_IP_Mode (NORMAL), IP_Address, IP_Subnet_Mask, BACnet_IP_UDP_Port, IP_Default_Gateway, IP_DNS_Server; router ports: Routing_Table |

Each virtual device has one Network Port (instance 1, Network_Type VIRTUAL).
The router device, when the gateway has one, has one per router port, whose
instance is the port ID.

A Present_Value can be backed by the application (`FuncProperty`): a field
device that cannot be reached sets Reliability to COMMUNICATION_FAILURE and
the FAULT flag.

## Data link layers

- BACnet/IP (Annex J), normal mode. No BBMD, no foreign device registration.
- BACnet/SC (Annex AB): node with hub connection, failover hub and direct
  connections; hub function.
- Virtual networks (Annex H): in-memory, MAC length 1 to 6 octets (default 3,
  the device instance), maximum APDU 1476 octets by default.

## Segmentation

Segmented requests and responses, both directions. Max_Segments_Accepted is
configured per device (16 in the examples); the window size is negotiated as
`min(Max_Segments_Accepted, proposed window size)`.

## Device address binding

Static binding is not supported: Device_Address_Binding is always empty.
Addresses are learned from I-Am.

## Networking options

- Router (clause 6), with any number of ports, added and removed while
  running.
- Annex H virtual networks and devices; device instances unique within the
  gateway and, with `Gateway.SetProbe`, checked on the internetwork, like the
  virtual network numbers.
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
- Network security (clause 24): not supported.

## Character sets

ISO 10646 (UTF-8), which includes ANSI X3.4.

## Known gaps

To fix or to state in a product's PICS:

1. Intrinsic reporting covers Analog Input, Output and Value
   (OUT_OF_RANGE), Binary Input and Value and Multi-state Input and Value
   (CHANGE_OF_STATE), and faults from Reliability for those
   (CHANGE_OF_RELIABILITY). Not implemented: COMMAND_FAILURE (Binary and
   Multi-state Output), the Integer Value and Trend Log algorithms,
   Time_Delay_Normal, Event_Message_Texts, Event_Algorithm_Inhibit, and
   recipients added with AddListElement. Objects without intrinsic
   reporting keep Event_State NORMAL. *To confirm against clause 13*: the
   time stamp of an ack notification (that of the transition here), the
   answer to acknowledging a transition twice (Result(+), no notification),
   the error classes of AcknowledgeAlarm (OBJECT / NO_ALARM_CONFIGURED,
   SERVICES / INVALID_EVENT_STATE, SERVICES / INVALID_TIME_STAMP), the
   property values of a change-of-reliability notification (Present_Value),
   and the network priority of a notification (0-63 life safety, 64-127
   critical equipment, 128-191 urgent, 192-255 normal).
2. A Trend Log monitors a property of its own device only, and has no
   Start_Time / Stop_Time, Align_Intervals, Client_COV_Increment or
   time-change records. *To confirm against 12.25*: the log-status record
   reserved when a log that stops when full fills up, the error of writing
   Enable TRUE to a full one (OBJECT / LOG_BUFFER_FULL here), of writing a
   non-zero Record_Count (PROPERTY / WRITE_ACCESS_DENIED), and of writing
   Trigger without a monitored property (OBJECT /
   NOT_CONFIGURED_FOR_TRIGGERED_LOGGING).
