#!/usr/bin/env python3
"""Mutation controls for the low-voltage BMS CAN storage mapping gate."""
import copy
import importlib.util
import sys
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
SPEC = importlib.util.spec_from_file_location(
    "can_storage_gate",
    ROOT / "scripts/validate_growatt_bms_can_storage_mapping.py",
)
gate = importlib.util.module_from_spec(SPEC)
sys.modules[SPEC.name] = gate
SPEC.loader.exec_module(gate)


def reject(change, error):
    """Apply one mutation and require the named refusal."""
    document = copy.deepcopy(gate.load())
    change(document)
    try:
        gate.validate_contract(document)
    except ValueError as exc:
        if error not in str(exc):
            raise AssertionError(f"{error}: {exc}") from exc
    else:
        raise AssertionError(f"{error} accepted")
    print(f"{error}: REJECTED")


def reject_path(path, error):
    """Require a path that is missing or not a gate to be refused."""
    try:
        gate.validate_file(path)
    except ValueError as exc:
        if error not in str(exc):
            raise AssertionError(f"{error}: {exc}") from exc
    else:
        raise AssertionError(f"{error} accepted")
    print(f"{error}: REJECTED")


def row(document, profile, source):
    """Return one profile field."""
    found = document["profiles"]
    profile_row = next(item for item in found if item["id"] == profile)
    return next(item for item in profile_row["fields"] if item["source"] == source)


def set_member(profile, source, member, value):
    """Replace one member of one field."""
    def change(document):
        row(document, profile, source)[member] = value
    return change


ROW_MEMBERS = (
    "profile", "source", "frame", "native", "element", "dimension", "quals", "disposition", "grade", "reason",
)
NATIVE_REASON = "no_storage_element_for_date_and_time"


def changed_rows(profile, source, **changes):
    """The inventory with the named members of one row replaced."""
    found = 0
    rows = []
    for item in gate.ROWS:
        if (item[0], item[1]) == (profile, source):
            members = dict(zip(ROW_MEMBERS, item))
            members.update(changes)
            item = tuple(members[name] for name in ROW_MEMBERS)
            found += 1
        rows.append(item)
    if found != 1:
        raise AssertionError(f"inventory row {profile} {source}: {found}")
    return tuple(rows)


def mapped_rows(*elements):
    """Every mapped inventory row of the named elements."""
    return [item for item in gate.ROWS if item[4] in elements and item[7] == "mapped"]


def withheld(profile, source):
    """The inventory with one row kept native."""
    return changed_rows(profile, source, element=None, disposition="not_admitted", reason=NATIVE_REASON)


def reject_inventory(error, **replaced):
    """Change the inventory, publish the record it gives and require the named rule to refuse it.

    The record agrees with the changed inventory, so only the rule can refuse it.
    """
    saved = {name: getattr(gate, name) for name in replaced}
    for name, value in replaced.items():
        setattr(gate, name, value)
    try:
        document = gate.document()
        try:
            gate.validate_contract(document)
        except ValueError as exc:
            if str(exc) != error:
                raise AssertionError(f"{error}: {exc}") from exc
        else:
            raise AssertionError(f"{error} accepted: {sorted(replaced)}")
    finally:
        for name, value in saved.items():
            setattr(gate, name, value)


def test_missing_and_malformed():
    """A missing path and a malformed document are refused before mapping.

    The inputs live in a fresh temporary directory, so a clean checkout runs the check.
    """
    with tempfile.TemporaryDirectory() as scratch:
        reject_path(Path(scratch) / "missing-can-storage-gate.json", "missing gate")
        malformed = Path(scratch) / "malformed-can-storage-gate.json"
        malformed.write_text("{", encoding="utf-8")
        reject_path(malformed, "malformed gate")


def test_positive():
    """The published gate, its page and its worked conversions agree."""
    gate.validate_file(gate.PATH)
    print("published-gate: PASS")


def test_header_and_identity():
    """Each header and identity member is refused when it changes alone."""
    reject(lambda document: document.update(contract="other"), "contract")
    reject(lambda document: document.update(mapping_id="other"), "mapping_id")
    reject(lambda document: document.update(status="draft"), "status")
    reject(lambda document: document["pack"].update(id="helianthus.pack.other"), "id")
    reject(lambda document: document["pack"].update(version="1.2.0"), "version")
    reject(lambda document: document["native_contract"]["qualification"].update(outbound_allowed=True), "qualification")
    reject(lambda document: document["native_contract"].update(admission="open"), "native_contract")
    reject(lambda document: document["identity"]["asset_id"].update(required=False), "asset_id")
    reject(lambda document: document["identity"]["asset_id"].update(source="unit"), "asset_id")
    reject(lambda document: document["identity"]["asset_id"].update(non_secret=False), "asset_id")
    reject(lambda document: document["identity"]["asset_id"].update(forbidden_derivations=["vendor"]), "asset_id")
    reject(lambda document: document["identity"]["source_id"].update(distinct_from="profile"), "source_id")
    reject(lambda document: document["identity"]["source_id"].update(required=False), "source_id")
    reject(lambda document: document["identity"]["source_id"].update(source="unit"), "source_id")
    reject(lambda document: document["identity"]["source_id"].update(non_secret=False), "source_id")
    reject(lambda document: document["identity"]["source_id"].update(forbidden_derivations=["vendor"]), "source_id")
    reject(lambda document: document["identity"]["binding_id"].update(stable_inputs=["asset_id"]), "binding_id")
    reject(lambda document: document["identity"]["binding_id"].update(required=False), "binding_id")
    reject(lambda document: document["identity"]["binding_id"].update(source="unit"), "binding_id")
    reject(lambda document: document["identity"]["binding_id"].update(non_secret=False), "binding_id")
    reject(lambda document: document["identity"]["resources"]["pack"].update(dimension="storage.dimension.cell"), "resources")
    reject(lambda document: document["identity"]["resources"]["pack"].update(source="asset_id"), "resources")
    reject(lambda document: document["identity"]["resources"]["pack"].update(required=False), "resources")
    reject(lambda document: document["identity"].update(native_identity_evidence=["interface"]), "native_identity_evidence")
    reject(lambda document: document["identity"].update(failure="continue"), "failure")
    reject(lambda document: document["lifecycle"].update(admission="best_effort"), "lifecycle")
    reject(lambda document: document.update(unsupported=["other"]), "unsupported")


