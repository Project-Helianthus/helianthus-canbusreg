package driver

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/roweval"

	canbusreg "github.com/Project-Helianthus/helianthus-canbusreg"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/link"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/pcs"
)

// selectionKeys are the When keys that name the configured selection. A key
// outside this set is a frame gate or a field disposition, not a membership test.
var selectionKeys = map[string]struct{}{
	"flavor": {}, "bank": {}, "contract-group": {}, "layout": {},
	"scope": {}, "direction": {}, "endpoint": {}, "group": {}, "slot": {},
	"destination": {}, "source": {}, "release-11": {}, "local": {}, "gateway": {},
	"local-units": {}, "group-two": {}, "group-eight": {}, "group-present": {},
	"fine-group": {}, "configuration-word": {},
}

func probeIdentity(name string) (canbus.InterfaceIdentity, error) {
	return canbus.NewInterfaceIdentity(name, 1)
}

func finishParse(iface string, raw json.RawMessage, o Options) (InstanceConfig, error) {
	if len(o.Units) != 0 && o.Profile != ProfileGree {
		return InstanceConfig{}, fmt.Errorf("options: units applies only to profile %q", ProfileGree)
	}
	if contextPresent(o.Context) && o.Profile != ProfilePCS && o.Profile != ProfileLINK {
		return InstanceConfig{}, errors.New("options: context applies only to the PCS and LINK profiles")
	}
	switch o.Profile {
	case ProfilePCS, ProfileLINK, ProfileV104, ProfileGree:
	default:
		if o.CacheAge != 0 || cacheAgeMemberSet(raw) {
			return InstanceConfig{}, errors.New("options: cache_age applies only to the V1.04, PCS, LINK and Gree profiles")
		}
	}
	var (
		cfg InstanceConfig
		err error
	)
	switch o.Profile {
	case ProfilePCS:
		seen, routeErr := validatePCSRouteMembers(raw)
		if routeErr != nil {
			return InstanceConfig{}, routeErr
		}
		cfg, err = finishPCS(iface, o, seen)
	case ProfileLINK:
		cfg, err = finishLINK(iface, o)
	case ProfileGree:
		cfg, err = finishGree(iface, o)
	case ProfileV104:
		cfg, err = finishLowVoltage(iface, o)
	default:
		if o.PCS != nil {
			return InstanceConfig{}, errors.New("options: pcs applies only to the PCS profile")
		}
		if len(o.Sources) != 0 {
			return InstanceConfig{}, errors.New("options: sources applies only to the LINK profile")
		}
		cfg = InstanceConfig{Interface: iface, Options: o}
	}
	if err != nil {
		return InstanceConfig{}, err
	}
	return noteConfigured(cfg), nil
}

func finishLowVoltage(iface string, o Options) (InstanceConfig, error) {
	if err := requireCache(o.CacheAge); err != nil {
		return InstanceConfig{}, err
	}
	if o.PCS != nil {
		return InstanceConfig{}, errors.New("options: pcs applies only to the PCS profile")
	}
	if len(o.Sources) != 0 {
		return InstanceConfig{}, errors.New("options: sources applies only to the LINK profile")
	}
	return InstanceConfig{Interface: iface, Options: o}, nil
}

func requireCache(age time.Duration) error {
	if age <= 0 {
		return errors.New("options: cache_age is required")
	}
	if age >= time.Duration(math.MaxInt64) {
		return errors.New("options: cache_age cannot be retained")
	}
	return nil
}

func finishPCS(iface string, o Options, routeSeen map[string]bool) (InstanceConfig, error) {
	if err := requireCache(o.CacheAge); err != nil {
		return InstanceConfig{}, err
	}
	if len(o.Sources) != 0 {
		return InstanceConfig{}, errors.New("options: sources applies only to the LINK profile")
	}
	if o.PCS == nil {
		return InstanceConfig{}, errors.New("options: pcs is required")
	}
	if err := requireExtendedPCSRoute(*o.PCS, routeSeen); err != nil {
		return InstanceConfig{}, err
	}
	id, err := probeIdentity(iface)
	if err != nil {
		return InstanceConfig{}, err
	}
	if _, err := NewPCSSelection(id, *o.PCS); err != nil {
		return InstanceConfig{}, fmt.Errorf("options: %w", err)
	}
	contexts, err := parseContexts(o.Context)
	if err != nil {
		return InstanceConfig{}, err
	}
	if len(contexts) != 1 {
		return InstanceConfig{}, errors.New("options: context requires one entry")
	}
	id, err = canbus.NewInterfaceIdentity(iface, contexts[0].InterfaceIndex)
	if err != nil {
		return InstanceConfig{}, err
	}
	if _, err := NewPCSSelection(id, *o.PCS); err != nil {
		return InstanceConfig{}, fmt.Errorf("options: %w", err)
	}
	return InstanceConfig{Interface: iface, Options: o, Context: contexts}, nil
}

