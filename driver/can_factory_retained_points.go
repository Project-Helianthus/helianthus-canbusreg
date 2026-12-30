package driver

import (
	"context"
	"crypto/sha256"
	"fmt"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus/receiver"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/roweval"

	canbusreg "github.com/Project-Helianthus/helianthus-canbusreg"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/bms"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/link"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/pcs"
)

// A retained point is one documented numeric value of a battery or of a Gree VRF
// unit, held from the last received frame that carries it. Reading it sends
// nothing. A host builds its protocol label from the text of the contract before
// "reg.retained_point".
const (
	retainedPointContract    semdriver.SchemaRef  = "canreg.retained_point"
	retainedPointNumber      semdriver.SchemaRef  = retainedPointContract + ".number"
	retainedPointTemperature semdriver.SchemaRef  = retainedPointContract + ".temperature"
	retainedPointNodeKind    semreg.DefinitionID  = "native.device.battery_pack"
	retainedPointMode        semdriver.AccessMode = "retained"
)

// pointForm converts a native value into the unit of its native family:
// value / divisor, plus the Celsius offset of a temperature.
type pointForm struct {
	schema  semdriver.SchemaRef
	unit    semreg.DefinitionID
	divisor int64
	celsius bool
}

func numberForm(unit semreg.DefinitionID, divisor int64) pointForm {
	return pointForm{schema: retainedPointNumber, unit: unit, divisor: divisor}
}

func temperatureForm(divisor int64) pointForm {
	return pointForm{schema: retainedPointTemperature, unit: "unit.kelvin", divisor: divisor, celsius: true}
}

var countForm = numberForm("unit.count", 1)

// pointForms is the form of each native unit of the battery rows. A unit with
// no entry has no native family (ampere-hour, resistance) or is not a quantity
// (index, state, flag, code, version, raw word).
var pointForms = map[string]pointForm{
	"native.decivolt":    numberForm("unit.volt", 10),
	"native.centivolt":   numberForm("unit.volt", 100),
	"native.millivolt":   numberForm("unit.volt", 1000),
	"native.volt":        numberForm("unit.volt", 1),
	"V":                  numberForm("unit.volt", 1),
	"mV":                 numberForm("unit.volt", 1000),
	"native.deciampere":  numberForm("unit.ampere", 10),
	"native.ampere":      numberForm("unit.ampere", 1),
	"A":                  numberForm("unit.ampere", 1),
	"native.decicelsius": temperatureForm(10),
	"native.celsius":     temperatureForm(1),
	"C":                  temperatureForm(1),
	"native.percent":     numberForm("unit.ratio", 100),
	"percent":            numberForm("unit.ratio", 100),
	"native.count":       countForm,
	"cycles":             countForm,
}

// pointFamilies are the register names that a protocol page numbers. The number
// is the index of the point, not part of its name.
var pointFamilies = []string{"cell_voltage_", "cell_temperature_", "balance_temperature_", "temperature_"}

func pointIndex(register string) (string, string) {
	for _, prefix := range pointFamilies {
		number, ok := strings.CutPrefix(register, prefix)
		if !ok {
			continue
		}
		if n, err := strconv.ParseUint(number, 10, 8); err == nil {
			return strings.TrimSuffix(prefix, "_"), strconv.FormatUint(n, 10)
		}
	}
	return register, ""
}

// pcsPointNames maps a PCS row, without its flavor prefix, to its point name.
// Not listed, so not a point: the 0x311 words, whose scale the page leaves open;
// the capacities, which are ampere-hours; the 0x1901 count, for which the page
// does not say what is counted; and the addressed 5XX and 6XX families, which an
// instance does not evaluate.
var pcsPointNames = map[string]string{
	"312.reported_count":        "reported_count",
	"313.legacy.voltage":        "pack_voltage",
	"313.release11.voltage":     "output_port_voltage",
	"313.current":               "current",
	"313.legacy.temperature":    "minimum_temperature",
	"313.release11.temperature": "average_temperature",
	"313.soc":                   "soc",
	"313.soh":                   "soh",
	"314.cycles":                "cycles",
	"314.spread":                "cell_voltage_spread",
	"316.cell_5":                "cell_voltage_5",
	"316.cell_6":                "cell_voltage_6",
	"316.cell_7":                "cell_voltage_7",
	"316.cell_8":                "cell_voltage_8",
	"316.l2.cycles":             "fine_cycles",
	"316.l8.cycles":             "fine_cycles",
	"317.soh_truncated":         "soh_truncated",
	"319.maximum_cell":          "maximum_cell_voltage",
	"319.minimum_cell":          "minimum_cell_voltage",
	"322.temperature_maximum":   "temperature_maximum",
	"322.temperature_minimum":   "temperature_minimum",
	"322.extra_6":               "maximum_soc",
	"322.extra_7":               "minimum_soc",
	"323.count":                 "configured_count",
	"323.gateway.count":         "configured_count",
	"323.threshold":             "threshold",
	"326.voltage":               "voltage",
	"326.current":               "current",
	"327.maximum_cell":          "maximum_cell_voltage",
	"327.minimum_cell":          "minimum_cell_voltage",
	"330.maximum_cell":          "located_maximum_cell_voltage",
	"330.minimum_cell":          "located_minimum_cell_voltage",
	"1902.pack_voltage":         "pack_voltage",
	"1902.port_voltage":         "port_voltage",
	"1902.current":              "current",
	"1902.soc":                  "soc",
	"1904.cycles":               "cycles",
	"1905.maximum_voltage":      "maximum_cell_voltage",
	"1905.minimum_voltage":      "minimum_cell_voltage",
}

