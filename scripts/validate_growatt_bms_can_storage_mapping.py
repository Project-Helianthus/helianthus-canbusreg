#!/usr/bin/env python3
"""Execute the low-voltage BMS CAN storage mapping gate."""
from __future__ import annotations

import importlib.util
import json
import re
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
PATH = ROOT / "driverdata/families/mapping-gates/growatt-bms-can-storage.json"
DOC = ROOT / "driverdata/families/mapping-gates/growatt-bms-can-storage.md"
_GRAPH_SPEC = importlib.util.spec_from_file_location(
    "mapping_gate_graph_rules", ROOT / "scripts/mapping_gate_graph_rules.py"
)
graph_rules = importlib.util.module_from_spec(_GRAPH_SPEC)
_GRAPH_SPEC.loader.exec_module(graph_rules)

CONTRACT = "helianthus.semantic.mapping.growatt-bms-can.storage/v1"
MAPPING_ID = "storage.mapping.growatt.can.low_voltage"
STATUS = "accepted_source_specific_read_only_mapping_gate"
PACK = {"id": "helianthus.pack.storage", "version": "1.1.0"}
ONE = {"coefficient": "1", "exponent10": 0}
ZERO = {"coefficient": "0", "exponent10": 0}
UNIT_IDENTITY = {"factor": dict(ONE), "offset": dict(ZERO)}
UNIT_CONVERSION = {
    ("V", "unit.volt"): UNIT_IDENTITY,
    ("A", "unit.ampere"): UNIT_IDENTITY,
    ("%", "unit.ratio"): {"factor": {"coefficient": "1", "exponent10": -2}, "offset": dict(ZERO)},
    ("degC", "unit.kelvin"): {"factor": dict(ONE), "offset": {"coefficient": "27315", "exponent10": -2}},
    ("kWh", "unit.joule"): {"factor": {"coefficient": "3600000", "exponent10": 0}, "offset": dict(ZERO)},
    ("Ah", "unit.ampere_hour"): {"factor": dict(ONE), "offset": dict(ZERO)},
    ("mV", "unit.volt"): {"factor": {"coefficient": "1", "exponent10": -3}, "offset": dict(ZERO)},
}
CONVERSION_RULE = {
    "V": "identity",
    "A": "identity",
    "%": "percent_over_100",
    "degC": "celsius_plus_273_15",
    "kWh": "kilowatt_hour_times_3600000",
    "Ah": "ampere_hour_unchanged",
    "mV": "millivolt_to_volt",
}
CANONICAL = {native: canonical for (native, canonical) in UNIT_CONVERSION}
SELECTORS = {
    "v1_04": "growatt.bms.low_voltage.can.v1_04",
    "v1_08": "growatt.bms.low_voltage.can.v1_08",
    "common": "growatt.bms.low_voltage.can.common_projection.v1",
    "pcs_standard": "growatt.bms.low_voltage.can.pcs.standard",
    "pcs_extended": "growatt.bms.low_voltage.can.pcs.extended",
    "pcs_gauge": "growatt.bms.low_voltage.can.pcs.gauge",
    "pcs_parallel": "growatt.bms.low_voltage.can.pcs.parallel",
    "link": "growatt.bms.low_voltage.can.link",
    "monitor": "growatt.bms.low_voltage.can.addressed_monitor.v1",
}
MEASUREMENT_POINTS = {
    "storage.pack.voltage": "pack_terminals",
    "storage.pack.current": "pack_terminals",
    "storage.limit.charge_current": "pack_terminals",
    "storage.limit.discharge_current": "pack_terminals",
    "storage.capacity.remaining": "pack_as_a_whole",
    "storage.capacity.full_charge": "pack_as_a_whole",
    "storage.state.soc": "pack_as_a_whole",
    "storage.state.soh": "pack_as_a_whole",
    "storage.temperature.pack": "pack_as_a_whole",
    "storage.state.cycle_count": "pack_as_a_whole",
    "storage.status.charge_direction": "pack_as_a_whole",
    "storage.cell.voltage_maximum": "cell_extremum",
    "storage.cell.voltage_minimum": "cell_extremum",
}
CHARGE_DIRECTION = "storage.status.charge_direction"
CELL_EXTREMA = ("storage.cell.voltage_maximum", "storage.cell.voltage_minimum")
CUMULATIVE_CHARGE = "storage.capacity.charge"
# The native code of each source of the charge direction. A code without a
# symbol states no direction.
CROSSWALKS = {
    "operating_state": (
        "operating_state_code_to_charge_direction",
        {"0": "starting", "1": None, "2": "charging", "3": "discharging"},
    ),
    "work_mode": (
        "work_mode_code_to_charge_direction",
        {"0": None, "1": "discharging", "2": "charging"},
    ),
}
# Each pack fact of these elements and the profiles that state it.
STATED_PACK_FACTS = {
    "storage.limit.charge_current": ("v1_04", "v1_08", "common", "monitor"),
    "storage.limit.discharge_current": ("v1_04", "v1_08", "common", "monitor"),
    "storage.capacity.remaining": ("v1_04", "v1_08", "pcs_standard", "pcs_extended", "link", "monitor"),
    "storage.capacity.full_charge": (
        "v1_04", "v1_08", "pcs_standard", "pcs_extended", "pcs_gauge", "link", "monitor",
    ),
    "storage.state.cycle_count": (
        "v1_04", "v1_08", "pcs_standard", "pcs_extended", "pcs_gauge", "pcs_parallel", "link", "monitor",
    ),
    "storage.status.charge_direction": ("v1_04", "v1_08", "monitor"),
}
LINK_FULL_CAPACITY_SOURCES = ("capacity", "full_charge_capacity")
# The cell extrema whose frame states a cell index, with the index position.
CELL_INDEX = {
    ("v1_04", "maximum_cell_voltage"): "B5",
    ("v1_04", "minimum_cell_voltage"): "B6",
    ("v1_08", "maximum_cell_voltage"): "B5",
    ("v1_08", "minimum_cell_voltage"): "B6",
    ("pcs_standard", "maximum_cell_voltage"): "B5",
    ("pcs_standard", "minimum_cell_voltage"): "B6",
    ("pcs_standard", "slot_maximum_cell_voltage"): "B5",
    ("pcs_standard", "slot_minimum_cell_voltage"): "B6",
    ("pcs_extended", "maximum_cell_voltage"): "B0-B1",
    ("pcs_extended", "minimum_cell_voltage"): "B4-B5",
    ("pcs_parallel", "maximum_cell_voltage"): "B0",
    ("pcs_parallel", "minimum_cell_voltage"): "B4",
    ("pcs_parallel", "slot_maximum_cell_voltage"): "B5",
    ("pcs_parallel", "slot_minimum_cell_voltage"): "B6",
    ("link", "minimum_cell_voltage"): "B3",
    ("monitor", "maximum_cell_voltage"): "B4-B5",
    ("monitor", "minimum_cell_voltage"): "B6-B7",
}
# profile, element, the source that supplies the fact, the sources ranked below
# it, the sources of the same value that stay native
PRECEDENCE = (
    ("pcs_gauge", "storage.capacity.full_charge", "full_charge_capacity", (), ("full_charge_capacity_estimate",)),
    ("link", "storage.capacity.full_charge", "capacity", ("full_charge_capacity",), ()),
    ("link", "storage.state.soc", "fine_state_of_charge", ("whole_state_of_charge",), ()),
    ("link", "storage.temperature.pack", "fine_average_temperature", ("average_temperature",), ()),
)
# The unit of each mapped quantity and the symbols of each mapped symbol fact.
ELEMENT_UNITS = {
    "storage.pack.voltage": "unit.volt",
    "storage.pack.current": "unit.ampere",
    "storage.limit.charge_current": "unit.ampere",
    "storage.limit.discharge_current": "unit.ampere",
    "storage.capacity.remaining": "unit.ampere_hour",
    "storage.capacity.full_charge": "unit.ampere_hour",
    "storage.state.soc": "unit.ratio",
    "storage.state.soh": "unit.ratio",
    "storage.temperature.pack": "unit.kelvin",
    "storage.temperature.cell": "unit.kelvin",
    "storage.state.cycle_count": "unit.one",
    "storage.cell.voltage_maximum": "unit.volt",
    "storage.cell.voltage_minimum": "unit.volt",
}
ELEMENT_SYMBOLS = {CHARGE_DIRECTION: {"charging", "discharging", "idle", "starting"}}
# Why the CAN driver of this repository publishes no fact from a mapped row.
UNPUBLISHED_REASONS = {
    "no_cell_resource_configured": "The driver resolves no cell resource for this profile, so the cell value stays among the native members.",
    "no_binding_for_this_source": "No row table binds an element to this source; the value stays among the native members.",
    "driver_does_not_evaluate_this_frame": "A row table binds this value and the driver does not evaluate the frame.",
}
CELL_SOURCES = ("maximum_cell_voltage", "minimum_cell_voltage")
# profile, reason, the mapped sources the driver publishes no fact from
UNPUBLISHED = (
    ("pcs_standard", "no_binding_for_this_source",
     ("remaining_capacity", "full_charge_capacity", "cycle_count", "slot_voltage", "slot_current")),
    ("pcs_extended", "no_binding_for_this_source",
     ("full_charge_capacity", "remaining_capacity", "cycle_count", "state_of_health")),
    ("pcs_gauge", "no_binding_for_this_source", ("full_charge_capacity", "fine_cycle_count")),
    ("pcs_parallel", "driver_does_not_evaluate_this_frame", ("summary_current", "state_of_charge")),
    ("pcs_parallel", "no_binding_for_this_source", ("cycle_count", *CELL_SOURCES, "slot_voltage", "slot_current")),
    ("monitor", "no_cell_resource_configured", CELL_SOURCES),
)
# Why a value stays native.
REASONS = {
    "no_charge_voltage_limit_element": "The storage pack has no charge voltage limit element.",
    "no_per_cell_voltage_element": "The storage pack has no element for the voltage of each cell; it has the highest and the lowest.",
    "no_insulation_resistance_element": "The storage pack has no insulation resistance element.",
    "no_storage_element_for_enable_or_force_charge": "No storage element states a charge enable, a discharge enable or a force-charge request.",
    "no_storage_element_for_date_and_time": "No storage element states the date and time of the device.",
    "no_storage_element_for_derating": "No storage element states why the device limits its power.",
    "limit_scale_not_stated": "The profile states no scale for the limit word or code.",
    "limit_quantity_unassigned": "The profile does not assign a quantity to the word.",
    "unit_not_stated": "The profile states a scale and no unit.",
    "capacity_unit_unassigned": "The profile states no unit for the word.",
    "capacity_field_is_not_stated_as_full_capacity": "The profile does not call this capacity the full capacity.",
    "full_capacity_is_supplied_by_0x316": "A second statement of the full capacity; the 0x316 word supplies the fact.",
    "integer_byte_order_not_stated": "The document does not state the byte order of the counter.",
    "accumulator_is_not_ampere_hour": "The accumulator has no conversion to a charge.",
    "multiplexer_selects_the_quantity": "A multiplexer selects which voltage the word holds.",
    "spread_is_not_a_cell_voltage": "A spread is not the voltage of a cell.",
    "mean_is_not_a_cell_or_an_extremum": "A mean is neither one cell nor the highest or lowest cell.",
    "sum_is_not_one_cell_voltage": "A sum of cells is not the voltage of one cell.",
    "output_port_is_not_pack_voltage": "The output-port voltage is not the pack voltage.",
    "port_voltage_is_not_pack_voltage": "The port voltage is not the pack voltage.",
    "frame_states_no_index_for_the_maximum_cell": "The frame gives no cell number for the highest voltage.",
    "cell_index_is_local_to_a_reported_location": "The cell number is local to a reported stack location, not to the pack.",
    "no_cell_number_for_this_temperature": "The frame gives no cell number for this temperature.",
    "temperature_position_is_not_a_cell_number": "The position is a sensor, a channel or is not stated to be a cell.",
    "gate_declares_no_cell_temperature": "The frame numbers the cell; this gate publishes the voltage extrema on cells and no cell temperature.",
    "extreme_cell_state_of_charge_is_not_the_pack": "The highest or lowest state of charge is not that of the pack.",
    "chemistry_codes_not_stated": "The profile does not state which chemistry each code means.",
    "chemistry_codes_name_no_single_battery_type": "The ternary code does not say which battery type symbol applies, so this gate declares no crosswalk.",
    "no_revision_selected_to_define_the_bits": "The common projection selects no revision, so the bits have no names.",
    "revisions_define_the_status_bits_differently": "V1.04 and V1.08 define bits 10 and 11 of the status word differently.",
    "revisions_define_the_temperature_differently": "V1.04 gives a highest cell temperature and V1.08 an average temperature here.",
    "status_hints_state_no_charge_direction": "The status bits name no charge or discharge state.",
    "no_condition_class_stated_for_the_bits": "The profile states no alarm, protection or warning class that the gate can use.",
}
# A reason that says the pack lacks an element names that element.
ABSENT_ELEMENTS = {
    "no_charge_voltage_limit_element": "storage.limit.charge_voltage",
    "no_per_cell_voltage_element": "storage.measurement.cell_voltage",
    "no_insulation_resistance_element": "storage.measurement.insulation_resistance",
}
CELL_RESOURCE = {
    "kind": "resource.battery_cell",
    "parent_kind": "resource.battery_pack",
    "slot": "cell-<index>",
    "index": "as_carried_by_the_frame",
    "scope": "index_local_to_the_pack_that_states_the_frame",
    "module_parent_kind": "resource.battery_module",
    "module_slot": "module-<n>",
    "module_stated_by": ["link:source_address", "pcs_standard:slot_report", "pcs_parallel:slot_report"],
}
FORBIDDEN = ["interface", "profile", "vendor", "version"]
IDENTITY = {
    "asset_id": {
        "source": "gateway_configured_semantic_asset_id",
        "required": True,
        "non_secret": True,
        "forbidden_derivations": FORBIDDEN,
    },
    "source_id": {
        "source": "gateway_configured_semantic_source_id",
        "required": True,
        "non_secret": True,
        "distinct_from": "asset_id",
        "forbidden_derivations": FORBIDDEN,
    },
    "native_identity_evidence": ["manufacturer_bytes", "hardware_version_byte", "software_version_byte"],
    "failure": "missing_or_invalid_asset_or_source_identity_fails_closed",
    "binding_id": {
        "source": "gateway_domain_separated_asset_source_profile_binding",
        "required": True,
        "non_secret": True,
        "stable_inputs": ["asset_id", "source_id", "profile"],
    },
    "resources": {
        "pack": {"dimension": "storage.dimension.pack", "source": "gateway_allocated_resource_id", "required": True},
        "cell": {
            "dimension": "storage.dimension.cell",
            "source": "gateway_allocated_resource_id",
            "required": False,
            "required_for": "cell_extrema",
        },
    },
}
NATIVE = {
    "family": "low_voltage_bms_can",
    "selection": "caller_selects_one_profile",
    "profiles_do_not_select_each_other": True,
    "admission": "fail_closed",
    "partial_last_known_good": True,
    "qualification": {"physical_qualified": False, "mapping_qualified": True, "outbound_allowed": False},
}
LIFECYCLE = {
    "required_observation_evidence": [
        "observation_id", "profile", "interface", "identifier", "payload",
        "receipt_monotonic", "source_epoch",
    ],
    "admission": "fail_closed",
    "partial_last_known_good": "retained_until_identity_or_admission_fails",
    "qualification": "mapping_qualified_and_physical_unqualified",
    "outbound_allowed": False,
}
UNSUPPORTED = [
    "repeated_pack_identity",
    "pack_module_cell_string_topology",
]
UNSTATED_BY = {
    "storage.relation.battery_pack": "membership:no_native_ground_and_configuration_not_admitted_by_the_catalog",
    "storage.relation.interface_supply": "configuration:electrical_supply_sign_reference_not_stated_by_this_gate",
    "storage.relation.module_cell": "unsupported:pack_module_cell_string_topology",
    "storage.relation.pack_interface": "configuration:no_storage_interface_published_by_this_gate",
    "storage.relation.pack_module": "unsupported:pack_module_cell_string_topology",
    "storage.relation.pack_string": "unsupported:pack_module_cell_string_topology",
}
SYSTEM_BATTERY = "storage.relation.system_battery"
BATTERY_PACK = "storage.relation.battery_pack"
MEMBERSHIP_CONTRACT = (
    "https://github.com/Project-Helianthus/helianthus-docs-canbus/blob/main/protocols/growatt/"
    "growatt-low-voltage-bms-can-common-projection-v1.md#pack-and-battery-membership"
)
GRAPH = {
    "resources": [{
        "kind": "resource.battery_pack",
        "anchor_class": "equipment",
        "anchor_basis": "operator_slot",
        "anchor_source": "operator_label",
        "identification_scheme": "none_listed",
        "parent_kind": None,
        "evidence": [
            "catalog_subject:storage.dimension.pack",
            "future_native_token:none_until_the_native_owner_documents_a_stable_pack_token",
            "native_owner_token_stability:unknown_until_the_native_owner_states_it",
            "identification_scheme:none_listed_for_family",
        ],
    }, {
        "kind": "resource.battery_module",
        "anchor_class": "component",
        "anchor_basis": "operator_slot",
        "anchor_source": "operator_label",
        "identification_scheme": "none_listed",
        "parent_kind": "resource.battery_pack",
        "evidence": [
            "catalog_subject:storage.dimension.module",
            "slot:module-<n>",
            "label:the_configured_link_source_or_pcs_slot",
        ],
    }, {
        "kind": "resource.battery_cell",
        "anchor_class": "component",
        "anchor_basis": "native_slot",
        "anchor_source": "native_position",
        "identification_scheme": "none_listed",
        "parent_kind": "resource.battery_pack",
        "evidence": [
            "catalog_subject:storage.dimension.cell",
            "slot:cell-<index>",
            "index:as_carried_by_the_frame",
        ],
    }, {
        "kind": "resource.storage_system",
        "anchor_class": "function",
        "anchor_basis": "operator_slot",
        "anchor_source": "operator_label",
        "identification_scheme": "none_listed",
        "parent_kind": None,
        "evidence": [
            "catalog_subject:storage.dimension.system",
            "native_contract:no_system_identifier_in_any_profile",
            "operator_configuration:slot_declared_by_the_operator",
        ],
    }, {
        "kind": "resource.battery",
        "anchor_class": "equipment",
        "anchor_basis": "operator_slot",
        "anchor_source": "operator_label",
        "identification_scheme": "none_listed",
        "parent_kind": None,
        "evidence": [
            "catalog_subject:storage.dimension.battery",
            "native_contract:no_persistent_battery_identifier_in_any_profile",
            "operator_configuration:slot_declared_by_the_operator",
        ],
    }],
    "relations": [{
        "definition": SYSTEM_BATTERY,
        "basis_class": "configuration",
        "from_kind": "resource.storage_system",
        "to_kind": "resource.battery",
        "evidence": ["operator_configuration:explicit_system_battery_statement"],
        "validity_scope": {
            "profile": "independent_of_the_selected_native_profile",
            "version": CONTRACT,
            "rule_scope": "each_explicit_operator_statement_that_names_one_system_and_one_battery",
        },
        "absence_sides": [],
    }],
    "relayed": [],
    "joins": [{
        "kind": "resource.battery_pack",
        "observations": ["read_directly_on_can", "seen_through_another_path"],
        "basis": "operator_declaration",
        "native_tokens": "not_exposed",
    }],
    "aggregates": [],
    "selectors": [
        {
            "selector": "profile",
            "classification": "provenance",
            "evidence": [
                "native_contract:profile",
                "graph:6.3:selector_is_provenance_until_native_owner_states_otherwise",
            ],
        },
        {
            "selector": "interface",
            "classification": "provenance",
            "evidence": [
                "native_contract:interface",
                "graph:6.3:an_interface_name_is_never_an_anchor",
            ],
        },
    ],
}
# profile, scope, what a native report names at most, the premise that is missing
# before its packs are the packs of one battery
MEMBERSHIP_SCOPES = (
    ("v1_04", "whole_profile", "address_of_a_pack_with_a_reported_fault_or_update",
     "packs_of_the_parallel_connection_are_not_listed"),
    ("v1_08", "whole_profile", "serial_of_one_battery_id", "battery_id_is_not_mapped_to_a_pack"),
    ("common", "whole_profile", "no_pack", "projection_carries_no_pack_identity"),
    ("pcs_standard", "local", "serial_of_one_slot_of_the_endpoint", "slots_are_not_stated_to_be_one_battery"),
    ("pcs_standard", "aggregate", "no_pack", "contributing_packs_are_not_named"),
    ("pcs_extended", "local_and_aggregate", "address_of_a_stack", "packs_in_each_stack_are_not_named"),
    ("pcs_gauge", "local", "no_pack", "gauge_frames_carry_no_pack_identifier"),
    ("pcs_parallel", "local", "serial_of_one_module_of_a_group_address",
     "group_address_is_not_stated_to_be_one_battery"),
    ("pcs_parallel", "aggregate", "no_pack", "contributing_groups_and_modules_are_not_named"),
    ("link", "local", "serial_of_one_module_source", "stack_of_the_module_sources_is_not_identified"),
    ("link", "aggregate", "no_pack", "aggregated_sources_are_not_named"),
    ("monitor", "whole_profile", "address_pair_of_one_bmu_and_one_bcu", "bcu_is_not_defined_as_a_battery"),
)
# The scopes that the native contract gives each profile. The membership scopes cover each of them once.
MEMBERSHIP_COVERAGE = {
    "v1_04": ("whole_profile",),
    "v1_08": ("whole_profile",),
    "common": ("whole_profile",),
    "pcs_standard": ("aggregate", "local"),
    "pcs_extended": ("aggregate", "local"),
    "pcs_gauge": ("local",),
    "pcs_parallel": ("aggregate", "local"),
    "link": ("aggregate", "local"),
    "monitor": ("whole_profile",),
}
PREMISES = {
    "packs_of_the_parallel_connection_are_not_listed": "The document counts the batteries in parallel and lists none; it defines neither battery nor system.",
    "battery_id_is_not_mapped_to_a_pack": "No statement maps a battery ID to a pack, or two battery IDs to one parallel connection.",
    "projection_carries_no_pack_identity": "The projection has a pack count and no pack ID or serial.",
    "slots_are_not_stated_to_be_one_battery": "No statement says that the slots of an endpoint are one battery, or that the list is complete.",
    "contributing_packs_are_not_named": "A summary value names no pack that contributed; a count does not name one.",
    "packs_in_each_stack_are_not_named": "The source address names a stack endpoint; no frame names the packs in it.",
    "gauge_frames_carry_no_pack_identifier": "The gauge frames 0x315 and 0x316 carry no slot, address or serial.",
    "group_address_is_not_stated_to_be_one_battery": "No statement says that one group address is one battery, or that two are not.",
    "contributing_groups_and_modules_are_not_named": "No field of a coordinator summary is assigned to a serial, group or module.",
    "stack_of_the_module_sources_is_not_identified": "No frame says which stack the sources belong to or which modules the coordinator accepted.",
    "aggregated_sources_are_not_named": "The coordinator gives a module count and does not say which sources it counted.",
    "bcu_is_not_defined_as_a_battery": "The profile does not define a BCU as a battery, and no record names its parent.",
}
# The catalog change that an operator statement of pack membership needs.
UPSTREAM_CHANGE = {
    "element": BATTERY_PACK,
    "member": "basis_classes",
    "current": ["gate_rule"],
    "required": ["configuration", "gate_rule"],
}
BASIS_ORIGIN = {
    "configuration": "operator",
    "gate_rule": "native_observation",
    "native_observation": "native_observation",
}
OPERATOR_STATEMENT = "operator_configuration:"
# The one evidence item that states each configured relation. A declared label is operator configuration, not a statement.
RELATION_STATEMENT = {SYSTEM_BATTERY: OPERATOR_STATEMENT + "explicit_system_battery_statement"}
STATEMENT_REASONS = {
    "relation_not_member": "The catalog has no such relation.",
    "basis_class_not_admitted": "The catalog does not admit the basis for the relation.",
    "origin_disagrees_with_basis": "The origin is not the one that the basis requires.",
    "native_scope_not_of_this_contract": "The native scope is not one of the scopes above.",
    "relation_not_stated_by_this_gate": "The gate does not state the relation.",
    "evidence_is_not_an_operator_statement": "A parent anchor, a count, an address or a shared bus is not a statement of the operator.",
    "statement_withdrawn": "The operator withdrew the statement.",
    "endpoint_kind_mismatch": "The relation does not admit the kind of an endpoint.",
    "endpoint_absent": "The named asset has no declared resource of that kind with the label.",
    "ambiguous_identity": "Two resources of that kind have the label in the named asset.",
    "identity_not_supported": "The endpoint is not anchored by an operator label.",
    "system_homed_in_another_asset": "Another asset publishes the system, and only that asset publishes its relations.",
}


