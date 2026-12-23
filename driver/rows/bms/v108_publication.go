package bms

import (
	"slices"
	"strings"

	"github.com/Project-Helianthus/helianthus-canbus"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/roweval"
)

// The V1.08 page names protection and warning bits in two frames: bytes 0 to 3
// of 0x312 and bytes 4 to 7 of 0x323. The value of a condition therefore takes
// the latest admitted frame of each:
//
//   - a set documented bit in the frame at hand gives active or present;
//   - no set bit in it and none in the latest other frame gives clear;
//   - no set bit in it and a set bit in the latest other frame gives no new
//     value, so the earlier one stands;
//   - no set bit in it and no other frame yet gives no value.

// heldElsewhere is the reason of a condition frame with no set bit while the
// latest other frame has one.
const heldElsewhere roweval.Reason = "set_in_other_frame"

// conditionHalf is what the latest admitted frame of one identifier states about
// one condition.
type conditionHalf struct {
	seen, set bool
	evidence  []semreg.EvidenceRef
}

// V108Conditions holds, for one battery, what the latest admitted 0x312 and
// 0x323 frames state about protection and warning. The zero value has seen no
// frame.
type V108Conditions struct {
	protection, warning [2]conditionHalf
}

// v108Condition is one condition: its row name, its element, the symbol of a set
// bit and, per frame, the documented bits of the value its row reads. The 0x312
// rows read a big-endian word; the 0x323 rows read bytes 4 to 7 with byte 4
// lowest.
type v108Condition struct {
	row          string
	fact         semreg.DefinitionID
	present      string
	mask         [2]uint64
	latestByHalf func(*V108Conditions) *[2]conditionHalf
}

var v108Conditions = []v108Condition{
	{row: "protection_flags", fact: "storage.status.protection", present: "active", mask: [2]uint64{0xffff, 0x000fffff},
		latestByHalf: func(c *V108Conditions) *[2]conditionHalf { return &c.protection }},
	{row: "warning_flags", fact: "storage.status.warning", present: "present", mask: [2]uint64{0xdef7, 0x0f000000},
		latestByHalf: func(c *V108Conditions) *[2]conditionHalf { return &c.warning }},
}

func (c v108Condition) binding() roweval.BindingRow {
	b := packReadIn(V108Profile, c.row, "CAN 0x312 and 0x323", c.fact, c.fact, 1, "")
	b.Read.ToRegistry = roweval.Convert{Hook: c.row}
	return b
}

// hook gives the value of the condition from the documented bits of the frame at
// hand and what the other frame last stated. set receives whether the frame at
// hand has one of the bits.
func (c v108Condition) hook(mask uint64, other conditionHalf, set *bool) roweval.RowHook {
	return func(_ roweval.DetachedInputs, _ roweval.RowID, _ roweval.Direction, value roweval.TypedValue) (roweval.DerivedValue, roweval.Reason) {
		raw, ok := decimalRat(value.Quantity.Number)
		if !ok || !raw.IsInt() || !raw.Num().IsUint64() {
			return roweval.DerivedValue{}, roweval.ReasonConversion
		}
		*set = raw.Num().Uint64()&mask != 0
		switch {
		case *set:
			return conditionSymbol(c.fact, c.present), ""
		case !other.seen:
			return roweval.DerivedValue{}, noValue
		case other.set:
			return roweval.DerivedValue{}, heldElsewhere
		default:
			return conditionSymbol(c.fact, "clear"), ""
		}
	}
}

// V108PublicationBindings lists the definitions the publication acquisition must
// resolve, including the separate pack power product.
func V108PublicationBindings() []roweval.BindingRow {
	table, power := v108PublicationRows()
	return append(table.Bindings, power)
}

func v108PublicationRows() (roweval.Table[Selector], roweval.BindingRow) {
	table := V108Table()
	table.Bindings = append(table.Bindings, operatingBinding(V108Profile), chargeDirectionBinding(V108Profile))
	for _, c := range v108Conditions {
		table.Bindings = append(table.Bindings, c.binding())
	}
	return table, powerBinding(V108Profile)
}

// EvaluateV108Publication evaluates one frame for publication under the V1.08
// profile: the rows of V108Table, the operating status and charge direction of
// 0x311, the protection and warning of 0x312 and 0x323 and the pack power of
// 0x313. held carries the conditions of one battery from frame to frame; a
// rejected frame leaves it unchanged. The pack current and power are marked as
// direction unstated.
func EvaluateV108Publication(frame canbus.Frame, a roweval.Acquired[Selector], held *V108Conditions) (map[string]roweval.Evaluation, error) {
	table, product := v108PublicationRows()
	// The condition bindings are evaluated below, on rows of their own.
	direct := table
	direct.Bindings = slices.DeleteFunc(slices.Clone(table.Bindings), func(b roweval.BindingRow) bool {
		return slices.ContainsFunc(v108Conditions, func(c v108Condition) bool { return b.NativeID == V108Profile+"."+c.row })
	})
	rows, reason, err := evaluateV108(direct, frame, a)
	if err != nil || reason != "" {
		return rows, err
	}
	switch frame.ID().Value() {
	case 0x311:
		return rows, addChargeDirection(table, V108Profile, frame, a, rows)
	case 0x312:
		return rows, addConditions(table, 0, frame, a, held, rows)
	case 0x313:
		return rows, addPackPower(table, V108Profile, product, frame, a, rows)
	case 0x323:
		return rows, addConditions(table, 1, frame, a, held, rows)
	}
	return rows, nil
}

// addConditions adds protection and warning from one of the two condition
// frames, half 0 being 0x312 and half 1 0x323. Both frames give one candidate
// identity per condition, so the later value replaces the earlier one.
func addConditions(table roweval.Table[Selector], half int, frame canbus.Frame, a roweval.Acquired[Selector], held *V108Conditions, rows map[string]roweval.Evaluation) error {
	for _, c := range v108Conditions {
		id := V108Profile + "." + c.row
		var source roweval.NativeRow[Selector]
		if half == 0 {
			source = nativeRowNamed(table, id)
		} else {
			source = nativeRowIn(V108Profile, 0x323, c.row, signalSlice{32, 32, bitSlice, false}, "native.raw")
		}
		latest := c.latestByHalf(held)
		other := latest[1-half]
		var set bool
		table.Hooks = map[string]roweval.RowHook{c.row: c.hook(c.mask[half], other, &set)}
		conditions := table
		conditions.Bindings = []roweval.BindingRow{c.binding()}
		ev, err := evaluateCopy(conditions, source, id, frame, a)
		if err != nil {
			return err
		}
		latest[half] = conditionHalf{seen: true, set: set, evidence: slices.Clone(a.Template.Evidence)}
		if ev.Candidate != nil && !set {
			ev.Candidate.Evidence = evidenceOfBoth(ev.Candidate.Evidence, other.evidence)
		}
		// The 0x312 evaluation keeps the native word of its row.
		if native := rows[id].Native; native != nil {
			ev.Native = native
		}
		rows[id] = ev
	}
	return nil
}

// evidenceOfBoth is the ordered set of the evidence of the two frames a clear
// condition rests on.
func evidenceOfBoth(a, b []semreg.EvidenceRef) []semreg.EvidenceRef {
	out := append(slices.Clone(a), b...)
	slices.SortFunc(out, func(x, y semreg.EvidenceRef) int { return strings.Compare(string(x.Digest), string(y.Digest)) })
	return slices.CompactFunc(out, func(x, y semreg.EvidenceRef) bool { return x.Digest == y.Digest })
}
