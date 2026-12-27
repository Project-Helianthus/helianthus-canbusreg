---
status: "accepted source-specific read-only mapping gate for the low-voltage BMS family over CAN; physical qualification remains false and no transmission is granted"
---

# Low-voltage BMS CAN storage mapping gate

This accepted, source-specific gate states how the CAN profiles of the
low-voltage BMS family map onto `helianthus.pack.storage` at `1.1.0`. It is
not a device support claim and not a physical qualification. Its
machine-readable companion is
[the mapping record](growatt-bms-can-storage.json).

The nine profiles are `v1_04`, `v1_08`, `common`, `pcs_standard`,
`pcs_extended`, `pcs_gauge`, `pcs_parallel`, `link` and `monitor`. The caller
selects one. A profile does not select another profile, and an identifier match
does not. Admission is fail-closed. A partial last-known-good value stays only
until identity or admission fails. Missing evidence is withheld. It is never
replaced with zero.

No bus request, device write or field installation is part of this gate.
`outbound_allowed` is false. The gate publishes no consumer binding. MCP
compatibility and GraphQL parity are unchanged because this gate adds no
consumer surface.

This is the copy of the record that the driver repository keeps. It follows the
[mapping page](https://github.com/Project-Helianthus/helianthus-docs-semantic/blob/main/api/v1/mappings/growatt-bms-can-storage-v1.md)
and adds what the CAN driver of this repository publishes. `emitted` in the
record, and the `Published` column here, are true only where the driver
publishes a fact from the row through its factory. A `mapped` row that is not
published keeps its value among the native members.

## Conversions

Canonical units are SI. A native engineering value keeps its native unit in
the evidence. The canonical value is that engineering value times a factor
plus an offset. The native contract of each profile states the scale from the
raw word to the engineering value.

| Native unit | Canonical unit | Rule |
| --- | --- | --- |
| percent | `unit.ratio` | percent / 100 |
| degree Celsius | `unit.kelvin` | degree Celsius + 273.15 |
| kilowatt-hour | `unit.joule` | kilowatt-hour times 3 600 000 |
| ampere-hour | `unit.ampere_hour` | ampere-hour unchanged |
| volt | `unit.volt` | identity |
| ampere | `unit.ampere` | identity |
| millivolt | `unit.volt` | millivolt / 1000 |
| cycle | `unit.one` | count unchanged |

No mapped row carries a kilowatt-hour quantity. The kilowatt-hour rule is
stated so a later native energy field cannot be given another factor.

The limit and capacity words reach the gate in amperes and ampere-hours:

- V1.04 and V1.08 count the `0x311` current limits in 0.1 A and the `0x314`
  remaining and full charge in 10 mAh. The common projection counts its `0x311`
  current limits in 0.1 A.
- The addressed monitor counts the permitted currents of `0x04050000` in 0.1 A
  and its capacity estimates in 0.1 Ah.
- The PCS standard `0x314` capacities count in 1/100 Ah. The PCS `0x1904` and
  `0x316` capacities and the LINK `0x1803` and `0x180B` capacities have the unit
  that the native contract of the selected release states.

A conversion that is not the identity, and is not an unchanged ampere-hour or
an unchanged count, declares a reversible `unit` loss. Pack current is positive
while charging in the catalog (graph EN-4). Where the native documentation
states that positive is charging, the driver keeps the value; where a profile
states no direction, it publishes the value with
`quality.reason.direction_unstated`. The native sign is kept as a reversible
`provenance` loss.

## Charge direction

`storage.status.charge_direction` is a symbol on the pack.

- `operating_state` of `0x311` (V1.04, V1.08): `0`, soft start, is `starting`;
  `1`, standby, states no direction; `2` is `charging`; `3` is `discharging`.
- `work_mode` of `0x04110000` (monitor): `0`, static, states no direction; `1`
  is `discharging`; `2` is `charging`.

A code without a symbol publishes no charge direction. The status word of the
common projection stays native because V1.04 and V1.08 define its bits
differently.

## Device-reported limits

The current limits of `0x311` (V1.04, V1.08, common projection) and the
permitted currents of `0x04050000` (monitor) are on
`storage.limit.charge_current` and `storage.limit.discharge_current`. A limit
belongs to the pack that states it: the subject is that pack, not an
interface. The charge voltage limit stays native because the
pack has no element for it. Operator-set charge and discharge power targets are
separate from the battery-reported limits.

## Capacity and cycle count

`storage.capacity.remaining` and `storage.capacity.full_charge` are the charge
left and the full charge of the pack. `storage.capacity.charge` is the
cumulative charge; no profile writes it. A LINK `capacity` or
`full_charge_capacity` word is a full capacity and goes to
`storage.capacity.full_charge`. A capacity is not derived into joule.

## Disposition

`mapped` names a fact that `helianthus.pack.storage` at `1.1.0` defines, on a
pack or on a cell. `not_admitted` stays native; its row names the reason in
place of an element.

Grades are `Proven`, `Hypothesis` and `Unknown`. A grade qualifies the row.
It does not qualify a device.

## Reasons a value stays native

| Reason | Meaning |
| --- | --- |
| `no_charge_voltage_limit_element` | The storage pack has no charge voltage limit element. |
| `no_per_cell_voltage_element` | The storage pack has no element for the voltage of each cell; it has the highest and the lowest. |
| `no_insulation_resistance_element` | The storage pack has no insulation resistance element. |
| `no_storage_element_for_enable_or_force_charge` | No storage element states a charge enable, a discharge enable or a force-charge request. |
| `no_storage_element_for_date_and_time` | No storage element states the date and time of the device. |
| `no_storage_element_for_derating` | No storage element states why the device limits its power. |
| `limit_scale_not_stated` | The profile states no scale for the limit word or code. |
| `limit_quantity_unassigned` | The profile does not assign a quantity to the word. |
| `unit_not_stated` | The profile states a scale and no unit. |
| `capacity_unit_unassigned` | The profile states no unit for the word. |
| `capacity_field_is_not_stated_as_full_capacity` | The profile does not call this capacity the full capacity. |
| `full_capacity_is_supplied_by_0x316` | A second statement of the full capacity; the 0x316 word supplies the fact. |
| `integer_byte_order_not_stated` | The document does not state the byte order of the counter. |
| `accumulator_is_not_ampere_hour` | The accumulator has no conversion to a charge. |
| `multiplexer_selects_the_quantity` | A multiplexer selects which voltage the word holds. |
| `spread_is_not_a_cell_voltage` | A spread is not the voltage of a cell. |
| `mean_is_not_a_cell_or_an_extremum` | A mean is neither one cell nor the highest or lowest cell. |
| `sum_is_not_one_cell_voltage` | A sum of cells is not the voltage of one cell. |
| `output_port_is_not_pack_voltage` | The output-port voltage is not the pack voltage. |
| `port_voltage_is_not_pack_voltage` | The port voltage is not the pack voltage. |
| `frame_states_no_index_for_the_maximum_cell` | The frame gives no cell number for the highest voltage. |
| `cell_index_is_local_to_a_reported_location` | The cell number is local to a reported stack location, not to the pack. |
| `no_cell_number_for_this_temperature` | The frame gives no cell number for this temperature. |
| `temperature_position_is_not_a_cell_number` | The position is a sensor, a channel or is not stated to be a cell. |
| `gate_declares_no_cell_temperature` | The frame numbers the cell; this gate publishes the voltage extrema on cells and no cell temperature. |
| `extreme_cell_state_of_charge_is_not_the_pack` | The highest or lowest state of charge is not that of the pack. |
| `chemistry_codes_not_stated` | The profile does not state which chemistry each code means. |
| `chemistry_codes_name_no_single_battery_type` | The ternary code does not say which battery type symbol applies, so this gate declares no crosswalk. |
| `no_revision_selected_to_define_the_bits` | The common projection selects no revision, so the bits have no names. |
| `revisions_define_the_status_bits_differently` | V1.04 and V1.08 define bits 10 and 11 of the status word differently. |
| `revisions_define_the_temperature_differently` | V1.04 gives a highest cell temperature and V1.08 an average temperature here. |
| `status_hints_state_no_charge_direction` | The status bits name no charge or discharge state. |
| `no_condition_class_stated_for_the_bits` | The profile states no alarm, protection or warning class that the gate can use. |

## Pack facts by profile

The limits, capacities, cycle count and charge direction are on the pack for
each profile that states them.

| Element | Profiles |
| --- | --- |
| `storage.limit.charge_current` | `v1_04`, `v1_08`, `common`, `monitor` |
| `storage.limit.discharge_current` | `v1_04`, `v1_08`, `common`, `monitor` |
| `storage.capacity.remaining` | `v1_04`, `v1_08`, `pcs_standard`, `pcs_extended`, `link`, `monitor` |
| `storage.capacity.full_charge` | `v1_04`, `v1_08`, `pcs_standard`, `pcs_extended`, `pcs_gauge`, `link`, `monitor` |
| `storage.state.cycle_count` | `v1_04`, `v1_08`, `pcs_standard`, `pcs_extended`, `pcs_gauge`, `pcs_parallel`, `link`, `monitor` |
| `storage.status.charge_direction` | `v1_04`, `v1_08`, `monitor` |

## Dimensions and qualifiers

The dimensions are pack, module, cell and interface. Bank and slot are
qualifiers, not dimensions. A parallel row carries `bank=caller_resolved_bank`
because the frame does not select the bank. A slot report, standard or
parallel, carries `slot=reporting_slot`. A stack row
carries `slot=stack_address`. A LINK row carries `slot=module_source`: the pack
of a LINK fact is the pack of the sending module. A per-cell row carries
`slot=cell_index`, and a temperature slot carries `slot=sensor_index`.

## Resources

The gate states the resources asked for by section 15 of the
[graph contract](https://github.com/Project-Helianthus/helianthus-docs-semantic/blob/main/api/v1/graph.md).

| Kind | Anchor class | Basis | Anchor source | Scheme | Parent kind |
| --- | --- | --- | --- | --- | --- |
| Pack, `resource.battery_pack` | equipment | `operator_slot` | `operator_label` | none listed | none |
| Module, `resource.battery_module` | component | `operator_slot` | `operator_label` | none listed | `resource.battery_pack` |
| Cell, `resource.battery_cell` | component | `native_slot` | `native_position` | none listed | `resource.battery_pack` |
| System, `resource.storage_system` | function | `operator_slot` | `operator_label` | none listed | none |
| Battery, `resource.battery` | equipment | `operator_slot` | `operator_label` | none listed | none |

The pack is anchored by an operator label. The catalog lists no identification
scheme for this family, so no pack token is recorded as stable. Its stability
is Unknown.

No profile gives a system or a battery a persistent identifier. Both exist only
where the operator declares them with a label. A configured instance, an
interface or a profile does not create one. The gate publishes no fact on them.

A cell is named by the cell index that the frame states, as carried, in the
slot `cell-<index>` under its pack. The highest and the lowest voltage are
facts of the cell that the index names; when the index changes, the fact
belongs to another cell. An index names a cell only where it is local to the
pack that states the frame. An aggregate view of a gateway states an index
local to one of its stacks, so that view names no cell. The `0x330` cell number
is local to a reported stack location and stays native.

Profiles that state no cell index publish no cell: `common`, `pcs_gauge`.
The LINK frame gives a cell number for the lowest voltage and none for the
highest, so its highest voltage stays native.

A module is declared below its pack where the profile names one, in the slot
`module-<n>`, and its cells are below it. A LINK module is the configured
source address. A PCS module is the slot of a `0x327` slot report, which is
admitted only when it is the configured slot. The cells of every other frame
are below the pack. A module or cell is declared only when a frame names a cell.

In every fact key, the value of the subject dimension is the
gateway-allocated resource identifier of that pack or cell.

The gate publishes no string or interface. It states one relation,
`storage.relation.system_battery`, under
[System, battery and pack membership](#system-battery-and-pack-membership).
Every other Storage relation stays unknown, not absent.
The gate states no containment relation, so a graph cut reports
`anchor_parent_unresolved` for each module and cell: the resource keeps its
identity and is not presented under a parent. A second view of the pack joins only by an
operator declaration. The profile and the interface name are provenance
selectors. The interface name is never an anchor and never identity evidence.
The gate states no plane membership.

## System, battery and pack membership

The native contract states what each profile reports about packs, batteries and
systems, and keeps native evidence, operator configuration and unknown
membership apart
([pack and battery membership](https://github.com/Project-Helianthus/helianthus-docs-canbus/blob/main/protocols/growatt/growatt-low-voltage-bms-can-common-projection-v1.md#pack-and-battery-membership)).
The [element catalog](https://github.com/Project-Helianthus/helianthus-docs-semantic/blob/main/api/v1/element-catalog-v1.json) states which basis each
relation admits.

- `storage.relation.system_battery`, from `resource.storage_system` to
  `resource.battery`, admits only `configuration`. The gate states it when the
  operator names one system and one battery, each by its home asset, kind and
  label. A resource with an equal label in another asset never takes the place
  of a named one: the statement then gives no edge. The origin is `operator`. No
  native profile is involved, so the end of a session or of a source epoch does
  not end it. It ends by explicit withdrawal. Without the statement it is
  unknown, not absent.
- `storage.relation.battery_pack`, from `resource.battery` to
  `resource.battery_pack`, admits only `gate_rule`, which derives the relation
  from native structure. No scope below has a native ground, so the gate does
  not state it. The rule of another battery protocol is not a ground here.

A resource and its label do not state a relation. The parent of an anchor, a
count, an equal address or serial, a shared bus and frames close in time do not
state one either.

### What pack membership needs

An operator can say which packs form a battery, and the native contract permits
that. The catalog does not admit the basis. The change that it needs is in the
catalog: the `basis_classes` of `storage.relation.battery_pack` go from
`gate_rule` to `configuration` and `gate_rule`. The rule table of
[the catalog generator](https://github.com/Project-Helianthus/helianthus-docs-semantic/blob/main/scripts/generate_element_catalog_v1.py)
holds the value. This gate then has to
add the relation with the limits of the native contract:

- the statement names the pack in one exact reporting context, including the
  session for LINK and the identity epoch for PCS;
- it ends when that session or epoch ends, or when the association changes. A
  relation with a `configuration` basis stays until it is withdrawn
  ([graph rule REL-5](https://github.com/Project-Helianthus/helianthus-docs-semantic/blob/main/api/v1/graph.md#73-rules)), so the publisher withdraws it.

Until then the operator can declare the system and its batteries, and each pack
stays without a battery.

## Native grounds for pack membership

Pack membership is unknown, not absent, in every scope. The last two columns
give the premise that is missing.

| Profile | Scope | A native report names at most | Missing premise | Meaning |
| --- | --- | --- | --- | --- |
| `v1_04` | `whole_profile` | `address_of_a_pack_with_a_reported_fault_or_update` | `packs_of_the_parallel_connection_are_not_listed` | The document counts the batteries in parallel and lists none; it defines neither battery nor system. |
| `v1_08` | `whole_profile` | `serial_of_one_battery_id` | `battery_id_is_not_mapped_to_a_pack` | No statement maps a battery ID to a pack, or two battery IDs to one parallel connection. |
| `common` | `whole_profile` | `no_pack` | `projection_carries_no_pack_identity` | The projection has a pack count and no pack ID or serial. |
| `pcs_standard` | `local` | `serial_of_one_slot_of_the_endpoint` | `slots_are_not_stated_to_be_one_battery` | No statement says that the slots of an endpoint are one battery, or that the list is complete. |
| `pcs_standard` | `aggregate` | `no_pack` | `contributing_packs_are_not_named` | A summary value names no pack that contributed; a count does not name one. |
| `pcs_extended` | `local_and_aggregate` | `address_of_a_stack` | `packs_in_each_stack_are_not_named` | The source address names a stack endpoint; no frame names the packs in it. |
| `pcs_gauge` | `local` | `no_pack` | `gauge_frames_carry_no_pack_identifier` | The gauge frames 0x315 and 0x316 carry no slot, address or serial. |
| `pcs_parallel` | `local` | `serial_of_one_module_of_a_group_address` | `group_address_is_not_stated_to_be_one_battery` | No statement says that one group address is one battery, or that two are not. |
| `pcs_parallel` | `aggregate` | `no_pack` | `contributing_groups_and_modules_are_not_named` | No field of a coordinator summary is assigned to a serial, group or module. |
| `link` | `local` | `serial_of_one_module_source` | `stack_of_the_module_sources_is_not_identified` | No frame says which stack the sources belong to or which modules the coordinator accepted. |
| `link` | `aggregate` | `no_pack` | `aggregated_sources_are_not_named` | The coordinator gives a module count and does not say which sources it counted. |
| `monitor` | `whole_profile` | `address_pair_of_one_bmu_and_one_bcu` | `bcu_is_not_defined_as_a_battery` | The profile does not define a BCU as a battery, and no record names its parent. |

A gauge frame has no slot, so its row rests on the local layout of the PCS
contract. The membership section of the native contract has no row of its own
for the gauge frames.

## Membership examples

The examples are synthetic. The record holds each statement with the resources
that it can name, and the validator decides each one again.

| Example | Relation | Basis | Outcome | Reason |
| --- | --- | --- | --- | --- |
| `one_system_and_one_battery` | `storage.relation.system_battery` | `configuration` | `stated` | none |
| `second_battery_of_the_system` | `storage.relation.system_battery` | `configuration` | `stated` | none |
| `system_and_battery_with_equal_labels` | `storage.relation.system_battery` | `configuration` | `stated` | none |
| `battery_homed_in_another_asset` | `storage.relation.system_battery` | `configuration` | `stated` | none |
| `equal_label_in_an_asset_not_named` | `storage.relation.system_battery` | `configuration` | `unknown_not_absent` | `endpoint_absent` |
| `system_from_a_foreign_source` | `storage.relation.system_battery` | `configuration` | `unknown_not_absent` | `system_homed_in_another_asset` |
| `two_batteries_with_one_label` | `storage.relation.system_battery` | `configuration` | `unknown_not_absent` | `ambiguous_identity` |
| `battery_not_declared` | `storage.relation.system_battery` | `configuration` | `unknown_not_absent` | `endpoint_absent` |
| `system_not_declared` | `storage.relation.system_battery` | `configuration` | `unknown_not_absent` | `endpoint_absent` |
| `battery_named_by_a_native_position` | `storage.relation.system_battery` | `configuration` | `unknown_not_absent` | `identity_not_supported` |
| `pack_in_place_of_the_battery` | `storage.relation.system_battery` | `configuration` | `unknown_not_absent` | `endpoint_kind_mismatch` |
| `parent_anchor_alone` | `storage.relation.system_battery` | `configuration` | `unknown_not_absent` | `evidence_is_not_an_operator_statement` |
| `equal_bus_and_count` | `storage.relation.system_battery` | `configuration` | `unknown_not_absent` | `evidence_is_not_an_operator_statement` |
| `withdrawn_statement` | `storage.relation.system_battery` | `configuration` | `unknown_not_absent` | `statement_withdrawn` |
| `system_membership_as_a_gate_rule` | `storage.relation.system_battery` | `gate_rule` | `unknown_not_absent` | `basis_class_not_admitted` |
| `configuration_with_a_native_origin` | `storage.relation.system_battery` | `configuration` | `unknown_not_absent` | `origin_disagrees_with_basis` |
| `invented_relation` | `storage.relation.system_pack` | `configuration` | `unknown_not_absent` | `relation_not_member` |
| `pack_membership_by_the_operator` | `storage.relation.battery_pack` | `configuration` | `unknown_not_absent` | `basis_class_not_admitted` |
| `pack_membership_as_a_native_observation` | `storage.relation.battery_pack` | `native_observation` | `unknown_not_absent` | `basis_class_not_admitted` |
| `packs_of_local_pcs_slots` | `storage.relation.battery_pack` | `gate_rule` | `unknown_not_absent` | `slots_are_not_stated_to_be_one_battery` |
| `packs_of_a_pcs_aggregate` | `storage.relation.battery_pack` | `gate_rule` | `unknown_not_absent` | `contributing_packs_are_not_named` |
| `packs_of_link_module_sources` | `storage.relation.battery_pack` | `gate_rule` | `unknown_not_absent` | `stack_of_the_module_sources_is_not_identified` |
| `packs_of_a_link_module_count` | `storage.relation.battery_pack` | `gate_rule` | `unknown_not_absent` | `aggregated_sources_are_not_named` |
| `rule_of_the_rs485_battery` | `storage.relation.battery_pack` | `gate_rule` | `unknown_not_absent` | `native_scope_not_of_this_contract` |

## Reasons a statement gives no edge

An example with a `gate_rule` basis in a scope above has the missing premise of
that scope as its reason. The other reasons are:

| Reason | Meaning |
| --- | --- |
| `relation_not_member` | The catalog has no such relation. |
| `basis_class_not_admitted` | The catalog does not admit the basis for the relation. |
| `origin_disagrees_with_basis` | The origin is not the one that the basis requires. |
| `native_scope_not_of_this_contract` | The native scope is not one of the scopes above. |
| `relation_not_stated_by_this_gate` | The gate does not state the relation. |
| `evidence_is_not_an_operator_statement` | A parent anchor, a count, an address or a shared bus is not a statement of the operator. |
| `statement_withdrawn` | The operator withdrew the statement. |
| `endpoint_kind_mismatch` | The relation does not admit the kind of an endpoint. |
| `endpoint_absent` | The named asset has no declared resource of that kind with the label. |
| `ambiguous_identity` | Two resources of that kind have the label in the named asset. |
| `identity_not_supported` | The endpoint is not anchored by an operator label. |
| `system_homed_in_another_asset` | Another asset publishes the system, and only that asset publishes its relations. |

## Subjects and measurement points

| Storage fact | Subject kind | Measurement point |
| --- | --- | --- |
| `storage.pack.voltage` | `resource.battery_pack` | `pack_terminals` |
| `storage.pack.current` | `resource.battery_pack` | `pack_terminals` |
| `storage.limit.charge_current` | `resource.battery_pack` | `pack_terminals` |
| `storage.limit.discharge_current` | `resource.battery_pack` | `pack_terminals` |
| `storage.capacity.remaining` | `resource.battery_pack` | `pack_as_a_whole` |
| `storage.capacity.full_charge` | `resource.battery_pack` | `pack_as_a_whole` |
| `storage.state.soc` | `resource.battery_pack` | `pack_as_a_whole` |
| `storage.state.soh` | `resource.battery_pack` | `pack_as_a_whole` |
| `storage.temperature.pack` | `resource.battery_pack` | `pack_as_a_whole` |
| `storage.state.cycle_count` | `resource.battery_pack` | `pack_as_a_whole` |
| `storage.status.charge_direction` | `resource.battery_pack` | `pack_as_a_whole` |
| `storage.cell.voltage_maximum` | `resource.battery_cell` | `cell_extremum` |
| `storage.cell.voltage_minimum` | `resource.battery_cell` | `cell_extremum` |

## Cell resources

Each row maps one voltage extremum onto the cell that the index at the stated
frame position names. The driver of this repository declares that cell and
publishes the fact on it. A later frame that names another cell moves the fact.
A frame that names no cell takes the earlier value away. A V1.04 index names a
cell from 1 to 16; the other profiles state no range and the index is taken as
carried. A PCS `0x319` or `0x1905` index names a cell only for a selection of
local scope. The LINK voltage needs a selection whose group states its unit
(L2 or L8). The driver publishes no cell of a `0x64X` or monitor frame.

| Profile | Source | Frame | Index bytes | Element |
| --- | --- | --- | --- | --- |
| `v1_04` | `maximum_cell_voltage` | `0x319` | B5 | `storage.cell.voltage_maximum` |
| `v1_04` | `minimum_cell_voltage` | `0x319` | B6 | `storage.cell.voltage_minimum` |
| `v1_08` | `maximum_cell_voltage` | `0x319` | B5 | `storage.cell.voltage_maximum` |
| `v1_08` | `minimum_cell_voltage` | `0x319` | B6 | `storage.cell.voltage_minimum` |
| `pcs_standard` | `maximum_cell_voltage` | `0x319` | B5 | `storage.cell.voltage_maximum` |
| `pcs_standard` | `minimum_cell_voltage` | `0x319` | B6 | `storage.cell.voltage_minimum` |
| `pcs_standard` | `slot_maximum_cell_voltage` | `0x327` | B5 | `storage.cell.voltage_maximum` |
| `pcs_standard` | `slot_minimum_cell_voltage` | `0x327` | B6 | `storage.cell.voltage_minimum` |
| `pcs_extended` | `maximum_cell_voltage` | `0x1905` | B0-B1 | `storage.cell.voltage_maximum` |
| `pcs_extended` | `minimum_cell_voltage` | `0x1905` | B4-B5 | `storage.cell.voltage_minimum` |
| `pcs_parallel` | `maximum_cell_voltage` | `0x64X` | B0 | `storage.cell.voltage_maximum` |
| `pcs_parallel` | `minimum_cell_voltage` | `0x64X` | B4 | `storage.cell.voltage_minimum` |
| `pcs_parallel` | `slot_maximum_cell_voltage` | `0x327` | B5 | `storage.cell.voltage_maximum` |
| `pcs_parallel` | `slot_minimum_cell_voltage` | `0x327` | B6 | `storage.cell.voltage_minimum` |
| `link` | `minimum_cell_voltage` | `0x1806` | B3 | `storage.cell.voltage_minimum` |
| `monitor` | `maximum_cell_voltage` | `0x04020000` | B4-B5 | `storage.cell.voltage_maximum` |
| `monitor` | `minimum_cell_voltage` | `0x04020000` | B6-B7 | `storage.cell.voltage_minimum` |

The monitor document leaves the index base of its positions to the profile.
The slot holds the position as carried.

## Values stated twice

Where one profile states a pack value twice, the supplier gives the fact. A
source ranked below it gives the fact only while the supplier gives none. A
source that stays native gives none.

| Profile | Element | Supplier | Ranked below | Stays native |
| --- | --- | --- | --- | --- |
| `pcs_gauge` | `storage.capacity.full_charge` | `full_charge_capacity` | none | `full_charge_capacity_estimate` |
| `link` | `storage.capacity.full_charge` | `capacity` | `full_charge_capacity` | none |
| `link` | `storage.state.soc` | `fine_state_of_charge` | `whole_state_of_charge` | none |
| `link` | `storage.temperature.pack` | `fine_average_temperature` | `average_temperature` | none |

## Mapped values the driver does not publish

| Profile | Reason | Sources |
| --- | --- | --- |
| `pcs_standard` | `no_binding_for_this_source` | `remaining_capacity`, `full_charge_capacity`, `cycle_count`, `slot_voltage`, `slot_current` |
| `pcs_extended` | `no_binding_for_this_source` | `full_charge_capacity`, `remaining_capacity`, `cycle_count`, `state_of_health` |
| `pcs_gauge` | `no_binding_for_this_source` | `full_charge_capacity`, `fine_cycle_count` |
| `pcs_parallel` | `driver_does_not_evaluate_this_frame` | `summary_current`, `state_of_charge` |
| `pcs_parallel` | `no_binding_for_this_source` | `cycle_count`, `maximum_cell_voltage`, `minimum_cell_voltage`, `slot_voltage`, `slot_current` |
| `monitor` | `no_cell_resource_configured` | `maximum_cell_voltage`, `minimum_cell_voltage` |

## Why a mapped value is not published

| Reason | Meaning |
| --- | --- |
| `no_cell_resource_configured` | The driver resolves no cell resource for this profile, so the cell value stays among the native members. |
| `no_binding_for_this_source` | No row table binds an element to this source; the value stays among the native members. |
| `driver_does_not_evaluate_this_frame` | A row table binds this value and the driver does not evaluate the frame. |

## Profiles

## v1_04

Selector `growatt.bms.low_voltage.can.v1_04`. The caller selects this profile. It does not select any other profile.

| Source | Frame | Element or reason | Dimension | Qualifiers | Conversion | Disposition | Published | Grade |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `charge_voltage_limit` | `0x311` | `no_charge_voltage_limit_element` | `interface` | none | `identity` | `not_admitted` | no | Proven |
| `charge_current_limit` | `0x311` | `storage.limit.charge_current` | `pack` | none | `identity` | `mapped` | yes | Proven |
| `discharge_current_limit` | `0x311` | `storage.limit.discharge_current` | `pack` | none | `identity` | `mapped` | yes | Proven |
| `operating_state` | `0x311` | `storage.status.charge_direction` | `pack` | none | `operating_state_code_to_charge_direction` | `mapped` | yes | Proven |
| `pack_voltage` | `0x313` | `storage.pack.voltage` | `pack` | none | `identity` | `mapped` | yes | Proven |
| `pack_current` | `0x313` | `storage.pack.current` | `pack` | none | `identity` | `mapped` | yes | Proven |
| `maximum_cell_temperature` | `0x313` | `no_cell_number_for_this_temperature` | `cell` | none | `celsius_plus_273_15` | `not_admitted` | no | Hypothesis |
| `state_of_charge` | `0x313` | `storage.state.soc` | `pack` | none | `percent_over_100` | `mapped` | yes | Proven |
| `state_of_health` | `0x313` | `storage.state.soh` | `pack` | none | `percent_over_100` | `mapped` | yes | Proven |
| `remaining_capacity` | `0x314` | `storage.capacity.remaining` | `pack` | none | `ampere_hour_unchanged` | `mapped` | yes | Proven |
| `full_charge_capacity` | `0x314` | `storage.capacity.full_charge` | `pack` | none | `ampere_hour_unchanged` | `mapped` | yes | Proven |
| `cell_voltage_spread` | `0x314` | `spread_is_not_a_cell_voltage` | `cell` | none | `millivolt_to_volt` | `not_admitted` | no | Proven |
| `cycle_count` | `0x314` | `storage.state.cycle_count` | `pack` | none | `count_unchanged` | `mapped` | yes | Proven |
| `cell_voltage` | `0x315` | `no_per_cell_voltage_element` | `cell` | slot=cell_index | `millivolt_to_volt` | `not_admitted` | no | Proven |
| `maximum_cell_voltage` | `0x319` | `storage.cell.voltage_maximum` | `cell` | none | `millivolt_to_volt` | `mapped` | yes | Proven |
| `minimum_cell_voltage` | `0x319` | `storage.cell.voltage_minimum` | `cell` | none | `millivolt_to_volt` | `mapped` | yes | Proven |
| `chemistry` | `0x319` | `chemistry_codes_not_stated` | `pack` | none | `none` | `not_admitted` | no | Proven |
| `enable_and_force_charge_bits` | `0x319` | `no_storage_element_for_enable_or_force_charge` | `pack` | none | `none` | `not_admitted` | no | Proven |
| `build_date_time` | `0x320` | `no_storage_element_for_date_and_time` | `pack` | none | `unassigned` | `not_admitted` | no | Proven |

### Qualified pack observations

These observations apply to admitted `v1_04` frames on the existing pack
dimension. The mapping is qualified for this profile. Physical qualification
is separate. Retain the source frame, decoded native fields and observation
time, including status and reserved bits.

The native contract covers the frame layout and status interpretation of
V1.04 Rev_04: the `0x311` operating state, the `0x312` bit assignments and the
`0x313`
measurements.
[Native CAN contract](https://github.com/Project-Helianthus/helianthus-docs-canbus/blob/main/protocols/growatt/low-voltage-bms-can-v104.md).

`storage.pack.power` is the voltage in volts multiplied by the current in
amperes from the same `0x313` frame, in watts. It keeps the source sign: the
document states no current direction, so the current and the power carry
`quality.reason.direction_unstated`. Mark its origin `derived` and retain
references to both input observations and their common frame. If either operand
is unavailable, withhold a new result. A retained input from a different frame
cannot supply the missing operand. Any permitted last-known-good power keeps
its original evidence and observation time.

The declared crosswalk for `storage.status.operating` uses bits 0–1 of the
`0x311` status word. Charging (`2`) and discharging (`3`) both map to
`storage.status.operating.active`. Standby (`1`) maps to
`storage.status.operating.standby`. Soft-starting (`0`) has no operating symbol.
The same field gives `storage.status.charge_direction`, as stated under
[Charge direction](#charge-direction).

For `0x312`, the named bits below are listed from bit 7 to bit 0. Byte
offsets are zero-based, and “reserved” entries stay native only.

| Condition | Byte offset | Bit names, 7 through 0 |
| --- | --- | --- |
| Protection | 0 | discharge over-current, charge over-current, short-circuit discharge, cell over-voltage, cell under-voltage, module over-voltage, module under-voltage, soft-start failure |
| Protection | 1 | discharge over-temperature, charge over-temperature, discharge under-temperature, charge under-temperature, system error, delta-voltage failure, reserved, reserved |
| Warning | 2 | discharge over-current, charge over-current, reserved, cell over-voltage, cell under-voltage, module over-voltage, module under-voltage, reserved |
| Warning | 3 | discharge over-temperature, charge over-temperature, discharge under-temperature, charge under-temperature, reserved, delta-voltage failure, warning before shutdown, internal communication failure |

If any named protection bit is set, publish `storage.status.protection.active`.
If any named warning bit is set, publish `storage.status.warning.present`.
When all named bits in a group are clear in an admitted frame, its symbol is
`storage.status.protection.clear` or `storage.status.warning.clear` for that
frame's observation time only. A missing or rejected frame supplies no clear
value. Retained clear evidence describes only its original frame and makes no
current battery-health claim. There is no `storage.status.alarm` mapping.

The three status mappings declare `symbol` loss with `reversible: false`.
Operating `active` loses the distinction between charging and discharging.
Protection `active` and warning `present` lose which named bits were set.
Exact native recovery requires the original admitted frame's status word or
the corresponding protection or warning bytes.

`storage.status.faults` and `storage.status.charge_faults` list the fault
members whose protection bits of `0x312` are set, by the masks of the record.
A frame with none of them gives two empty lists.

## v1_08

Selector `growatt.bms.low_voltage.can.v1_08`. The caller selects this profile. It does not select any other profile.

| Source | Frame | Element or reason | Dimension | Qualifiers | Conversion | Disposition | Published | Grade |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `charge_voltage_limit` | `0x311` | `no_charge_voltage_limit_element` | `interface` | none | `identity` | `not_admitted` | no | Proven |
| `charge_current_limit` | `0x311` | `storage.limit.charge_current` | `pack` | none | `identity` | `mapped` | yes | Proven |
| `discharge_current_limit` | `0x311` | `storage.limit.discharge_current` | `pack` | none | `identity` | `mapped` | yes | Proven |
| `operating_state` | `0x311` | `storage.status.charge_direction` | `pack` | none | `operating_state_code_to_charge_direction` | `mapped` | yes | Proven |
| `derating_reason` | `0x312` | `no_storage_element_for_derating` | `pack` | none | `none` | `not_admitted` | no | Proven |
| `pack_voltage` | `0x313` | `storage.pack.voltage` | `pack` | none | `identity` | `mapped` | yes | Proven |
| `pack_current` | `0x313` | `storage.pack.current` | `pack` | none | `identity` | `mapped` | yes | Proven |
| `average_temperature` | `0x313` | `storage.temperature.pack` | `pack` | none | `celsius_plus_273_15` | `mapped` | yes | Proven |
| `state_of_charge` | `0x313` | `storage.state.soc` | `pack` | none | `percent_over_100` | `mapped` | yes | Proven |
| `state_of_health` | `0x313` | `storage.state.soh` | `pack` | none | `percent_over_100` | `mapped` | yes | Proven |
| `remaining_capacity` | `0x314` | `storage.capacity.remaining` | `pack` | none | `ampere_hour_unchanged` | `mapped` | yes | Proven |
| `full_charge_capacity` | `0x314` | `storage.capacity.full_charge` | `pack` | none | `ampere_hour_unchanged` | `mapped` | yes | Proven |
| `cell_voltage_spread` | `0x314` | `spread_is_not_a_cell_voltage` | `cell` | none | `millivolt_to_volt` | `not_admitted` | no | Proven |
| `cycle_count` | `0x314` | `storage.state.cycle_count` | `pack` | none | `count_unchanged` | `mapped` | yes | Proven |
| `cell_voltage` | `0x315` | `no_per_cell_voltage_element` | `cell` | slot=cell_index | `millivolt_to_volt` | `not_admitted` | no | Proven |
| `maximum_cell_voltage` | `0x319` | `storage.cell.voltage_maximum` | `cell` | none | `millivolt_to_volt` | `mapped` | yes | Proven |
| `minimum_cell_voltage` | `0x319` | `storage.cell.voltage_minimum` | `cell` | none | `millivolt_to_volt` | `mapped` | yes | Proven |
| `battery_type` | `0x319` | `chemistry_codes_name_no_single_battery_type` | `pack` | none | `none` | `not_admitted` | no | Proven |
| `enable_and_force_charge_bits` | `0x319` | `no_storage_element_for_enable_or_force_charge` | `pack` | none | `none` | `not_admitted` | no | Proven |
| `highest_cell_temperature` | `0x322` | `gate_declares_no_cell_temperature` | `cell` | none | `celsius_plus_273_15` | `not_admitted` | no | Proven |
| `lowest_cell_temperature` | `0x322` | `gate_declares_no_cell_temperature` | `cell` | none | `celsius_plus_273_15` | `not_admitted` | no | Proven |
| `extreme_cell_states_of_charge` | `0x322` | `extreme_cell_state_of_charge_is_not_the_pack` | `cell` | none | `percent_over_100` | `not_admitted` | no | Proven |

### Qualified pack observations

These observations apply to admitted `v1_08` frames on the existing pack
dimension, under the
[native CAN contract](https://github.com/Project-Helianthus/helianthus-docs-canbus/blob/main/protocols/growatt/low-voltage-bms-can-v108.md)
for V1.08. `storage.pack.power`, `storage.status.operating` and
`storage.status.charge_direction` follow the same rules as for `v1_04`.

The protection and warning bits are in two frames: bytes 0 to 3 of `0x312` and
bytes 4 to 7 of `0x323`. Named bits are listed from bit 7 to bit 0.

| Condition | Frame and byte | Bit names, 7 through 0 |
| --- | --- | --- |
| Protection | 0x312 byte 0 | discharge over-current, charge over-current, short-circuit discharge, cell over-voltage, cell under-voltage, module over-voltage, module under-voltage, soft-start failure |
| Protection | 0x312 byte 1 | discharge over-temperature, charge over-temperature, discharge under-temperature, charge under-temperature, system error, delta-voltage failure, parallel failure, parallel-version disagreement |
| Protection | 0x323 byte 4 | total-current sample fault, cell lost, analog-front-end communication fault, hardware fault, precharge failure, external communication fault, discharge over-power, charge over-power |
| Protection | 0x323 byte 5 | primary-to-secondary voltage difference, parallel fault, hardware over-current, hardware over-voltage, bus reverse connection, calibration-parameter load fault, load-side voltage sample fault, total-voltage sample fault |
| Protection | 0x323 byte 6 | reserved, reserved, reserved, reserved, main-path open, discharge-limit failure, charge-limit failure, hardware discharge over-current |
| Warning | 0x312 byte 2 | discharge over-current, charge over-current, reserved, cell over-voltage, cell under-voltage, module over-voltage, module under-voltage, reserved |
| Warning | 0x312 byte 3 | discharge over-temperature, charge over-temperature, discharge under-temperature, charge under-temperature, reserved, delta-voltage failure, warning before shutdown, internal communication failure |
| Warning | 0x323 byte 7 | reserved, reserved, reserved, reserved, internal discharge circulation, internal charge circulation, discharge over-power, charge over-power |

A set named bit in either frame gives `storage.status.protection.active` or
`storage.status.warning.present`. A `clear` symbol needs all named bits of the
latest admitted frame of each identifier clear, and it rests on both frames.
A frame without a set bit, while the latest other frame has one, gives no new
value. A frame without a set bit, before the other frame has arrived, gives no
value and ends an earlier report of the same condition. The documents state no
period, so no age bound applies to the other frame. A rejected frame changes
nothing. Exact native recovery requires the admitted frames.

## common

Selector `growatt.bms.low_voltage.can.common_projection.v1`. The caller selects this profile. It does not select any other profile.

| Source | Frame | Element or reason | Dimension | Qualifiers | Conversion | Disposition | Published | Grade |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `charge_voltage_limit` | `0x311` | `no_charge_voltage_limit_element` | `interface` | none | `identity` | `not_admitted` | no | Proven |
| `charge_current_limit` | `0x311` | `storage.limit.charge_current` | `pack` | none | `identity` | `mapped` | yes | Proven |
| `discharge_current_limit` | `0x311` | `storage.limit.discharge_current` | `pack` | none | `identity` | `mapped` | yes | Proven |
| `status_word` | `0x311` | `revisions_define_the_status_bits_differently` | `pack` | none | `none` | `not_admitted` | no | Proven |
| `protection_and_warning_status_word` | `0x312` | `no_revision_selected_to_define_the_bits` | `pack` | none | `none` | `not_admitted` | no | Proven |
| `pack_voltage` | `0x313` | `storage.pack.voltage` | `pack` | none | `identity` | `mapped` | yes | Proven |
| `pack_current` | `0x313` | `storage.pack.current` | `pack` | none | `identity` | `mapped` | yes | Proven |
| `temperature` | `0x313` | `revisions_define_the_temperature_differently` | `pack` | none | `celsius_plus_273_15` | `not_admitted` | no | Proven |
| `state_of_charge` | `0x313` | `storage.state.soc` | `pack` | none | `percent_over_100` | `mapped` | yes | Proven |
| `state_of_health` | `0x313` | `storage.state.soh` | `pack` | none | `percent_over_100` | `mapped` | yes | Proven |

## pcs_standard

Selector `growatt.bms.low_voltage.can.pcs.standard`. The caller selects this profile. It does not select any other profile.

| Source | Frame | Element or reason | Dimension | Qualifiers | Conversion | Disposition | Published | Grade |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `charge_voltage_limit` | `0x311` | `no_charge_voltage_limit_element` | `interface` | none | `unassigned` | `not_admitted` | no | Proven |
| `charge_current_limit` | `0x311` | `limit_scale_not_stated` | `pack` | none | `unassigned` | `not_admitted` | no | Hypothesis |
| `discharge_current_limit` | `0x311` | `limit_scale_not_stated` | `pack` | none | `unassigned` | `not_admitted` | no | Hypothesis |
| `status_word` | `0x311` | `status_hints_state_no_charge_direction` | `pack` | none | `none` | `not_admitted` | no | Hypothesis |
| `fault_summary_bits` | `0x312` | `no_condition_class_stated_for_the_bits` | `pack` | none | `none` | `not_admitted` | no | Hypothesis |
| `pack_voltage` | `0x313` | `storage.pack.voltage` | `pack` | none | `identity` | `mapped` | yes | Proven |
| `output_port_voltage` | `0x313` | `output_port_is_not_pack_voltage` | `pack` | none | `identity` | `not_admitted` | no | Proven |
| `pack_current` | `0x313` | `storage.pack.current` | `pack` | none | `identity` | `mapped` | yes | Proven |
| `reported_temperature` | `0x313` | `storage.temperature.pack` | `pack` | none | `celsius_plus_273_15` | `mapped` | yes | Hypothesis |
| `state_of_charge` | `0x313` | `storage.state.soc` | `pack` | none | `percent_over_100` | `mapped` | yes | Proven |
| `state_of_health` | `0x313` | `storage.state.soh` | `pack` | none | `percent_over_100` | `mapped` | yes | Proven |
| `remaining_capacity` | `0x314` | `storage.capacity.remaining` | `pack` | none | `ampere_hour_unchanged` | `mapped` | no | Proven |
| `full_charge_capacity` | `0x314` | `storage.capacity.full_charge` | `pack` | none | `ampere_hour_unchanged` | `mapped` | no | Proven |
| `cell_voltage_spread` | `0x314` | `spread_is_not_a_cell_voltage` | `cell` | none | `millivolt_to_volt` | `not_admitted` | no | Proven |
| `cycle_count` | `0x314` | `storage.state.cycle_count` | `pack` | none | `count_unchanged` | `mapped` | no | Proven |
| `maximum_cell_voltage` | `0x319` | `storage.cell.voltage_maximum` | `cell` | none | `millivolt_to_volt` | `mapped` | yes | Proven |
| `minimum_cell_voltage` | `0x319` | `storage.cell.voltage_minimum` | `cell` | none | `millivolt_to_volt` | `mapped` | yes | Proven |
| `temperature_maximum` | `0x322` | `temperature_position_is_not_a_cell_number` | `cell` | none | `celsius_plus_273_15` | `not_admitted` | no | Hypothesis |
| `temperature_minimum` | `0x322` | `temperature_position_is_not_a_cell_number` | `cell` | none | `celsius_plus_273_15` | `not_admitted` | no | Hypothesis |
| `slot_voltage` | `0x326` | `storage.pack.voltage` | `pack` | slot=reporting_slot | `identity` | `mapped` | no | Proven |
| `slot_current` | `0x326` | `storage.pack.current` | `pack` | slot=reporting_slot | `identity` | `mapped` | no | Hypothesis |
| `slot_maximum_cell_voltage` | `0x327` | `storage.cell.voltage_maximum` | `cell` | slot=reporting_slot | `millivolt_to_volt` | `mapped` | yes | Proven |
| `slot_minimum_cell_voltage` | `0x327` | `storage.cell.voltage_minimum` | `cell` | slot=reporting_slot | `millivolt_to_volt` | `mapped` | yes | Proven |
| `location_maximum_cell_voltage` | `0x330` | `cell_index_is_local_to_a_reported_location` | `cell` | none | `millivolt_to_volt` | `not_admitted` | no | Proven |
| `location_minimum_cell_voltage` | `0x330` | `cell_index_is_local_to_a_reported_location` | `cell` | none | `millivolt_to_volt` | `not_admitted` | no | Proven |

## pcs_extended

Selector `growatt.bms.low_voltage.can.pcs.extended`. The caller selects this profile. It does not select any other profile.

| Source | Frame | Element or reason | Dimension | Qualifiers | Conversion | Disposition | Published | Grade |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `pack_voltage` | `0x1902` | `storage.pack.voltage` | `pack` | slot=stack_address | `identity` | `mapped` | yes | Proven |
| `port_voltage` | `0x1902` | `port_voltage_is_not_pack_voltage` | `pack` | slot=stack_address | `identity` | `not_admitted` | no | Proven |
| `pack_current` | `0x1902` | `storage.pack.current` | `pack` | slot=stack_address | `identity` | `mapped` | yes | Proven |
| `state_of_charge` | `0x1902` | `storage.state.soc` | `pack` | slot=stack_address | `percent_over_100` | `mapped` | yes | Proven |
| `limit_word_0` | `0x1903` | `limit_quantity_unassigned` | `interface` | slot=stack_address | `unassigned` | `not_admitted` | no | Unknown |
| `limit_word_1` | `0x1903` | `limit_quantity_unassigned` | `interface` | slot=stack_address | `unassigned` | `not_admitted` | no | Unknown |
| `full_charge_capacity` | `0x1904` | `storage.capacity.full_charge` | `pack` | slot=stack_address | `ampere_hour_unchanged` | `mapped` | no | Proven |
| `remaining_capacity` | `0x1904` | `storage.capacity.remaining` | `pack` | slot=stack_address | `ampere_hour_unchanged` | `mapped` | no | Proven |
| `cycle_count` | `0x1904` | `storage.state.cycle_count` | `pack` | slot=stack_address | `count_unchanged` | `mapped` | no | Proven |
| `maximum_cell_voltage` | `0x1905` | `storage.cell.voltage_maximum` | `cell` | slot=stack_address | `millivolt_to_volt` | `mapped` | yes | Proven |
| `minimum_cell_voltage` | `0x1905` | `storage.cell.voltage_minimum` | `cell` | slot=stack_address | `millivolt_to_volt` | `mapped` | yes | Proven |
| `temperature_maximum` | `0x1906` | `temperature_position_is_not_a_cell_number` | `cell` | slot=stack_address | `celsius_plus_273_15` | `not_admitted` | no | Hypothesis |
| `temperature_minimum` | `0x1906` | `temperature_position_is_not_a_cell_number` | `cell` | slot=stack_address | `celsius_plus_273_15` | `not_admitted` | no | Hypothesis |
| `state_of_health` | `0x1906` | `storage.state.soh` | `pack` | slot=stack_address | `percent_over_100` | `mapped` | no | Hypothesis |
| `fault_block_0` | `0x1907` | `no_condition_class_stated_for_the_bits` | `pack` | slot=stack_address | `none` | `not_admitted` | no | Hypothesis |
| `fault_block_1` | `0x1908` | `no_condition_class_stated_for_the_bits` | `pack` | slot=stack_address | `none` | `not_admitted` | no | Hypothesis |

## pcs_gauge

Selector `growatt.bms.low_voltage.can.pcs.gauge`. The caller selects this profile. It does not select any other profile.

| Source | Frame | Element or reason | Dimension | Qualifiers | Conversion | Disposition | Published | Grade |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `full_charge_capacity` | `0x316` | `storage.capacity.full_charge` | `pack` | none | `ampere_hour_unchanged` | `mapped` | no | Proven |
| `full_charge_capacity_estimate` | `0x315` | `full_capacity_is_supplied_by_0x316` | `pack` | none | `ampere_hour_unchanged` | `not_admitted` | no | Proven |
| `fine_cycle_count` | `0x316` | `storage.state.cycle_count` | `pack` | none | `count_unchanged` | `mapped` | no | Proven |
| `cell_source_word` | `0x315` | `no_per_cell_voltage_element` | `cell` | slot=cell_index | `millivolt_to_volt` | `not_admitted` | no | Hypothesis |
| `biased_accumulator` | `0x316` | `accumulator_is_not_ampere_hour` | `pack` | none | `unassigned` | `not_admitted` | no | Proven |

## pcs_parallel

Selector `growatt.bms.low_voltage.can.pcs.parallel`. The caller selects this profile. It does not select any other profile.

| Source | Frame | Element or reason | Dimension | Qualifiers | Conversion | Disposition | Published | Grade |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `summary_voltage` | `0x61X` | `multiplexer_selects_the_quantity` | `pack` | bank=caller_resolved_bank | `unassigned` | `not_admitted` | no | Unknown |
| `summary_current` | `0x61X` | `storage.pack.current` | `pack` | bank=caller_resolved_bank | `identity` | `mapped` | no | Hypothesis |
| `port_voltage` | `0x61X` | `port_voltage_is_not_pack_voltage` | `pack` | bank=caller_resolved_bank | `identity` | `not_admitted` | no | Proven |
| `state_of_charge` | `0x61X` | `storage.state.soc` | `pack` | bank=caller_resolved_bank | `percent_over_100` | `mapped` | no | Hypothesis |
| `limit_word_0` | `0x62X` | `limit_quantity_unassigned` | `interface` | bank=caller_resolved_bank | `unassigned` | `not_admitted` | no | Unknown |
| `limit_word_1` | `0x62X` | `limit_quantity_unassigned` | `interface` | bank=caller_resolved_bank | `unassigned` | `not_admitted` | no | Unknown |
| `full_charge_capacity` | `0x63X` | `capacity_unit_unassigned` | `pack` | bank=caller_resolved_bank | `unassigned` | `not_admitted` | no | Unknown |
| `remaining_capacity` | `0x63X` | `capacity_unit_unassigned` | `pack` | bank=caller_resolved_bank | `unassigned` | `not_admitted` | no | Unknown |
| `cycle_count` | `0x63X` | `storage.state.cycle_count` | `pack` | bank=caller_resolved_bank | `count_unchanged` | `mapped` | no | Unknown |
| `maximum_cell_voltage` | `0x64X` | `storage.cell.voltage_maximum` | `cell` | bank=caller_resolved_bank | `millivolt_to_volt` | `mapped` | no | Proven |
| `minimum_cell_voltage` | `0x64X` | `storage.cell.voltage_minimum` | `cell` | bank=caller_resolved_bank | `millivolt_to_volt` | `mapped` | no | Proven |
| `temperature_maximum` | `0x65X` | `temperature_position_is_not_a_cell_number` | `cell` | bank=caller_resolved_bank | `celsius_plus_273_15` | `not_admitted` | no | Hypothesis |
| `temperature_minimum` | `0x65X` | `temperature_position_is_not_a_cell_number` | `cell` | bank=caller_resolved_bank | `celsius_plus_273_15` | `not_admitted` | no | Hypothesis |
| `cell_sum_voltage` | `0x6DX` | `sum_is_not_one_cell_voltage` | `pack` | bank=caller_resolved_bank | `identity` | `not_admitted` | no | Proven |
| `slot_voltage` | `0x326` | `storage.pack.voltage` | `pack` | bank=caller_resolved_bank, slot=reporting_slot | `identity` | `mapped` | no | Proven |
| `slot_current` | `0x326` | `storage.pack.current` | `pack` | bank=caller_resolved_bank, slot=reporting_slot | `identity` | `mapped` | no | Hypothesis |
| `slot_maximum_cell_voltage` | `0x327` | `storage.cell.voltage_maximum` | `cell` | bank=caller_resolved_bank, slot=reporting_slot | `millivolt_to_volt` | `mapped` | yes | Proven |
| `slot_minimum_cell_voltage` | `0x327` | `storage.cell.voltage_minimum` | `cell` | bank=caller_resolved_bank, slot=reporting_slot | `millivolt_to_volt` | `mapped` | yes | Proven |
| `diagnostic_code_words` | `0x52X` | `no_condition_class_stated_for_the_bits` | `pack` | bank=caller_resolved_bank | `unassigned` | `not_admitted` | no | Hypothesis |

## link

Selector `growatt.bms.low_voltage.can.link`. The caller selects this profile. It does not select any other profile.

| Source | Frame | Element or reason | Dimension | Qualifiers | Conversion | Disposition | Published | Grade |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `module_voltage` | `0x1805` | `storage.pack.voltage` | `pack` | slot=module_source | `identity` | `mapped` | yes | Proven |
| `module_current` | `0x1805` | `storage.pack.current` | `pack` | slot=module_source | `identity` | `mapped` | yes | Proven |
| `port_voltage` | `0x1805` | `port_voltage_is_not_pack_voltage` | `module` | slot=module_source | `identity` | `not_admitted` | no | Proven |
| `charge_limit` | `0x1805` | `limit_scale_not_stated` | `pack` | slot=module_source | `unassigned` | `not_admitted` | no | Unknown |
| `discharge_limit` | `0x1805` | `limit_scale_not_stated` | `pack` | slot=module_source | `unassigned` | `not_admitted` | no | Unknown |
| `permission_flags` | `0x1800` | `no_storage_element_for_enable_or_force_charge` | `pack` | slot=module_source | `none` | `not_admitted` | no | Hypothesis |
| `maximum_cell_voltage` | `0x1806` | `frame_states_no_index_for_the_maximum_cell` | `cell` | slot=module_source | `millivolt_to_volt` | `not_admitted` | no | Proven |
| `minimum_cell_voltage` | `0x1806` | `storage.cell.voltage_minimum` | `cell` | slot=module_source | `millivolt_to_volt` | `mapped` | yes | Proven |
| `mean_cell_voltage` | `0x1806` | `mean_is_not_a_cell_or_an_extremum` | `cell` | slot=module_source | `millivolt_to_volt` | `not_admitted` | no | Proven |
| `cell_voltage` | `0x1810` | `no_per_cell_voltage_element` | `cell` | slot=module_source, slot=cell_index | `millivolt_to_volt` | `not_admitted` | no | Proven |
| `temperature_maximum` | `0x1808` | `temperature_position_is_not_a_cell_number` | `cell` | slot=module_source | `celsius_plus_273_15` | `not_admitted` | no | Hypothesis |
| `temperature_minimum` | `0x1808` | `temperature_position_is_not_a_cell_number` | `cell` | slot=module_source | `celsius_plus_273_15` | `not_admitted` | no | Hypothesis |
| `average_temperature` | `0x1808` | `storage.temperature.pack` | `pack` | slot=module_source | `celsius_plus_273_15` | `mapped` | yes | Hypothesis |
| `temperature_slot` | `0x1830` | `temperature_position_is_not_a_cell_number` | `cell` | slot=module_source, slot=sensor_index | `celsius_plus_273_15` | `not_admitted` | no | Hypothesis |
| `fine_state_of_charge` | `0x1807` | `storage.state.soc` | `pack` | slot=module_source | `percent_over_100` | `mapped` | yes | Hypothesis |
| `whole_state_of_charge` | `0x1807` | `storage.state.soc` | `pack` | slot=module_source | `percent_over_100` | `mapped` | yes | Hypothesis |
| `capacity` | `0x1803` | `storage.capacity.full_charge` | `pack` | slot=module_source | `ampere_hour_unchanged` | `mapped` | yes | Proven |
| `full_charge_capacity` | `0x180B` | `storage.capacity.full_charge` | `pack` | slot=module_source | `ampere_hour_unchanged` | `mapped` | yes | Proven |
| `remaining_capacity` | `0x180B` | `storage.capacity.remaining` | `pack` | slot=module_source | `ampere_hour_unchanged` | `mapped` | yes | Proven |
| `fine_cycle_count` | `0x180B` | `storage.state.cycle_count` | `pack` | slot=module_source | `count_unchanged` | `mapped` | yes | Proven |
| `fine_temperature_maximum` | `0x1862` | `temperature_position_is_not_a_cell_number` | `cell` | slot=module_source | `celsius_plus_273_15` | `not_admitted` | no | Hypothesis |
| `fine_temperature_minimum` | `0x1862` | `temperature_position_is_not_a_cell_number` | `cell` | slot=module_source | `celsius_plus_273_15` | `not_admitted` | no | Hypothesis |
| `fine_average_temperature` | `0x1862` | `storage.temperature.pack` | `pack` | slot=module_source | `celsius_plus_273_15` | `mapped` | yes | Hypothesis |
| `clock` | `0x1809` | `no_storage_element_for_date_and_time` | `pack` | slot=module_source | `unassigned` | `not_admitted` | no | Proven |
| `fault_bytes` | `0x1850` | `no_condition_class_stated_for_the_bits` | `pack` | slot=module_source | `none` | `not_admitted` | no | Hypothesis |

## monitor

Selector `growatt.bms.low_voltage.can.addressed_monitor.v1`. The caller selects this profile. It does not select any other profile.

| Source | Frame | Element or reason | Dimension | Qualifiers | Conversion | Disposition | Published | Grade |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `pack_voltage` | `0x04010000` | `storage.pack.voltage` | `pack` | none | `identity` | `mapped` | yes | Hypothesis |
| `pack_current` | `0x04010000` | `storage.pack.current` | `pack` | none | `identity` | `mapped` | yes | Hypothesis |
| `output_port_voltage` | `0x04010000` | `output_port_is_not_pack_voltage` | `pack` | none | `identity` | `not_admitted` | no | Hypothesis |
| `maximum_cell_voltage` | `0x04020000` | `storage.cell.voltage_maximum` | `cell` | none | `millivolt_to_volt` | `mapped` | no | Hypothesis |
| `minimum_cell_voltage` | `0x04020000` | `storage.cell.voltage_minimum` | `cell` | none | `millivolt_to_volt` | `mapped` | no | Hypothesis |
| `maximum_cell_temperature` | `0x04030000` | `temperature_position_is_not_a_cell_number` | `cell` | none | `celsius_plus_273_15` | `not_admitted` | no | Hypothesis |
| `state_of_charge_and_health` | `0x04040000` | `unit_not_stated` | `pack` | none | `unassigned` | `not_admitted` | no | Hypothesis |
| `cycle_count` | `0x04040000` | `storage.state.cycle_count` | `pack` | none | `count_unchanged` | `mapped` | yes | Hypothesis |
| `permitted_charge_current` | `0x04050000` | `storage.limit.charge_current` | `pack` | none | `identity` | `mapped` | yes | Hypothesis |
| `permitted_discharge_current` | `0x04050000` | `storage.limit.discharge_current` | `pack` | none | `identity` | `mapped` | yes | Hypothesis |
| `full_charge_capacity_estimate` | `0x04050000` | `storage.capacity.full_charge` | `pack` | none | `ampere_hour_unchanged` | `mapped` | yes | Hypothesis |
| `remaining_capacity_estimate` | `0x04050000` | `storage.capacity.remaining` | `pack` | none | `ampere_hour_unchanged` | `mapped` | yes | Hypothesis |
| `cumulative_charge` | `0x04060000` | `integer_byte_order_not_stated` | `pack` | none | `unassigned` | `not_admitted` | no | Unknown |
| `cumulative_energy` | `0x04070000` | `integer_byte_order_not_stated` | `pack` | none | `unassigned` | `not_admitted` | no | Unknown |
| `alarm_and_fault_bits` | `0x040A0000` | `no_condition_class_stated_for_the_bits` | `pack` | none | `none` | `not_admitted` | no | Hypothesis |
| `qmax_capacity` | `0x04100000` | `capacity_field_is_not_stated_as_full_capacity` | `pack` | none | `ampere_hour_unchanged` | `not_admitted` | no | Hypothesis |
| `work_mode` | `0x04110000` | `storage.status.charge_direction` | `pack` | none | `work_mode_code_to_charge_direction` | `mapped` | yes | Hypothesis |
| `insulation_resistance` | `0x04170000` | `no_insulation_resistance_element` | `pack` | none | `unassigned` | `not_admitted` | no | Hypothesis |
| `cell_voltage` | `0x08000000` | `no_per_cell_voltage_element` | `cell` | slot=cell_index | `millivolt_to_volt` | `not_admitted` | no | Hypothesis |
| `temperature_slot` | `0x10000000` | `temperature_position_is_not_a_cell_number` | `cell` | slot=sensor_index | `celsius_plus_273_15` | `not_admitted` | no | Hypothesis |

## Validation

Run `python3 scripts/validate_growatt_bms_can_storage_mapping.py` and
`python3 scripts/test_validate_growatt_bms_can_storage_mapping.py`.