def example_resource(kind, slot, home="asset-a", anchor_basis="operator_slot"):
    return {"kind": "resource." + kind, "slot": slot, "anchor_basis": anchor_basis, "home": home}


def example_endpoint(kind, slot, home="asset-a"):
    """An endpoint as the operator names it: the home asset, the kind and the label."""
    return {"kind": "resource." + kind, "slot": slot, "home": home}


SYSTEM_A = example_resource("storage_system", "system-a")
BATTERY_A = example_resource("battery", "battery-a")
BATTERY_B = example_resource("battery", "battery-b")
PACK_A = example_resource("battery_pack", "pack-a")


def example(name, resources, reason=None, **changes):
    """One synthetic statement, the resources it can name, and the reason if it gives no edge."""
    statement = {
        "definition": SYSTEM_BATTERY,
        "basis_class": "configuration",
        "origin": "operator",
        "native_scope": None,
        "evidence": [OPERATOR_STATEMENT + "explicit_system_battery_statement"],
        "withdrawn": False,
        "publisher": "asset-a",
        "from": example_endpoint("storage_system", "system-a"),
        "to": example_endpoint("battery", "battery-a"),
    }
    statement.update(changes)
    return {
        "id": name,
        "statement": statement,
        "resources": [dict(item) for item in resources],
        "outcome": "stated" if reason is None else "unknown_not_absent",
        "reason": reason,
    }


