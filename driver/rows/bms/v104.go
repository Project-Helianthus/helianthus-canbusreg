package bms

import (
	"errors"
	"fmt"
	"math/bits"
	"slices"
	"strconv"
	"strings"

	"github.com/Project-Helianthus/helianthus-canbus"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/roweval"
)

// rowName returns the native row name without the profile prefix.
func rowName(id string) string { return strings.TrimPrefix(id, Profile+".") }

// Profile is the profile identifier of the V1.04 low-voltage BMS CAN profile.
const Profile = "growatt.bms.low_voltage.can.v1_04"

// Selector identifies a field within a CAN data frame.
type Selector struct {
	Identifier  uint32
	Extended    bool
	DLC, RawDLC uint8
	Slice       signalSlice
}

type signalSlice struct {
	offset, width uint16
	order         string
	signed        bool
}

const (
	bigEndian    = "big-endian"
	littleEndian = "little-endian"
	bitSlice     = "bit-slice"
	packRole     = "pack"
	// packSlot names the coordinate slot that carries the configured pack
	// resource. The fact key takes its dimension from this slot, never from
	// the role name, so two configured packs give two keys.
	packSlot      = "pack-resource"
	packDimension = "storage.dimension.pack"
	sohValidBit   = 63

	// storageDefinitionVersion is the version of the storage pack definitions
	// the pinned SemReg module carries. Every definition reference the table
	// names carries it, as the catalog's own references do.
	storageDefinitionVersion = "1.1.0"

	// sohValidityHook is the validity-bit gate of the SOH binding, the same
	// hook the EX03 exemplar signs. Frame admission is FrameDisposition, not a
	// row hook.
	sohValidityHook = "soh-validity"
)

// catalogRefused is the reason of a candidate the pinned storage catalog refuses.
// Its native value and evidence stay published.
const catalogRefused roweval.Reason = "catalog_refused"

func nativeRow(id uint32, name string, slice signalSlice, unit string) roweval.NativeRow[Selector] {
	return nativeRowIn(Profile, id, name, slice, unit)
}

// nativeRowIn is the native row of one field of the named profile. The
// selector is the standard identifier with DLC 8 and raw DLC 8 for every
// profile of this package.
func nativeRowIn(profile string, id uint32, name string, slice signalSlice, unit string) roweval.NativeRow[Selector] {
	codec := "unsigned"
	if slice.signed {
		codec = "signed"
	}
	return roweval.NativeRow[Selector]{
		ID:      profile + "." + name,
		Unit:    unit,
		SpecRef: fmt.Sprintf("CAN %#x", id),
		At:      Selector{Identifier: id, DLC: 8, RawDLC: 8, Slice: slice},
		Wire:    roweval.Layout{BitOffset: slice.offset, Width: slice.width, Codec: codec, ByteOrder: slice.order, BitOrder: "lsb0", WordOrder: "single"},
	}
}

// bitRow is the native row of one bit: bit of the byte at byteIdx.
func bitRow(id uint32, byteIdx, bit int, name string) roweval.NativeRow[Selector] {
	return nativeRow(id, name, signalSlice{offset: uint16(8*byteIdx + bit), width: 1, order: bitSlice}, "native.flag")
}

// bitRows returns one native row per named bit of the byte at byteIdx, bit
// index i being names[i]. An empty name is a reserved or unnamed bit: it has
// no row and stays inside the raw word rows.
func bitRows(id uint32, byteIdx int, names ...string) []roweval.NativeRow[Selector] {
	var rows []roweval.NativeRow[Selector]
	for bit, name := range names {
		if name != "" {
			rows = append(rows, bitRow(id, byteIdx, bit, name))
		}
	}
	return rows
}

func storageRef(id semreg.DefinitionID) semreg.DefinitionRef {
	return semreg.DefinitionRef{Pack: semreg.PackRef{ID: "helianthus.pack.storage", Version: storageDefinitionVersion}, ID: id, Version: storageDefinitionVersion}
}