func finishLINK(iface string, o Options) (InstanceConfig, error) {
	if err := requireCache(o.CacheAge); err != nil {
		return InstanceConfig{}, err
	}
	if o.PCS != nil {
		return InstanceConfig{}, errors.New("options: pcs applies only to the PCS profile")
	}
	if len(o.Sources) == 0 {
		return InstanceConfig{}, errors.New("options: sources is required")
	}
	id, err := probeIdentity(iface)
	if err != nil {
		return InstanceConfig{}, err
	}
	if _, err := NewLINKSelections(id, o.Sources); err != nil {
		return InstanceConfig{}, fmt.Errorf("options: %w", err)
	}
	contexts, err := parseContexts(o.Context)
	if err != nil {
		return InstanceConfig{}, err
	}
	if len(contexts) != len(o.Sources) {
		return InstanceConfig{}, errors.New("options: context requires one entry per source")
	}
	for n := 1; n < len(contexts); n++ {
		if contexts[n].InterfaceIndex != contexts[0].InterfaceIndex {
			return InstanceConfig{}, fmt.Errorf("options: context[%d].interface_index differs from context[0]", n)
		}
	}
	id, err = canbus.NewInterfaceIdentity(iface, contexts[0].InterfaceIndex)
	if err != nil {
		return InstanceConfig{}, err
	}
	if _, err := NewLINKSelections(id, o.Sources); err != nil {
		return InstanceConfig{}, fmt.Errorf("options: %w", err)
	}
	return InstanceConfig{Interface: iface, Options: o, Context: contexts}, nil
}

// RequireResolvedSelections checks the result of a successful ParseConfig for
// callers that require a resolved native contract before explicit enablement.
// It uses the configured interface name and index, opens no interface, and
// returns nil for profiles other than PCS and LINK. An unresolved LINK error
// identifies the zero-based index in the configured source list.
func (c InstanceConfig) RequireResolvedSelections() error {
	if c.Options.Profile != ProfilePCS && c.Options.Profile != ProfileLINK {
		return nil
	}
	id, err := c.receiverIdentity()
	if err != nil {
		return err
	}
	if c.Options.Profile == ProfilePCS {
		selection, err := NewPCSSelection(id, *c.Options.PCS)
		if err != nil {
			return err
		}
		if selection.SelectionGroup() == "" {
			return errors.New("unsupported explicit native selection")
		}
		return nil
	}
	selections, err := NewLINKSelections(id, c.Options.Sources)
	if err != nil {
		return err
	}
	for i, entry := range selections.Entries {
		if entry.Selection.SelectionGroup() == "" {
			return fmt.Errorf("context[%d]: unsupported explicit native selection", i)
		}
	}
	return nil
}

func projectCommandIDs(profile Profile) []string {
	switch profile {
	case ProfilePCS:
		ids := make([]string, 0, len(pcs.Commands())+len(pcs.ExtendedCommands()))
		for _, row := range pcs.Commands() {
			ids = append(ids, row.ID)
		}
		for _, row := range pcs.ExtendedCommands() {
			ids = append(ids, row.ID)
		}
		return ids
	case ProfileLINK:
		ids := make([]string, 0, len(link.Commands()))
		for _, row := range link.Commands() {
			ids = append(ids, row.ID)
		}
		return ids
	case ProfileGree:
		return greeCommandIDs()
	default:
		return nil
	}
}