def alternate(member, current):
    """A different value for one field member."""
    if member == "disposition":
        return "mapped" if current != "mapped" else "not_admitted"
    if member == "emitted":
        return not current
    if member == "grade":
        return "Unknown" if current != "Unknown" else "Proven"
    if member == "qualifiers":
        return [] if current else [{"name": "bank", "role": "other"}]
    if member == "conversion":
        return None if current else {"rule": "other"}
    if member == "loss":
        return [] if current else [{"kind": "policy", "reversible": False}]
    if current:
        return None
    return "other"


def flip(profile, source, member):
    """Replace one member with a different value."""
    def change(document):
        field = row(document, profile, source)
        field[member] = alternate(member, field[member])
    return change


def test_profile_and_field_members():
    """Each profile id and each field-key member is refused when it changes alone."""
    reject(lambda document: document["profiles"][0].update(id="other"), "profile")
    reject(lambda document: document["profiles"][0].update(selector="other"), "profile")
    reject(lambda document: document["profiles"][0]["fields"].pop(), "source")
    samples = (
        ("v1_04", "pack_voltage"),
        ("v1_04", "charge_voltage_limit"),
        ("v1_04", "remaining_capacity"),
        ("v1_04", "maximum_cell_voltage"),
        ("monitor", "work_mode"),
    )
    members = (
        "source", "frame", "native_unit", "element", "dimension", "qualifiers",
        "conversion", "disposition", "grade", "subject_kind", "measurement_point",
        "loss", "emitted", "cell_index", "reason",
    )
    for profile, source in samples:
        for member in members:
            reject(flip(profile, source, member), member)
    reject(set_member("v1_04", "cell_voltage", "qualifiers", [{"name": "bank", "role": "caller_resolved_bank"}]), "qualifiers")
    reject(set_member("link", "cell_voltage", "qualifiers", [{"name": "slot", "role": "module_source"}]), "qualifiers")
    reject(set_member("pcs_parallel", "summary_current", "qualifiers", []), "qualifiers")


def test_conversions_and_blocks():
    """The unit-rule conversions, the symbol crosswalks and each record block are refused when altered."""
    reject(lambda document: row(document, "v1_04", "pack_voltage").update(element="storage.energy.charged"), "element")
    soc = ("v1_04", "state_of_charge")
    reject(lambda document: row(document, *soc)["conversion"]["factor"].update(coefficient="2"), "conversion")
    reject(lambda document: row(document, *soc)["conversion"]["offset"].update(coefficient="1"), "conversion")
    temperature = ("v1_04", "maximum_cell_temperature")
    reject(lambda document: row(document, *temperature)["conversion"]["offset"].update(coefficient="0"), "conversion")
    saved = copy.deepcopy(gate.UNIT_CONVERSION)
    gate.UNIT_CONVERSION[("kWh", "unit.joule")]["factor"]["coefficient"] = "1"
    try:
        reject(lambda document: None, "kilowatt_hour_times_3600000")
    finally:
        gate.UNIT_CONVERSION.clear()
        gate.UNIT_CONVERSION.update(saved)
    saved = copy.deepcopy(gate.UNIT_CONVERSION)
    gate.UNIT_CONVERSION[("Ah", "unit.ampere_hour")]["factor"]["coefficient"] = "1000"
    try:
        reject(lambda document: None, "ampere_hour_unchanged")
    finally:
        gate.UNIT_CONVERSION.clear()
        gate.UNIT_CONVERSION.update(saved)
    saved = copy.deepcopy(gate.UNIT_CONVERSION)
    gate.UNIT_CONVERSION[("%", "unit.ratio")]["factor"]["exponent10"] = 0
    try:
        reject(lambda document: None, "percent_over_100")
    finally:
        gate.UNIT_CONVERSION.clear()
        gate.UNIT_CONVERSION.update(saved)
    saved = copy.deepcopy(gate.UNIT_CONVERSION)
    gate.UNIT_CONVERSION[("degC", "unit.kelvin")]["offset"]["coefficient"] = "0"
    try:
        reject(lambda document: None, "celsius_plus_273_15")
    finally:
        gate.UNIT_CONVERSION.clear()
        gate.UNIT_CONVERSION.update(saved)
    for code in ("0", "1", "2", "3"):
        reject(lambda document: row(document, "v1_04", "operating_state")["conversion"]["symbols"].update({code: "idle"}),
               "conversion")
    for member in gate.cell_resource():
        reject(lambda document: document["cell_resource"].update({member: "other"}), "cell_resource")
    for index, item in enumerate(gate.source_precedence()):
        for member in item:
            reject(lambda document: document["source_precedence"][index].update({member: "other"}), "source_precedence")
    for member in ("dimension", "source", "required", "required_for"):
        reject(lambda document: document["identity"]["resources"]["cell"].update({member: "other"}), "resources")
    for member, error in (
        ("kind", "kind_not_member"),
        ("anchor_class", "anchor_class_mismatch"),
        ("anchor_basis", "invalid_value"),
        ("anchor_source", "anchor_source_not_allowed"),
        ("identification_scheme", "invalid_value"),
        ("parent_kind", "kind_not_member"),
        ("evidence", "invalid_value"),
    ):
        reject(lambda document: document["graph"]["resources"][2].update({member: "other"}), error)
    reject(lambda document: document["field_rules"][0].update(target="storage.pack.power"), "field_rules")
    reject(lambda document: document["graph"]["resources"][0].update(kind="resource.not_a_catalog_kind"), "kind_not_member")
    reject(lambda document: document.update(plane="physical"), "plane_membership_stated")
    reject(lambda document: document["graph"]["resources"][0].update(planes=["physical"]), "plane_membership_stated")


