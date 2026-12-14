# Virtual devices PICS (draft)

The PICS of the virtual BACnet devices behind the gateway's router, which
Annex A requires separately from the [gateway PICS](pics-gateway.md). It
describes a superset of every type of virtual device the gateway can
present: a product lists here what its virtual devices can have, and states
which of its device types have what. See [pics.md](pics.md).

## General information

| | |
|---|---|
| Vendor name / Vendor_Identifier | set by the product. The examples use 0 (ASHRAE), which a product must not ship with. |
| Product name, model, firmware and software versions | set by the product (Device object of each virtual device). |
| Protocol_Version / Protocol_Revision | 1 / 30 (`objectmodel.ProtocolRevision`): 135-2024, per its History of Revisions |
| Standardized device profile | B-ASC (L.4.3) |

B-ASC requires DS-RP-B, DS-WP-B, DM-DDB-B, DM-DOB-B and DM-DCC-B, which every
virtual device supports. The virtual devices cannot claim B-AAC: it also
requires time synchronization (DM-TS-B or DM-UTC-B) and scheduling
(SCHED-I-B), which the stack does not implement.

Each virtual device meets the minimum device requirements of 22.1.5, as
K.7.1 (GW-VN-B) requires: one Device object, ReadProperty, Who-Is and
Who-Has, WriteProperty, a device instance from 0 to 4194302, and a Network
Port object.

## BIBBs supported

Server side, by every virtual device:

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
| T-VMT-I-B | Trend Log objects (`objectmodel.TrendLog`), read with ReadRange (K.4.2) |
| AE-N-I-B | intrinsic reporting (`objectmodel.EnableIntrinsicReporting`): OUT_OF_RANGE, CHANGE_OF_STATE, COMMAND_FAILURE, CHANGE_OF_RELIABILITY; Notification Class objects; Confirmed and Unconfirmed EventNotification |
| AE-ACK-B | AcknowledgeAlarm (`EnableEvents`) |
| AE-INFO-B | GetEventInformation (`EnableEvents`) |

Client side (the `servicelayer` client API, through a device's service
handler): DS-RP-A, DS-RPM-A, DS-WP-A, DS-WPM-A, DS-COV-A, DS-COVP-A,
DM-DDB-A, DM-DOB-A, DM-DCC-A, DM-RD-A, AE-N-A (receiving event
notifications), AE-ACK-A, AE-INFO-A, and ReadRange. `ReadProperty` decodes
primitive values, a whole array or list included; values of a constructed
type are returned undecoded.