def pack_example(name, reason, **changes):
    """A synthetic statement that a pack is part of a battery, on native structure unless changed."""
    values = {
        "definition": BATTERY_PACK,
        "basis_class": "gate_rule",
        "origin": "native_observation",
        "evidence": ["native_contract:reported_structure"],
        "from": example_endpoint("battery", "battery-a"),
        "to": example_endpoint("battery_pack", "pack-a"),
    }
    values.update(changes)
    return example(name, (BATTERY_A, PACK_A), reason, **values)


MEMBERSHIP_EXAMPLES = (
    example("one_system_and_one_battery", (SYSTEM_A, BATTERY_A)),
    example("second_battery_of_the_system", (SYSTEM_A, BATTERY_A, BATTERY_B),
            to=example_endpoint("battery", "battery-b")),
    example("system_and_battery_with_equal_labels", (SYSTEM_A, example_resource("battery", "system-a")),
            to=example_endpoint("battery", "system-a")),
    example("battery_homed_in_another_asset", (SYSTEM_A, example_resource("battery", "battery-a", "asset-b")),
            to=example_endpoint("battery", "battery-a", "asset-b")),
    example("equal_label_in_an_asset_not_named", (SYSTEM_A, example_resource("battery", "battery-a", "asset-b")),
            "endpoint_absent"),
    example("system_from_a_foreign_source", (example_resource("storage_system", "system-a", "asset-b"), BATTERY_A),
            "system_homed_in_another_asset", **{"from": example_endpoint("storage_system", "system-a", "asset-b")}),
    example("two_batteries_with_one_label", (SYSTEM_A, BATTERY_A, BATTERY_A), "ambiguous_identity"),
    example("battery_not_declared", (SYSTEM_A,), "endpoint_absent"),
    example("system_not_declared", (BATTERY_A,), "endpoint_absent"),
    example("battery_named_by_a_native_position",
            (SYSTEM_A, example_resource("battery", "battery-a", anchor_basis="native_slot")),
            "identity_not_supported"),
    example("pack_in_place_of_the_battery", (SYSTEM_A, PACK_A), "endpoint_kind_mismatch",
            to=example_endpoint("battery_pack", "pack-a")),
    example("parent_anchor_alone", (SYSTEM_A, BATTERY_A), "evidence_is_not_an_operator_statement",
            evidence=["anchor_parent:system-a"]),
    example("equal_bus_and_count", (SYSTEM_A, BATTERY_A), "evidence_is_not_an_operator_statement",
            evidence=["native_contract:one_bus", "native_contract:reported_count"]),
    example("withdrawn_statement", (SYSTEM_A, BATTERY_A), "statement_withdrawn", withdrawn=True),
    example("system_membership_as_a_gate_rule", (SYSTEM_A, BATTERY_A), "basis_class_not_admitted",
            basis_class="gate_rule", origin="native_observation", native_scope="link:local"),
    example("configuration_with_a_native_origin", (SYSTEM_A, BATTERY_A), "origin_disagrees_with_basis",
            origin="native_observation"),
    example("invented_relation", (SYSTEM_A, PACK_A), "relation_not_member",
            definition="storage.relation.system_pack", to=example_endpoint("battery_pack", "pack-a")),
    pack_example("pack_membership_by_the_operator", "basis_class_not_admitted", basis_class="configuration",
                 origin="operator", evidence=[OPERATOR_STATEMENT + "explicit_battery_pack_statement"]),
    pack_example("pack_membership_as_a_native_observation", "basis_class_not_admitted",
                 basis_class="native_observation", native_scope="link:local"),
    pack_example("packs_of_local_pcs_slots", "slots_are_not_stated_to_be_one_battery",
                 native_scope="pcs_standard:local"),
    pack_example("packs_of_a_pcs_aggregate", "contributing_packs_are_not_named",
                 native_scope="pcs_standard:aggregate"),
    pack_example("packs_of_link_module_sources", "stack_of_the_module_sources_is_not_identified",
                 native_scope="link:local"),
    pack_example("packs_of_a_link_module_count", "aggregated_sources_are_not_named", native_scope="link:aggregate"),
    pack_example("rule_of_the_rs485_battery", "native_scope_not_of_this_contract", native_scope="rs485:whole_profile"),
)
# profile, source, frame, native unit, element, dimension, qualifiers, disposition, grade, reason
ROWS = (
    ("v1_04", "charge_voltage_limit", "0x311", "V", None, "interface", "", "not_admitted", "Proven", "no_charge_voltage_limit_element"),
    ("v1_04", "charge_current_limit", "0x311", "A", "storage.limit.charge_current", "pack", "", "mapped", "Proven", None),
    ("v1_04", "discharge_current_limit", "0x311", "A", "storage.limit.discharge_current", "pack", "", "mapped", "Proven", None),
    ("v1_04", "operating_state", "0x311", "code", "storage.status.charge_direction", "pack", "", "mapped", "Proven", None),
    ("v1_04", "pack_voltage", "0x313", "V", "storage.pack.voltage", "pack", "", "mapped", "Proven", None),
    ("v1_04", "pack_current", "0x313", "A", "storage.pack.current", "pack", "", "mapped", "Proven", None),
    ("v1_04", "maximum_cell_temperature", "0x313", "degC", None, "cell", "", "not_admitted", "Hypothesis", "no_cell_number_for_this_temperature"),
    ("v1_04", "state_of_charge", "0x313", "%", "storage.state.soc", "pack", "", "mapped", "Proven", None),
    ("v1_04", "state_of_health", "0x313", "%", "storage.state.soh", "pack", "", "mapped", "Proven", None),
    ("v1_04", "remaining_capacity", "0x314", "Ah", "storage.capacity.remaining", "pack", "", "mapped", "Proven", None),
    ("v1_04", "full_charge_capacity", "0x314", "Ah", "storage.capacity.full_charge", "pack", "", "mapped", "Proven", None),
    ("v1_04", "cell_voltage_spread", "0x314", "mV", None, "cell", "", "not_admitted", "Proven", "spread_is_not_a_cell_voltage"),
    ("v1_04", "cycle_count", "0x314", "cycles", "storage.state.cycle_count", "pack", "", "mapped", "Proven", None),
    ("v1_04", "cell_voltage", "0x315", "mV", None, "cell", "slot:cell_index", "not_admitted", "Proven", "no_per_cell_voltage_element"),
    ("v1_04", "maximum_cell_voltage", "0x319", "mV", "storage.cell.voltage_maximum", "cell", "", "mapped", "Proven", None),
    ("v1_04", "minimum_cell_voltage", "0x319", "mV", "storage.cell.voltage_minimum", "cell", "", "mapped", "Proven", None),
    ("v1_04", "chemistry", "0x319", "code", None, "pack", "", "not_admitted", "Proven", "chemistry_codes_not_stated"),
    ("v1_04", "enable_and_force_charge_bits", "0x319", "flag", None, "pack", "", "not_admitted", "Proven", "no_storage_element_for_enable_or_force_charge"),
    ("v1_04", "build_date_time", "0x320", "unassigned", None, "pack", "", "not_admitted", "Proven", "no_storage_element_for_date_and_time"),
    ("v1_08", "charge_voltage_limit", "0x311", "V", None, "interface", "", "not_admitted", "Proven", "no_charge_voltage_limit_element"),
    ("v1_08", "charge_current_limit", "0x311", "A", "storage.limit.charge_current", "pack", "", "mapped", "Proven", None),
    ("v1_08", "discharge_current_limit", "0x311", "A", "storage.limit.discharge_current", "pack", "", "mapped", "Proven", None),
    ("v1_08", "operating_state", "0x311", "code", "storage.status.charge_direction", "pack", "", "mapped", "Proven", None),
    ("v1_08", "derating_reason", "0x312", "flag", None, "pack", "", "not_admitted", "Proven", "no_storage_element_for_derating"),
    ("v1_08", "pack_voltage", "0x313", "V", "storage.pack.voltage", "pack", "", "mapped", "Proven", None),
    ("v1_08", "pack_current", "0x313", "A", "storage.pack.current", "pack", "", "mapped", "Proven", None),
    ("v1_08", "average_temperature", "0x313", "degC", "storage.temperature.pack", "pack", "", "mapped", "Proven", None),
    ("v1_08", "state_of_charge", "0x313", "%", "storage.state.soc", "pack", "", "mapped", "Proven", None),
    ("v1_08", "state_of_health", "0x313", "%", "storage.state.soh", "pack", "", "mapped", "Proven", None),
    ("v1_08", "remaining_capacity", "0x314", "Ah", "storage.capacity.remaining", "pack", "", "mapped", "Proven", None),
    ("v1_08", "full_charge_capacity", "0x314", "Ah", "storage.capacity.full_charge", "pack", "", "mapped", "Proven", None),
    ("v1_08", "cell_voltage_spread", "0x314", "mV", None, "cell", "", "not_admitted", "Proven", "spread_is_not_a_cell_voltage"),
    ("v1_08", "cycle_count", "0x314", "cycles", "storage.state.cycle_count", "pack", "", "mapped", "Proven", None),
    ("v1_08", "cell_voltage", "0x315", "mV", None, "cell", "slot:cell_index", "not_admitted", "Proven", "no_per_cell_voltage_element"),
    ("v1_08", "maximum_cell_voltage", "0x319", "mV", "storage.cell.voltage_maximum", "cell", "", "mapped", "Proven", None),
    ("v1_08", "minimum_cell_voltage", "0x319", "mV", "storage.cell.voltage_minimum", "cell", "", "mapped", "Proven", None),
    ("v1_08", "battery_type", "0x319", "code", None, "pack", "", "not_admitted", "Proven", "chemistry_codes_name_no_single_battery_type"),
    ("v1_08", "enable_and_force_charge_bits", "0x319", "flag", None, "pack", "", "not_admitted", "Proven", "no_storage_element_for_enable_or_force_charge"),
    ("v1_08", "highest_cell_temperature", "0x322", "degC", None, "cell", "", "not_admitted", "Proven", "gate_declares_no_cell_temperature"),
    ("v1_08", "lowest_cell_temperature", "0x322", "degC", None, "cell", "", "not_admitted", "Proven", "gate_declares_no_cell_temperature"),
    ("v1_08", "extreme_cell_states_of_charge", "0x322", "%", None, "cell", "", "not_admitted", "Proven", "extreme_cell_state_of_charge_is_not_the_pack"),
    ("common", "charge_voltage_limit", "0x311", "V", None, "interface", "", "not_admitted", "Proven", "no_charge_voltage_limit_element"),
    ("common", "charge_current_limit", "0x311", "A", "storage.limit.charge_current", "pack", "", "mapped", "Proven", None),
    ("common", "discharge_current_limit", "0x311", "A", "storage.limit.discharge_current", "pack", "", "mapped", "Proven", None),
    ("common", "status_word", "0x311", "code", None, "pack", "", "not_admitted", "Proven", "revisions_define_the_status_bits_differently"),
    ("common", "protection_and_warning_status_word", "0x312", "flag", None, "pack", "", "not_admitted", "Proven", "no_revision_selected_to_define_the_bits"),
    ("common", "pack_voltage", "0x313", "V", "storage.pack.voltage", "pack", "", "mapped", "Proven", None),
    ("common", "pack_current", "0x313", "A", "storage.pack.current", "pack", "", "mapped", "Proven", None),
    ("common", "temperature", "0x313", "degC", None, "pack", "", "not_admitted", "Proven", "revisions_define_the_temperature_differently"),
    ("common", "state_of_charge", "0x313", "%", "storage.state.soc", "pack", "", "mapped", "Proven", None),
    ("common", "state_of_health", "0x313", "%", "storage.state.soh", "pack", "", "mapped", "Proven", None),
    ("pcs_standard", "charge_voltage_limit", "0x311", "unassigned", None, "interface", "", "not_admitted", "Proven", "no_charge_voltage_limit_element"),
    ("pcs_standard", "charge_current_limit", "0x311", "unassigned", None, "pack", "", "not_admitted", "Hypothesis", "limit_scale_not_stated"),
    ("pcs_standard", "discharge_current_limit", "0x311", "unassigned", None, "pack", "", "not_admitted", "Hypothesis", "limit_scale_not_stated"),
    ("pcs_standard", "status_word", "0x311", "code", None, "pack", "", "not_admitted", "Hypothesis", "status_hints_state_no_charge_direction"),
    ("pcs_standard", "fault_summary_bits", "0x312", "flag", None, "pack", "", "not_admitted", "Hypothesis", "no_condition_class_stated_for_the_bits"),
    ("pcs_standard", "pack_voltage", "0x313", "V", "storage.pack.voltage", "pack", "", "mapped", "Proven", None),
    ("pcs_standard", "output_port_voltage", "0x313", "V", None, "pack", "", "not_admitted", "Proven", "output_port_is_not_pack_voltage"),
    ("pcs_standard", "pack_current", "0x313", "A", "storage.pack.current", "pack", "", "mapped", "Proven", None),
    ("pcs_standard", "reported_temperature", "0x313", "degC", "storage.temperature.pack", "pack", "", "mapped", "Hypothesis", None),
    ("pcs_standard", "state_of_charge", "0x313", "%", "storage.state.soc", "pack", "", "mapped", "Proven", None),
    ("pcs_standard", "state_of_health", "0x313", "%", "storage.state.soh", "pack", "", "mapped", "Proven", None),
    ("pcs_standard", "remaining_capacity", "0x314", "Ah", "storage.capacity.remaining", "pack", "", "mapped", "Proven", None),
    ("pcs_standard", "full_charge_capacity", "0x314", "Ah", "storage.capacity.full_charge", "pack", "", "mapped", "Proven", None),
    ("pcs_standard", "cell_voltage_spread", "0x314", "mV", None, "cell", "", "not_admitted", "Proven", "spread_is_not_a_cell_voltage"),
    ("pcs_standard", "cycle_count", "0x314", "cycles", "storage.state.cycle_count", "pack", "", "mapped", "Proven", None),
    ("pcs_standard", "maximum_cell_voltage", "0x319", "mV", "storage.cell.voltage_maximum", "cell", "", "mapped", "Proven", None),
    ("pcs_standard", "minimum_cell_voltage", "0x319", "mV", "storage.cell.voltage_minimum", "cell", "", "mapped", "Proven", None),
    ("pcs_standard", "temperature_maximum", "0x322", "degC", None, "cell", "", "not_admitted", "Hypothesis", "temperature_position_is_not_a_cell_number"),
    ("pcs_standard", "temperature_minimum", "0x322", "degC", None, "cell", "", "not_admitted", "Hypothesis", "temperature_position_is_not_a_cell_number"),
    ("pcs_standard", "slot_voltage", "0x326", "V", "storage.pack.voltage", "pack", "slot:reporting_slot", "mapped", "Proven", None),
    ("pcs_standard", "slot_current", "0x326", "A", "storage.pack.current", "pack", "slot:reporting_slot", "mapped", "Hypothesis", None),
    ("pcs_standard", "slot_maximum_cell_voltage", "0x327", "mV", "storage.cell.voltage_maximum", "cell", "slot:reporting_slot", "mapped", "Proven", None),
    ("pcs_standard", "slot_minimum_cell_voltage", "0x327", "mV", "storage.cell.voltage_minimum", "cell", "slot:reporting_slot", "mapped", "Proven", None),
    ("pcs_standard", "location_maximum_cell_voltage", "0x330", "mV", None, "cell", "", "not_admitted", "Proven", "cell_index_is_local_to_a_reported_location"),
    ("pcs_standard", "location_minimum_cell_voltage", "0x330", "mV", None, "cell", "", "not_admitted", "Proven", "cell_index_is_local_to_a_reported_location"),
    ("pcs_extended", "pack_voltage", "0x1902", "V", "storage.pack.voltage", "pack", "slot:stack_address", "mapped", "Proven", None),
    ("pcs_extended", "port_voltage", "0x1902", "V", None, "pack", "slot:stack_address", "not_admitted", "Proven", "port_voltage_is_not_pack_voltage"),
    ("pcs_extended", "pack_current", "0x1902", "A", "storage.pack.current", "pack", "slot:stack_address", "mapped", "Proven", None),
    ("pcs_extended", "state_of_charge", "0x1902", "%", "storage.state.soc", "pack", "slot:stack_address", "mapped", "Proven", None),
    ("pcs_extended", "limit_word_0", "0x1903", "unassigned", None, "interface", "slot:stack_address", "not_admitted", "Unknown", "limit_quantity_unassigned"),
    ("pcs_extended", "limit_word_1", "0x1903", "unassigned", None, "interface", "slot:stack_address", "not_admitted", "Unknown", "limit_quantity_unassigned"),
    ("pcs_extended", "full_charge_capacity", "0x1904", "Ah", "storage.capacity.full_charge", "pack", "slot:stack_address", "mapped", "Proven", None),
    ("pcs_extended", "remaining_capacity", "0x1904", "Ah", "storage.capacity.remaining", "pack", "slot:stack_address", "mapped", "Proven", None),
    ("pcs_extended", "cycle_count", "0x1904", "cycles", "storage.state.cycle_count", "pack", "slot:stack_address", "mapped", "Proven", None),
    ("pcs_extended", "maximum_cell_voltage", "0x1905", "mV", "storage.cell.voltage_maximum", "cell", "slot:stack_address", "mapped", "Proven", None),
    ("pcs_extended", "minimum_cell_voltage", "0x1905", "mV", "storage.cell.voltage_minimum", "cell", "slot:stack_address", "mapped", "Proven", None),
    ("pcs_extended", "temperature_maximum", "0x1906", "degC", None, "cell", "slot:stack_address", "not_admitted", "Hypothesis", "temperature_position_is_not_a_cell_number"),
    ("pcs_extended", "temperature_minimum", "0x1906", "degC", None, "cell", "slot:stack_address", "not_admitted", "Hypothesis", "temperature_position_is_not_a_cell_number"),
    ("pcs_extended", "state_of_health", "0x1906", "%", "storage.state.soh", "pack", "slot:stack_address", "mapped", "Hypothesis", None),
    ("pcs_extended", "fault_block_0", "0x1907", "flag", None, "pack", "slot:stack_address", "not_admitted", "Hypothesis", "no_condition_class_stated_for_the_bits"),
    ("pcs_extended", "fault_block_1", "0x1908", "flag", None, "pack", "slot:stack_address", "not_admitted", "Hypothesis", "no_condition_class_stated_for_the_bits"),
    ("pcs_gauge", "full_charge_capacity", "0x316", "Ah", "storage.capacity.full_charge", "pack", "", "mapped", "Proven", None),
    ("pcs_gauge", "full_charge_capacity_estimate", "0x315", "Ah", None, "pack", "", "not_admitted", "Proven", "full_capacity_is_supplied_by_0x316"),
    ("pcs_gauge", "fine_cycle_count", "0x316", "cycles", "storage.state.cycle_count", "pack", "", "mapped", "Proven", None),
    ("pcs_gauge", "cell_source_word", "0x315", "mV", None, "cell", "slot:cell_index", "not_admitted", "Hypothesis", "no_per_cell_voltage_element"),
    ("pcs_gauge", "biased_accumulator", "0x316", "unassigned", None, "pack", "", "not_admitted", "Proven", "accumulator_is_not_ampere_hour"),
    ("pcs_parallel", "summary_voltage", "0x61X", "unassigned", None, "pack", "bank:caller_resolved_bank", "not_admitted", "Unknown", "multiplexer_selects_the_quantity"),
    ("pcs_parallel", "summary_current", "0x61X", "A", "storage.pack.current", "pack", "bank:caller_resolved_bank", "mapped", "Hypothesis", None),
    ("pcs_parallel", "port_voltage", "0x61X", "V", None, "pack", "bank:caller_resolved_bank", "not_admitted", "Proven", "port_voltage_is_not_pack_voltage"),
    ("pcs_parallel", "state_of_charge", "0x61X", "%", "storage.state.soc", "pack", "bank:caller_resolved_bank", "mapped", "Hypothesis", None),
    ("pcs_parallel", "limit_word_0", "0x62X", "unassigned", None, "interface", "bank:caller_resolved_bank", "not_admitted", "Unknown", "limit_quantity_unassigned"),
    ("pcs_parallel", "limit_word_1", "0x62X", "unassigned", None, "interface", "bank:caller_resolved_bank", "not_admitted", "Unknown", "limit_quantity_unassigned"),
    ("pcs_parallel", "full_charge_capacity", "0x63X", "unassigned", None, "pack", "bank:caller_resolved_bank", "not_admitted", "Unknown", "capacity_unit_unassigned"),
    ("pcs_parallel", "remaining_capacity", "0x63X", "unassigned", None, "pack", "bank:caller_resolved_bank", "not_admitted", "Unknown", "capacity_unit_unassigned"),
    ("pcs_parallel", "cycle_count", "0x63X", "cycles", "storage.state.cycle_count", "pack", "bank:caller_resolved_bank", "mapped", "Unknown", None),
    ("pcs_parallel", "maximum_cell_voltage", "0x64X", "mV", "storage.cell.voltage_maximum", "cell", "bank:caller_resolved_bank", "mapped", "Proven", None),
    ("pcs_parallel", "minimum_cell_voltage", "0x64X", "mV", "storage.cell.voltage_minimum", "cell", "bank:caller_resolved_bank", "mapped", "Proven", None),
    ("pcs_parallel", "temperature_maximum", "0x65X", "degC", None, "cell", "bank:caller_resolved_bank", "not_admitted", "Hypothesis", "temperature_position_is_not_a_cell_number"),
    ("pcs_parallel", "temperature_minimum", "0x65X", "degC", None, "cell", "bank:caller_resolved_bank", "not_admitted", "Hypothesis", "temperature_position_is_not_a_cell_number"),
    ("pcs_parallel", "cell_sum_voltage", "0x6DX", "V", None, "pack", "bank:caller_resolved_bank", "not_admitted", "Proven", "sum_is_not_one_cell_voltage"),
    ("pcs_parallel", "slot_voltage", "0x326", "V", "storage.pack.voltage", "pack", "bank:caller_resolved_bank+slot:reporting_slot", "mapped", "Proven", None),
    ("pcs_parallel", "slot_current", "0x326", "A", "storage.pack.current", "pack", "bank:caller_resolved_bank+slot:reporting_slot", "mapped", "Hypothesis", None),
    ("pcs_parallel", "slot_maximum_cell_voltage", "0x327", "mV", "storage.cell.voltage_maximum", "cell", "bank:caller_resolved_bank+slot:reporting_slot", "mapped", "Proven", None),
    ("pcs_parallel", "slot_minimum_cell_voltage", "0x327", "mV", "storage.cell.voltage_minimum", "cell", "bank:caller_resolved_bank+slot:reporting_slot", "mapped", "Proven", None),
    ("pcs_parallel", "diagnostic_code_words", "0x52X", "unassigned", None, "pack", "bank:caller_resolved_bank", "not_admitted", "Hypothesis", "no_condition_class_stated_for_the_bits"),
    ("link", "module_voltage", "0x1805", "V", "storage.pack.voltage", "pack", "slot:module_source", "mapped", "Proven", None),
    ("link", "module_current", "0x1805", "A", "storage.pack.current", "pack", "slot:module_source", "mapped", "Proven", None),
    ("link", "port_voltage", "0x1805", "V", None, "module", "slot:module_source", "not_admitted", "Proven", "port_voltage_is_not_pack_voltage"),
    ("link", "charge_limit", "0x1805", "unassigned", None, "pack", "slot:module_source", "not_admitted", "Unknown", "limit_scale_not_stated"),
    ("link", "discharge_limit", "0x1805", "unassigned", None, "pack", "slot:module_source", "not_admitted", "Unknown", "limit_scale_not_stated"),
    ("link", "permission_flags", "0x1800", "flag", None, "pack", "slot:module_source", "not_admitted", "Hypothesis", "no_storage_element_for_enable_or_force_charge"),
    ("link", "maximum_cell_voltage", "0x1806", "mV", None, "cell", "slot:module_source", "not_admitted", "Proven", "frame_states_no_index_for_the_maximum_cell"),
    ("link", "minimum_cell_voltage", "0x1806", "mV", "storage.cell.voltage_minimum", "cell", "slot:module_source", "mapped", "Proven", None),
    ("link", "mean_cell_voltage", "0x1806", "mV", None, "cell", "slot:module_source", "not_admitted", "Proven", "mean_is_not_a_cell_or_an_extremum"),
    ("link", "cell_voltage", "0x1810", "mV", None, "cell", "slot:module_source+slot:cell_index", "not_admitted", "Proven", "no_per_cell_voltage_element"),
    ("link", "temperature_maximum", "0x1808", "degC", None, "cell", "slot:module_source", "not_admitted", "Hypothesis", "temperature_position_is_not_a_cell_number"),
    ("link", "temperature_minimum", "0x1808", "degC", None, "cell", "slot:module_source", "not_admitted", "Hypothesis", "temperature_position_is_not_a_cell_number"),
    ("link", "average_temperature", "0x1808", "degC", "storage.temperature.pack", "pack", "slot:module_source", "mapped", "Hypothesis", None),
    ("link", "temperature_slot", "0x1830", "degC", None, "cell", "slot:module_source+slot:sensor_index", "not_admitted", "Hypothesis", "temperature_position_is_not_a_cell_number"),
    ("link", "fine_state_of_charge", "0x1807", "%", "storage.state.soc", "pack", "slot:module_source", "mapped", "Hypothesis", None),
    ("link", "whole_state_of_charge", "0x1807", "%", "storage.state.soc", "pack", "slot:module_source", "mapped", "Hypothesis", None),
    ("link", "capacity", "0x1803", "Ah", "storage.capacity.full_charge", "pack", "slot:module_source", "mapped", "Proven", None),
    ("link", "full_charge_capacity", "0x180B", "Ah", "storage.capacity.full_charge", "pack", "slot:module_source", "mapped", "Proven", None),
    ("link", "remaining_capacity", "0x180B", "Ah", "storage.capacity.remaining", "pack", "slot:module_source", "mapped", "Proven", None),
    ("link", "fine_cycle_count", "0x180B", "cycles", "storage.state.cycle_count", "pack", "slot:module_source", "mapped", "Proven", None),
    ("link", "fine_temperature_maximum", "0x1862", "degC", None, "cell", "slot:module_source", "not_admitted", "Hypothesis", "temperature_position_is_not_a_cell_number"),
    ("link", "fine_temperature_minimum", "0x1862", "degC", None, "cell", "slot:module_source", "not_admitted", "Hypothesis", "temperature_position_is_not_a_cell_number"),
    ("link", "fine_average_temperature", "0x1862", "degC", "storage.temperature.pack", "pack", "slot:module_source", "mapped", "Hypothesis", None),
    ("link", "clock", "0x1809", "unassigned", None, "pack", "slot:module_source", "not_admitted", "Proven", "no_storage_element_for_date_and_time"),
    ("link", "fault_bytes", "0x1850", "flag", None, "pack", "slot:module_source", "not_admitted", "Hypothesis", "no_condition_class_stated_for_the_bits"),
    ("monitor", "pack_voltage", "0x04010000", "V", "storage.pack.voltage", "pack", "", "mapped", "Hypothesis", None),
    ("monitor", "pack_current", "0x04010000", "A", "storage.pack.current", "pack", "", "mapped", "Hypothesis", None),
    ("monitor", "output_port_voltage", "0x04010000", "V", None, "pack", "", "not_admitted", "Hypothesis", "output_port_is_not_pack_voltage"),
    ("monitor", "maximum_cell_voltage", "0x04020000", "mV", "storage.cell.voltage_maximum", "cell", "", "mapped", "Hypothesis", None),
    ("monitor", "minimum_cell_voltage", "0x04020000", "mV", "storage.cell.voltage_minimum", "cell", "", "mapped", "Hypothesis", None),
    ("monitor", "maximum_cell_temperature", "0x04030000", "degC", None, "cell", "", "not_admitted", "Hypothesis", "temperature_position_is_not_a_cell_number"),
    ("monitor", "state_of_charge_and_health", "0x04040000", "unassigned", None, "pack", "", "not_admitted", "Hypothesis", "unit_not_stated"),
    ("monitor", "cycle_count", "0x04040000", "cycles", "storage.state.cycle_count", "pack", "", "mapped", "Hypothesis", None),
    ("monitor", "permitted_charge_current", "0x04050000", "A", "storage.limit.charge_current", "pack", "", "mapped", "Hypothesis", None),
    ("monitor", "permitted_discharge_current", "0x04050000", "A", "storage.limit.discharge_current", "pack", "", "mapped", "Hypothesis", None),
    ("monitor", "full_charge_capacity_estimate", "0x04050000", "Ah", "storage.capacity.full_charge", "pack", "", "mapped", "Hypothesis", None),
    ("monitor", "remaining_capacity_estimate", "0x04050000", "Ah", "storage.capacity.remaining", "pack", "", "mapped", "Hypothesis", None),
    ("monitor", "cumulative_charge", "0x04060000", "unassigned", None, "pack", "", "not_admitted", "Unknown", "integer_byte_order_not_stated"),
    ("monitor", "cumulative_energy", "0x04070000", "unassigned", None, "pack", "", "not_admitted", "Unknown", "integer_byte_order_not_stated"),
    ("monitor", "alarm_and_fault_bits", "0x040A0000", "flag", None, "pack", "", "not_admitted", "Hypothesis", "no_condition_class_stated_for_the_bits"),
    ("monitor", "qmax_capacity", "0x04100000", "Ah", None, "pack", "", "not_admitted", "Hypothesis", "capacity_field_is_not_stated_as_full_capacity"),
    ("monitor", "work_mode", "0x04110000", "code", "storage.status.charge_direction", "pack", "", "mapped", "Hypothesis", None),
    ("monitor", "insulation_resistance", "0x04170000", "unassigned", None, "pack", "", "not_admitted", "Hypothesis", "no_insulation_resistance_element"),
    ("monitor", "cell_voltage", "0x08000000", "mV", None, "cell", "slot:cell_index", "not_admitted", "Hypothesis", "no_per_cell_voltage_element"),
    ("monitor", "temperature_slot", "0x10000000", "degC", None, "cell", "slot:sensor_index", "not_admitted", "Hypothesis", "temperature_position_is_not_a_cell_number"),
)
TOP = {
    "contract", "mapping_id", "pack", "status", "native_contract", "identity", "graph",
    "unstated_relations", "membership", "lifecycle", "unsupported", "cell_resource", "source_precedence", "profiles",
    "field_rules", "qualified_observations", "unpublished",
}
FIELD_ORDER = (
    "source", "frame", "native_unit", "element", "dimension", "qualifiers", "conversion",
    "disposition", "grade", "subject_kind", "measurement_point", "loss", "emitted", "cell_index", "reason",
)
DOCS_CANBUS = "https://github.com/Project-Helianthus/helianthus-docs-canbus/blob/main/protocols/growatt/"
PACK_POWER = {
    "target": "storage.pack.power",
    "frame": "0x313",
    "inputs": ["pack_voltage", "pack_current"],
    "input_scope": "same_frame",
    "missing_input": "withhold_new_result",
    "operation": "multiply",
    "unit": "unit.watt",
    "sign": "source_sign",
    "quality": "quality.reason.direction_unstated",
    "origin": "derived",
    "evidence": "both_inputs_and_frame",
}
OPERATING = {
    "target": "storage.status.operating",
    "frame": "0x311",
    "source": "status_word",
    "mask": "0x0003",
    "mapping_basis": "declared",
    "symbols": {
        "0": None,
        "1": "storage.status.operating.standby",
        "2": "storage.status.operating.active",
        "3": "storage.status.operating.active",
    },
    "loss": [{
        "kind": "symbol",
        "reversible": False,
        "description": "Active collapses charging and discharging. "
                       "Recover the exact state from the status word of the original admitted frame.",
    }],
}
ALARM_BITS = [
    "discharge over-current", "charge over-current", "short-circuit discharge", "cell over-voltage",
    "cell under-voltage", "module over-voltage", "module under-voltage", "soft-start failure",
]
TEMPERATURE_BITS = [
    "discharge over-temperature", "charge over-temperature", "discharge under-temperature",
    "charge under-temperature",
]
WARNING_BITS = [
    "discharge over-current", "charge over-current", None, "cell over-voltage",
    "cell under-voltage", "module over-voltage", "module under-voltage", None,
]
WARNING_TEMPERATURE_BITS = [
    *TEMPERATURE_BITS, None, "delta-voltage failure", "warning before shutdown",
    "internal communication failure",
]