def test_stated_pack_facts():
    """Each limit, capacity, count and direction is on the pack for each profile that states it.

    Every mapped row of the six elements is withheld alone. The LINK full capacity
    rows are refused by the LINK full capacity rule.
    """
    rows = mapped_rows(*gate.STATED_PACK_FACTS)
    for item in rows:
        profile, source = item[0], item[1]
        link_full = profile == "link" and source in gate.LINK_FULL_CAPACITY_SOURCES
        reject_inventory("link_full_capacity" if link_full else "stated_pack_fact", ROWS=withheld(profile, source))
    seen = {(item[0], item[4]) for item in rows}
    want = {(profile, element) for element, profiles in gate.STATED_PACK_FACTS.items() for profile in profiles}
    if seen != want:
        raise AssertionError("stated pack facts")
    # A fact that the profile does not state is refused too: the 0x63X capacity has no unit.
    reject_inventory("stated_pack_fact", ROWS=changed_rows(
        "pcs_parallel", "full_charge_capacity", native="Ah", element="storage.capacity.full_charge",
        disposition="mapped", reason=None,
    ))
    print(f"stated pack facts: all {len(rows)} withheld rows rejected")


def test_cumulative_charge_is_not_written():
    """No profile writes the cumulative charge, and a LINK full capacity is the full charge."""
    rows = mapped_rows("storage.capacity.full_charge", "storage.capacity.remaining")
    for item in rows:
        reject_inventory("cumulative_charge_written", ROWS=changed_rows(
            item[0], item[1], element="storage.capacity.charge",
        ))
    reject_inventory("cumulative_charge_written", ROWS=changed_rows(
        "monitor", "cumulative_charge", native="Ah", element="storage.capacity.charge",
        disposition="mapped", reason=None,
    ))
    for source in ("capacity", "full_charge_capacity"):
        field = row(gate.load(), "link", source)
        if field["element"] != "storage.capacity.full_charge" or field["emitted"] is not True:
            raise AssertionError(f"link {source} is not the full charge")
        reject_inventory("link_full_capacity", ROWS=changed_rows("link", source, element="storage.capacity.remaining"))
    print("cumulative charge: REJECTED")


def test_native_reasons():
    """A native row has a stated reason, and no element that the pack has is called absent or waiting."""
    reject_inventory("native_reason", ROWS=changed_rows("v1_04", "chemistry", reason="waits_for_the_pack"))
    for reason, element in gate.ABSENT_ELEMENTS.items():
        if not any(item[9] == reason for item in gate.ROWS):
            raise AssertionError(f"unused reason {reason}")
        catalog = copy.deepcopy(gate.catalog_document())
        added = copy.deepcopy(next(
            item for item in catalog["elements"] if item["ref"]["id"] == "storage.pack.voltage"
        ))
        added["ref"]["id"] = element
        catalog["elements"].append(added)
        try:
            gate.validate_contract(gate.load(), catalog)
        except ValueError as exc:
            if str(exc) != "element_exists":
                raise AssertionError(f"element_exists: {exc}") from exc
        else:
            raise AssertionError(f"element_exists accepted: {element}")
    for disposition in ("waiting", "missing"):
        saved = gate.ROWS
        gate.ROWS = changed_rows("v1_04", "chemistry", disposition=disposition)
        try:
            gate.document()
        except RuntimeError as exc:
            if str(exc) != "chemistry":
                raise AssertionError(f"{disposition}: {exc}") from exc
        else:
            raise AssertionError(f"{disposition} row accepted")
        finally:
            gate.ROWS = saved
    print("native reasons: REJECTED")


def test_units_and_symbols_follow_the_pack():
    """Each mapped element has the dimension, unit or symbols the gate states for it."""
    elements = sorted({item[4] for item in gate.ROWS if item[4] is not None})
    for element in elements:
        if element in gate.ELEMENT_UNITS:
            units = {**gate.ELEMENT_UNITS, element: "unit.watt"}
            reject_inventory("element_unit", ELEMENT_UNITS=units)
        else:
            symbols = {**gate.ELEMENT_SYMBOLS, element: {"charging"}}
            reject_inventory("element_symbol", ELEMENT_SYMBOLS=symbols)
        catalog = copy.deepcopy(gate.catalog_document())
        fact = next(item for item in catalog["elements"] if item["ref"]["id"] == element)
        fact["attributes"]["subject"]["dimension"]["id"] = "storage.dimension.module"
        try:
            gate.check_units(gate.load(), gate.graph_rules.Index(catalog))
        except ValueError as exc:
            if str(exc) != "element_dimension":
                raise
        else:
            raise AssertionError(f"element_dimension accepted: {element}")
    print(f"storage pack fields: all {len(elements)} elements checked")


def test_standby_states_no_direction():
    """Standby and static publish no charge direction, even with a pack symbol."""
    for source, code in (("operating_state", "1"), ("work_mode", "0")):
        crosswalks = copy.deepcopy(gate.CROSSWALKS)
        crosswalks[source][1][code] = "idle"
        reject_inventory("standby_states_a_direction", CROSSWALKS=crosswalks)
        crosswalks = copy.deepcopy(gate.CROSSWALKS)
        crosswalks[source][1]["2"] = "resting"
        reject_inventory("element_symbol", CROSSWALKS=crosswalks)
    print("standby direction: REJECTED")