Not supported: algorithmic reporting (Event Enrollment objects), alarm and
enrollment summaries (AE-ASUM-*, AE-ESUM-*), scheduling (SCHED-*), automated
trend retrieval (T-ATR-*, which needs BUFFER_READY reporting by the Trend
Log), time synchronization (DM-TS-*, DM-UTC-*), object creation and deletion
(DM-OCD-*), backup and restore (DM-BR-*), file access, private transfer,
virtual terminal.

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
| Device | System_Status (W), Vendor_Name (W), Vendor_Identifier, Model_Name, Firmware_Revision (W), Application_Software_Version, Protocol_Version, Protocol_Revision, Protocol_Services_Supported, Protocol_Object_Types_Supported, Object_List, Max_APDU_Length_Accepted, Segmentation_Supported, Max_Segments_Accepted, APDU_Timeout, APDU_Segment_Timeout (W), Number_Of_APDU_Retries, Device_Address_Binding, Database_Revision, Local_Date, Local_Time (the host clock); with `EnableCOV`: Active_COV_Subscriptions (a SubscribeCOV subscription is listed as monitoring Present_Value) |
| Analog Input | Present_Value, Status_Flags, Event_State, Reliability, Out_Of_Service (W), Units (W), COV_Increment (W); intrinsic reporting: Event_Detection_Enable (W), Notification_Class (W), Event_Enable (W), Notify_Type (W), Time_Delay (W), Acked_Transitions, Event_Time_Stamps, High_Limit (W), Low_Limit (W), Deadband (W), Limit_Enable (W) |
| Analog Output | Present_Value (W), Status_Flags, Event_State, Reliability, Out_Of_Service (W), Units (W), Priority_Array, Relinquish_Default (W), Current_Command_Priority, COV_Increment (W), Min_Pres_Value, Max_Pres_Value (set by the application); intrinsic reporting: Event_Detection_Enable (W), Notification_Class (W), Event_Enable (W), Notify_Type (W), Time_Delay (W), Acked_Transitions, Event_Time_Stamps, High_Limit (W), Low_Limit (W), Deadband (W), Limit_Enable (W) |
| Analog Value | Present_Value (W), Status_Flags, Event_State, Reliability, Out_Of_Service (W), Units (W), COV_Increment (W); commandable: Priority_Array, Relinquish_Default (W), Current_Command_Priority, Min_Pres_Value, Max_Pres_Value (set by the application); intrinsic reporting: Event_Detection_Enable (W), Notification_Class (W), Event_Enable (W), Notify_Type (W), Time_Delay (W), Acked_Transitions, Event_Time_Stamps, High_Limit (W), Low_Limit (W), Deadband (W), Limit_Enable (W) |
| Binary Input | Present_Value, Status_Flags, Event_State, Reliability, Out_Of_Service (W), Polarity (W); intrinsic reporting: Event_Detection_Enable (W), Notification_Class (W), Event_Enable (W), Notify_Type (W), Time_Delay (W), Acked_Transitions, Event_Time_Stamps, Alarm_Value (W) |
| Binary Output | Present_Value (W), Status_Flags, Event_State, Reliability, Out_Of_Service (W), Polarity (W), Priority_Array, Relinquish_Default (W), Current_Command_Priority; Feedback_Value (set by the application); intrinsic reporting: Event_Detection_Enable (W), Notification_Class (W), Event_Enable (W), Notify_Type (W), Time_Delay (W), Acked_Transitions, Event_Time_Stamps |
| Binary Value | Present_Value (W), Status_Flags, Event_State, Reliability, Out_Of_Service (W); commandable: Priority_Array, Relinquish_Default (W), Current_Command_Priority; intrinsic reporting: Event_Detection_Enable (W), Notification_Class (W), Event_Enable (W), Notify_Type (W), Time_Delay (W), Acked_Transitions, Event_Time_Stamps, Alarm_Value (W) |
| Multi-state Input | Present_Value, Status_Flags, Event_State, Reliability, Out_Of_Service (W), Number_Of_States, State_Text; intrinsic reporting: Event_Detection_Enable (W), Notification_Class (W), Event_Enable (W), Notify_Type (W), Time_Delay (W), Acked_Transitions, Event_Time_Stamps, Alarm_Values (W) |
| Multi-state Output | Present_Value (W), Status_Flags, Event_State, Reliability, Out_Of_Service (W), Number_Of_States, State_Text, Priority_Array, Relinquish_Default (W), Current_Command_Priority; Feedback_Value (set by the application); intrinsic reporting: Event_Detection_Enable (W), Notification_Class (W), Event_Enable (W), Notify_Type (W), Time_Delay (W), Acked_Transitions, Event_Time_Stamps |
| Multi-state Value | Present_Value (W), Status_Flags, Event_State, Reliability, Out_Of_Service (W), Number_Of_States, State_Text; commandable: Priority_Array, Relinquish_Default (W), Current_Command_Priority; intrinsic reporting: Event_Detection_Enable (W), Notification_Class (W), Event_Enable (W), Notify_Type (W), Time_Delay (W), Acked_Transitions, Event_Time_Stamps, Alarm_Values (W) |
| Integer Value | Present_Value (W), Status_Flags, Event_State, Reliability, Out_Of_Service (W), Units (W), COV_Increment (W) |
| CharacterString Value | Present_Value (W), Status_Flags, Event_State, Reliability, Out_Of_Service (W) |
| Notification Class | Notification_Class, Priority (W), Ack_Required (W), Recipient_List (W) |
| Trend Log | Enable (W), Start_Time (W), Stop_Time (W), Stop_When_Full (W), Buffer_Size, Log_Buffer (ReadRange only), Record_Count (W, 0 only), Total_Record_Count, Logging_Type, Status_Flags, Event_State, Reliability; polled, or COV with a monitored property: Log_Interval (W; writing 0 makes a polled log a COV one, and a non-zero value a COV log a polled one); triggered: Trigger (W); monitoring a property of its device: Log_DeviceObjectProperty |
| Structured View | Node_Type, Subordinate_List, Subordinate_Annotations, Subordinate_Node_Types; optionally Node_Subtype. Set by the application, read-only for clients. |
| Network Port | Status_Flags, Reliability, Out_Of_Service, Network_Type (VIRTUAL), Protocol_Level, Network_Number, Network_Number_Quality, MAC_Address, APDU_Length, Link_Speed, Changes_Pending |

Each virtual device has one Network Port (instance 1, Network_Type VIRTUAL).

A Present_Value can be backed by the application (`FuncProperty`): a field
device that cannot be reached sets Reliability to COMMUNICATION_FAILURE and
the FAULT flag.

Writes to slow or sleeping non-BACnet devices (H.2.1.1, H.2.1.5): with
`FuncProperty.WithWriteBehind`, a write is acknowledged at once, read back,
and passed to the device later (`Device.FlushWrites`).

Offline non-BACnet devices (H.2.2.1): a request that fails because the field
device cannot be reached gets no answer, and a device the application marks
offline (`VirtualDevice.SetOnline`) answers no request and sends no I-Am or
I-Have until it is back online. A device that reports on a schedule and
misses its report (`VirtualDevice.SetReportTimeout`) is taken offline the
same way (H.2.1.5).

## Data link layer

Virtual network (Annex H): in-memory, MAC length 1 to 6 octets (default 3,
the device instance), maximum APDU 1476 octets by default; a unicast to a
station whose queue is full waits for room. The devices are
reached through the gateway's router, whose data link layers and networking
options are in the gateway PICS.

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

## Known gaps

To fix or to state in a product's PICS:

1. Intrinsic reporting covers Analog Input, Output and Value
   (OUT_OF_RANGE), Binary Input and Value and Multi-state Input and Value
   (CHANGE_OF_STATE), Binary and Multi-state Output (COMMAND_FAILURE), and
   faults from Reliability for those (CHANGE_OF_RELIABILITY, with the
   Feedback_Value of an output). Not implemented: the Integer Value and
   Trend Log algorithms,
   Time_Delay_Normal, Event_Message_Texts, Event_Algorithm_Inhibit, and
   recipients added with AddListElement. Objects without intrinsic
   reporting keep Event_State NORMAL. AcknowledgeAlarm cannot be refused
   for lack of authorization (SERVICES / SERVICE_REQUEST_DENIED).
2. A Trend Log monitors a property of its own device only (no
   T-VMT-E-B), and has no clock-aligned logging (Align_Intervals,
   Interval_Offset), Client_COV_Increment or COV_Resubscription_Interval,
   which 12.25 leaves optional. Writing a non-zero Record_Count returns
   PROPERTY / VALUE_OUT_OF_RANGE, 12.25 naming no error. Time-change records
   do not apply: the device never sets its clock (no DM-TS-B or DM-UTC-B).