def condition(name, value, bits_member, bits, description):
    """One pack condition: its symbols, its named bits and its loss."""
    return {
        "target": "storage.status." + name,
        "set": f"storage.status.{name}.{value}",
        "clear": f"storage.status.{name}.clear",
        bits_member: bits,
        "loss": [{"kind": "symbol", "reversible": False, "description": description}],
    }


QUALIFIED_OBSERVATIONS = [{
    "profile": "v1_04",
    "dimension": "storage.dimension.pack",
    "retain_native": True,
    "native_evidence": {"contract": DOCS_CANBUS + "low-voltage-bms-can-v104.md", "revision": "V1.04 Rev_04"},
    "pack_power": PACK_POWER,
    "operating": OPERATING,
    "conditions": {
        "frame": "0x312",
        "named_bits_order": "7_to_0",
        "set_when": "any_named_bit_set",
        "clear_when": "all_named_bits_clear_in_admitted_frame",
        "clear_scope": "frame_observation_time_only",
        "protection": condition(
            "protection", "active", "named_bits_by_byte",
            {"0": ALARM_BITS, "1": [*TEMPERATURE_BITS, "system error", "delta-voltage failure", None, None]},
            "Active collapses all nonzero patterns of named protection bits. "
            "Recover the exact pattern from bytes 0 and 1 of the original admitted frame."),
        "warning": condition(
            "warning", "present", "named_bits_by_byte",
            {"2": WARNING_BITS, "3": WARNING_TEMPERATURE_BITS},
            "Present collapses all nonzero patterns of named warning bits. "
            "Recover the exact pattern from bytes 2 and 3 of the original admitted frame."),
    },
    "fault_lists": {
        "frame": "0x312",
        "word": "bytes_0_and_1_byte_0_high",
        "no_member_bit_set": "empty_list",
        "faults": {
            "target": "storage.status.faults",
            "member_masks": {"over_temperature": "0x00c0", "under_temperature": "0x0030", "unspecified": "0xff0c"},
        },
        "charge_faults": {
            "target": "storage.status.charge_faults",
            "member_masks": {
                "battery_over_voltage": "0x1400", "battery_too_cold": "0x0010", "battery_too_hot": "0x0040",
                "battery_under_voltage": "0x0a00", "unspecified": "0x4000",
            },
        },
    },
}, {
    "profile": "v1_08",
    "dimension": "storage.dimension.pack",
    "retain_native": True,
    "native_evidence": {"contract": DOCS_CANBUS + "low-voltage-bms-can-v108.md", "revision": "V1.08"},
    "pack_power": PACK_POWER,
    "operating": OPERATING,
    "conditions": {
        "frames": ["0x312", "0x323"],
        "named_bits_order": "7_to_0",
        "set_when": "any_named_bit_set_in_the_admitted_frame",
        "clear_when": "all_named_bits_clear_in_the_latest_admitted_frame_of_both",
        "held_when": "no_named_bit_in_the_admitted_frame_and_one_in_the_latest_other_frame",
        "no_value_when": "no_named_bit_in_the_admitted_frame_and_the_other_frame_not_received",
        "age_bound": "none_stated",
        "protection": condition(
            "protection", "active", "named_bits_by_frame_byte",
            {
                "0x312": {
                    "0": ALARM_BITS,
                    "1": [*TEMPERATURE_BITS, "system error", "delta-voltage failure", "parallel failure",
                          "parallel-version disagreement"],
                },
                "0x323": {
                    "4": ["total-current sample fault", "cell lost", "analog-front-end communication fault",
                          "hardware fault", "precharge failure", "external communication fault",
                          "discharge over-power", "charge over-power"],
                    "5": ["primary-to-secondary voltage difference", "parallel fault", "hardware over-current",
                          "hardware over-voltage", "bus reverse connection", "calibration-parameter load fault",
                          "load-side voltage sample fault", "total-voltage sample fault"],
                    "6": [None, None, None, None, "main-path open", "discharge-limit failure",
                          "charge-limit failure", "hardware discharge over-current"],
                },
            },
            "Active collapses all nonzero patterns of named protection bits. Recover the exact pattern from "
            "bytes 0 and 1 of 0x312 and bytes 4 to 6 of 0x323 of the original admitted frames."),
        "warning": condition(
            "warning", "present", "named_bits_by_frame_byte",
            {
                "0x312": {"2": WARNING_BITS, "3": WARNING_TEMPERATURE_BITS},
                "0x323": {
                    "7": [None, None, None, None, "internal discharge circulation",
                          "internal charge circulation", "discharge over-power", "charge over-power"],
                },
            },
            "Present collapses all nonzero patterns of named warning bits. Recover the exact pattern from "
            "bytes 2 and 3 of 0x312 and byte 7 of 0x323 of the original admitted frames."),
    },
}]