def test_cells():
    """A cell fact needs the frame's index, is a voltage extremum and has the pack as parent."""
    withheld_cells = {("monitor", source) for source in gate.CELL_SOURCES}
    withheld_cells |= {("pcs_parallel", source) for source in gate.CELL_SOURCES}
    for profile, source in gate.CELL_INDEX:
        field = row(gate.load(), profile, source)
        published = (profile, source) not in withheld_cells
        if field["emitted"] is not published or field["subject_kind"] != "resource.battery_cell":
            raise AssertionError(f"{profile} {source} is not a cell fact with its publication")
        reject_inventory("cell_extremum_withheld", ROWS=withheld(profile, source))
    unindexed = (
        ("link", "maximum_cell_voltage", "storage.cell.voltage_maximum"),
        ("pcs_standard", "location_maximum_cell_voltage", "storage.cell.voltage_maximum"),
        ("pcs_standard", "location_minimum_cell_voltage", "storage.cell.voltage_minimum"),
    )
    for profile, source, element in unindexed:
        reject_inventory("cell_without_index", ROWS=changed_rows(
            profile, source, element=element, disposition="mapped", reason=None,
        ))
    reject_inventory("cell_without_index", ROWS=changed_rows(
        "monitor", "maximum_cell_temperature", element="storage.temperature.cell",
        disposition="mapped", reason=None,
    ))
    for parent in ("resource.battery_module", "resource.battery"):
        graph = copy.deepcopy(gate.GRAPH)
        graph["resources"][2]["parent_kind"] = parent
        reject_inventory("cell_parent", GRAPH=graph)
    graph = copy.deepcopy(gate.GRAPH)
    del graph["resources"][2]
    reject_inventory("cell_parent", GRAPH=graph)
    if gate.profiles_without_index() != ["common", "pcs_gauge"]:
        raise AssertionError("profiles without a cell index")
    if gate.load()["cell_resource"]["profiles_without_index"] != ["common", "pcs_gauge"]:
        raise AssertionError("published profiles without a cell index")
    print("cell resources: REJECTED")


def changed_example(name, change):
    """The examples with one of them changed."""
    items = copy.deepcopy(gate.MEMBERSHIP_EXAMPLES)
    found = [item for item in items if item["id"] == name]
    if len(found) != 1:
        raise AssertionError(f"example {name}: {len(found)}")
    change(found[0])
    return items


def decide(name, change=lambda item: None, catalog=None):
    """The reason that the gate gives for one example after a change."""
    item = next(copy.deepcopy(entry) for entry in gate.MEMBERSHIP_EXAMPLES if entry["id"] == name)
    change(item)
    index = gate.graph_rules.Index(gate.catalog_document() if catalog is None else catalog)
    return gate.statement_reason(item["statement"], item["resources"], gate.load(), index)


def test_membership_relations():
    """The one stated edge is the configured one, and a fabricated edge is refused."""
    graph = gate.load()["graph"]
    stated = [(item["definition"], item["basis_class"], item["from_kind"], item["to_kind"]) for item in graph["relations"]]
    if stated != [("storage.relation.system_battery", "configuration", "resource.storage_system", "resource.battery")]:
        raise AssertionError(f"stated relations: {stated}")
    unstated = {item["definition"] for item in gate.load()["unstated_relations"]}
    pack_relations = {item["ref"]["id"] for item in gate.storage_relations(gate.catalog_document())}
    if unstated != pack_relations - {"storage.relation.system_battery"}:
        raise AssertionError("unstated relations")

    def edge(definition, basis, from_kind, to_kind):
        item = copy.deepcopy(gate.GRAPH["relations"][0])
        item.update(definition=definition, basis_class=basis, from_kind=from_kind, to_kind=to_kind)
        return item

    pack_ends = ("resource.battery", "resource.battery_pack")
    cases = (
        ("fabricated_edge", [edge(gate.BATTERY_PACK, "gate_rule", *pack_ends)]),
        ("basis_class_not_admitted", [edge(gate.BATTERY_PACK, "configuration", *pack_ends)]),
        ("fabricated_edge", [edge("relation.relays", "configuration", *pack_ends)]),
        ("relation_not_member", [edge("storage.relation.system_pack", "configuration", *pack_ends)]),
        ("endpoint_kind_mismatch", [edge(gate.SYSTEM_BATTERY, "configuration", "resource.storage_system",
                                         "resource.battery_pack")]),
        ("basis_class_not_admitted", [edge(gate.SYSTEM_BATTERY, "gate_rule", "resource.storage_system",
                                           "resource.battery")]),
    )
    for error, added in cases:
        changed = copy.deepcopy(gate.GRAPH)
        changed["relations"] = [item for item in changed["relations"]
                                if item["definition"] != added[0]["definition"]] + added
        reject_inventory(error, GRAPH=changed)
    empty = copy.deepcopy(gate.GRAPH)
    empty["relations"] = []
    unstated_by = {**gate.UNSTATED_BY, gate.SYSTEM_BATTERY: "configuration:none"}
    reject_inventory("no_relation_stated", GRAPH=empty, UNSTATED_BY=unstated_by)
    for kind in ("resource.storage_system", "resource.battery"):
        changed = copy.deepcopy(gate.GRAPH)
        changed["resources"] = [item for item in changed["resources"] if item["kind"] != kind]
        reject_inventory("dangling_endpoint", GRAPH=changed)
    for member, value in (("evidence", ["anchor_parent:system-a"]), ("absence_sides", ["to"])):
        reject(lambda document: document["graph"]["relations"][0].update({member: value}), "relations")
    for member in ("profile", "version", "rule_scope"):
        reject(lambda document: document["graph"]["relations"][0]["validity_scope"].update({member: "other"}),
               "relations")
    print("membership relations: REJECTED")


