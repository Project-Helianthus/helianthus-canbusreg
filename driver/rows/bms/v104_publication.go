package bms

import (
	"slices"

	"github.com/Project-Helianthus/helianthus-canbus"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/roweval"
)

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

	power := packRead("pack_voltage", "CAN 0x313", "storage.pack.power", "unit.watt", 1, "")
	power.Read.ToRegistry = roweval.Convert{}
	power.Read.Product = &[2]roweval.ProductOperand{
		{Fact: storageRef("storage.pack.voltage"), Unit: "unit.volt"},
		{Fact: storageRef("storage.pack.current"), Unit: "unit.ampere"},
	}
	table.Bindings = append(table.Bindings, operating, protection, warning)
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

// EvaluateV104Publication evaluates the native and directly bound rows first.
// The product can only use the two candidates from this acquisition.
func EvaluateV104Publication(frame canbus.Frame, a roweval.Acquired[Selector]) (map[string]roweval.Evaluation, error) {
	table, product := v104PublicationRows()
	rows, reason, err := EvaluateFrame(table, frame, a)
	if err != nil || reason != "" || frame.ID().Value() != 0x313 {
		return rows, err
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