// pcsRawCounts are the PCS counts whose row keeps a unitless word.
var pcsRawCounts = map[string]bool{"312.reported_count": true, "323.count": true, "323.gateway.count": true}

// linkPoint is one LINK register that is a point. A row that keeps a unitless
// word states the form of the page and, where the page qualifies the unit for
// some selections only, the qualifier that the selection must hold.
type linkPoint struct {
	name  string
	raw   *pointForm
	needs string
}

var (
	linkMillivolt = numberForm("unit.volt", 1000)
	linkPercent   = numberForm("unit.ratio", 100)
)

// linkPoints maps a LINK row, without its prefix, to its point. Not listed, so
// not a point: the capacities (ampere-hours), words for which the page or the
// rows state no unit, and the 0x1806 mean, which an instance does not evaluate.
func linkPoints() map[string]linkPoint {
	points := map[string]linkPoint{
		"cells":               {name: "configured_cell_count", raw: &countForm},
		"sensors":             {name: "configured_sensor_count", raw: &countForm},
		"1805.current":        {name: "current"},
		"pack_voltage":        {name: "pack_voltage"},
		"port_voltage":        {name: "port_voltage"},
		"1806.maximum":        {name: "maximum_cell_voltage", raw: &linkMillivolt, needs: "local-units"},
		"1806.minimum":        {name: "minimum_cell_voltage", raw: &linkMillivolt, needs: "local-units"},
		"1807.b4":             {name: "fine_soc"},
		"whole_estimate":      {name: "whole_soc", raw: &linkPercent, needs: "group-eight"},
		"temperature_maximum": {name: "temperature_maximum"},
		"temperature_minimum": {name: "temperature_minimum"},
		"1862.maximum":        {name: "fine_temperature_maximum"},
		"1862.minimum":        {name: "fine_temperature_minimum"},
		"1862.mean":           {name: "fine_temperature_mean"},
		"fine_cycles":         {name: "fine_cycles"},
	}
	for n := 1; n <= 16; n++ {
		field := "cell_voltage_" + strconv.Itoa(n)
		points[field] = linkPoint{name: field}
	}
	for n := 1; n <= 4; n++ {
		field := "temperature_" + strconv.Itoa(n)
		points[field] = linkPoint{name: field}
	}
	return points
}

// pointRow says which point one evaluated row feeds.
type pointRow struct {
	name, channel string
	// unit is the native unit the evaluated value must carry. Another variant of
	// the same row keeps an unscaled word and feeds nothing.
	unit  string
	form  pointForm
	scope semdriver.ScopeID
	// slotRow is the row of the same frame that carries the index of the point.
	slotRow string
	// validRow is the flag row of the same frame that must be set.
	validRow string
}

// retainedKey names one point. device is the class of a Gree VRF unit and empty
// for a battery pack.
type retainedKey struct{ device, name, channel string }

type retainedPoint struct {
	row        pointRow
	value      []byte
	received   time.Duration
	current    bool
	registered bool
	// subject is the equipment that the point is about, where the options name it
	// and the instance key can be part of its identity.
	subject *semdriver.NodeRef
	// held reads the value, its receipt and whether it is current from the
	// register image of a Gree VRF unit. A battery point keeps its own.
	held func() ([]byte, time.Duration, bool)
}