func packRead(name, ref string, fact, unit semreg.DefinitionID, divisor int64, hook string) roweval.BindingRow {
	return packReadIn(Profile, name, ref, fact, unit, divisor, hook)
}

// packReadIn binds the named native row of the profile to a pack fact. The
// binding declares no write: no command of the page sets the value.
func packReadIn(profile, name, ref string, fact, unit semreg.DefinitionID, divisor int64, hook string) roweval.BindingRow {
	return roweval.BindingRow{NativeID: profile + "." + name, SubjectRole: packRole, SpecRef: ref,
		Service: storageRef("storage.service.pack"), Capability: storageRef("storage.capability.read.pack"),
		Read: &roweval.ReadRow{Fact: storageRef(fact), Unit: unit,
			Dimensions: map[semreg.DefinitionID]string{packDimension: packSlot},
			ToRegistry: roweval.Convert{Numeric: &roweval.Affine{Num: 1, Den: divisor}, Hook: hook}}}
}

// cellReadIn binds the named native row of the profile to a cell fact of the
// cell subject role. The conversion is the affine the caller states, applied to
// the decoded native value. The binding declares no write.
func cellReadIn(profile, name, ref string, fact, unit semreg.DefinitionID, conv roweval.Affine) roweval.BindingRow {
	return roweval.BindingRow{NativeID: profile + "." + name, SubjectRole: cellRole, SpecRef: ref,
		Service: storageRef("storage.service.cell"), Capability: storageRef("storage.capability.read.cell"),
		Read: &roweval.ReadRow{Fact: storageRef(fact), Unit: unit,
			Dimensions: map[semreg.DefinitionID]string{cellDimension: cellSlot},
			ToRegistry: roweval.Convert{Numeric: &conv}}}
}

// withPolicy returns the table with every read row bound to the freshness
// policy of the caller's template, the source policy the host applies. The
// table itself names no policy.
func withPolicy(t roweval.Table[Selector], policy semreg.PolicyID) roweval.Table[Selector] {
	bindings := make([]roweval.BindingRow, len(t.Bindings))
	for i, b := range t.Bindings {
		if b.Read != nil {
			r := *b.Read
			r.Policy = policy
			b.Read = &r
		}
		bindings[i] = b
	}
	t.Bindings = bindings
	return t
}

// withoutEmptySlots removes a pack or cell coordinate that is present with an
// empty value, so the evaluator reports the subject as unresolved instead of
// emitting a fact key with an empty dimension.
func withoutEmptySlots(c map[string]string) map[string]string {
	if c[packSlot] != "" && c[cellSlot] != "" {
		return c
	}
	out := make(map[string]string, len(c))
	for k, v := range c {
		if (k == packSlot || k == cellSlot) && v == "" {
			continue
		}
		out[k] = v
	}
	return out
}