def fail(code):
    raise ValueError(code)


def load():
    return json.loads(PATH.read_text(encoding="utf-8"))


def catalog_document():
    return graph_rules.load_catalog()


def qualifiers(text):
    """Bank and slot are the only qualifiers, and each pair is unique."""
    if text == "":
        return []
    rows = []
    seen = set()
    for part in text.split("+"):
        name, role = part.split(":")
        pair = (name, role)
        if name not in {"bank", "slot"} or role == "" or pair in seen:
            raise RuntimeError("qualifier")
        seen.add(pair)
        rows.append({"name": name, "role": role})
    return rows


def conversion(native):
    """Engineering native unit to the canonical unit. Counts, codes and flags have their own shape."""
    if native in {"unassigned", "code", "flag"}:
        return None
    if native == "cycles":
        return {
            "native_unit": "cycles", "canonical_unit": "unit.one", "factor": dict(ONE),
            "offset": dict(ZERO), "rule": "count_unchanged",
        }
    canonical = CANONICAL[native]
    pair = UNIT_CONVERSION[(native, canonical)]
    return {
        "native_unit": native,
        "canonical_unit": canonical,
        "factor": pair["factor"],
        "offset": pair["offset"],
        "rule": CONVERSION_RULE[native],
    }


def crosswalk(source):
    """The declared symbol crosswalk of one source of the charge direction."""
    rule, symbols = CROSSWALKS[source]
    return {"native_unit": "code", "canonical_unit": None, "rule": rule, "symbols": dict(symbols)}