func (i *instance) projectDecoder(identity canbus.InterfaceIdentity) (decoder, error) {
	switch i.config.Options.Profile {
	case ProfilePCS:
		if i.config.Options.PCS == nil {
			return nil, errors.New("options: pcs is required")
		}
		if _, err := NewPCSSelection(identity, *i.config.Options.PCS); err != nil {
			return nil, err
		}
	case ProfileLINK:
		if _, err := NewLINKSelections(identity, i.config.Options.Sources); err != nil {
			return nil, err
		}
	case ProfileGree:
		return i.greeDecoder(identity)
	default:
		return nil, fmt.Errorf("unsupported profile %q", i.config.Options.Profile)
	}
	return func(e canbusreg.Evidence) (any, bool) {
		ev, reason, err := i.projectProfileEvaluation(e)
		return ev, err == nil && reason == "" && len(ev) > 0
	}, nil
}

func (i *instance) projectEvaluations(e canbusreg.Evidence) (map[string]roweval.Evaluation, error) {
	ev, _, err := i.projectProfileEvaluation(e)
	return ev, err
}

func (i *instance) projectProfileEvaluation(e canbusreg.Evidence) (map[string]roweval.Evaluation, roweval.Reason, error) {
	return i.projectNamedEvaluation(e, nil)
}

// conditionNames collects the condition names of the rows of one evaluation,
// keyed by row identifier. A nil collection takes none.
type conditionNames map[string]string

func (c conditionNames) add(names map[string]string, suffix string) {
	if c == nil {
		return
	}
	for id, name := range names {
		c[id+suffix] = name
	}
}

func (i *instance) projectNamedEvaluation(e canbusreg.Evidence, names conditionNames) (map[string]roweval.Evaluation, roweval.Reason, error) {
	switch i.config.Options.Profile {
	case ProfilePCS:
		return i.evaluatePCSNamed(e, names)
	case ProfileLINK:
		return i.evaluateLINKNamed(e, names)
	default:
		return nil, "", nil
	}
}

// pcsInput carries the configured selection and its association context.
// The context supplies the publisher, measurement, temperature and sensor-count
// assertions. Topology association is retained on the context and is not an
// input of the row evaluators.
func pcsInput(sel canbusreg.Selection, e canbusreg.Evidence, ctx associationContext) canbusreg.PCSStandardPCSInput {
	in := canbusreg.PCSStandardPCSInput{
		LINKInput:         linkContext(sel.SelectionSpecValue(), e),
		PublisherResolved: ctx.PublisherResolved,
		MeasurementValid:  ctx.MeasurementValid,
		TemperatureValid:  ctx.TemperatureValid,
		CountValid:        ctx.Sensors.CountValid,
		Count:             uint16(ctx.Sensors.Count),
	}
	in.FieldAge = ctx.FieldAge
	return in
}

func linkContext(c canbusreg.SelectionSpec, e canbusreg.Evidence) canbusreg.LINKInput {
	return canbusreg.LINKInput{
		Evidence: e, Epoch: c.Epoch, Direction: c.Direction, Scope: c.Scope, Bank: c.Bank,
		Endpoint: c.Endpoint, Group: c.Group, Slot: c.Slot,
	}
}

func (i *instance) evaluatePCS(e canbusreg.Evidence) (map[string]roweval.Evaluation, roweval.Reason, error) {
	return i.evaluatePCSNamed(e, nil)
}