// V104Table returns the native rows of the V1.04 frames 0x311 to 0x321 and the
// bindings that feed storage elements from frames 0x311, 0x313 and 0x314: the
// current limits, the pack measurements and states, the capacities and the cycle
// count. The charge voltage limit has no storage element. The table enforces frame admission itself: a 0x312 frame whose count bytes are outside
// 1 through 254, or a 0x313 frame whose SOC is above 100, yields no rows.
//
// The cell bindings are added during evaluation. EvaluateV104Publication adds
// the charge direction, the qualified status bindings and the pack power product.
//
// The V1.04 document gives the pack current of 0x313 as a signed word in 0.1 A
// and states no direction for it ("Frame Map"): the value keeps the source sign,
// and the evaluators mark it as direction unstated.
func V104Table() roweval.Table[Selector] {
	rows := []roweval.NativeRow[Selector]{
		nativeRow(0x311, "charge_voltage_limit", signalSlice{0, 16, bigEndian, false}, "native.decivolt"),
		nativeRow(0x311, "charge_current_limit", signalSlice{16, 16, bigEndian, false}, "native.deciampere"),
		nativeRow(0x311, "discharge_current_limit", signalSlice{32, 16, bigEndian, false}, "native.deciampere"),
		nativeRow(0x311, "status_word", signalSlice{48, 16, bigEndian, false}, "native.raw"),
		nativeRow(0x311, "operating_state", signalSlice{56, 2, bitSlice, false}, "native.state"),
		nativeRow(0x312, "protection_flags", signalSlice{0, 16, bigEndian, false}, "native.raw"),
		nativeRow(0x312, "warning_flags", signalSlice{16, 16, bigEndian, false}, "native.raw"),
		nativeRow(0x312, "pack_count", signalSlice{32, 8, bitSlice, false}, "native.count"),
		nativeRow(0x312, "manufacturer", signalSlice{40, 16, bigEndian, false}, "native.raw"),
		nativeRow(0x312, "total_cell_count", signalSlice{56, 8, bitSlice, false}, "native.count"),
		nativeRow(0x313, "pack_voltage", signalSlice{0, 16, bigEndian, true}, "native.centivolt"),
		nativeRow(0x313, "pack_current", signalSlice{16, 16, bigEndian, true}, "native.deciampere"),
		nativeRow(0x313, "maximum_cell_temperature", signalSlice{32, 16, bigEndian, true}, "native.decicelsius"),
		nativeRow(0x313, "soc", signalSlice{48, 8, bitSlice, false}, "native.percent"),
		nativeRow(0x313, "soh", signalSlice{56, 7, bitSlice, false}, "native.percent"),
		nativeRow(0x313, "soh_valid", signalSlice{63, 1, bitSlice, false}, "native.flag"),
	}
	rows = append(rows, v104NamedRows()...)
	return roweval.Table[Selector]{
		Native: rows,
		Bindings: append([]roweval.BindingRow{
			packRead("pack_current", "CAN 0x313", "storage.pack.current", "unit.ampere", 10, ""),
			packRead("pack_voltage", "CAN 0x313", "storage.pack.voltage", "unit.volt", 100, ""),
			packRead("soc", "CAN 0x313", "storage.state.soc", "unit.ratio", 100, ""),
			packRead("soh", "CAN 0x313", "storage.state.soh", "unit.ratio", 100, sohValidityHook),
		}, append(limitBindings(Profile), capacityBindings(Profile)...)...),
		Hooks: map[string]roweval.RowHook{
			sohValidityHook: sohValidity,
		},
	}
}

// limitBindings binds the current limits of 0x311, words in 0.1 A.
func limitBindings(profile string) []roweval.BindingRow {
	return []roweval.BindingRow{
		packReadIn(profile, "charge_current_limit", "CAN 0x311", "storage.limit.charge_current", "unit.ampere", 10, ""),
		packReadIn(profile, "discharge_current_limit", "CAN 0x311", "storage.limit.discharge_current", "unit.ampere", 10, ""),
	}
}

// capacityBindings binds the capacities of 0x314, words in 10 mAh, and its cycle
// count, as cellFrameRows lays them out for the V1.04 and V1.08 profiles.
func capacityBindings(profile string) []roweval.BindingRow {
	return []roweval.BindingRow{
		packReadIn(profile, "remaining_capacity", "CAN 0x314", "storage.capacity.remaining", "unit.ampere_hour", 100, ""),
		packReadIn(profile, "full_charge_capacity", "CAN 0x314", "storage.capacity.full_charge", "unit.ampere_hour", 100, ""),
		packReadIn(profile, "cycle_count", "CAN 0x314", "storage.state.cycle_count", "unit.one", 1, ""),
	}
}

