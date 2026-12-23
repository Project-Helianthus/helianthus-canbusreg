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

// V104PublicationBindings lists the definitions the publication acquisition
// must resolve, including the separate pack power product. The source states no
// direction for the pack current, so EvaluateV104Publication marks the current
// and the power as direction unstated.
func V104PublicationBindings() []roweval.BindingRow {
	table, power := v104PublicationRows()
	return append(table.Bindings, power)
}

func v104PublicationRows() (roweval.Table[Selector], roweval.BindingRow) {
	table := V104Table()
	operating := packRead("operating_state", "CAN 0x311", "storage.status.operating", "storage.status.operating", 1, "")
	operating.Read.ToRegistry = roweval.Convert{Symbols: map[string]string{
		"1": "storage.status.operating.standby",
		"2": "storage.status.operating.active",
		"3": "storage.status.operating.active",
	}}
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

	power := packRead("pack_voltage", "CAN 0x313", "storage.pack.power", "unit.watt", 1, "")
	power.Read.ToRegistry = roweval.Convert{}
	power.Read.Product = &[2]roweval.ProductOperand{
		{Fact: storageRef("storage.pack.voltage"), Unit: "unit.volt"},
		{Fact: storageRef("storage.pack.current"), Unit: "unit.ampere"},
	}
	table.Bindings = append(table.Bindings, operating, protection, warning, faults, chargeFaults)
	return table, power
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
		symbol := semreg.Symbol{Namespace: fact, Token: string(fact) + "." + token, Known: true}
		return roweval.DerivedValue{Value: semreg.Value{Kind: semreg.ValueSymbol, Symbol: &symbol}}, ""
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

// evaluateFaultLists adds the fault lists of an admitted 0x312 frame. A native
// row takes one binding, so each list reads its own copy of the protection row;
// the copy adds a candidate and no native value.
func evaluateFaultLists(table roweval.Table[Selector], frame canbus.Frame, a roweval.Acquired[Selector], rows map[string]roweval.Evaluation) error {
	index := slices.IndexFunc(table.Native, func(row roweval.NativeRow[Selector]) bool { return row.ID == Profile+".protection_flags" })
	source := table.Native[index]
	a.Coordinates = withoutEmptySlots(a.Coordinates)
	for _, name := range v104FaultLists {
		row := source
		row.ID = Profile + "." + name
		list := table
		list.Native = []roweval.NativeRow[Selector]{row}
		ev, err := evaluateRow(withPolicy(list, a.Template.FreshnessPolicy.PolicyID), frame, row, a)
		if err != nil {
			return err
		}
		if ev.Candidate != nil {
			ev.Native = nil
			rows[row.ID] = ev
		}
	}
	return nil
}

// EvaluateV104Publication evaluates the native and directly bound rows first.
// The product can only use the two candidates from this acquisition.
func EvaluateV104Publication(frame canbus.Frame, a roweval.Acquired[Selector]) (map[string]roweval.Evaluation, error) {
	table, product := v104PublicationRows()
	rows, reason, err := EvaluateFrame(table, frame, a)
	if err != nil || reason != "" {
		return rows, err
	}
	switch frame.ID().Value() {
	case 0x312:
		return rows, evaluateFaultLists(table, frame, a, rows)
	case 0x313:
	default:
		return rows, nil
	}
	voltage := rows[product.NativeID].Candidate
	current := rows[Profile+".pack_current"].Candidate
	if voltage == nil || current == nil {
		return rows, nil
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
	index := slices.IndexFunc(table.Native, func(row roweval.NativeRow[Selector]) bool { return row.ID == product.NativeID })
	row := table.Native[index]
	row.ID = Profile + ".pack_power"
	product.NativeID = row.ID
	table.Native = []roweval.NativeRow[Selector]{row}
	table.Bindings = []roweval.BindingRow{product}
	ev, err := evaluateRow(withPolicy(table, a.Template.FreshnessPolicy.PolicyID), frame, row, a)
	if ev.Candidate != nil {
		ev.Native = nil
		rows[row.ID] = ev
	}
	return rows, err
}