// retainedSet is the retained points of one instance. nsBook.mu guards it.
type retainedSet struct {
	registry semdriver.ObservedNativeRegistry
	rows     map[string]pointRow
	points   map[retainedKey]*retainedPoint
	// A monitor frame names a controller and, for module data, a module by
	// address. No label carries an address, so the points keep the first of each
	// that sends and take no value from another.
	controller, module *uint32
}

// bindRetainedPoints declares the points of the configured profile. A registry
// without observed members takes none.
func (b *nsBook) bindRetainedPoints() error {
	b.mu.Lock()
	registry, ok := b.reg.(semdriver.ObservedNativeRegistry)
	b.mu.Unlock()
	if !ok {
		return nil
	}
	rows, err := retainedPointRows(b.inst)
	if err != nil {
		return err
	}
	b.mu.Lock()
	b.retained = retainedSet{registry: registry, rows: rows, points: map[retainedKey]*retainedPoint{}}
	var keys []retainedKey
	for _, row := range rows {
		key := retainedKey{name: row.name, channel: row.channel}
		if row.slotRow != "" || b.retained.points[key] != nil {
			continue
		}
		b.retained.points[key] = &retainedPoint{row: row}
		keys = append(keys, key)
	}
	b.mu.Unlock()
	sort.Slice(keys, func(a, c int) bool {
		if keys[a].name != keys[c].name {
			return keys[a].name < keys[c].name
		}
		return keys[a].channel < keys[c].channel
	})
	for _, key := range keys {
		if err := b.registerPoint(key); err != nil {
			return err
		}
	}
	if b.inst.config.Options.Profile == ProfileGree {
		return b.declareIdentifiedGreePoints()
	}
	return nil
}

func retainedPointRows(i *instance) (map[string]pointRow, error) {
	out := map[string]pointRow{}
	switch i.config.Options.Profile {
	case ProfileV104:
		bmsPointRows(out, bms.V104Table().Native, bms.Profile+".")
		soh := out[bms.Profile+".soh"]
		soh.validRow = bms.Profile + ".soh_valid"
		out[bms.Profile+".soh"] = soh
	case ProfileV108:
		bmsPointRows(out, bms.V108Table().Native, "growatt.bms.low_voltage.can.v1_08.")
	case ProfileMonitor:
		bmsPointRows(out, monitorRows(), bms.MonitorProfile+".")
	case ProfilePCS:
		return out, pcsPointRows(out, i.config)
	case ProfileLINK:
		return out, linkPointRows(out, i.config)
	}
	return out, nil
}

// bmsPointRows takes every row with a native family. Its register name is the
// row name. The two monitor counts keep a unitless word.
func bmsPointRows(out map[string]pointRow, rows []roweval.NativeRow[bms.Selector], prefix string) {
	for _, row := range rows {
		register := strings.TrimPrefix(row.ID, prefix)
		form, ok := pointForms[row.Unit]
		if prefix == bms.MonitorProfile+"." && (register == "cycle_count" || register == "cell_number") {
			form, ok = countForm, true
		}
		if !ok {
			continue
		}
		name, channel := pointIndex(register)
		out[row.ID] = pointRow{name: name, channel: channel, unit: row.Unit, form: form, scope: "instance"}
	}
}

func pcsPointRows(out map[string]pointRow, cfg InstanceConfig) error {
	id, err := cfg.receiverIdentity()
	if err != nil {
		return err
	}
	if cfg.Options.PCS == nil {
		return fmt.Errorf("options: pcs is required")
	}
	sel, err := NewPCSSelection(id, *cfg.Options.PCS)
	if err != nil {
		return err
	}
	ctx := associationContext{}
	if len(cfg.Context) > 0 {
		ctx = cfg.Context[0]
	}
	q := pcs.Qualifiers(sel, pcsInput(sel, canbusreg.Evidence{}, ctx))
	scope := semdriver.ScopeID(projectScope(cfg.Options))
	for _, row := range pcs.CombinedTable().Native {
		if !selectionAdmits(row.When, q) {
			continue
		}
		parts := strings.SplitN(row.ID, ".", 5)
		if len(parts) != 5 {
			continue
		}
		prefix, register := strings.Join(parts[:4], ".")+".", parts[4]
		name, listed := pcsPointNames[register]
		form, scaled := pointForms[row.Unit]
		if pcsRawCounts[register] && row.Unit == "" {
			form, scaled = countForm, true
		}
		if !listed || !scaled {
			continue
		}
		name, channel := pointIndex(name)
		point := pointRow{name: name, channel: channel, unit: row.Unit, form: form, scope: scope}
		switch {
		case strings.HasPrefix(register, "326."):
			point.slotRow = prefix + "326.slot"
		case strings.HasPrefix(register, "327."):
			point.slotRow = prefix + "327.slot"
		case register == "317.soh_truncated" && scope == coordinatorScope:
			// An aggregate publisher rotates the slot of this frame.
			point.slotRow = prefix + "317.slot"
		}
		out[row.ID] = point
	}
	return nil
}