func (i *instance) evaluatePCSNamed(e canbusreg.Evidence, names conditionNames) (map[string]roweval.Evaluation, roweval.Reason, error) {
	if i.config.Options.PCS == nil {
		return nil, "", errors.New("options: pcs is required")
	}
	if !i.ownsRecord(e) {
		return nil, "", nil
	}
	id, err := i.config.receiverIdentity()
	if err != nil {
		return nil, "", err
	}
	sel, err := NewPCSSelection(id, *i.config.Options.PCS)
	if err != nil {
		return nil, "", err
	}
	ctx := i.contextAt(0)
	in := pcsInput(sel, e, ctx)
	frame := e.Frame.ID()
	if frame.Extended() {
		return i.evaluatePCSExtended(sel, in, e, names)
	}
	switch frame.Value() {
	case 0x311, 0x313, 0x314:
		return i.evaluatePCSBasic(sel, in, e)
	case 0x312:
		return i.evaluatePCSSummary(sel, in, e, names)
	case 0x315, 0x316, 0x317, 0x318:
		// Positions 5 to 8 read Count as the cell count. The standard input's
		// Count is the sensor count, so the gauge input takes the cell assertion.
		gauge := identityInput(in, ctx)
		gauge.Count = uint16(ctx.Cells.Count)
		gauge.CountValid = ctx.Cells.CountValid
		res, reason, err := pcs.EvaluateGauge(sel, gauge)
		names.add(res.Names, "")
		return res.Rows, reason, err
	case 0x319, 0x322, 0x330:
		res, reason, err := pcs.EvaluateExtrema(sel, in)
		if err != nil || reason != "" || frame.Value() != 0x319 {
			return res.Rows, reason, err
		}
		rows, err := attachCellCandidates(i, link.PCSBoundTable(), e, pcs.ExtremaQualifiers(sel, in), pcs.Descriptors(), res.Rows)
		return rows, "", err
	case 0x320, 0x321, 0x323, 0x324, 0x325:
		return i.evaluatePCSIdentity(sel, identityInput(in, ctx), e, names)
	case 0x326, 0x327, 0x333, 0x334:
		slot := slotInput(in, ctx)
		res, reason, err := pcs.EvaluateSlots(sel, slot)
		if err != nil || reason != "" || frame.Value() != 0x327 {
			return res.Rows, reason, err
		}
		rows, err := attachCellCandidates(i, link.PCSBoundTable(), e, pcs.SlotQualifiers(sel, slot), pcs.Descriptors(), res.Rows)
		return rows, "", err
	default:
		return nil, "", nil
	}
}

func (i *instance) evaluatePCSBasic(sel canbusreg.Selection, in canbusreg.PCSStandardPCSInput, e canbusreg.Evidence) (map[string]roweval.Evaluation, roweval.Reason, error) {
	res, reason, err := pcs.Evaluate(sel, in)
	if err != nil || reason != "" {
		return res.Rows, reason, err
	}
	table := pcs.BoundTable()
	extra, err := candidatesOf(table, e, pcs.Qualifiers(sel, in), pcs.Descriptors(), i.projectTemplate(e, policyOf(table.Bindings), ""), projectRoles(i.key, "", table.Bindings), func(at pcs.Selector) bool {
		return at.Identifier == e.Frame.ID().Value() && at.Extended == e.Frame.ID().Extended() && at.DLC == e.Frame.DLC() && at.RawDLC == e.Frame.RawDLC()
	})
	if err != nil {
		return nil, "", err
	}
	return mergeCandidates(res.Rows, extra), "", nil
}

// evaluatePCSSummary keeps the summary word and evaluates the summary bits.
// The word rows come from the standard table. The bit members, including
// growatt.bms.pcs.standard.312.A/0, come only from EvaluateSummaryBits.
func (i *instance) evaluatePCSSummary(sel canbusreg.Selection, in canbusreg.PCSStandardPCSInput, e canbusreg.Evidence, names conditionNames) (map[string]roweval.Evaluation, roweval.Reason, error) {
	rows, reason, err := i.evaluatePCSBasic(sel, in, e)
	if err != nil || reason != "" {
		return rows, reason, err
	}
	bits, bitReason, err := pcs.EvaluateSummaryBits(sel, canbusreg.PCSSummaryPCSInput{PCSStandardPCSInput: in})
	if err != nil || bitReason != "" {
		return rows, bitReason, err
	}
	names.add(bits.Names, "")
	return mergeCandidates(rows, bits.Rows), "", nil
}

// evaluatePCSIdentity keeps the identity rows. Frame 0x323 also carries the
// summary bits. A bit rejection leaves those identity rows and an empty reason.
func (i *instance) evaluatePCSIdentity(sel canbusreg.Selection, in canbusreg.PCSIdentityPCSInput, e canbusreg.Evidence, names conditionNames) (map[string]roweval.Evaluation, roweval.Reason, error) {
	res, reason, err := pcs.EvaluateIdentity(sel, in)
	if err != nil || reason != "" || e.Frame.ID().Value() != 0x323 {
		return res.Rows, reason, err
	}
	bits, bitReason, bitErr := pcs.EvaluateSummaryBits(sel, canbusreg.PCSSummaryPCSInput{PCSStandardPCSInput: in.PCSStandardPCSInput})
	if bitErr != nil {
		return nil, "", bitErr
	}
	if bitReason != "" {
		return res.Rows, "", nil
	}
	names.add(bits.Names, "")
	return mergeCandidates(res.Rows, bits.Rows), "", nil
}

