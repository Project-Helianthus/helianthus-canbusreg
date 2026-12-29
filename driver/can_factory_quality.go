package driver

import (
	"slices"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/catalog"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/roweval"

	canbusreg "github.com/Project-Helianthus/helianthus-canbusreg"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/bms"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/gree"
)

// The template of a received frame has the quality of a decoded value whose
// mapping nothing states: candidate and unpromoted. The two axes rise
// separately, and only for a row and an element named here.
//
// A candidate is qualified when the native owner declares the mapping of its
// row from the specification. For Growatt that is a row the storage mapping
// gate (driverdata/families/mapping-gates/growatt-bms-can-storage.md) grades
// Proven or lists under its qualified pack observations. A row with the grade
// Hypothesis, which includes every row of the addressed monitor, is not in the
// list and keeps the template quality. For Gree it is a read row of the
// thermal correspondence
// (https://github.com/Project-Helianthus/helianthus-docs-semantic/blob/main/api/v1/mappings/gree-vrf-can-thermal-v1.md).
//
// Neither list says anything about the family, a model, a firmware release or
// a hardware test.
var (
	growattDeclaredRows = declaredRows()
	greeDeclaredPoints  = declaredPoints()
)

func declaredRows() map[string]bool {
	out := map[string]bool{}
	add := func(prefix string, names ...string) {
		for _, name := range names {
			out[prefix+name] = true
		}
	}
	revision := []string{
		"pack_voltage", "pack_current", "pack_power", "soc", "soh",
		"charge_current_limit", "discharge_current_limit", "operating_state", "charge_direction",
		"protection_flags", "warning_flags",
		"remaining_capacity", "full_charge_capacity", "cycle_count",
		"maximum_cell_voltage", "minimum_cell_voltage",
	}
	add(bms.Profile+".", revision...)
	add(bms.Profile+".", "faults", "charge_faults")
	add(bms.V108Profile+".", revision...)
	add(bms.V108Profile+".", "average_temperature")
	add(string(bms.CommonProfile)+".", "pack_voltage", "pack_current", "soc", "soh", "charge_current_limit", "discharge_current_limit")
	add("growatt.bms.pcs.standard.",
		"313.legacy.voltage", "313.current", "313.soc", "313.soh",
		"319.maximum_cell", "319.minimum_cell", "327.maximum_cell", "327.minimum_cell")
	add("growatt.bms.pcs.extended19.", "1902.pack_voltage", "1902.current", "1902.soc", "1905.maximum_voltage", "1905.minimum_voltage")
	add("growatt.bms.pcs.parallel.", "327.maximum_cell", "327.minimum_cell")
	add("growatt.bms.link.", "pack_voltage", "1805.current", "1806.minimum", "capacity", "full_capacity", "remaining_capacity", "fine_cycles")
	return out
}

func declaredPoints() map[gree.Coordinate]bool {
	out := map[gree.Coordinate]bool{}
	for kind, points := range map[canbusreg.GreeVRFDictionaryKind][][2]uint8{
		canbusreg.GreeVRFDictionaryByte: {
			{0x20, 0x00}, {0x20, 0x09}, {0x20, 0x18}, {0x20, 0x50}, {0x20, 0x51}, {0x20, 0x52}, {0x20, 0x69}, {0x20, 0x6a},
			{0x21, 0x00}, {0x21, 0x51}, {0x31, 0x85}, {0x31, 0x91}, {0x31, 0x93}, {0x73, 0x00},
		},
		canbusreg.GreeVRFDictionaryBit: {{0x1e, 0x00}, {0x1e, 0x51}, {0x1e, 0x8a}, {0x1f, 0x04}, {0x1f, 0x51}},
	} {
		for _, point := range points {
			out[gree.Coordinate{Type: point[0], Start: uint16(point[1]), Kind: kind}] = true
		}
	}
	return out
}