def test_membership_statement():
    """Only the explicit statement of the relation carries its edge; a declared label does not."""
    statement = "operator_configuration:explicit_system_battery_statement"
    label = "operator_configuration:slot_declared_by_the_operator"
    reason = "evidence_is_not_an_operator_statement"
    refused = (
        [label],
        [statement, label],
        ["operator_configuration:explicit_battery_pack_statement"],
        ["operator_configuration:"],
        [],
    )
    for evidence in refused:
        found = decide("one_system_and_one_battery", lambda item: item["statement"].update(evidence=evidence))
        if found != reason:
            raise AssertionError(f"{evidence}: {found}")
        reject_inventory("membership_example", MEMBERSHIP_EXAMPLES=changed_example(
            "one_system_and_one_battery", lambda item: item["statement"].update(evidence=evidence)))
        if evidence:
            changed = copy.deepcopy(gate.GRAPH)
            changed["relations"][0]["evidence"] = evidence
            reject_inventory(reason, GRAPH=changed)
    print("membership statement: REJECTED")


def test_membership_scopes():
    """Each profile and scope gives its own missing premise, and no basis gives a pack edge."""
    scopes = gate.load()["membership"]["scopes"]
    split = {(item["profile"], item["scope"]) for item in scopes}
    for profile in ("pcs_standard", "pcs_parallel", "link"):
        if not {(profile, "local"), (profile, "aggregate")} <= split:
            raise AssertionError(f"{profile} does not keep local and aggregate apart")
    for item in scopes:
        found = decide("packs_of_local_pcs_slots", lambda entry: entry["statement"].update(native_scope=item["id"]))
        if found != item["missing_premise"]:
            raise AssertionError(f"{item['id']}: {found}")
    if len({item["missing_premise"] for item in scopes}) != len(scopes):
        raise AssertionError("two scopes share a premise")
    for index, entry in enumerate(gate.MEMBERSHIP_SCOPES):
        others = gate.MEMBERSHIP_SCOPES[:index] + gate.MEMBERSHIP_SCOPES[index + 1:]
        reject_inventory("membership_premise", MEMBERSHIP_SCOPES=others + (entry[:3] + ("",),))
        reject_inventory("membership_scope", MEMBERSHIP_SCOPES=others)
        reject_inventory("membership_scope", MEMBERSHIP_SCOPES=gate.MEMBERSHIP_SCOPES + (entry,))
        for scope in {"local", "aggregate", "local_and_aggregate", "whole_profile", "other"} - {entry[1]}:
            changed = others + ((entry[0], scope, *entry[2:]),)
            reject_inventory("membership_scope", MEMBERSHIP_SCOPES=changed)
    for index, item in enumerate(scopes):
        for member in item:
            reject(lambda document: document["membership"]["scopes"][index].update({member: "other"}), "membership")
    print(f"membership scopes: all {len(scopes)} scopes checked")


def test_membership_examples():
    """Each example has the stated outcome, and each part of a statement decides one reason."""
    decided = {item["id"]: item["reason"] for item in gate.load()["membership"]["examples"]}
    if list(decided.values()).count(None) != 4:
        raise AssertionError("accepted examples")
    for name, reason in decided.items():
        if decide(name) != reason:
            raise AssertionError(f"{name}: {decide(name)}")
        other = "relation_not_member" if reason != "relation_not_member" else "endpoint_absent"
        reject_inventory("membership_example", MEMBERSHIP_EXAMPLES=changed_example(
            name, lambda item: item.update(outcome="unknown_not_absent", reason=other)))
        if reason is not None:
            reject_inventory("membership_example", MEMBERSHIP_EXAMPLES=changed_example(
                name, lambda item: item.update(outcome="stated", reason=None)))
    accepted = "one_system_and_one_battery"
    changes = (
        (lambda item: item["statement"].update(definition="storage.relation.other"), "relation_not_member"),
        (lambda item: item["statement"].update(basis_class="gate_rule"), "basis_class_not_admitted"),
        (lambda item: item["statement"].update(origin="native_observation"), "origin_disagrees_with_basis"),
        (lambda item: item["statement"].update(evidence=[]), "evidence_is_not_an_operator_statement"),
        (lambda item: item["statement"]["evidence"].append("anchor_parent:system-a"),
         "evidence_is_not_an_operator_statement"),
        (lambda item: item["statement"].update(withdrawn=True), "statement_withdrawn"),
        (lambda item: item["statement"].update(publisher="asset-b"), "system_homed_in_another_asset"),
        (lambda item: item["statement"]["from"].update(kind="resource.site"), "endpoint_kind_mismatch"),
        (lambda item: item["statement"]["to"].update(kind="resource.battery_pack"), "endpoint_kind_mismatch"),
        (lambda item: item["statement"]["from"].update(slot="other"), "endpoint_absent"),
        (lambda item: item["statement"]["to"].update(slot="other"), "endpoint_absent"),
        (lambda item: item["resources"].append(item["resources"][0]), "ambiguous_identity"),
        (lambda item: item["resources"].append(item["resources"][1]), "ambiguous_identity"),
        (lambda item: item["resources"][0].update(anchor_basis="native_slot"), "identity_not_supported"),
        (lambda item: item["resources"][1].update(anchor_basis="native_identity"), "identity_not_supported"),
        (lambda item: (item["resources"][0].update(home="asset-b"), item["statement"]["from"].update(home="asset-b")),
         "system_homed_in_another_asset"),
        (lambda item: item["resources"][0].update(home="asset-b"), "endpoint_absent"),
        (lambda item: item["resources"][1].update(home="asset-b"), "endpoint_absent"),
    )
    for change, reason in changes:
        if decide(accepted, change) != reason:
            raise AssertionError(f"{reason}: {decide(accepted, change)}")
    print(f"membership examples: all {len(decided)} examples and {len(changes)} changes checked")