def loss_for(produced, element, index):
    """A non-identity quantity conversion is a unit loss. Native sign is a provenance loss."""
    losses = []
    identity_rules = {"identity", "ampere_hour_unchanged", "count_unchanged"}
    if produced is not None and "factor" in produced and produced["rule"] not in identity_rules:
        losses.append({"kind": "unit", "reversible": True})
    fact = index.facts.get(element) if element else None
    if fact is not None and fact.get("direction") == "signed":
        losses.append({"kind": "provenance", "reversible": True})
    return losses


def row_shape(disposition, element, reason, index):
    """A mapped row names a pack fact. A native row names a reason and no element."""
    if disposition == "mapped":
        return element in index.facts and reason is None
    return disposition == "not_admitted" and element is None and bool(reason)


def unpublished_sources():
    """The mapped profile sources the driver publishes no fact from."""
    return {(profile, source) for profile, _code, sources in UNPUBLISHED for source in sources}


def unpublished_blocks():
    return [
        {"profile": profile, "reason": code, "sources": list(sources)}
        for profile, code, sources in UNPUBLISHED
    ]


def one_field(row, index):
    """Expand one inventory row into the published field object."""
    profile, source, frame, native, element, dimension, quals, disposition, grade, reason = row
    if grade not in {"Proven", "Hypothesis", "Unknown"} or dimension not in {"pack", "module", "cell", "interface"}:
        raise RuntimeError("row")
    if not row_shape(disposition, element, reason, index):
        raise RuntimeError(source)
    subject = None
    point = None
    if disposition == "mapped":
        fact = index.facts[element]
        subject = fact["subject"]["kind"]
        catalog_dimension = fact["subject"]["dimension"]["id"].rsplit(".", 1)[-1]
        if catalog_dimension != dimension:
            raise RuntimeError(source)
        point = MEASUREMENT_POINTS.get(element)
    produced = crosswalk(source) if element == CHARGE_DIRECTION else conversion(native)
    return {
        "source": source,
        "frame": frame,
        "native_unit": native,
        "element": element,
        "dimension": dimension,
        "qualifiers": qualifiers(quals),
        "conversion": produced,
        "disposition": disposition,
        "grade": grade,
        "subject_kind": subject,
        "measurement_point": point,
        "loss": loss_for(produced, element, index),
        "emitted": disposition == "mapped" and (profile, source) not in unpublished_sources(),
        "cell_index": CELL_INDEX.get((profile, source)),
        "reason": reason,
    }


def build_profiles(index):
    """Group the inventory by profile, in selector order."""
    grouped = {key: [] for key in SELECTORS}
    seen = set()
    for row in ROWS:
        key = (row[0], row[1])
        if row[0] not in grouped or key in seen:
            raise RuntimeError("rows")
        seen.add(key)
        grouped[row[0]].append(one_field(row, index))
    return [{"id": key, "selector": SELECTORS[key], "fields": grouped[key]} for key in SELECTORS]


def field_rule(field):
    """The conversion rule of one mapped field."""
    produced = field["conversion"]
    if "symbols" in produced:
        unit = None
        applied = {"rule": produced["rule"], "symbols": produced["symbols"]}
    else:
        unit = produced["canonical_unit"]
        applied = {"factor": produced["factor"], "offset": produced["offset"]}
    return {
        "target": field["element"],
        "native_unit": field["native_unit"],
        "unit": unit,
        "conversion": applied,
        "subject_kind": field["subject_kind"],
        "measurement_point": field["measurement_point"],
        "dimension": "storage.dimension." + field["dimension"],
        "loss": field["loss"],
    }


def build_field_rules(index):
    """One rule per mapped element and crosswalk. Later profiles must state the same conversion."""
    rules = []
    seen = {}
    for row in ROWS:
        field = one_field(row, index)
        if field["disposition"] != "mapped":
            continue
        rule = field_rule(field)
        key = (rule["target"], field["conversion"]["rule"])
        previous = seen.get(key)
        if previous is not None and previous != rule:
            raise RuntimeError(rule["target"])
        if previous is None:
            seen[key] = rule
            rules.append(rule)
    return rules


def profiles_without_index():
    """Profiles whose frames give no cell number for a voltage extremum."""
    indexed = {profile for profile, _source in CELL_INDEX}
    return [profile for profile in SELECTORS if profile not in indexed]


def cell_resource():
    return {**CELL_RESOURCE, "profiles_without_index": profiles_without_index()}


def source_precedence():
    return [
        {
            "profile": profile, "target": element, "supplier": supplier,
            "ranks_below": list(ranked), "stays_native": list(native),
        }
        for profile, element, supplier, ranked, native in PRECEDENCE
    ]


def storage_relations(catalog):
    """Storage pack relations in catalog order."""
    rows = []
    for element in catalog.get("elements", []):
        ref = element.get("ref", {})
        owner = ref.get("owner", {})
        pack = owner.get("pack")
        if element.get("disposition") != "member" or element.get("element_kind") != "relation":
            continue
        if owner.get("kind") == "pack" and pack == PACK:
            rows.append(element)
    return rows


def unstated_rows(catalog):
    """Every storage relation this gate does not state stays unknown, not absent."""
    rows = []
    stated = {relation["definition"] for relation in GRAPH["relations"]}
    for element in storage_relations(catalog):
        name = element["ref"]["id"]
        if name in stated:
            continue
        attributes = element["attributes"]
        rows.append({
            "definition": name,
            "from_kind": attributes["from_kinds"][0],
            "to_kind": attributes["to_kinds"][0],
            "outcome": "unknown_not_absent",
            "withheld_by": UNSTATED_BY[name],
        })
    return rows