func (i *instance) evaluateLINK(e canbusreg.Evidence) (map[string]roweval.Evaluation, roweval.Reason, error) {
	return i.evaluateLINKNamed(e, nil)
}

func (i *instance) evaluateLINKNamed(e canbusreg.Evidence, names conditionNames) (map[string]roweval.Evaluation, roweval.Reason, error) {
	if !i.ownsRecord(e) {
		return nil, "", nil
	}
	id, err := i.config.receiverIdentity()
	if err != nil {
		return nil, "", err
	}
	sels, err := NewLINKSelections(id, i.config.Options.Sources)
	if err != nil {
		return nil, "", err
	}
	address := uint8(e.Frame.ID().Value())
	entry, ok := sels.Lookup(address)
	if !ok {
		return nil, "", nil
	}
	idx := 0
	for n, item := range sels.Entries {
		if item.Source == address {
			idx = n
			break
		}
	}
	ctx := i.contextAt(idx)
	in := linkContext(entry.Selection.SelectionSpecValue(), e)
	in.FieldAge = ctx.FieldAge
	res, reason, err := linkObservation(entry, in, ctx)
	names.add(res.Names, fmt.Sprintf(".%02X", entry.Source))
	if err != nil || reason != "" {
		return qualifySource(res.Rows, entry.Source), reason, err
	}
	if entry.Coordinator {
		return qualifySource(res.Rows, entry.Source), "", nil
	}
	family := uint16(e.Frame.ID().Value() >> 16)
	table := link.BoundTable()
	q := link.Qualifiers(entry.Selection, in)
	if family == 0x1862 || family == 0x180b {
		table = link.BoundFineTable()
		q = link.FineQualifiers(entry.Selection, in, ctx.summaryGates())
	}
	source := fmt.Sprintf("%02X", entry.Source)
	extra, err := candidatesOf(table, e, q, link.Descriptors(), i.projectTemplate(e, policyOf(table.Bindings), source), projectRoles(i.key, source, table.Bindings), func(at link.Selector) bool {
		return at.Family == family && at.Extended == e.Frame.ID().Extended() && at.DLC == e.Frame.DLC() && at.RawDLC == e.Frame.RawDLC()
	})
	if err != nil {
		return nil, "", err
	}
	if family == 0x1806 {
		cells := link.CellBoundTable()
		cellExtra, err := candidatesOf(cells, e, q, link.Descriptors(), i.projectTemplate(e, policyOf(cells.Bindings), source), cellRoles(i.key, source, cells.Bindings), func(at link.Selector) bool {
			return at.Family == family && at.Extended == e.Frame.ID().Extended() && at.DLC == e.Frame.DLC() && at.RawDLC == e.Frame.RawDLC()
		})
		if err != nil {
			return nil, "", err
		}
		extra = mergeCandidates(extra, cellExtra)
	}
	rows := qualifySource(mergeCandidates(res.Rows, extra), entry.Source)
	qualifyPackDimension(rows, source)
	return rows, "", nil
}

func linkObservation(entry LINKEntry, in canbusreg.LINKInput, ctx associationContext) (link.Result, roweval.Reason, error) {
	if entry.Coordinator {
		return link.EvaluateAggregate(entry.Selection, in)
	}
	switch uint16(in.Evidence.Frame.ID().Value() >> 16) {
	case 0x1862, 0x180b:
		res, reason, err := link.EvaluateFine(entry.Selection, in, ctx.summaryGates())
		if err != nil || reason != "" {
			return res, reason, err
		}
		markInvalidDisposition(res.Rows, ctx)
		return res, "", nil
	case 0x1810, 0x1811, 0x1812, 0x1813:
		return link.EvaluateVector(entry.Selection, in, link.VectorState{Kind: "cells", Count: ctx.Cells.Count, CountValid: ctx.Cells.CountValid}, ctx.cellGates())
	case 0x1830:
		res, reason, err := link.EvaluateVector(entry.Selection, in, link.VectorState{Kind: "temperatures", Count: ctx.Sensors.Count, CountValid: ctx.Sensors.CountValid}, ctx.sensorGates())
		if err != nil || reason != "" || ctx.TemperatureValid {
			return res, reason, err
		}
		// A false temperature assertion withholds the typed channel values.
		// The sensor count and the channel gates do not accept them alone.
		for id, ev := range res.Rows {
			if ev.Native == nil || ev.Native.Value == nil {
				continue
			}
			native := *ev.Native
			native.Value = nil
			native.Unit = ""
			native.Disposition = "raw"
			ev.Native = &native
			res.Rows[id] = ev
			if res.Grades != nil {
				res.Grades[id] = "Unknown"
			}
		}
		return res, "", nil
	case 0x1809, 0x18fb:
		return link.EvaluateIdentity(entry.Selection, in)
	case 0x1850, 0x1851, 0x1852, 0x1853, 0x1861, 0x1869:
		return link.EvaluateDiagnostics(entry.Selection, in)
	default:
		return link.Evaluate(entry.Selection, in)
	}
}

