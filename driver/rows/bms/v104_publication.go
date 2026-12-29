package bms

import (
	"slices"

	"github.com/Project-Helianthus/helianthus-canbus"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/roweval"
)

// faultMember is one member of a fault list and the bits of protection_flags
// that report it. The word is big-endian, so protection byte 0 is its high byte.
type faultMember struct {
	token string
	mask  uint64
}

// The members of the two lists, in token order. A list therefore is sorted and
// names a fault once, however many of its bits are set. Bits 0 and 1 of
// protection byte 1 have no meaning in V1.04 and are in no mask.
var (
	v104Faults = []faultMember{
		{"over_temperature", 0x00c0},
		{"under_temperature", 0x0030},
		{"unspecified", 0xff0c},
	}
	v104ChargeFaults = []faultMember{
		{"battery_over_voltage", 0x1400},
		{"battery_too_cold", 0x0010},
		{"battery_too_hot", 0x0040},
		{"battery_under_voltage", 0x0a00},
		{"unspecified", 0x4000},
	}
)

// v104FaultLists names the publication rows of the two fault lists. Each reads
// the protection word, as storage.status.protection does.
var v104FaultLists = []string{"faults", "charge_faults"}

// noValue is the reason of a publication row whose admitted frame states no
// value for its element, so a value the row published earlier no longer holds.
const noValue roweval.Reason = "no_value"

// Unstated returns the identities of the candidates that the evaluated rows of
// one frame leave without a value: an operating status or a charge direction in
// a state that has none, and a V1.08 condition that no received frame supports.
// template is the candidate identity of the acquisition that evaluated the rows.
func Unstated(template semreg.CandidateID, rows map[string]roweval.Evaluation) []semreg.CandidateID {
	var out []semreg.CandidateID
	for id, ev := range rows {
		if ev.Reason == noValue {
			out = append(out, rowCandidateID(template, id))
		}
	}
	slices.Sort(out)
	return out
}

// V104PublicationBindings lists the definitions the publication acquisition
// must resolve, including the separate pack power product. The source states no
// direction for the pack current, so EvaluateV104Publication marks the current
// and the power as direction unstated.
func V104PublicationBindings() []roweval.BindingRow {
	table, power := v104PublicationRows()
	return append(table.Bindings, power)
}

// operatingBinding maps the operating state of 0x311 to the operating status.
// Soft start has no operating symbol, so it ends an earlier status.
func operatingBinding(profile string) roweval.BindingRow {
	operating := packReadIn(profile, "operating_state", "CAN 0x311", "storage.status.operating", "storage.status.operating", 1, "")
	operating.Read.ToRegistry = roweval.Convert{Symbols: map[string]string{
		"1": "storage.status.operating.standby",
		"2": "storage.status.operating.active",
		"3": "storage.status.operating.active",
	}}
	return operating
}

// chargeDirectionBinding maps the operating state of 0x311 to the charge
// direction: soft start, charging and discharging. Standby states none.
func chargeDirectionBinding(profile string) roweval.BindingRow {
	direction := packReadIn(profile, "charge_direction", "CAN 0x311", "storage.status.charge_direction", "storage.status.charge_direction", 1, "")
	direction.Read.ToRegistry = roweval.Convert{Symbols: map[string]string{
		"0": "starting",
		"2": "charging",
		"3": "discharging",
	}}
	return direction
}

// powerBinding is the pack power of one 0x313 frame, the product of its voltage
// and current. It is keyed to the pack voltage row until addPackPower gives it a
// row of its own.
func powerBinding(profile string) roweval.BindingRow {
	power := packReadIn(profile, "pack_voltage", "CAN 0x313", "storage.pack.power", "unit.watt", 1, "")
	power.Read.ToRegistry = roweval.Convert{}
	power.Read.Product = &[2]roweval.ProductOperand{
		{Fact: storageRef("storage.pack.voltage"), Unit: "unit.volt"},
		{Fact: storageRef("storage.pack.current"), Unit: "unit.ampere"},
	}
	return power
}