def membership(index):
    """The decision on the system, battery and pack relations, for each native scope."""
    return {
        "native_contract": MEMBERSHIP_CONTRACT,
        "relations": [
            {
                "definition": SYSTEM_BATTERY,
                "basis_classes": list(index.relations[SYSTEM_BATTERY]["basis_classes"]),
                "outcome": "configured_if_declared",
                "otherwise": "unknown_not_absent",
                "ends": "explicit_withdrawal",
            },
            {
                "definition": BATTERY_PACK,
                "basis_classes": list(index.relations[BATTERY_PACK]["basis_classes"]),
                "outcome": "unknown_not_absent",
                "otherwise": "unknown_not_absent",
                "ends": None,
            },
        ],
        "scopes": [
            {
                "id": f"{profile}:{scope}", "profile": profile, "scope": scope, "native_report_names": named,
                "battery_pack": "unknown_not_absent", "missing_premise": premise,
            }
            for profile, scope, named, premise in MEMBERSHIP_SCOPES
        ],
        "upstream_change": UPSTREAM_CHANGE,
        "examples": list(MEMBERSHIP_EXAMPLES),
    }


def document():
    """The published gate, derived from the inventory and the element catalog."""
    catalog = catalog_document()
    index = graph_rules.Index(catalog)
    return {
        "contract": CONTRACT,
        "mapping_id": MAPPING_ID,
        "pack": PACK,
        "status": STATUS,
        "native_contract": NATIVE,
        "identity": IDENTITY,
        "graph": GRAPH,
        "unstated_relations": unstated_rows(catalog),
        "membership": membership(index),
        "lifecycle": LIFECYCLE,
        "unsupported": UNSUPPORTED,
        "cell_resource": cell_resource(),
        "source_precedence": source_precedence(),
        "qualified_observations": QUALIFIED_OBSERVATIONS,
        "unpublished": unpublished_blocks(),
        "profiles": build_profiles(index),
        "field_rules": build_field_rules(index),
    }


def check_unit_table():
    """The four unit-rule conversions stay the stated exact factors and offsets."""
    kilowatt = UNIT_CONVERSION[("kWh", "unit.joule")]
    percent = UNIT_CONVERSION[("%", "unit.ratio")]["factor"]
    temperature = UNIT_CONVERSION[("degC", "unit.kelvin")]["offset"]
    ampere_hour = UNIT_CONVERSION[("Ah", "unit.ampere_hour")]
    if kilowatt["factor"] != {"coefficient": "3600000", "exponent10": 0} or kilowatt["offset"] != {"coefficient": "0", "exponent10": 0}:
        fail("kilowatt_hour_times_3600000")
    if percent != {"coefficient": "1", "exponent10": -2}:
        fail("percent_over_100")
    if temperature != {"coefficient": "27315", "exponent10": -2}:
        fail("celsius_plus_273_15")
    if ampere_hour["factor"] != {"coefficient": "1", "exponent10": 0} or ampere_hour["offset"] != {"coefficient": "0", "exponent10": 0}:
        fail("ampere_hour_unchanged")


def check_header(got):
    """Contract, pack and status."""
    if got.get("contract") != CONTRACT:
        fail("contract")
    if got.get("mapping_id") != MAPPING_ID:
        fail("mapping_id")
    if got.get("status") != STATUS:
        fail("status")
    pack = got.get("pack")
    if not isinstance(pack, dict) or set(pack) != set(PACK) or pack.get("id") != PACK["id"]:
        fail("id")
    if pack.get("version") != PACK["version"]:
        fail("version")


def check_native(got):
    """Caller-selected profile, fail-closed admission, no transmission."""
    native = got.get("native_contract")
    if not isinstance(native, dict) or set(native) != set(NATIVE):
        fail("native_contract")
    for key, value in NATIVE.items():
        if native[key] != value:
            fail(key if key == "qualification" else "native_contract")


def check_identity(got):
    """Each identity member. Profile and interface are not identity evidence."""
    identity = got.get("identity")
    if not isinstance(identity, dict) or set(identity) != set(IDENTITY):
        fail("identity")
    for key, value in IDENTITY.items():
        if identity[key] != value:
            fail(key)


def differ_key(got, expected):
    """First top-level member that differs, if both values are objects."""
    if not isinstance(got, dict) or not isinstance(expected, dict):
        return None
    keys = list(expected) + [key for key in got if key not in expected]
    for key in keys:
        if got.get(key) != expected.get(key):
            return key
    return None


def check_profiles(got, index):
    """Each profile and, within it, each field member."""
    actual = got.get("profiles")
    expected = build_profiles(index)
    if not isinstance(actual, list) or [item.get("id") if isinstance(item, dict) else None for item in actual] != list(SELECTORS):
        fail("profile")
    for found, want in zip(actual, expected):
        if set(found) != {"id", "selector", "fields"} or found["selector"] != want["selector"]:
            fail("profile")
        rows = found["fields"]
        if not isinstance(rows, list) or len(rows) != len(want["fields"]):
            fail("source")
        for row, exp in zip(rows, want["fields"]):
            if not isinstance(row, dict) or set(row) != set(FIELD_ORDER):
                fail("field")
            for key in FIELD_ORDER:
                if row[key] != exp[key]:
                    fail(key)


def check_blocks(got, catalog, index):
    """Graph, relations, lifecycle, cell resource, precedence, publication and conversion rules."""
    if got.get("graph") != GRAPH:
        fail(differ_key(got.get("graph"), GRAPH) or "graph")
    if got.get("unstated_relations") != unstated_rows(catalog):
        fail("unstated_relations")
    if got.get("membership") != membership(index):
        fail("membership")
    if got.get("lifecycle") != LIFECYCLE:
        fail("lifecycle")
    if got.get("unsupported") != UNSUPPORTED:
        fail("unsupported")
    if got.get("cell_resource") != cell_resource():
        fail("cell_resource")
    if got.get("source_precedence") != source_precedence():
        fail("source_precedence")
    if got.get("field_rules") != build_field_rules(index):
        fail("field_rules")
    if got.get("unpublished") != unpublished_blocks():
        fail("unpublished")


def published_fields(got):
    """Every field of the record with its profile."""
    return [(profile["id"], field) for profile in got["profiles"] for field in profile["fields"]]


def check_native_rows(got, index):
    """A row is mapped or native. A native row has a stated reason, and no element the pack has is called absent."""
    for _profile, field in published_fields(got):
        if field["disposition"] == "mapped":
            continue
        if field["reason"] not in REASONS:
            fail("native_reason")
        if ABSENT_ELEMENTS.get(field["reason"]) in index.facts:
            fail("element_exists")


def check_cumulative_charge(got):
    """No profile writes the cumulative charge. A LINK full capacity is the full charge."""
    for profile, field in published_fields(got):
        if field["element"] == CUMULATIVE_CHARGE:
            fail("cumulative_charge_written")
        if (profile == "link" and field["source"] in LINK_FULL_CAPACITY_SOURCES
                and field["element"] != "storage.capacity.full_charge"):
            fail("link_full_capacity")


def check_stated_pack_facts(got):
    """Each limit, capacity, count and direction is mapped to the pack for each profile that states it."""
    mapped = set()
    for profile, field in published_fields(got):
        if field["element"] in STATED_PACK_FACTS:
            published = (profile, field["source"]) not in unpublished_sources()
            if field["dimension"] != "pack" or field["emitted"] is not published:
                fail("stated_pack_fact")
            mapped.add((profile, field["element"]))
    if mapped != {(profile, element) for element, profiles in STATED_PACK_FACTS.items() for profile in profiles}:
        fail("stated_pack_fact")


def check_standby(got):
    """The standby and static codes state no charge direction."""
    for _profile, field in published_fields(got):
        if field["element"] == CHARGE_DIRECTION:
            symbols = field["conversion"]["symbols"]
            code = "1" if field["source"] == "operating_state" else "0"
            if symbols[code] is not None:
                fail("standby_states_a_direction")


def check_cells(got):
    """A cell fact is a voltage extremum of an indexed frame, on a cell whose parent is the pack."""
    indexed = set()
    for profile, field in published_fields(got):
        if field["dimension"] != "cell" or field["disposition"] != "mapped":
            continue
        key = (profile, field["source"])
        if field["element"] not in CELL_EXTREMA or key not in CELL_INDEX or field["cell_index"] != CELL_INDEX[key]:
            fail("cell_without_index")
        indexed.add(key)
    if indexed != set(CELL_INDEX):
        fail("cell_extremum_withheld")
    cells = [item for item in got["graph"]["resources"] if item["kind"] == "resource.battery_cell"]
    if len(cells) != 1 or cells[0]["parent_kind"] != "resource.battery_pack":
        fail("cell_parent")


def check_module_source(got):
    """A LINK pack fact keeps the source address of the module whose pack it is."""
    for profile, field in published_fields(got):
        if profile == "link" and field["disposition"] == "mapped":
            if {"name": "slot", "role": "module_source"} not in field["qualifiers"]:
                fail("module_source_dropped")


def stated_twice(got):
    """Pack facts that one profile states from more than one source, with the sources."""
    stated = {}
    for profile, field in published_fields(got):
        if field["disposition"] == "mapped" and field["dimension"] == "pack" and field["element"] != CHARGE_DIRECTION:
            quals = tuple((item["name"], item["role"]) for item in field["qualifiers"])
            stated.setdefault((profile, field["element"], quals), set()).add(field["source"])
    return {key: sources for key, sources in stated.items() if len(sources) > 1}


def check_native_second_sources(got, fields):
    """A full capacity that another word supplies stays native and is declared."""
    native = {(item["profile"], source) for item in got["source_precedence"] for source in item["stays_native"]}
    for key, field in fields.items():
        if field["reason"] == "full_capacity_is_supplied_by_0x316" and key not in native:
            fail("second_source_unstated")
    for key in native:
        if fields.get(key, {}).get("disposition") != "not_admitted":
            fail("second_source_unstated")


def check_precedence(got):
    """Where one profile states one pack value twice, the gate says which source supplies it."""
    fields = {(profile, field["source"]): field for profile, field in published_fields(got)}
    declared = {(item["profile"], item["target"]): item for item in got["source_precedence"]}
    for (profile, element, _quals), sources in stated_twice(got).items():
        item = declared.get((profile, element))
        if item is None or sources != {item["supplier"], *item["ranks_below"]}:
            fail("second_source_unstated")
    for (profile, element), item in declared.items():
        for source in (item["supplier"], *item["ranks_below"]):
            if fields.get((profile, source), {}).get("element") != element:
                fail("second_source_unstated")
    check_native_second_sources(got, fields)


def endpoint_reason(endpoint, kinds, resources, anchors):
    """Why an endpoint of a statement names no single supported resource, or None."""
    if endpoint["kind"] not in kinds:
        return "endpoint_kind_mismatch"
    named = (endpoint["home"], endpoint["kind"], endpoint["slot"])
    found = [item for item in resources if (item["home"], item["kind"], item["slot"]) == named]
    if not found:
        return "endpoint_absent"
    if len(found) > 1:
        return "ambiguous_identity"
    if found[0]["anchor_basis"] != anchors.get(endpoint["kind"]):
        return "identity_not_supported"
    return None


def basis_reason(statement, got, index):
    """Why the basis of a statement does not carry the relation, or None."""
    definition = index.relations.get(statement["definition"])
    if definition is None:
        return "relation_not_member"
    basis = statement["basis_class"]
    if basis not in definition["basis_classes"]:
        return "basis_class_not_admitted"
    if statement["origin"] != BASIS_ORIGIN[basis]:
        return "origin_disagrees_with_basis"
    if basis != "configuration":
        premises = {item["id"]: item["missing_premise"] for item in got["membership"]["scopes"]}
        return premises.get(statement["native_scope"], "native_scope_not_of_this_contract")
    if statement["definition"] not in {relation["definition"] for relation in got["graph"]["relations"]}:
        return "relation_not_stated_by_this_gate"
    if statement["evidence"] != [RELATION_STATEMENT.get(statement["definition"])]:
        return "evidence_is_not_an_operator_statement"
    return "statement_withdrawn" if statement["withdrawn"] else None