// nativeValidity is the namespace status of one native row. A refusal reason
// is invalid, and a row with no value is absent. A vector position the hook
// withholds carries outside_domain plus its own disposition. unconfigured and
// absent stay those statuses; any other refusal stays invalid.
func nativeValidity(n *roweval.Native, hasValue bool) string {
	if n.Reason == roweval.ReasonOutsideDomain {
		switch n.Disposition {
		case "unconfigured", "absent":
			return n.Disposition
		}
	}
	if n.Reason != "" {
		return "invalid"
	}
	if !hasValue {
		return "absent"
	}
	return "good"
}

// markInvalidDisposition records a reason on a fine word the summary decoder
// refused. The evaluator copies that refusal onto the disposition and leaves
// the reason empty. An empty reason publishes the raw word as a good reading,
// and the namespace retains the last accepted value only when a reason is set.
// An explicitly invalid temperature assertion also refuses configured summary
// measurements whose disposition fell back to raw.
func markInvalidDisposition(rows map[string]roweval.Evaluation, ctx associationContext) {
	for id, ev := range rows {
		if ev.Native == nil || ev.Native.Reason != "" {
			continue
		}
		native := *ev.Native
		switch {
		case rejectedFineDisposition(native.Disposition):
			native.Reason = roweval.Reason(native.Disposition)
		case native.Disposition == "raw" && !ctx.TemperatureValid && configuredSummaryMeasurement(id, ctx):
			native.Reason = "invalid"
		default:
			continue
		}
		ev.Native = &native
		rows[id] = ev
	}
}

func configuredSummaryMeasurement(id string, ctx associationContext) bool {
	switch id {
	case "growatt.bms.link.1862.maximum":
		return ctx.Sensors.Gates[0].Configured
	case "growatt.bms.link.1862.minimum":
		return ctx.Sensors.Gates[1].Configured
	case "growatt.bms.link.1862.mean":
		return ctx.Sensors.Gates[2].Configured
	default:
		return false
	}
}

func rejectedFineDisposition(disposition string) bool {
	switch disposition {
	case "absent", "invalid", "unsupported", "stale", "conflict":
		return true
	default:
		return false
	}
}

// qualifySource keeps each LINK module's native reading under its own source.
// Fact candidate identifiers are already source-qualified and stay as they are.
func qualifySource(rows map[string]roweval.Evaluation, source uint8) map[string]roweval.Evaluation {
	if len(rows) == 0 {
		return rows
	}
	suffix := fmt.Sprintf(".%02X", source)
	out := make(map[string]roweval.Evaluation, len(rows))
	for id, ev := range rows {
		out[id+suffix] = ev
	}
	return out
}

func (i *instance) projectTemplate(e canbusreg.Evidence, policy semreg.PolicyID, source string) semreg.FactCandidate {
	tpl := i.template(e)
	age := int64(i.config.Options.CacheAge)
	tpl.FreshnessPolicy.PolicyID = policy
	tpl.FreshnessPolicy.FreshForNS = semreg.Uint64(strconv.FormatInt(age, 10))
	tpl.FreshnessPolicy.RetainForNS = semreg.Uint64(strconv.FormatInt(age+1, 10))
	if source != "" {
		tpl.CandidateID = semreg.CandidateID(string(tpl.CandidateID) + "." + source)
		binding := semreg.NativeBindingID("binding." + string(i.key) + "." + source)
		tpl.BindingID = &binding
		tpl.Origin.BindingID = &binding
	}
	return tpl
}