def test_membership_names_the_home_asset():
    """An equal label in an asset that the statement does not name never takes the place of the endpoint."""
    accepted = "one_system_and_one_battery"
    for position, side in enumerate(("from", "to")):
        def add_twin(item):
            item["resources"].append({**item["resources"][position], "home": "asset-b"})

        def only_twin(item):
            add_twin(item)
            del item["resources"][position]

        if decide(accepted, add_twin) is not None:
            raise AssertionError(f"{side}: the named endpoint is not found beside its twin")
        if decide(accepted, only_twin) != "endpoint_absent":
            raise AssertionError(f"{side}: another asset's resource takes the place of the endpoint")
    examples = {item["id"]: item for item in gate.load()["membership"]["examples"]}
    named, other = examples["battery_homed_in_another_asset"], examples["equal_label_in_an_asset_not_named"]
    if named["resources"] != other["resources"] or (named["outcome"], other["outcome"]) != ("stated", "unknown_not_absent"):
        raise AssertionError("the named asset does not decide the edge")
    print("membership home asset: REJECTED")


def test_upstream_change():
    """The recorded catalog change is the missing basis, and the gate is refused once the catalog has it."""
    change = gate.load()["membership"]["upstream_change"]
    catalog = gate.catalog_document()
    entry = next(item for item in catalog["elements"] if item["ref"]["id"] == change["element"])
    if entry["attributes"][change["member"]] != change["current"]:
        raise AssertionError("the catalog does not have the recorded basis")
    entry["attributes"][change["member"]] = change["required"]
    name = "pack_membership_by_the_operator"
    if decide(name) != "basis_class_not_admitted":
        raise AssertionError("the missing basis is not the reason")
    if decide(name, catalog=catalog) != "relation_not_stated_by_this_gate":
        raise AssertionError("the catalog change alone gives an edge")
    original = gate.catalog_document
    reject_inventory("upstream_change", catalog_document=lambda: copy.deepcopy(catalog))
    if gate.catalog_document is not original:
        raise AssertionError("catalog_document not restored")
    for member in change:
        reject(lambda document: document["membership"]["upstream_change"].update({member: "other"}), "membership")
    print("upstream change: REJECTED")


def test_module_source():
    """A LINK pack or cell fact keeps the address of the module that sent it."""
    rows = [item for item in gate.ROWS if item[0] == "link" and item[7] == "mapped"]
    for item in rows:
        reject_inventory("module_source_dropped", ROWS=changed_rows("link", item[1], quals=""))
        reject_inventory("module_source_dropped", ROWS=changed_rows("link", item[1], quals="slot:other"))
    print(f"module source: all {len(rows)} link rows checked")


def test_second_source_is_stated():
    """Where a profile states a pack value twice, the gate names the source that supplies it."""
    for index, entry in enumerate(gate.PRECEDENCE):
        profile, element, supplier, ranked, native = entry
        others = gate.PRECEDENCE[:index] + gate.PRECEDENCE[index + 1:]
        reject_inventory("second_source_unstated", PRECEDENCE=others)
        for changed in (
            (profile, element, "remaining_capacity", ranked, native),
            (profile, element, supplier, ("remaining_capacity",), native),
            ("monitor", element, supplier, ranked, native),
            (profile, "storage.state.soh", supplier, ranked, native),
        ):
            reject_inventory("second_source_unstated", PRECEDENCE=others + (changed,))
    reject_inventory("second_source_unstated", ROWS=changed_rows(
        "pcs_gauge", "full_charge_capacity_estimate", element="storage.capacity.full_charge",
        disposition="mapped", reason=None,
    ))
    print("second sources: REJECTED")


def test_publication_is_stated():
    """Every mapped row says whether the driver publishes it, and each unpublished row has its reason."""
    document = gate.load()
    unpublished = gate.unpublished_sources()
    for profile in document["profiles"]:
        for field in profile["fields"]:
            key = (profile["id"], field["source"])
            want = field["disposition"] == "mapped" and key not in unpublished
            if field["emitted"] is not want:
                raise AssertionError(f"{key} emitted")
            if field["disposition"] == "mapped":
                reject(set_member(*key, "emitted", not want), "emitted")
    for index, item in enumerate(document["unpublished"]):
        if item["reason"] not in gate.UNPUBLISHED_REASONS:
            raise AssertionError(f"unpublished reason {item['reason']}")
        for member in ("profile", "reason", "sources"):
            reject(lambda changed: changed["unpublished"][index].update({member: "other"}), "unpublished")
    reject(lambda changed: changed["unpublished"].pop(), "unpublished")
    totals = [sum(field["emitted"] for field in profile["fields"]) for profile in document["profiles"]]
    if totals != [12, 13, 6, 9, 5, 0, 2, 11, 8]:
        raise AssertionError(f"published totals {totals}")
    print("publication statements: PASS")