func v104PublicationRows() (roweval.Table[Selector], roweval.BindingRow) {
	table := V104Table()
	protection := packRead("protection_flags", "CAN 0x312", "storage.status.protection", "storage.status.protection", 1, "")
	warning := packRead("warning_flags", "CAN 0x312", "storage.status.warning", "storage.status.warning", 1, "")
	protection.Read.ToRegistry = roweval.Convert{Hook: "protection-disposition"}
	warning.Read.ToRegistry = roweval.Convert{Hook: "warning-disposition"}
	table.Hooks["protection-disposition"] = conditionDisposition(0xfffc, "storage.status.protection", "active")
	table.Hooks["warning-disposition"] = conditionDisposition(0xdef7, "storage.status.warning", "present")
	faults := packRead("faults", "CAN 0x312", "storage.status.faults", "storage.status.faults", 1, "")
	chargeFaults := packRead("charge_faults", "CAN 0x312", "storage.status.charge_faults", "storage.status.charge_faults", 1, "")
	faults.Read.ToRegistry = roweval.Convert{Hook: "faults"}
	chargeFaults.Read.ToRegistry = roweval.Convert{Hook: "charge-faults"}
	table.Hooks["faults"] = faultList(v104Faults, "storage.status.faults")
	table.Hooks["charge-faults"] = faultList(v104ChargeFaults, "storage.status.charge_faults")

	table.Bindings = append(table.Bindings, operatingBinding(Profile), chargeDirectionBinding(Profile), protection, warning, faults, chargeFaults)
	return table, powerBinding(Profile)
}

func conditionSymbol(fact semreg.DefinitionID, token string) roweval.DerivedValue {
	symbol := semreg.Symbol{Namespace: fact, Token: string(fact) + "." + token, Known: true}
	return roweval.DerivedValue{Value: semreg.Value{Kind: semreg.ValueSymbol, Symbol: &symbol}}
}

func conditionDisposition(mask uint16, fact semreg.DefinitionID, present string) roweval.RowHook {
	return func(_ roweval.DetachedInputs, _ roweval.RowID, _ roweval.Direction, value roweval.TypedValue) (roweval.DerivedValue, roweval.Reason) {
		raw, ok := decimalRat(value.Quantity.Number)
		if !ok || !raw.IsInt() || !raw.Num().IsUint64() {
			return roweval.DerivedValue{}, roweval.ReasonConversion
		}
		token := "clear"
		if raw.Num().Uint64()&uint64(mask) != 0 {
			token = present
		}
		return conditionSymbol(fact, token), ""
	}
}

// faultList gives the members whose bits are set in the protection word. A word
// with none of them gives the empty set, which clears an earlier fault.
func faultList(members []faultMember, fact semreg.DefinitionID) roweval.RowHook {
	return func(_ roweval.DetachedInputs, _ roweval.RowID, _ roweval.Direction, value roweval.TypedValue) (roweval.DerivedValue, roweval.Reason) {
		raw, ok := decimalRat(value.Quantity.Number)
		if !ok || !raw.IsInt() || !raw.Num().IsUint64() {
			return roweval.DerivedValue{}, roweval.ReasonConversion
		}
		symbols := []semreg.Symbol{}
		for _, member := range members {
			if raw.Num().Uint64()&member.mask != 0 {
				symbols = append(symbols, semreg.Symbol{Namespace: fact, Token: member.token, Known: true})
			}
		}
		return roweval.DerivedValue{Value: semreg.Value{Kind: semreg.ValueSymbols, Symbols: symbols}}, ""
	}
}

