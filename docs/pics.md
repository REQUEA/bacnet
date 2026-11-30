# Protocol Implementation Conformance Statements (draft)

These are the PICS of the stack as used by the Annex H gateway (`gateway`
package, example in `main/virtual_gateway`): a BACnet router whose ports are a
BACnet/IP or BACnet/SC network and one or more virtual networks, each holding
virtual devices.

Annex A requires a gateway that presents a network of virtual BACnet devices
to provide a separate PICS for them, describing a superset of the
functionality of every type of virtual device it can present. There are
therefore two:

- [Gateway PICS](pics-gateway.md): the router and its own device (B-GW,
  B-RTR).
- [Virtual devices PICS](pics-virtual-devices.md): the virtual devices behind
  the router (B-ASC).

A product built on the stack fills in the general information and the
gateway options, and removes what its application does not use (objects,
COV, alarms and events, trend logs).

Clause numbers refer to ASHRAE 135-2024. Items marked *to confirm* were
written without the text of the standard at hand.