V104_MUTATIONS = (
    (("profile",), "pcs_standard"),
    (("dimension",), "storage.dimension.interface"),
    (("retain_native",), False),
    (("retain_native",), 1),
    (("pack_power", "target"), "storage.pack.current"),
    (("pack_power", "frame"), "0x311"),
    (("pack_power", "inputs", 0), "output_port_voltage"),
    (("pack_power", "inputs", 1), "discharge_current_limit"),
    (("pack_power", "input_scope"), "latest_available"),
    (("pack_power", "missing_input"), "substitute_zero"),
    (("pack_power", "operation"), "add"),
    (("pack_power", "unit"), "unit.ampere"),
    (("pack_power", "sign"), "charge_positive"),
    (("pack_power", "quality"), None),
    (("pack_power", "origin"), "native_observation"),
    (("pack_power", "evidence"), "one_input"),
    (("operating", "target"), "storage.status.protection"),
    (("operating", "frame"), "0x312"),
    (("operating", "source"), "system_state"),
    (("operating", "mask"), "0x000F"),
    (("operating", "mapping_basis"), "inferred"),
    (("operating", "symbols", "0"), "storage.status.operating.standby"),
    (("operating", "symbols", "1"), "storage.status.operating.active"),
    (("operating", "symbols", "2"), None),
    (("operating", "symbols", "3"), None),
    (("conditions", "frame"), "0x313"),
    (("conditions", "named_bits_order"), "0_to_7"),
    (("conditions", "set_when"), "any_bit_set"),
    (("conditions", "clear_when"), "admitted_or_missing_frame"),
    (("conditions", "clear_scope"), "until_next_frame"),
    (("conditions", "protection", "target"), "storage.status.alarm"),
    (("conditions", "protection", "set"), "storage.status.protection.clear"),
    (("conditions", "protection", "clear"), "storage.status.protection.active"),
    (("conditions", "protection", "named_bits_by_byte", "0", 0), None),
    (("conditions", "protection", "named_bits_by_byte", "1", 7), "other protection"),
    (("conditions", "warning", "target"), "storage.status.alarm"),
    (("conditions", "warning", "set"), "storage.status.warning.clear"),
    (("conditions", "warning", "clear"), "storage.status.warning.present"),
    (("conditions", "warning", "named_bits_by_byte", "2", 2), "other warning"),
    (("conditions", "warning", "named_bits_by_byte", "3", 7), None),
    (("fault_lists", "frame"), "0x313"),
    (("fault_lists", "no_member_bit_set"), "no_value"),
    (("fault_lists", "faults", "target"), "storage.status.alarm"),
    (("fault_lists", "faults", "member_masks", "unspecified"), "0xffff"),
    (("fault_lists", "charge_faults", "member_masks", "battery_too_cold"), "0x0020"),
)
V108_MUTATIONS = (
    (("profile",), "v1_04"),
    (("conditions", "frames"), ["0x312"]),
    (("conditions", "set_when"), "any_bit_set"),
    (("conditions", "clear_when"), "all_named_bits_clear_in_admitted_frame"),
    (("conditions", "held_when"), "never"),
    (("conditions", "no_value_when"), "never"),
    (("conditions", "age_bound"), "one_second"),
    (("conditions", "protection", "named_bits_by_frame_byte", "0x312", "1", 7), None),
    (("conditions", "protection", "named_bits_by_frame_byte", "0x323", "6", 0), "other protection"),
    (("conditions", "warning", "named_bits_by_frame_byte", "0x323", "7", 7), None),
)


def test_qualified_observations():
    """Refuse drift in frame selection, signed derivation, status and fault rules of both profiles."""
    def replace(document, entry, path, value):
        parent = document["qualified_observations"][entry]
        for key in path[:-1]:
            parent = parent[key]
        parent[path[-1]] = value

    for entry, mutations in enumerate((V104_MUTATIONS, V108_MUTATIONS)):
        for path, value in mutations:
            reject(lambda document: replace(document, entry, path, value), "qualified_observations")
    reject(lambda document: document["qualified_observations"].pop(), "qualified_observations")
    print("qualified observations: all record mutations rejected")


def test_qualified_native_evidence():
    """The qualified frames cite the native contract page and revision of their profile."""
    for entry, revision in enumerate(("V1.04 Rev_04", "V1.08")):
        evidence = gate.load()["qualified_observations"][entry].get("native_evidence")
        assert evidence is not None, "qualified observations lack native evidence"
        assert evidence["revision"] == revision
        reject(lambda document: document["qualified_observations"][entry].pop("native_evidence"),
               "qualified_observations")
        for key in ("contract", "revision"):
            reject(lambda document: document["qualified_observations"][entry]["native_evidence"].update({key: ""}),
                   "qualified_observations")


def test_qualified_symbol_losses():
    """Each status crosswalk declares loss and cannot claim symbol-only recovery."""
    for entry in (0, 1):
        for path in (("operating",), ("conditions", "protection"), ("conditions", "warning")):
            def crosswalk(document):
                rule = document["qualified_observations"][entry]
                for key in path:
                    rule = rule[key]
                return rule

            losses = crosswalk(gate.load()).get("loss")
            assert losses and losses[0]["kind"] == "symbol", f"{path} lacks symbol loss"
            assert losses[0]["reversible"] is False
            reject(lambda document: crosswalk(document).pop("loss"), "qualified_observations")
            for key, value in (("kind", "unit"), ("reversible", True), ("reversible", 0), ("description", "")):
                reject(lambda document: crosswalk(document)["loss"][0].update({key: value}), "qualified_observations")


def test_qualified_observation_catalog_target():
    """The signed product must still target a pack quantity in the live catalog."""
    document = gate.load()
    for path, value in (
        (("value_kind",), "symbol"),
        (("subject", "kind"), "resource.storage_interface"),
        (("subject", "dimension", "id"), "storage.dimension.interface"),
    ):
        catalog = gate.catalog_document()
        fact = next(item for item in catalog["elements"] if item["ref"]["id"] == "storage.pack.power")
        parent = fact["attributes"]
        for key in path[:-1]:
            parent = parent[key]
        parent[path[-1]] = value
        try:
            gate.validate_contract(document, catalog)
        except ValueError as exc:
            if str(exc) != "qualified_observation_target":
                raise
        else:
            raise AssertionError(f"catalog target drift accepted at {path}")
    print("qualified observation catalog target drift: REJECTED")


PARENTLESS = (
    "Pack, `resource.battery_pack` | equipment | `operator_slot` | `operator_label` | none listed | none |",
    "System, `resource.storage_system` | function | `operator_slot` | `operator_label` | none listed | none |",
    "Battery, `resource.battery` | equipment | `operator_slot` | `operator_label` | none listed | none |",
)