func policyOf(rows []roweval.BindingRow) semreg.PolicyID {
	for _, row := range rows {
		if row.Read != nil && row.Read.Policy != "" {
			return row.Read.Policy
		}
	}
	return ""
}

func projectRoles(instance semdriver.InstanceKey, source string, bindings []roweval.BindingRow) roweval.Roles {
	suffix := "pack"
	if source != "" {
		suffix += "." + source
	}
	capability := semreg.CapabilityInstanceID("capability." + string(instance) + "." + suffix)
	return roweval.Roles{
		Subjects: map[string]roweval.RoleBinding{
			"pack": {ServiceInstance: semreg.ServiceInstanceID("service." + string(instance) + "." + suffix), CapabilityInstance: &capability},
		},
		Catalog: roleCatalog(bindings),
	}
}

func candidatesOf[S any](table roweval.Table[S], e canbusreg.Evidence, q roweval.Qualifiers, desc roweval.Descriptors[S], template semreg.FactCandidate, roles roweval.Roles, match func(S) bool) (map[string]roweval.Evaluation, error) {
	out := map[string]roweval.Evaluation{}
	for _, row := range table.Native {
		if row.ID == "" || !match(row.At) {
			continue
		}
		one := template
		one.CandidateID = semreg.CandidateID(string(template.CandidateID) + "." + row.ID)
		if link.DirectionUnstated(row.ID) || pcs.DirectionUnstated(row.ID) {
			one.Quality.Reasons = append(slices.Clone(one.Quality.Reasons), semreg.ReasonDirectionUnstated)
			slices.Sort(one.Quality.Reasons)
		}
		ev, err := roweval.Evaluate(table, roweval.Acquired[S]{
			Template: one, Roles: roles, Qualifiers: q, Descriptors: desc, Selector: row.At, Payload: e.Frame.Data(),
			Receipt: roweval.Receipt{ReceivedAt: one.Times.ReceivedAt, Monotonic: one.Times.ReceiptMonotonic},
		})
		if err != nil {
			return nil, err
		}
		// Rows that share a selector are evaluated once for that selector. Keeping
		// the candidate under every iterated row publishes the same fact twice.
		if ev.Candidate != nil && ev.Native != nil && ev.Native.RowID == row.ID {
			out[row.ID] = ev
		}
	}
	return out, nil
}

// qualifyPackDimension names each LINK module's pack by its source address.
// The row binding stores the role name, so two modules would otherwise share
// one pack fact key.
func qualifyPackDimension(rows map[string]roweval.Evaluation, source string) {
	if source == "" {
		return
	}
	label := linkPackLabel(source)
	for id, ev := range rows {
		if ev.Candidate == nil {
			continue
		}
		cand := *ev.Candidate
		dims := make([]semreg.Dimension, len(cand.Key.Dimensions))
		copy(dims, cand.Key.Dimensions)
		wrote := false
		for i := range dims {
			if dims[i].ID != "storage.dimension.pack" || dims[i].Value.Text == nil {
				continue
			}
			text := label
			dims[i].Value.Text = &text
			wrote = true
		}
		if !wrote {
			continue
		}
		cand.Key.Dimensions = dims
		ev.Candidate = &cand
		rows[id] = ev
	}
}

func linkPackLabel(source string) string { return "pack." + source }

func mergeCandidates(rows, extra map[string]roweval.Evaluation) map[string]roweval.Evaluation {
	if len(extra) == 0 {
		return rows
	}
	if rows == nil {
		rows = map[string]roweval.Evaluation{}
	}
	for id, ev := range extra {
		cur := rows[id]
		cur.Candidate, cur.Subject = ev.Candidate, ev.Subject
		if cur.Native == nil {
			cur.Native = ev.Native
		}
		rows[id] = cur
	}
	return rows
}

func (b *nsBook) bindInstanceRows(node semdriver.NodeRef) error {
	switch b.inst.config.Options.Profile {
	case ProfilePCS, ProfileLINK:
		return b.bindProjectRows(node)
	default:
		return b.bindRows(node)
	}
}

