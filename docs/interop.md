# Interoperability tests

The Annex H gateway (`main/virtual_gateway`) and the stack's client side were
tested against [bacnet-stack](https://github.com/bacnet-stack/bacnet-stack)
(commit 1520f2c6), an independent C implementation, over BACnet/IP.

## Setup

Both stacks need UDP port 47808, and a BACnet/IP broadcast goes to the
sender's own port, so each runs in its own container on a private Docker
bridge network, where broadcasts behave as on a LAN.

```sh
# bacnet-stack tools, built for Linux (serial build: the parallel one fails)
cp -R path/to/bacnet-stack /tmp/bacnet-stack-src
docker run --rm -v /tmp/bacnet-stack-src:/src -w /src golang:1.25 make BACDL=bip all

# the gateway
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o /tmp/interop/virtual_gateway ./main/virtual_gateway

docker network create --subnet 172.30.0.0/24 bacnet-interop
docker run -d --rm --name bacgw --network bacnet-interop --ip 172.30.0.10 \
    -v /tmp/interop:/gw:ro debian:12-slim \
    /gw/virtual_gateway -ip 172.30.0.10 -prefix 24 -net 10 -vnet 1001 -devices 3 -probe 2s
docker run -d --rm --name bacclient --network bacnet-interop --ip 172.30.0.20 \
    -e BACNET_IFACE=eth0 -v /tmp/bacnet-stack-src/bin:/bac:ro debian:12-slim sleep infinity
docker exec bacclient /bac/bacwi -1
```

The gateway is the router device 2000 on network 10, and virtual devices
2001 to 2003 on network 1001. Traffic was checked with tcpdump from a
container sharing the gateway's network namespace
(`docker run --rm --network container:bacgw nicolaka/netshoot tcpdump ...`).

## bacnet-stack as client, the gateway as server

| Test | Tool | Result |
|---|---|---|
| Discovery through the router | `bacwi -1` | 2000 local, 2001 to 2003 on network 1001 through the router |
| Who-Is-Router-To-Network | `bacwir 1001` | I-Am-Router-To-Network 1001 |
| What-Is-Network-Number | `bacwinn -1` | Network-Number-Is 10 |
| Initialize-Routing-Table | `bacinitr` | Ack. The tool sends one fixed entry (network 2709 on port 1), which the router applies |
| ReadProperty, routed | `bacrp` | values read, array index included |
| ReadProperty errors | `bacrp` | unknown-property, unknown-object, property-is-not-an-array |
| ReadPropertyMultiple | `bacrpm` | values read |
| WriteProperty | `bacwp` | written; value-out-of-range from the application's check; priority 8 in Priority_Array |
| ReadRange on an array | `bacrr` | Error PROPERTY_IS_NOT_A_LIST (the tool prints nothing) |
| Full EPICS | `bacepics -v` | every property of every object read, without error |
| Who-Has | `bacwh Setpoint` | I-Have from each device |
| SubscribeCOV, unconfirmed and confirmed | `bacscov` | notifications decoded; confirmed ones acknowledged |
| DeviceCommunicationControl | `bacdcc` | DISABLE_INITIATION: still answers ReadProperty and Who-Is; enabled again |
| Network number conflict | `baciamr 1001` | the router logs the conflict and does not learn or relay the route |
| Device instance conflict | `bacserv 2002` started first | with `-probe`, the gateway leaves its device 2002 out and starts with the others |
| Routing_Table | `baciamr 3000`, then `bacrp` | entry for network 3000 through the client's address, available (checked on the wire: the tool cannot decode BACnetRouterEntry) |

bacnet-stack cannot decode an empty list (it prints "unable to decode" for
Device_Address_Binding and an empty Routing_Table); the reply on the wire is
an empty list, `3e 3f`.

## The stack as client, bacnet-stack's `bacserv` as server

A small client (Who-Is, ReadProperty, WriteProperty, SubscribeCOV, ReadRange)
was run against `bacserv 2002`:

| Test | Result |
|---|---|
| Who-Is with limits | I-Am received |
| ReadProperty, with and without array index | values read |
| WriteProperty AO 1 at priority 8, then NULL at priority 8 | written, read back from Priority_Array[8], relinquished |
| SubscribeCOV, unconfirmed and confirmed, and its cancellation | accepted; notifications received |
| ReadRange on a Trend Log, by position | records received |

## Bugs found and fixed

1. A context-tagged BOOLEAN was encoded and decoded like an application-tagged
   one, with the value in the tag's length field. It has a length of 1 and a
   content octet (20.2.3). bacnet-stack rejected our SubscribeCOV requests.
2. Unsigned values encoded with a context tag lacked the context class bit:
   process identifiers, lifetimes, time remaining, array indexes, priorities,
   Who-Is limits. bacnet-stack could not decode our COV notifications and
   rejected or ignored SubscribeCOV and WriteProperty with a priority.

Our own decoder accepted both forms, so the stack's tests, client and server
on both sides, did not see these.

## Not ours

bacnet-stack's `bacserv` answers a SubscribeCOV it cannot decode with an
Error PDU whose error class is 4 octets of garbage, instead of a Reject.