def test_page_rows_follow_record():
    """Refuse drift in the page's native citations, fields or named bits."""
    original = gate.DOC.read_text(encoding="utf-8")
    contracts = [entry["native_evidence"]["contract"] for entry in gate.load()["qualified_observations"]]
    drifts = (
        *((contract, "https://example.invalid/native-contract") for contract in contracts),
        ("| `percent_over_100` | `mapped` | yes | Hypothesis |",
         "| `percent_over_100` | `not_admitted` | yes | Hypothesis |"),
        ("| `percent_over_100` | `mapped` | yes | Hypothesis |",
         "| `percent_over_100` | `mapped` | no | Hypothesis |"),
        ("| `pcs_gauge` | `no_binding_for_this_source` |", "| `pcs_gauge` | `no_cell_resource_configured` |"),
        ("| `driver_does_not_evaluate_this_frame` | A row table", "| `driver_does_not_evaluate_this_frame` | A table"),
        ("| `pack_voltage` | `0x313` | `storage.pack.voltage` |", "| `pack_voltage` | `0x313` | `storage.pack.current` |"),
        ("| `minimum_cell_voltage` | `0x1806` | `storage.cell.voltage_minimum` | `cell` | slot=module_source | `millivolt_to_volt` |",
         "| `minimum_cell_voltage` | `0x1806` | `storage.cell.voltage_minimum` | `cell` | slot=module_source | `identity` |"),
        ("| `v1_04` | `maximum_cell_voltage` | `0x319` | B5 |", "| `v1_04` | `maximum_cell_voltage` | `0x319` | B6 |"),
        ("| `storage.capacity.full_charge` | `capacity` | `full_charge_capacity` |",
         "| `storage.capacity.full_charge` | `full_charge_capacity` | `capacity` |"),
        ("| `storage.status.charge_direction` | `v1_04`, `v1_08`, `monitor` |",
         "| `storage.status.charge_direction` | `v1_04`, `monitor` |"),
        ("| `storage.limit.charge_current` | `resource.battery_pack` | `pack_terminals` |",
         "| `storage.limit.charge_current` | `resource.storage_interface` | `pack_terminals` |"),
        ("| `no_charge_voltage_limit_element` | The storage pack has no", "| `no_charge_voltage_limit_element` | The pack has no"),
        ("| `link` | `aggregate` | `no_pack` |", "| `link` | `aggregate` | `serial_of_one_module_source` |"),
        ("| `parent_anchor_alone` | `storage.relation.system_battery` | `configuration` | `unknown_not_absent` |",
         "| `parent_anchor_alone` | `storage.relation.system_battery` | `configuration` | `stated` |"),
        ("| `ambiguous_identity` | Two resources", "| `ambiguous_identity` | Three resources"),
        ("| Battery, `resource.battery` | equipment | `operator_slot` |", "| Battery, `resource.battery` | equipment | `native_slot` |"),
        *((f"| {row}", f"| {row[:-len('none |')]}`resource.storage_system` |") for row in PARENTLESS),
        *((f"| {row}", f"| {row}\n| {row[:-len('none |')]}`resource.storage_system` |") for row in PARENTLESS),
        ("| none listed | `resource.battery_pack` |", "| none listed | none |"),
        ("| none listed | none |", "| `serial` | none |"),
        (gate.MEMBERSHIP_CONTRACT, "https://example.invalid/membership"),
        ("| Warning | 2 | discharge over-current, charge over-current, reserved,",
         "| Warning | 2 | discharge over-current, reserved, charge over-current,"),
        ("| Protection | 0x323 byte 6 |", "| Protection | 0x323 byte 5 |"),
    )
    with tempfile.TemporaryDirectory() as scratch:
        for before, after in drifts:
            if before not in original:
                raise AssertionError(f"page fixture row missing: {before}")
            page = Path(scratch) / "page.md"
            page.write_text(original.replace(before, after, 1), encoding="utf-8")
            saved = gate.DOC
            gate.DOC = page
            try:
                gate.check_page(gate.load())
            except ValueError as exc:
                if "page" not in str(exc):
                    raise AssertionError(f"page: {exc}") from exc
            else:
                raise AssertionError(f"page drift accepted: {after}")
            finally:
                gate.DOC = saved
    print("page drift: REJECTED")


def test_page_statements():
    """The page says which profiles publish no cell and calls nothing waiting."""
    original = gate.DOC.read_text(encoding="utf-8")
    cases = (
        (original.replace("publish no cell: `common`, `pcs_gauge`.", "publish no cell: `common`."), "page_cell_index"),
        (original + "\nThe limit waits for an element.\n", "page_waiting"),
        (original + "\nA waiting row.\n", "page_waiting"),
    )
    with tempfile.TemporaryDirectory() as scratch:
        for text, error in cases:
            if text == original:
                raise AssertionError(f"{error}: page fixture unchanged")
            page = Path(scratch) / "page.md"
            page.write_text(text, encoding="utf-8")
            saved = gate.DOC
            gate.DOC = page
            try:
                gate.check_page(gate.load())
            except ValueError as exc:
                if str(exc) != error:
                    raise AssertionError(f"{error}: {exc}") from exc
            else:
                raise AssertionError(f"{error} accepted")
            finally:
                gate.DOC = saved
    print("page statements: REJECTED")


def main():
    test_missing_and_malformed()
    test_positive()
    test_header_and_identity()
    test_profile_and_field_members()
    test_conversions_and_blocks()
    test_stated_pack_facts()
    test_cumulative_charge_is_not_written()
    test_native_reasons()
    test_units_and_symbols_follow_the_pack()
    test_standby_states_no_direction()
    test_cells()
    test_membership_relations()
    test_membership_statement()
    test_membership_scopes()
    test_membership_examples()
    test_membership_names_the_home_asset()
    test_upstream_change()
    test_module_source()
    test_second_source_is_stated()
    test_publication_is_stated()
    test_qualified_observations()
    test_qualified_native_evidence()
    test_qualified_symbol_losses()
    test_qualified_observation_catalog_target()
    test_page_rows_follow_record()
    test_page_statements()
    print("can storage mapping mutations: PASS")


if __name__ == "__main__":
    main()