// linkPointRows names the points of the module sources. A module's source
// address labels nothing. A module with a configured slot labels its unindexed
// points with it. A label set that two modules would share, and every cell and
// sensor point, belongs to the first configured module.
func linkPointRows(out map[string]pointRow, cfg InstanceConfig) error {
	id, err := cfg.receiverIdentity()
	if err != nil {
		return err
	}
	sels, err := NewLINKSelections(id, cfg.Options.Sources)
	if err != nil {
		return err
	}
	points := linkPoints()
	taken := map[retainedKey]string{}
	first := ""
	for n, entry := range sels.Entries {
		if entry.Coordinator {
			continue
		}
		source := fmt.Sprintf("%02X", entry.Source)
		if first == "" {
			first = source
		}
		ctx := associationContext{}
		if n < len(cfg.Context) {
			ctx = cfg.Context[n]
		}
		spec := entry.Selection.SelectionSpecValue()
		in := linkContext(spec, canbusreg.Evidence{Frame: quietFrame()})
		in.FieldAge = ctx.FieldAge
		q := link.FineQualifiers(entry.Selection, in, ctx.summaryGates())
		slot := ""
		// The documented ordinary slot range is 1 to 16.
		if number, err := strconv.ParseUint(spec.Slot, 10, 8); err == nil && number >= 1 && number <= 16 {
			slot = strconv.FormatUint(number, 10)
		}
		for _, row := range link.AllTable().Native {
			register := strings.TrimPrefix(row.ID, "growatt.bms.link.")
			point, listed := points[register]
			if !listed || !selectionAdmits(row.When, q) {
				continue
			}
			form, ok := pointForms[row.Unit]
			if point.raw != nil && row.Unit == "" {
				form, ok = *point.raw, point.needs == "" || q.Values[point.needs] == "true"
			}
			if !ok {
				continue
			}
			name, channel := pointIndex(point.name)
			if channel == "" {
				channel = slot
			} else if source != first {
				continue
			}
			if channel == "" && source != first {
				continue
			}
			key := retainedKey{name: name, channel: channel}
			if holder, held := taken[key]; held && holder != source {
				continue
			}
			taken[key] = source
			out[row.ID+"."+source] = pointRow{name: name, channel: channel, unit: row.Unit, form: form, scope: semdriver.ScopeID(spec.Scope)}
		}
	}
	return nil
}

// retain updates the points from the rows of one admitted frame and returns the
// points of the frame that are not declared yet. b.mu is held.
func (b *nsBook) retain(e canbusreg.Evidence, evaluations map[string]roweval.Evaluation) []retainedKey {
	if b.retained.points == nil || !b.monitorSender(e) {
		return nil
	}
	var undeclared []retainedKey
	for id, one := range evaluations {
		row, ok := b.retained.rows[id]
		if !ok || one.Native == nil {
			continue
		}
		if row.slotRow != "" {
			if row.channel, ok = acceptedText(evaluations, row.slotRow, e.Monotonic); !ok {
				continue
			}
		}
		value, accepted := []byte(nil), one.Native.Reason == "" && one.Native.Unit == row.unit
		if row.validRow != "" {
			flag, ok := acceptedText(evaluations, row.validRow, e.Monotonic)
			accepted = accepted && ok && flag == "1"
		}
		if accepted {
			value, accepted = row.form.encode(rowFrom(one.Native, e.Monotonic))
		}
		key := retainedKey{name: row.name, channel: row.channel}
		point := b.retained.points[key]
		if point == nil {
			if !accepted {
				continue
			}
			point = &retainedPoint{row: row}
			b.retained.points[key] = point
		}
		if !point.registered {
			undeclared = append(undeclared, key)
		}
		// A refused value keeps the last one with its receipt, no longer fresh.
		point.current = accepted
		if accepted {
			point.value, point.received = value, e.Monotonic
		}
	}
	return undeclared
}

