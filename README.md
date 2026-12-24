# helianthus-ebus-vdev

`helianthus-ebus-vdev` is a virtual eBUS device emulator for the Helianthus platform. It emulates slave devices on the eBUS network, allowing non-Vaillant data sources (Home Assistant sensors, Matter thermostats, etc.) to appear as native Vaillant peripherals to a VRC700 system controller.

## Purpose and Scope

### What belongs in this repo

- Virtual device implementations (`internal/device/thermostat/`) — currently VR90 room controller.
- Slave wire FSM and frame parsing (`internal/bus/`) — passive listen, ACK/NACK, response encoding, collision detection.
- Data source adapters (`internal/datasource/`) — GraphQL zone subscription from the Helianthus gateway.
- Configuration and binary entrypoint (`internal/config/`, `cmd/vdev/`).

### What does not belong in this repo

- Low-level transport framing and bus primitives (use `helianthus-ebusgo`).
- Registry/provider model or schema definitions (use `helianthus-ebusreg`).
- Gateway runtime, GraphQL API surfaces, or master-side bus operations (use `helianthus-gateway`).

## How It Works

```text
  Gateway (master)              eBUS Network
┌──────────────────┐                 │
│ GraphQL API      │                 │
│ zone_update sub   │──── master ─────┤
└──────┬───────────┘                 │
       │ WebSocket subscription      │
       ▼                             │
  helianthus-ebus-vdev               │
┌──────────────────┐                 │
│ VR90 @ 0x75      │──── slave ──────┤
│ reports Zone2    │                 │
│ temp as Zone3    │                 │
└──────────────────┘                 │
                                     │
                              VRC700 (0x10)
                              polls emulated VR90
```

The emulator connects to the eBUS adapter as a passive listener. When the VRC700 polls a slave address owned by a virtual device, the emulator responds with properly encoded eBUS slave responses — including identification, scan ID chunks, and live sensor data from the gateway's GraphQL subscription.

## Supported Devices

| Device | Type String | Protocol | Description |
|--------|-------------|----------|-------------|
| VR90   | `thermostat/vr90` | B509 (0xB5/0x09) | Room controller with temperature reporting |

### VR90 Features

- Identifies as Vaillant `RC C` (MF=0xB5, SW=0508, HW=6201)
- Reports live temperature from a configurable gateway zone via GraphQL subscription
- Slow-drift jitter: random walk bounded by configurable range (default ±0.5°C)
- Sensor fault fallback when data source is unavailable
- Accepts B509 write commands silently

## VR 81/2 discovery on HC1 (offline only)

Run the in-memory tests from the repository root with
`GOWORK=off go test -count=1 -run '^TestVR81' ./internal/device/thermostat`.
They select `thermostat.VR81HC1DiscoveryProfile()` explicitly. The fixture
registers no address and sends no measurements or status requests.

**Keep this fixture out of YAML.** The current binary constructs a VR90
even when given an unrecognised non-empty device type. A preferred address
of `0x30` maps to the same target `0x35`. No VR 81/2 runtime option exists.

