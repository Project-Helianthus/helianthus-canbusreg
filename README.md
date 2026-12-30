# helianthus-canbusreg

helianthus-canbusreg is the CAN driver; it may map to SemReg through the permitted public packages `semreg/v1`, `semreg/v1/driver`, `semreg/v1/roweval`, `semreg/v1/catalog` and `semreg/v1/operation`, and encodes the frames the documentation defines as commands; frames are sent through the `helianthus-canbus` publication API; interface setup belongs to the transport.

Fail-closed CAN profile registry for Helianthus.

The caller-selected, receive-only [Growatt low-voltage BMS common
projection](https://github.com/Project-Helianthus/helianthus-docs-canbus/blob/main/protocols/growatt/growatt-low-voltage-bms-can-common-projection-v1.md)
exposes only fields shared by the documented V1.04 and V1.08 layouts for one
explicit source interface. It retains raw evidence, never derives a protocol
revision from firmware, and does not alter the separately selected V1.04
profile.

The bounded `GrowattBMSProvider` wraps the existing caller-selected V1.04
qualification replay. Its constructor
`NewGrowattBMSProvider(interfaceIdentity, BMSRevisionV104)` requires an exact
interface name/index and an explicit revision; other revision selections are
rejected. It does not infer a revision from firmware or change
the common-field projection or native admission rules. The native contract
remains owned by [helianthus-docs-canbus](https://github.com/Project-Helianthus/helianthus-docs-canbus).

Inject a `BMSReceiveSource` implementing
`Receive(context.Context) (BMSObservation, error)` and call
`Start(source, generation)`. Each observation supplies value-owned `Evidence`
and the same positive source generation. Generations must increase across
starts, and observation sequences must strictly increase within a generation
(the first sequence may be zero). Wrong-interface, wrong-generation and repeated
or older-sequence observations are discarded before replay and raw publication.
The provider never opens or configures an interface and exposes no send or probe
method. The source must return promptly on context cancellation. `Stop()`
fences publication, cancels and joins the receiver; replacement starts also join
the predecessor before creating a fresh replay. A source that ignores cancellation
can prevent stop or replacement from completing.

`Snapshot()` returns detached status, the latest accepted source-local raw
observation and at most one last accepted V1.04 tuple. Raw and projection
generations identify historical data across restarts. `stopped` means no active
source; `awaiting` means a complete tuple has not been accepted by the current
replay; `receiving` means the replay most recently accepted a tuple; `degraded`
means the source returned an error. These states are not freshness or physical
qualification claims. Source loss, partial or malformed input, stop and restart
preserve the last accepted tuple. A successor cannot combine its partial tuple
with predecessor replay state. Retention is bounded and in memory only; errors
are reported as degraded status without retaining source error text.

Proven: focused synthetic offline lifecycle behavior. Hypothesis: suitability
for production acquisition when composed with a transport owner. Unknown:
physical acceptance, Gree raw/candidate lifecycle, actual interface ownership
and gateway composition. These evidence labels are separate from V1.04 replay
qualification. This partial provider slice makes no physical support or release
closure claim; the API is not stable before Helianthus 1.0.

Provider identifiers use behavior names for selection, replay, LINK, PCS and BMS providers. The offline rename is reproducible with `python3 scripts/rename_provider_names.py`. Native records, qualification and retained partial state are unchanged. Gateway adoption is coordinated in Project-Helianthus/helianthus-gateway#1476.

## Recorded input for a managed CAN driver

Register the factory from `driver.NewFactoryWithRecordedSource(origin, open)`
with the host and use the ordinary instance configuration. The opener takes
the configured interface name and supplies its positive interface index and
two callbacks. An opener can use this signature with standard library types.

```go
func open(name string) (
    index int,
    receive func(context.Context) ([]byte, uint64, time.Duration, error),
    closeInput func() error,
    err error,
)
```

Each receive returns the exact native-endian Linux `struct can_frame` bytes,
the sequence within that open, and elapsed receive time relative to the
nonzero wall-clock `origin` shared by the factory's inputs. Supply nonnegative
offsets and sequences in recorded order. The driver uses that origin for
receipt timestamps and for the age of retained observations. It uses the
configured name and supplied index for native admission. Its regular receive
loop validates the bytes and skips malformed records.

Opens can run concurrently. Provide independent callbacks and input state for
each successful open, including reopen of the same interface. The input
transfers ownership of each returned byte slice to the driver. When idle,
receive can wait for a record and must return promptly on context cancellation.
Other receive errors follow the ordinary managed lifecycle. The driver owns
the successful open and closes it once, potentially while the canceled receive
is returning. A close error is reported through the managed lifecycle. The
opener cleans up any input it fails to open.

Use the recorded factory for receive-only composition. `driver.NewFactory()`
continues to open the live receiver and the eligible live send paths.

## Startup flags

`driver.Factory.BindFlags(fs)` declares the startup flags of the CAN families on
the host's flag set. Call the returned function after parsing. `options` holds
one record per configured instance: the `driver.Config` to plan, the position of
a `-fieldbus-instances` entry (zero for family flags) and, when the instance is
refused, the reason. A refused record is disabled and carries no operands.
`enabled` reports that at least one instance is to be started. The host plans one
instance per record, so it declares each accepted record separately.

| Flag | Default | Accepted value |
| --- | --- | --- |
| `-growatt-bms-can-enabled` | `false` | boolean |
| `-growatt-bms-can-interface` | empty | CAN interface name; required when enabled |
| `-growatt-bms-can-stale-after` | `0s` | positive Go duration when enabled |
| `-growatt-bms-{pcs,link}-can-enabled` | `false` | boolean |
| `-growatt-bms-{pcs,link}-can-interface` | empty | CAN interface name; required when enabled |
| `-growatt-bms-{pcs,link}-can-stale-after` | `0s` | positive Go duration when enabled |
| `-growatt-bms-{pcs,link}-can-project-code` | empty | exact-case project code; LINK uses it for `use_default` entries |
| `-growatt-bms-{pcs,link}-can-release` | empty | four-digit release; LINK uses it for `use_default` entries |
| `-growatt-bms-{pcs,link}-can-native-profile` | empty | `standard`, `extended19` or `parallel` |
| `-growatt-bms-{pcs,link}-can-scope` | empty | `local` or `aggregate`; LINK requires `local` |
| `-growatt-bms-{pcs,link}-can-bank` | empty | `parallel` for the parallel profile, else `ordinary` |
| `-growatt-bms-{pcs,link}-can-context` | empty | JSON array of 1..32 entries, at most 128 KiB, every key required; PCS takes one entry, LINK one per selector |
| `-growatt-bms-pcs-can-native-contract` | empty | empty, `legacy19` or `release11` |
| `-growatt-bms-link-can-source-selectors` | empty | JSON array of 1..32 selectors, at most 16 KiB |
| `-fieldbus-instances` | empty | JSON array of `{"interface": string, "options": object}` |

A flag of a disabled family refuses that family. An interface claimed by more
than one enabled family or declared entry refuses every claimant. A profile stays
with its first accepted instance, family flags first.

## Storage system and battery of a CAN instance

No Growatt CAN profile says which storage system or battery it reports. The
operator can name both in the options of any Growatt instance:

```json
{"profile": "growatt-bms-can-v108", "system": "home", "battery": "stack-a"}
```

Each label has 1 to 128 letters, digits, `.`, `_`, `:`, `@` or `-`, and starts
with a letter or a digit. It names a resource in the asset of its own instance.
Instances in the same asset share each named system or battery of the same kind
and label. Different assets have separate resources, even when their labels
match. In the identifiers below, `<asset-digest>` is the lowercase hexadecimal
SHA-256 of the SemReg home asset ID. The parentless operator slot is
`sha256:` followed by the lowercase hexadecimal SHA-256 of the resource ID.

| Instance options | Resources | Relations |
| --- | --- | --- |
| `system` and `battery` | `can/asset/<asset-digest>/storage-system/@home`, `can/asset/<asset-digest>/storage-battery/@stack-a` | `storage.relation.system_battery` from the system to the battery |
| only one of them | that resource | none |
| none | none | none |

The relation has the `configuration` basis and an `operator` origin. Its
definition is in the
[storage mapping gate](driverdata/families/mapping-gates/growatt-bms-can-storage.md#system-battery-and-pack-membership).
The driver publishes the resources and the relation with the first record that
gives a value, also when the value is only a native member or comes from the
common projection without a `selection`, so an instance that is disabled, not
opened or silent states nothing. They stay when the instance
stops. When the operator changes or removes a label, the next start withdraws
what the options no longer state, before the first record and also on a silent
interface. Each resource or relation also declared by another CAN instance
keeps that instance's evidence and stays in the graph. A relation that another
publisher states for the same system or battery stays as long as both of its
resources stay. A statement that one of them
has no such relation stays as long as that resource stays. Only the source of a
native relation or statement can withdraw it. A system or battery that one names
stays until that record ends, and the relation from the system to the battery is
withdrawn without that wait. If the host refuses a
withdrawal, the driver sends it again until the host takes it, with or without
records. If the host refuses the declaration, the values of the record are
still published and the declaration is sent again with the next record.

The labels do not say which packs the battery has. That relation,
`storage.relation.battery_pack`, is not published: no profile gives a native
ground for it, and the element catalog does not admit an operator's statement.

## Read services and capabilities

With the first fact about a resource, an instance publishes one read service
that names the resource and one read capability of that service. The mapping row
that gives the fact names both definitions, for example `storage.service.pack`
and `storage.capability.read.pack`. Both records carry the native binding, the
source epoch and the driver generation of the reading. A humidity or operation
that is a certified inference names no binding in its own fact; its service names
the binding that the native point was read on.

A resource without an admitted reading has no service. A service states that the
driver can read the resource and not that a value is present: when a reading is
missing, stale or withdrawn, its fact says so and the service stays. Services end
with the session of their instance, and the next session declares them again from
its own records. A cell has a service from the first time that a frame names it as
the highest or lowest cell. The driver publishes no control capability.

## Gree VRF units

The `units` option of a `gree-vrf-can` instance lists the configured units. The
bus does not say which system a unit belongs to or which modules share a
refrigerant circuit, so a unit entry declares both:

```json
{"anchor": "module-a", "unit": 8,
 "system": {"system": "vrf-a", "basis": "commissioning record", "priority": 1},
 "refrigerant_circuit": {"circuit": "circuit-a", "basis": "piping drawing", "priority": 1}}
```

`system` publishes the system mode, operation, fault and outdoor air temperature,
which only the master outdoor unit (coordinate `8`) supplies.
`refrigerant_circuit` publishes the high-side and low-side pressure and the
condensing and evaporating temperature. A module is its own source of a circuit,
and the master also supplies the system temperature values of its circuit. Among
sources of equal priority the latest receipt wins. A member without `priority`
publishes nothing for its subject, and a subject that is not declared stays
absent; the native points are kept either way. The fault and the operation of an
outdoor module need no declaration.

### Retained points of a Gree unit

A unit declares its named numeric registers as retained native points under the
contract `canreg.retained_point`, the same contract as the Growatt batteries. The
node kind is `native.device.` and the device class, and the node names the
configured equipment as its subject. An instance key that is not an identity
token (a letter or a digit, then letters, digits, `.`, `_`, `:`, `@` or `-`) gives
the equipment no identity; its points are then declared without a subject. The
channel is the documented number of the unit within its class: 1 to 4 for
coordinates `8` to `11`, and 1 to 80 for coordinates `32` to `111`.

| Point | Register | Device class | Unit |
| --- | --- | --- | --- |
| `indoor_air_temperature` | `20:00` | `indoor_unit` | `unit.kelvin` |
| `temperature_setpoint` | `73:00` | `indoor_unit` | `unit.kelvin` |
| `relative_humidity` | `20:09` | any known class | `unit.ratio` |
| `wired_remote_humidity` | `20:18` | any known class | `unit.ratio` |
| `module_running_capacity` | `31:85` | `outdoor_unit` | `unit.ratio` |

The points need a complete device identifier with a known class from the data
family. A register of one class is then declared at once and holds no
observation until it arrives. The two humidity points are declared with their
first value, because the class does not say that a unit has the sensor. A value
is stale after `cache_age`, after a withdrawal, and when the address reports
another device identifier. A zero is a value. Reading a point sends nothing.

The mapping follows these public contracts:

- [point names and register coordinates](https://github.com/Project-Helianthus/helianthus-docs-canbus/blob/main/protocols/gree/gree-vrf-can-typed-point-mcp-v1.md#thermal-mapping-point-names);
- [register meanings, value types and native units](https://github.com/Project-Helianthus/helianthus-docs-canbus/blob/main/protocols/gree/gree-vrf-can-dictionary.md#thermal-placement),
  which are °C, percent and per mille;
- [device classes, their identifiers and unit numbers](https://github.com/Project-Helianthus/helianthus-docs-canbus/blob/main/protocols/gree/gree-vrf-can-device-classes.md#classes);
- [the class that supplies each register, and the kelvin and ratio
  conversions](https://github.com/Project-Helianthus/helianthus-docs-semantic/blob/main/api/v1/mappings/gree-vrf-can-thermal-v1.md#read-rows).
  `module_running_capacity` is the native per mille value divided by 1000. Its
  reference capacity is unknown, so it is not a thermal power.

Qualification status of these retained points: the mapping is declared from the
specification and verified offline, with synthetic frames replayed through the
managed driver. It has not been accepted on a physical device. The offline
tests do not show that a given unit sends a register or that its reading is
accurate. The
[qualification card](https://github.com/Project-Helianthus/helianthus-docs-canbus/blob/main/protocols/gree/gree-vrf-can-qualification-card-v1.md#qualification-status-and-handoff)
records physical qualification of the Gree CAN profile as `false`.

These have no retained point and stay available as native members:

- addressed data, whose unit is the destination of the frame and not its source;
- numeric registers without a point name on the protocol pages, among them the
  pressures `31:91` and `31:93` and the temperatures `20:50` to `20:52`, `20:69`
  and `20:6a`;
- modes, faults and other states, which are not quantities.