// promotedElements are the elements with a Matter or eeBUS source, which the
// SemReg promotion rule
// (https://github.com/Project-Helianthus/helianthus-docs-semantic/blob/main/api/v1/driver-contract.md#3-qualification)
// promotes whichever driver supplies them. The scope table of that repository
// (acceptance/scope/denominator.tsv) names the source of each.
//
// The elements the bound rows also give and this list leaves out are
// storage.capacity.remaining, storage.capacity.full_charge,
// storage.cell.voltage_maximum, storage.cell.voltage_minimum,
// storage.status.charge_direction, thermal.mode.terminal_unit,
// thermal.status.terminal_unit_fault and
// thermal.status.terminal_unit_operation. The table contradicts itself on the
// first four. For the charge direction it establishes only the coarse operating
// state, and neither published target maps the exact direction. It has no row
// for the last three. Their facts stay unpromoted.
var promotedElements = map[semreg.DefinitionID]bool{
	"storage.state.soc":                                       true,
	"storage.state.soh":                                       true,
	"storage.state.cycle_count":                               true,
	"storage.pack.voltage":                                    true,
	"storage.pack.current":                                    true,
	"storage.pack.power":                                      true,
	"storage.temperature.pack":                                true,
	"storage.limit.charge_current":                            true,
	"storage.limit.discharge_current":                         true,
	"storage.status.operating":                                true,
	"storage.status.protection":                               true,
	"storage.status.warning":                                  true,
	"storage.status.faults":                                   true,
	"storage.status.charge_faults":                            true,
	"thermal.mode.system":                                     true,
	"thermal.status.operation":                                true,
	"thermal.status.fault":                                    true,
	gree.ModuleOperation:                                      true,
	gree.ModuleFault:                                          true,
	gree.ZoneHumidity:                                         true,
	"thermal.measurement.air_temperature":                     true,
	"thermal.measurement.outdoor_air_temperature":             true,
	"thermal.measurement.refrigerant_high_side_pressure":      true,
	"thermal.measurement.refrigerant_low_side_pressure":       true,
	"thermal.measurement.refrigerant_condensing_temperature":  true,
	"thermal.measurement.refrigerant_evaporating_temperature": true,
	"thermal.setpoint.temperature_setpoint":                   true,
}

// reasonDeclared is the basis of a qualified candidate. The specification itself
// is evidence of the family record: the kernel admits no evidence reference of
// the kind specification on a candidate, whose evidence is its frames.
const reasonDeclared = semreg.DefinitionID(catalog.ReasonDeclaredBySpecification)

// declareQuality returns the candidate of a row whose mapping is declared with
// that qualification and its reason, and promoted where its element is. It
// changes no other axis: an unstated direction, the validity and the freshness
// stay as they are.
func declareQuality(fact semreg.FactCandidate) semreg.FactCandidate {
	fact.Quality.Qualification = semreg.QualificationQualified
	if !slices.Contains(fact.Quality.Reasons, reasonDeclared) {
		fact.Quality.Reasons = append(slices.Clone(fact.Quality.Reasons), reasonDeclared)
		slices.Sort(fact.Quality.Reasons)
	}
	if promotedElements[fact.Key.FactID] {
		fact.Quality.Promotion = semreg.PromotionPromoted
	}
	return fact
}

// declareGrowattQuality sets the quality of the candidates of one frame. The
// row that gave a candidate is its native row, or the name of the evaluation
// where the row has no native value of its own. A Gree candidate has its
// quality from its evaluation, before its revision is assigned.
func (i *instance) declareGrowattQuality(evals map[string]roweval.Evaluation) {
	if i.config.Options.Profile == ProfileGree {
		return
	}
	for id, ev := range evals {
		if ev.Candidate == nil {
			continue
		}
		row := id
		if ev.Native != nil {
			row = ev.Native.RowID
		}
		if !growattDeclaredRows[row] {
			continue
		}
		fact := declareQuality(*ev.Candidate)
		ev.Candidate = &fact
		evals[id] = ev
	}
}

// declareGreeQuality sets the quality of the candidate of one read row.
func declareGreeQuality(row gree.Coordinate, fact semreg.FactCandidate) semreg.FactCandidate {
	if !greeDeclaredPoints[row] {
		return fact
	}
	return declareQuality(fact)
}