// evaluateCopy evaluates the binding of the row called name over source. A
// native row takes one binding, so a further element of a field reads its own
// copy of the row; the copy adds no native value.
func evaluateCopy(table roweval.Table[Selector], source roweval.NativeRow[Selector], id string, frame canbus.Frame, a roweval.Acquired[Selector]) (roweval.Evaluation, error) {
	row := source
	row.ID = id
	table.Native = []roweval.NativeRow[Selector]{row}
	a.Coordinates = withoutEmptySlots(a.Coordinates)
	ev, err := evaluateRow(withPolicy(table, a.Template.FreshnessPolicy.PolicyID), frame, row, a)
	ev.Native = nil
	return ev, err
}

// nativeRowNamed is the native row of the table with the identifier. The caller
// names a row the table declares.
func nativeRowNamed(table roweval.Table[Selector], id string) roweval.NativeRow[Selector] {
	return table.Native[slices.IndexFunc(table.Native, func(row roweval.NativeRow[Selector]) bool { return row.ID == id })]
}

// addChargeDirection adds the charge direction of an admitted 0x311 frame. A
// state with no direction, or with no operating status, is recorded as such,
// with no candidate.
func addChargeDirection(table roweval.Table[Selector], profile string, frame canbus.Frame, a roweval.Acquired[Selector], rows map[string]roweval.Evaluation) error {
	id := profile + ".charge_direction"
	ev, err := evaluateCopy(table, nativeRowNamed(table, profile+".operating_state"), id, frame, a)
	if err != nil {
		return err
	}
	rows[id] = ev
	for _, id := range []string{id, profile + ".operating_state"} {
		if ev := rows[id]; ev.Reason == roweval.ReasonConversion {
			ev.Reason = noValue
			rows[id] = ev
		}
	}
	return nil
}

// addPackPower adds the pack power of an admitted 0x313 frame. The product can
// only use the two candidates from this acquisition.
func addPackPower(table roweval.Table[Selector], profile string, product roweval.BindingRow, frame canbus.Frame, a roweval.Acquired[Selector], rows map[string]roweval.Evaluation) error {
	voltage := rows[product.NativeID].Candidate
	current := rows[profile+".pack_current"].Candidate
	if voltage == nil || current == nil {
		return nil
	}

	a.ProductInputs = [2]*semreg.FactCandidate{voltage, current}
	a.Template.Quality.Assertion = semreg.AssertionInferred
	a.Template.Origin = semreg.OriginRef{
		OriginID: a.Template.Origin.OriginID + ".pack_power",
		Kind:     semreg.OriginDerived, Evidence: a.Template.Origin.Evidence,
	}
	a.Template.BindingID, a.Template.SourceEpochID, a.Template.DriverGeneration = nil, nil, nil
	a.Template.Derivation = &semreg.Derivation{
		Algorithm: "algorithm.can.growatt.pack_power", Version: "1.0.0", Evidence: []semreg.EvidenceRef{},
	}
	source := nativeRowNamed(table, product.NativeID)
	id := profile + ".pack_power"
	product.NativeID = id
	table.Bindings = []roweval.BindingRow{product}
	ev, err := evaluateCopy(table, source, id, frame, a)
	if ev.Candidate != nil {
		rows[id] = ev
	}
	return err
}

// EvaluateV104Publication evaluates the native and directly bound rows first,
// then the rows that read a field a second time and the pack power.
func EvaluateV104Publication(frame canbus.Frame, a roweval.Acquired[Selector]) (map[string]roweval.Evaluation, error) {
	table, product := v104PublicationRows()
	rows, reason, err := EvaluateFrame(table, frame, a)
	if err != nil || reason != "" {
		return rows, err
	}
	switch frame.ID().Value() {
	case 0x311:
		return rows, addChargeDirection(table, Profile, frame, a, rows)
	case 0x312:
		source := nativeRowNamed(table, Profile+".protection_flags")
		for _, name := range v104FaultLists {
			ev, err := evaluateCopy(table, source, Profile+"."+name, frame, a)
			if err != nil {
				return nil, err
			}
			if ev.Candidate != nil {
				rows[Profile+"."+name] = ev
			}
		}
	case 0x313:
		return rows, addPackPower(table, Profile, product, frame, a, rows)
	}
	return rows, nil
}