def statement_reason(statement, resources, got, index):
    """Why a membership statement gives no edge. None means that the gate states the edge."""
    reason = basis_reason(statement, got, index)
    if reason is not None:
        return reason
    definition = index.relations[statement["definition"]]
    anchors = {item["kind"]: item["anchor_basis"] for item in got["graph"]["resources"]}
    for side in ("from", "to"):
        reason = endpoint_reason(statement[side], definition[f"{side}_kinds"], resources, anchors)
        if reason is not None:
            return reason
    return None if statement["from"]["home"] == statement["publisher"] else "system_homed_in_another_asset"


def check_relation_evidence(got):
    """Each stated edge rests on the explicit statement of its own relation."""
    for item in got["graph"]["relations"]:
        if item["evidence"] != [RELATION_STATEMENT.get(item["definition"])]:
            fail("evidence_is_not_an_operator_statement")


def check_membership(got, index):
    """Only an operator statement gives a membership edge, and each other scope has its missing premise."""
    decided = got["membership"]
    edges = {(item["definition"], item["basis_class"]) for item in got["graph"]["relations"]}
    if not edges:
        fail("no_relation_stated")
    configured = {
        (item["definition"], "configuration") for item in decided["relations"]
        if item["outcome"] == "configured_if_declared"
    }
    if edges != configured:
        fail("fabricated_edge")
    check_relation_evidence(got)
    covered = {profile: [] for profile in SELECTORS}
    for item in decided["scopes"]:
        covered.setdefault(item["profile"], []).extend(item["scope"].split("_and_"))
    if {profile: tuple(sorted(scopes)) for profile, scopes in covered.items()} != MEMBERSHIP_COVERAGE:
        fail("membership_scope")
    for item in decided["scopes"]:
        if item["missing_premise"] not in PREMISES:
            fail("membership_premise")
    change = decided["upstream_change"]
    if index.relations[change["element"]][change["member"]] != change["current"]:
        fail("upstream_change")
    for item in decided["examples"]:
        reason = statement_reason(item["statement"], item["resources"], got, index)
        outcome = "stated" if reason is None else "unknown_not_absent"
        if (item["outcome"], item["reason"]) != (outcome, reason):
            fail("membership_example")


def check_units(got, index):
    """Each mapped row has the dimension and value kind of its element, and its unit or symbols."""
    for _profile, field in published_fields(got):
        if field["disposition"] != "mapped":
            continue
        fact = index.facts.get(field["element"], {})
        if fact.get("subject", {}).get("dimension", {}).get("id") != "storage.dimension." + field["dimension"]:
            fail("element_dimension")
        produced = field["conversion"]
        if fact.get("value_kind") == "quantity":
            if produced is None or produced["canonical_unit"] != ELEMENT_UNITS.get(field["element"]):
                fail("element_unit")
        elif not {token for token in produced["symbols"].values() if token is not None} <= ELEMENT_SYMBOLS.get(
                field["element"], set()):
            fail("element_symbol")


def check_qualified_observations(got, index):
    qualified = got["qualified_observations"]
    if qualified != QUALIFIED_OBSERVATIONS:
        fail("qualified_observations")
    for entry in qualified:
        if entry["retain_native"] is not True:
            fail("qualified_observations")
        targets = (
            (entry["pack_power"], "quantity"),
            (entry["operating"], "symbol"),
            (entry["conditions"]["protection"], "symbol"),
            (entry["conditions"]["warning"], "symbol"),
        )
        for rule, value_kind in targets:
            if value_kind == "symbol" and rule["loss"][0]["reversible"] is not False:
                fail("qualified_observations")
            fact = index.facts.get(rule["target"], {})
            subject = fact.get("subject", {})
            if (fact.get("value_kind") != value_kind or subject.get("kind") != "resource.battery_pack"
                    or subject.get("dimension", {}).get("id") != entry["dimension"]):
                fail("qualified_observation_target")


def named_bit_rows(conditions):
    rows = []
    for name in ("protection", "warning"):
        if "named_bits_by_byte" in conditions[name]:
            tables = [("", conditions[name]["named_bits_by_byte"])]
        else:
            tables = [(frame + " byte ", bytes_) for frame, bytes_ in sorted(
                conditions[name]["named_bits_by_frame_byte"].items())]
        for prefix, table in tables:
            for offset, bits in sorted(table.items()):
                names = ", ".join(bit or "reserved" for bit in bits)
                rows.append(f"| {name.capitalize()} | {prefix}{offset} | {names} |")
    return rows


def page_row(field):
    """The page table row for one published field."""
    named = field["element"] if field["element"] is not None else field["reason"]
    quals = ", ".join(f"{item['name']}={item['role']}" for item in field["qualifiers"]) or "none"
    if field["conversion"] is not None:
        rule = field["conversion"]["rule"]
    else:
        rule = "unassigned" if field["native_unit"] == "unassigned" else "none"
    return (
        f"| `{field['source']}` | `{field['frame']}` | `{named}` | `{field['dimension']}` | {quals} "
        f"| `{rule}` | `{field['disposition']}` | {'yes' if field['emitted'] else 'no'} | {field['grade']} |"
    )


def ticked(names):
    return ", ".join(f"`{name}`" for name in names)


def summary_tables(got):
    """The page tables that summarise the published record, by section heading."""
    facts = [
        f"| `{element}` | {ticked(profiles)} |" for element, profiles in STATED_PACK_FACTS.items()
    ]
    subjects = {}
    cells = []
    reasons = set()
    for profile, field in published_fields(got):
        if field["disposition"] != "mapped":
            reasons.add(field["reason"])
            continue
        subjects[field["element"]] = (
            f"| `{field['element']}` | `{field['subject_kind']}` | `{field['measurement_point']}` |"
        )
        if field["dimension"] == "cell":
            cells.append(
                f"| `{profile}` | `{field['source']}` | `{field['frame']}` | {field['cell_index']} "
                f"| `{field['element']}` |"
            )
    twice = []
    for item in got["source_precedence"]:
        below = ticked(item["ranks_below"]) or "none"
        native = ticked(item["stays_native"]) or "none"
        twice.append(f"| `{item['profile']}` | `{item['target']}` | `{item['supplier']}` | {below} | {native} |")
    return {
        "Pack facts by profile": facts,
        "Subjects and measurement points": [subjects[element] for element in MEASUREMENT_POINTS if element in subjects],
        "Cell resources": cells,
        "Values stated twice": twice,
        "Mapped values the driver does not publish": [
            f"| `{item['profile']}` | `{item['reason']}` | {ticked(item['sources'])} |"
            for item in got["unpublished"]
        ],
        "Why a mapped value is not published": [
            f"| `{code}` | {text} |" for code, text in UNPUBLISHED_REASONS.items()
        ],
        "Reasons a value stays native": [
            f"| `{code}` | {text} |" for code, text in REASONS.items() if code in reasons
        ],
    }


def membership_tables(got):
    """The page tables of the membership decision, by section heading."""
    decided = got["membership"]
    return {
        "Native grounds for pack membership": [
            f"| `{item['profile']}` | `{item['scope']}` | `{item['native_report_names']}` | `{item['missing_premise']}` "
            f"| {PREMISES[item['missing_premise']]} |"
            for item in decided["scopes"]
        ],
        "Membership examples": [
            f"| `{item['id']}` | `{item['statement']['definition']}` | `{item['statement']['basis_class']}` "
            f"| `{item['outcome']}` | {ticked([item['reason']]) if item['reason'] else 'none'} |"
            for item in decided["examples"]
        ],
        "Reasons a statement gives no edge": [
            f"| `{code}` | {text} |" for code, text in STATEMENT_REASONS.items()
        ],
    }


def resource_rows(got):
    """The row of each resource on the page, from its kind to its parent kind."""
    return [
        f"`{item['kind']}` | {item['anchor_class']} | `{item['anchor_basis']}` | `{item['anchor_source']}` "
        f"| {item['identification_scheme'].replace('_', ' ')} "
        f"| {ticked([item['parent_kind']]) if item['parent_kind'] else 'none'} |"
        for item in got["graph"]["resources"]
    ]


def stated_resource_rows(body):
    """The resource rows of the page, each without the plain name before the kind."""
    rows = [line for line in body.splitlines() if line.startswith("|") and "`resource." in line]
    return [line[line.index("`resource."):] for line in rows]


def check_page(got):
    """The page repeats the evidence citations, field, summary and named bit tables."""
    text = DOC.read_text(encoding="utf-8")
    required = ["3 600 000", "273.15", "ampere-hour", "Proven", "Hypothesis", "Unknown", *SELECTORS, *SELECTORS.values()]
    required.extend((CELL_RESOURCE["slot"], CUMULATIVE_CHARGE))
    required.append(f"({got['membership']['native_contract']})")
    for entry in got["qualified_observations"]:
        evidence = entry["native_evidence"]
        required.extend((evidence["revision"], f"({evidence['contract']})"))
    for item in required:
        if re.search(r"(?<![A-Za-z0-9_])" + re.escape(item) + r"(?![A-Za-z0-9_])", text) is None:
            fail("page")
    if re.search(r"\bwait(s|ing)?\b", text, flags=re.IGNORECASE):
        fail("page_waiting")
    without = "Profiles that state no cell index publish no cell: " + ticked(profiles_without_index()) + "."
    if without not in " ".join(text.split()):
        fail("page_cell_index")
    sections = {}
    for chunk in re.split(r"^## ", text, flags=re.MULTILINE)[1:]:
        heading, _, body = chunk.partition("\n")
        sections[heading.strip()] = body
    if stated_resource_rows(sections.get("Resources", "")) != resource_rows(got):
        fail("page_resources")
    expected = {**summary_tables(got), **membership_tables(got)}
    expected.update({profile["id"]: [page_row(field) for field in profile["fields"]] for profile in got["profiles"]})
    for heading, rows in expected.items():
        body = sections.get(heading)
        if body is None:
            fail("page")
        if [line for line in body.splitlines() if line.startswith("| `")] != rows:
            fail("page")
    for entry in got["qualified_observations"]:
        bit_table = [line for line in sections[entry["profile"]].splitlines()
                     if line.startswith(("| Protection |", "| Warning |"))]
        if bit_table != named_bit_rows(entry["conditions"]):
            fail("page_named_bits")


def validate_contract(got, catalog=None):
    """Refuse a gate that drifts from the inventory, the catalog or the unit rule."""
    check_unit_table()
    catalog = catalog_document() if catalog is None else catalog
    failures = graph_rules.check(got, catalog)
    if failures:
        fail(failures[0][0])
    if set(got) != TOP:
        fail("field")
    check_header(got)
    check_native(got)
    check_identity(got)
    index = graph_rules.Index(catalog)
    check_profiles(got, index)
    check_blocks(got, catalog, index)
    check_native_rows(got, index)
    check_cumulative_charge(got)
    check_stated_pack_facts(got)
    check_units(got, index)
    check_standby(got)
    check_cells(got)
    check_membership(got, index)
    check_module_source(got)
    check_precedence(got)
    check_qualified_observations(got, index)


def validate_file(path):
    """Load one gate file. A missing or malformed file is refused."""
    if not Path(path).is_file():
        fail("missing gate")
    try:
        got = json.loads(Path(path).read_text(encoding="utf-8"))
    except json.JSONDecodeError:
        fail("malformed gate")
    validate_contract(got)
    if Path(path).resolve() == PATH.resolve():
        check_page(got)


def main():
    validate_file(PATH)
    print("growatt bms can storage mapping: PASS")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