// monitorSender reports whether the points take values from this frame. Every
// frame of another profile is taken. b.mu is held.
func (b *nsBook) monitorSender(e canbusreg.Evidence) bool {
	if b.inst.config.Options.Profile != ProfileMonitor {
		return true
	}
	id := e.Frame.ID().Value()
	controller := id & 0xff
	if b.retained.controller == nil {
		b.retained.controller = &controller
	}
	if *b.retained.controller != controller {
		return false
	}
	// Families 08, 10 and 14 carry the module address in bits 20 to 23.
	if id>>24 == 0x04 {
		return true
	}
	module := id >> 20 & 0x0f
	if b.retained.module == nil {
		b.retained.module = &module
	}
	return *b.retained.module == module
}

func acceptedText(evaluations map[string]roweval.Evaluation, id string, at time.Duration) (string, bool) {
	one, ok := evaluations[id]
	if !ok || one.Native == nil || one.Native.Reason != "" {
		return "", false
	}
	row := rowFrom(one.Native, at)
	if row.value == nil {
		return "", false
	}
	n, ok := new(big.Rat).SetString(*row.value)
	if !ok || !n.IsInt() {
		return "", false
	}
	return n.Num().String(), true
}

func (f pointForm) encode(row nsRow) ([]byte, bool) {
	if row.value == nil {
		return nil, false
	}
	n, ok := new(big.Rat).SetString(*row.value)
	if !ok {
		return nil, false
	}
	n.Quo(n, big.NewRat(f.divisor, 1))
	if f.celsius {
		n.Add(n, big.NewRat(27315, 100))
	}
	out, _ := n.Float64()
	return strconv.AppendFloat(nil, out, 'g', -1, 64), true
}

// registerPoint declares the node and the member of one point. A point already
// declared is left as it is.
func (b *nsBook) registerPoint(key retainedKey) error {
	b.mu.Lock()
	registry, point := b.retained.registry, b.retained.points[key]
	if point == nil || point.registered {
		b.mu.Unlock()
		return nil
	}
	row, subject := point.row, point.subject
	b.mu.Unlock()
	root := registry.Root()
	local := key.name + "/" + key.channel
	if key.device != "" {
		local = key.device + "/" + local
	}
	node, err := registry.Node(semdriver.NodeSpec{
		Parent: &root, Kind: key.nodeKind(), Contract: retainedPointContract, Subject: subject,
		Local: semdriver.NodeID(fmt.Sprintf("point.%x", sha256.Sum256([]byte(local)))),
	})
	if err != nil {
		return err
	}
	if err := registry.ObserveMember(node, semdriver.MemberSpec{
		Local: semdriver.MemberID(key.name), Schema: row.form.schema, Units: row.form.unit,
		Mode: retainedPointMode, Channel: key.channel, Scope: row.scope,
	}, func(context.Context) (semdriver.NativeObservation, error) {
		return b.observePoint(key)
	}); err != nil {
		return err
	}
	b.mu.Lock()
	point.registered = true
	b.mu.Unlock()
	return nil
}

// observePoint is the retained observation of one point. The window is the
// configured cache_age. A profile without one has no retention time, so the
// freshness of its points is unknown. A withdrawn instance is stale.
func (b *nsBook) observePoint(key retainedKey) (semdriver.NativeObservation, error) {
	closed, _, _, withdrawn := b.inst.namespaceState()
	if closed {
		return semdriver.NativeObservation{}, errNamespaceStopped
	}
	b.mu.Lock()
	point := b.retained.points[key]
	if point == nil {
		b.mu.Unlock()
		return semdriver.NativeObservation{Absent: true}, nil
	}
	value, received, current, held := append([]byte(nil), point.value...), point.received, point.current, point.held
	b.mu.Unlock()
	if held != nil {
		value, received, current = held()
	}
	if len(value) == 0 {
		return semdriver.NativeObservation{Absent: true}, nil
	}
	var now time.Duration
	if b.inst.clock.Now != nil {
		now = b.inst.clock.Now()
	} else {
		now = receiver.MonotonicAt(time.Now())
	}
	age := max(now-received, 0)
	ageNS := semreg.Uint64(strconv.FormatInt(age.Nanoseconds(), 10))
	at := b.inst.transportPoint(received).wall
	out := semdriver.NativeObservation{Encoded: value, Age: &ageNS, ReceivedAt: &at, Freshness: semreg.FreshnessFresh}
	window := b.inst.config.Options.CacheAge
	switch {
	case withdrawn || !current || window > 0 && age >= window:
		out.Freshness = semreg.FreshnessStale
	case window <= 0:
		out.Freshness = semreg.FreshnessUnknown
	}
	return out, nil
}