// v104NamedRows returns the native rows of the named status bits, the
// 0x314 to 0x321 fields and the raw spans of the V1.04 frames, with the slice
// and codec the frozen report decoder names for each (DD03, V1.04 report).
func v104NamedRows() []roweval.NativeRow[Selector] {
	var rows []roweval.NativeRow[Selector]
	// 0x311: byte 7 bits 0 and 1 are operating_state; bits 2 to 7 are named.
	rows = append(rows, bitRows(0x311, 7, "", "", "error_byte_valid", "cell_balance", "sleep", "discharge_output", "charge_output", "battery_terminal_open")...)
	rows = append(rows,
		nativeRow(0x311, "master_operation_mode", signalSlice{48, 2, bitSlice, false}, "native.state"),
		nativeRow(0x311, "storage_system_state", signalSlice{50, 2, bitSlice, false}, "native.state"),
	)
	// 0x312: the protection and warning bytes, one row per named bit. Bits the
	// page leaves reserved (byte 1 bits 0 and 1, byte 2 bits 0 and 5, byte 3
	// bit 3) have no row and stay in the raw word rows.
	rows = append(rows, bitRows(0x312, 0, "protection_soft_start_failure", "protection_module_undervoltage", "protection_module_overvoltage", "protection_cell_undervoltage", "protection_cell_overvoltage", "protection_short_circuit_discharge", "protection_charge_overcurrent", "protection_discharge_overcurrent")...)
	rows = append(rows, bitRows(0x312, 1, "", "", "protection_delta_voltage_failure", "protection_system_error", "protection_charge_undertemperature", "protection_discharge_undertemperature", "protection_charge_overtemperature", "protection_discharge_overtemperature")...)
	rows = append(rows, bitRows(0x312, 2, "", "warning_module_undervoltage", "warning_module_overvoltage", "warning_cell_undervoltage", "warning_cell_overvoltage", "", "warning_charge_overcurrent", "warning_discharge_overcurrent")...)
	rows = append(rows, bitRows(0x312, 3, "warning_internal_communication_failure", "warning_before_shutdown", "warning_delta_voltage_failure", "", "warning_charge_undertemperature", "warning_discharge_undertemperature", "warning_charge_overtemperature", "warning_discharge_overtemperature")...)
	rows = append(rows, cellFrameRows(Profile)...)
	// 0x319: the request byte, the cell extrema and the protected pack.
	rows = append(rows,
		nativeRow(0x319, "battery_chemistry_code", signalSlice{0, 2, bitSlice, false}, "native.code"),
		bitRow(0x319, 0, 5, "force_charge_request"),
		bitRow(0x319, 0, 6, "discharge_enable"),
		bitRow(0x319, 0, 7, "charge_enable"),
		nativeRow(0x319, "maximum_cell_voltage", signalSlice{8, 16, bigEndian, false}, "native.millivolt"),
		nativeRow(0x319, "minimum_cell_voltage", signalSlice{24, 16, bigEndian, false}, "native.millivolt"),
		nativeRow(0x319, "maximum_cell_index", signalSlice{40, 8, bitSlice, false}, "native.index"),
		nativeRow(0x319, "minimum_cell_index", signalSlice{48, 8, bitSlice, false}, "native.index"),
		nativeRow(0x319, "protected_pack_id", signalSlice{56, 8, bitSlice, false}, "native.index"),
	)
	// 0x320: identity and version. The packed build date and time keep their
	// four bytes as a raw bit pattern: the page leaves their field positions and
	// byte order unspecified, so the row states no interpretation of them.
	rows = append(rows,
		nativeRow(0x320, "manufacturer_identity", signalSlice{0, 16, bigEndian, false}, "native.raw"),
		nativeRow(0x320, "hardware_version", signalSlice{16, 8, bitSlice, false}, "native.version"),
		nativeRow(0x320, "software_version", signalSlice{24, 8, bitSlice, false}, "native.version"),
		nativeRow(0x320, "build_date_time", signalSlice{32, 32, bitSlice, false}, "native.raw"),
	)
	// 0x321: update state and progress; the bytes the page leaves unnamed stay raw.
	rows = append(rows,
		nativeRow(0x321, "update_state", signalSlice{0, 8, bitSlice, false}, "native.state"),
		nativeRow(0x321, "pack_progress", signalSlice{8, 8, bitSlice, false}, "native.raw"),
		nativeRow(0x321, "programming_pack_id", signalSlice{16, 8, bitSlice, false}, "native.index"),
		nativeRow(0x321, "successful_update_count", signalSlice{24, 8, bitSlice, false}, "native.count"),
		nativeRow(0x321, "reserved_bytes", signalSlice{32, 32, bitSlice, false}, "native.raw"),
	)
	return rows
}