func (b *nsBook) bindProjectRows(node semdriver.NodeRef) error {
	id, err := b.inst.config.receiverIdentity()
	if err != nil {
		return err
	}
	rows, err := projectNativeRows(b.inst.config, id)
	if err != nil {
		return err
	}
	ids := make([]string, 0, len(rows))
	units := map[string]string{}
	scopes := map[string]string{}
	for _, row := range rows {
		if _, ok := units[row.id]; ok {
			continue
		}
		units[row.id] = row.unit
		scopes[row.id] = row.scope
		ids = append(ids, row.id)
	}
	sort.Strings(ids)
	b.mu.Lock()
	for _, local := range ids {
		if _, ok := b.rows[local]; !ok {
			b.rows[local] = nsRow{unit: units[local], validity: "absent"}
		}
	}
	b.mu.Unlock()
	fallback := projectScope(b.inst.config.Options)
	for _, local := range ids {
		scope := scopes[local]
		if scope == "" {
			scope = fallback
		}
		if err := b.bind(node, readingSpec(local, "canbusreg.native.row", units[local], scope)); err != nil {
			return err
		}
	}
	return nil
}

type namedRow struct {
	id, unit, scope string
}

func projectNativeRows(cfg InstanceConfig, id canbus.InterfaceIdentity) ([]namedRow, error) {
	o := cfg.Options
	switch o.Profile {
	case ProfilePCS:
		if o.PCS == nil {
			return nil, errors.New("options: pcs is required")
		}
		sel, err := NewPCSSelection(id, *o.PCS)
		if err != nil {
			return nil, err
		}
		ctx := associationContext{}
		if len(cfg.Context) > 0 {
			ctx = cfg.Context[0]
		}
		return admitRows(pcs.CombinedTable().Native, []roweval.Qualifiers{pcs.Qualifiers(sel, pcsInput(sel, canbusreg.Evidence{}, ctx))}), nil
	case ProfileLINK:
		sels, err := NewLINKSelections(id, o.Sources)
		if err != nil {
			return nil, err
		}
		frame := quietFrame()
		var rows []namedRow
		for n, entry := range sels.Entries {
			ctx := associationContext{}
			if n < len(cfg.Context) {
				ctx = cfg.Context[n]
			}
			in := linkContext(entry.Selection.SelectionSpecValue(), canbusreg.Evidence{Frame: frame})
			in.FieldAge = ctx.FieldAge
			q := link.FineQualifiers(entry.Selection, in, ctx.summaryGates())
			suffix := fmt.Sprintf(".%02X", entry.Source)
			scope := entry.Selection.SelectionSpecValue().Scope
			for _, row := range admitRows(link.AllTable().Native, []roweval.Qualifiers{q}) {
				row.id += suffix
				row.scope = scope
				rows = append(rows, row)
			}
		}
		return rows, nil
	default:
		return nil, nil
	}
}

func admitRows[S any](rows []roweval.NativeRow[S], qs []roweval.Qualifiers) []namedRow {
	seen := map[string]bool{}
	out := make([]namedRow, 0, len(rows))
	for _, row := range rows {
		if row.ID == "" || seen[row.ID] || !anySelection(row.When, qs) {
			continue
		}
		seen[row.ID] = true
		out = append(out, namedRow{id: row.ID, unit: row.Unit})
	}
	return out
}

func anySelection(when roweval.When, qs []roweval.Qualifiers) bool {
	for _, q := range qs {
		if selectionAdmits(when, q) {
			return true
		}
	}
	return false
}

func selectionAdmits(when roweval.When, q roweval.Qualifiers) bool {
	for key, want := range when.Equal {
		if _, keep := selectionKeys[key]; !keep {
			continue
		}
		if q.Values[key] != want {
			return false
		}
	}
	return true
}

func projectScope(o Options) string {
	switch o.Profile {
	case ProfilePCS:
		if o.PCS != nil && (o.PCS.Scope == "local" || o.PCS.Scope == "aggregate") {
			return o.PCS.Scope
		}
	case ProfileLINK:
		for _, entry := range o.Sources {
			if entry.Direction != coordinatorDirection {
				return "local"
			}
		}
		if len(o.Sources) > 0 {
			return coordinatorScope
		}
	}
	return "instance"
}

func quietFrame() canbus.Frame {
	id, err := canbus.NewExtendedID(0x18000000)
	if err != nil {
		return canbus.Frame{}
	}
	frame, err := canbus.NewFrame(id, make([]byte, 8))
	if err != nil {
		return canbus.Frame{}
	}
	return frame
}