The [synthetic example in the local responder contract](https://github.com/Project-Helianthus/helianthus-docs-ebus/blob/f730fbefbd5e84124a741c5d01f0a495ef868ce5/api/ebus-local-responder.md#minimal-synthetic-read-only-scope-and-ordinary-surfaces)
uses invented identity fields. This offline replay uses the identity
the contributor emulated at `0x35`. A [public FHEM scan](https://forum.fhem.de/index.php?topic=46098.300)
shows matching family and version fields at `0x75` on another installation.
The identity contains no serial number. Of the two recorded
discovery destinations, only `0x35` matches this profile. The
read-only classification applies to the request. Sending an answer on a
live bus would be a write and could change HC1 association.

- **Proven.** In [one reported exchange](https://github.com/Project-Helianthus/helianthus-docs-ebus/issues/1273#issuecomment-8030081128),
  a calorMATIC 470 reported detection and HC1 association after an emulated
  `V8100` reply (SW `0202`, HW `2502`). The HC2 flag read `00` both
  before and after the reply. The compiled plan reproduces
  the response bytes for the empty `10 → 35 07 04` request (hex).
- **Hypothesis.** That reply alone may suffice for detection and HC1
  association under the reported conditions.
- **Unknown.** Behaviour of a physical VR 81/2, other firmware versions,
  ACK timing and recovery after updates stop require isolated bench tests.
  Verify measurement changes and expiry separately. Association alone
  does not establish that the controller has a current temperature.

The tests check each decoded request against its intended fields before
comparing it with the selector. They also compare every field of the
compiled plan with fixed expectations. The recorded exchange must contain
exactly 20 bytes, including both ACKs. The tests check length and CRC
on the request and response. A synthetic SYN delimits only the isolated
request for the frame reader. It is absent from the recorded exchange.
The tests check the inputs to malformed requests and compilation refusals
separately because different cases can produce the same error. Conflicts
and expired leases prevent compilation. Live arbitration, ACK generation
and enforcement after installation belong to a separate integration test.

## Configuration

```yaml
adapter:
  protocol: enh          # "enh" or "tcp-plain"
  address: "192.168.100.2:9999"

gateway:
  graphql_url: "ws://localhost:8080/graphql"

devices:
  - type: thermostat/vr90
    name: "Zone3 Virtual Thermostat"
    source_zone: "zone-2"
    preferred_address: 0x70       # RCC master address
    temp_jitter_c: 0.5            # ±°C jitter bound (default: 0.5)
    response_delay_ms: 8          # slave response delay (default: 8)
    scan_id: ""                   # optional scan ID string
    force_address_conflict: false  # ignore address collisions
```

### Valid RCC Addresses

Master/slave pairs for room controllers:

| Master | Slave |
|--------|-------|
| 0x17   | 0x1C  |
| 0x30   | 0x35  |
| 0x37   | 0x3C  |
| 0x70   | 0x75  |
| 0x77   | 0x7C  |
| 0xF0   | 0xF5  |
| 0xF7   | 0xFC  |

## Quickstart

### Build

```bash
cd helianthus-ebus-vdev
go build ./cmd/vdev/
```

### Cross-compile for Home Assistant (RPi4)

```bash
GOOS=linux GOARCH=arm64 go build -o vdev-arm64 ./cmd/vdev/
```

### Run

```bash
./vdev -config config.yaml
```

### Run tests

```bash
go test ./...
go test -race -count=1 ./...
```

## Startup Sequence

1. Load and validate YAML config
2. Dial eBUS adapter (ENH or TCP-plain transport)
3. Preflight listen (3s) — detect slave address conflicts on the bus
4. Build emulation targets for each configured device
5. Start GraphQL zone subscriptions (one per device)
6. Run slave responder — listen for polls, respond as configured devices
7. Graceful shutdown on SIGINT/SIGTERM

## Helianthus Dependency Chain

```text
helianthus-ebusgo  ->  helianthus-ebus-vdev
 (transport/proto)      (virtual device emulation)

helianthus-ebusgo  ->  helianthus-ebusreg  ->  helianthus-gateway
 (transport/proto)     (registry/schema)        (runtime/API)
```

`helianthus-ebus-vdev` depends only on `helianthus-ebusgo` for transport, protocol, emulation, and type codecs. It has no dependency on `helianthus-ebusreg` or `helianthus-gateway`.

## Project Structure

```
helianthus-ebus-vdev/
├── cmd/vdev/main.go                      # binary entrypoint
├── internal/
│   ├── bus/
│   │   ├── frame_reader.go               # SYN-delimited frame parser
│   │   ├── slave_responder.go            # slave wire FSM
│   │   └── slave_responder_test.go
│   ├── config/
│   │   ├── config.go                     # YAML config + RCC validation
│   │   └── config_test.go
│   ├── datasource/
│   │   ├── source.go                     # ZoneSource interface
│   │   ├── graphql_zone.go               # GraphQL subscription client
│   │   └── graphql_zone_test.go
│   └── device/
│       ├── device.go                     # Device interface
│       ├── registry.go                   # thread-safe device registry
│       ├── registry_test.go
│       └── thermostat/
│           ├── vr90.go                   # VR90 device implementation
│           └── vr90_test.go
├── go.mod
└── go.sum
```

## Link Map

- `helianthus-ebusgo`: https://github.com/Project-Helianthus/helianthus-ebusgo
- `helianthus-gateway`: https://github.com/Project-Helianthus/helianthus-gateway
- VR90 emulation protocol docs: https://github.com/Project-Helianthus/helianthus-docs-ebus/blob/main/protocols/ebus-vaillant-vr90-emulation.md
- eBUS overview: https://github.com/Project-Helianthus/helianthus-docs-ebus/blob/main/protocols/ebus-overview.md
- Issue tracker: https://github.com/Project-Helianthus/helianthus-ebus-vdev/issues

## License

GNU Affero General Public License v3.0 — see [LICENSE](LICENSE).

## Gateway zone subscription

The source requests `subscription { zone_update { id state { zone_room_temperature zone_room_humidity } } }`.
It reads the nested `state` for the configured zone ID. Temperature remains in
 degrees Celsius and humidity in percent. Missing or null measurements retain
 each field's last known value; zero is a measurement. Matching zone events
 refresh the existing shared freshness timeout. Reconnection and cancellation
 behavior are unchanged. Previous field spellings are unsupported.

This is a breaking consumer contract change coordinated with the gateway.
Synthetic contract checks do not establish native qualification or physical
validation. Release requires renewed affected security, hardware and candidate
 evidence and the coordinated public documentation contract.