// cellFrameRows returns the native rows the V1.04 and V1.08 profiles share for
// frames 0x314 to 0x318: the capacities and cycle count of 0x314, and the cell
// voltages of cells 1 to 16 in four big-endian words per frame. The capacities
// are counts of 10 mAh; the cell voltage spread is in mV.
func cellFrameRows(profile string) []roweval.NativeRow[Selector] {
	rows := []roweval.NativeRow[Selector]{
		nativeRowIn(profile, 0x314, "remaining_capacity", signalSlice{0, 16, bigEndian, false}, "native.decamilliampere_hour"),
		nativeRowIn(profile, 0x314, "full_charge_capacity", signalSlice{16, 16, bigEndian, false}, "native.decamilliampere_hour"),
		nativeRowIn(profile, 0x314, "cell_voltage_spread", signalSlice{32, 16, bigEndian, false}, "native.millivolt"),
		nativeRowIn(profile, 0x314, "cycle_count", signalSlice{48, 16, bigEndian, false}, "native.count"),
	}
	for id := uint32(0x315); id <= 0x318; id++ {
		for i := 0; i < 4; i++ {
			cell := 4*(id-0x315) + uint32(i) + 1
			rows = append(rows, nativeRowIn(profile, id, fmt.Sprintf("cell_voltage_%d", cell), signalSlice{uint16(16 * i), 16, bigEndian, false}, "native.millivolt"))
		}
	}
	return rows
}

// FrameDisposition is the frame-level admission of the V1.04 profile. It runs
// before any native row of the frame is evaluated, so a rejected frame gives no
// extracted field, no value and no candidate. A frame that matches no row gives
// roweval.ReasonNoMatch; a frame of a listed identifier that fails the frozen
// growattV104Valid rule gives "not valid".
func FrameDisposition(frame canbus.Frame) roweval.Reason {
	if frame.ID().Extended() || frame.DLC() != 8 || frame.RawDLC() != 8 {
		return roweval.ReasonNoMatch
	}
	p := frame.Bytes()
	switch frame.ID().Value() {
	case 0x311:
	case 0x312:
		if p[4] < 1 || p[4] > 254 || p[7] < 1 || p[7] > 254 {
			return "not valid"
		}
	case 0x313:
		if p[6] > 100 {
			return "not valid"
		}
	case 0x314, 0x315, 0x316, 0x317, 0x318, 0x319, 0x320, 0x321:
		// The frozen V1.04 rule admits these frames by geometry alone.
	default:
		return roweval.ReasonNoMatch
	}
	return ""
}

// EvaluateFrame gates the frame with FrameDisposition and, only when it is
// admitted, evaluates every native row of the frame and its bindings. The table
// must be the V1.04 table: the frame gate is the V1.04 gate, so a table of any
// other profile gives roweval.ReasonNoMatch and no evaluation, and no value or
// candidate is emitted under another profile. A rejected frame returns the
// rejection and no evaluation: no sibling slice is extracted from it.
func EvaluateFrame(table roweval.Table[Selector], frame canbus.Frame, a roweval.Acquired[Selector]) (map[string]roweval.Evaluation, roweval.Reason, error) {
	if !tableOfProfile(table, Profile) {
		return nil, roweval.ReasonNoMatch, nil
	}
	if reason := FrameDisposition(frame); reason != "" {
		return nil, reason, nil
	}
	return evaluateAdmitted(withCellBindings(table), frame, a)
}

// tableOfProfile reports whether a table is non-empty and every native row and
// binding of it names the profile. A table that mixes profiles is not of any
// one profile.
func tableOfProfile(t roweval.Table[Selector], profile string) bool {
	if len(t.Native) == 0 {
		return false
	}
	for _, r := range t.Native {
		if !strings.HasPrefix(r.ID, profile+".") {
			return false
		}
	}
	for _, b := range t.Bindings {
		if !strings.HasPrefix(b.NativeID, profile+".") {
			return false
		}
	}
	return true
}

// evaluateAdmitted evaluates every native row of an admitted frame and its
// bindings, for a table whose frame gate the caller has already run.
func evaluateAdmitted(table roweval.Table[Selector], frame canbus.Frame, a roweval.Acquired[Selector]) (map[string]roweval.Evaluation, roweval.Reason, error) {
	table = withPolicy(table, a.Template.FreshnessPolicy.PolicyID)
	a.Coordinates = withoutEmptySlots(a.Coordinates)
	out := make(map[string]roweval.Evaluation)
	for _, row := range table.Native {
		if row.At.Identifier != frame.ID().Value() {
			continue
		}
		ev, err := evaluateRow(table, frame, row, a)
		if err != nil {
			return nil, "", err
		}
		out[row.ID] = ev
	}
	return out, "", nil
}

// directionUnstatedFacts are the signed facts this package binds. No document of
// a profile of this package states which flow its positive current is: V1.04,
// V1.08, the common projection and the addressed monitor profile give the word,
// its scale and its offset only. The value is published as the source gives it,
// with no sign change, and its candidate carries
// semreg.ReasonDirectionUnstated. Pack power is the product of the pack voltage
// and that current, so it carries the same reason.
var directionUnstatedFacts = map[semreg.DefinitionID]bool{
	"storage.pack.current": true,
	"storage.pack.power":   true,
}

// markDirectionUnstated adds semreg.ReasonDirectionUnstated to the candidate of
// a fact of directionUnstatedFacts. The value is not changed.
func markDirectionUnstated(ev *roweval.Evaluation) {
	if ev.Candidate == nil || !directionUnstatedFacts[ev.Candidate.Key.FactID] {
		return
	}
	reasons := append(slices.Clone(ev.Candidate.Quality.Reasons), semreg.ReasonDirectionUnstated)
	slices.Sort(reasons)
	ev.Candidate.Quality.Reasons = reasons
}

// evaluateRow evaluates one native row and its binding, then withholds the
// candidate the catalog bounds of its fact refuse (bindings.go). The refusal is
// explicit: the evaluation keeps the native value, its evidence and the refusal
// detail, and the candidate of every other row of the frame stays publishable,
// so one refused value cannot reject a batch that carries valid siblings. A
// signed candidate is marked as markDirectionUnstated states.
func evaluateRow(table roweval.Table[Selector], frame canbus.Frame, row roweval.NativeRow[Selector], a roweval.Acquired[Selector]) (roweval.Evaluation, error) {
	ev, err := evaluateUnchecked(table, frame, row, a)
	if err != nil {
		return ev, err
	}
	refuseUncatalogued(&ev)
	markDirectionUnstated(&ev)
	return ev, nil
}

// evaluateUnchecked evaluates one native row and its binding without the
// storage catalog check.
func evaluateUnchecked(table roweval.Table[Selector], frame canbus.Frame, row roweval.NativeRow[Selector], a roweval.Acquired[Selector]) (roweval.Evaluation, error) {
	// Each row of a frame may produce its own candidate; the candidate identity
	// is the template's identity extended by the row, so the candidates of one
	// frame are distinct within a batch.
	a.Template.CandidateID = rowCandidateID(a.Template.CandidateID, row.ID)
	a.Selector = Selector{Identifier: frame.ID().Value(), Extended: frame.ID().Extended(), DLC: frame.DLC(), RawDLC: frame.RawDLC(), Slice: row.At.Slice}
	a.Payload = frame.Data()
	a.Descriptors = V104Descriptors()
	ev, err := roweval.Evaluate(table, a)
	var inputErr *roweval.InputError
	if errors.As(err, &inputErr) {
		// An unresolved role or pack slot withholds only the candidate. The
		// native evaluation the evaluator computed is kept with the reason.
		switch inputErr.Kind {
		case roweval.InputUnresolvedRole:
			ev.Reason = roweval.ReasonUnresolvedRole
		case roweval.InputUnresolvedSlot:
			ev.Reason = unresolvedSlot
		default:
			return ev, err
		}
		ev.Candidate, ev.Subject = nil, nil
		ev.Detail = inputErr.Detail
		return ev, nil
	}
	return ev, err
}

// rowCandidateID is the identity of the candidate the named row publishes under
// a template identity.
func rowCandidateID(template semreg.CandidateID, rowID string) semreg.CandidateID {
	return semreg.CandidateID(string(template) + "." + rowName(rowID))
}

// unresolvedSlot is the reason of a binding whose pack resource slot is not
// supplied by the caller.
const unresolvedSlot roweval.Reason = "unresolved_slot"

// sohValidity admits the SOH candidate only when the frame's validity bit (B7
// bit 7) is set. It is the signed EX03 gate and nothing more: a valid SOH above
// the catalog bound of storage.state.soh is not withheld here. The pinned
// storage validator refuses that fact at ingestion, and the report lists it.
// The native SOH row is kept regardless of the bit.
func sohValidity(inputs roweval.DetachedInputs, _ roweval.RowID, _ roweval.Direction, value roweval.TypedValue) (roweval.DerivedValue, roweval.Reason) {
	payload := inputs.Inputs()[0].Payload
	if payload[sohValidBit/8]&(1<<(sohValidBit%8)) == 0 {
		return roweval.DerivedValue{}, "not valid"
	}
	return roweval.DerivedValue{Value: value}, ""
}

// V104Descriptors returns the codecs and byte, bit and word orders the V1.04
// table names.
func V104Descriptors() roweval.Descriptors[Selector] {
	identity := func(raw uint64, _ uint16) (uint64, error) { return raw, nil }
	swap16 := func(raw uint64, width uint16) (uint64, error) {
		if width != 16 {
			return 0, fmt.Errorf("big-endian CAN word: width %d", width)
		}
		return uint64(bits.ReverseBytes16(uint16(raw))), nil
	}
	return roweval.Descriptors[Selector]{
		Codecs: map[string]roweval.Codec{"signed": integerCodec(true), "unsigned": integerCodec(false)},
		ByteOrders: map[string]roweval.Order{
			bigEndian: {Decode: swap16, Encode: swap16}, littleEndian: {Decode: identity, Encode: identity}, bitSlice: {Decode: identity, Encode: identity},
		},
		BitOrders:  map[string]roweval.Order{"lsb0": {Decode: identity, Encode: identity}},
		WordOrders: map[string]roweval.Order{"single": {Decode: identity, Encode: identity}},
		Extent:     func(at Selector) (int, bool) { return int(at.DLC), true },
	}
}

func integerCodec(signed bool) roweval.Codec {
	return roweval.Codec{
		Decode: func(raw uint64, width uint16) (semreg.Decimal, error) {
			n := int64(raw)
			if signed && raw&(1<<(width-1)) != 0 {
				n -= 1 << width
			}
			d := semreg.Decimal{}
			for n != 0 && n%10 == 0 {
				n /= 10
				d.Exponent10++
			}
			d.Coefficient = strconv.FormatInt(n, 10)
			return d, nil
		},
		Encode: func(d semreg.Decimal, width uint16) (uint64, error) {
			if err := d.Validate(); err != nil {
				return 0, err
			}
			if d.Exponent10 < 0 {
				return 0, fmt.Errorf("CAN integer cannot encode a fraction")
			}
			s := d.Coefficient + strings.Repeat("0", int(d.Exponent10))
			if signed {
				n, err := strconv.ParseInt(s, 10, int(width))
				return uint64(n) & ((1 << width) - 1), err
			}
			return strconv.ParseUint(s, 10, int(width))
		},
	}
}
