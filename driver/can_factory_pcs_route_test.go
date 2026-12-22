package driver

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/roweval"

	canbusreg "github.com/Project-Helianthus/helianthus-canbusreg"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/pcs"
)

const packVoltageRow = "growatt.bms.pcs.extended19.1902.pack_voltage"

// extendedRouteSelection is a local extended selection. Destination 0xF2 and
// source 2 are distinct, so a swapped assignment does not match a frame that
// uses this route.
func extendedRouteSelection() PCSSelection {
	sel := standardPCS()
	sel.Flavor = "pcs-extended19"
	sel.Release = "0006"
	sel.RouteSet = true
	sel.Destination = 0xF2
	sel.Source = 2
	return sel
}

func pcsWithRoute(fragment string) string {
	body := strings.Replace(pcsSelectionJSON, `"epoch":4`, fragment+`,"epoch":4`, 1)
	return `{"profile":"growatt-bms-can-pcs","cache_age":1000000000,"pcs":` + body + `,"context":[` + openText(1) + `]}`
}

// pcsMerged appends a second pcs member. The decoder would merge every case
// variant into one selection.
func pcsMerged(fragment, later string) string {
	return strings.Replace(pcsWithRoute(fragment), `,"context":`, `,"PCS":`+later+`,"context":`, 1)
}

// pcsNullThenComplete places a null PCS member between two pcs objects.
// The decoder would clear the selection on that null and keep the later object.
func pcsNullThenComplete(fragment, source string) string {
	later := strings.Replace(pcsSelectionJSON, `"epoch":4`, `"source":`+source+`,"route_set":true,"destination":242,"epoch":4`, 1)
	return strings.Replace(pcsWithRoute(fragment), `,"context":`, `,"PCS":null,"pcs":`+later+`,"context":`, 1)
}

func planRoute(t *testing.T, key string, sel PCSSelection) *instance {
	t.Helper()
	raw, err := marshalProject(Options{Profile: ProfilePCS, CacheAge: time.Second, PCS: &sel})
	if err != nil {
		t.Fatal(err)
	}
	return plannedNamespace(t, key, "can0", string(raw))
}

func refuseRoute(t *testing.T, options, needle string) {
	t.Helper()
	requireOptionError(t, options, needle)
}

// TestExtendedPCSRouteMembersAreStrict covers route_set, destination and source.
// A duplicate, including a case alias, is accepted if the walk keeps the last
// value. Null is accepted if the decoder's zero is kept. A mistyped value or a
// value outside 0..255 is accepted if the integer or boolean conversion is
// skipped. Swapping destination and source passes the selection check only when
// NewPCSSelection drops one of them.
func TestExtendedPCSRouteMembersAreStrict(t *testing.T) {
	cfg, err := parseOptions(t, pcsWithRoute(`"route_set":true,"destination":242,"source":2`))
	if err != nil {
		t.Fatal(err)
	}
	got := cfg.Options.PCS
	if got == nil || !got.RouteSet || got.Destination != 242 || got.Source != 2 || got.Destination == got.Source {
		t.Fatalf("route %+v", got)
	}
	id, err := canbus.NewInterfaceIdentity("can0", cfg.Context[0].InterfaceIndex)
	if err != nil {
		t.Fatal(err)
	}
	sel, err := NewPCSSelection(id, *got)
	if err != nil {
		t.Fatal(err)
	}
	spec := sel.SelectionSpecValue()
	if !spec.RouteSet || spec.Destination != got.Destination || spec.Source != got.Source {
		t.Fatalf("selection route %+v", spec)
	}
	for _, fragment := range []string{
		`"route_set":false,"destination":0,"source":0`,
		`"route_set":true,"destination":255,"source":255`,
	} {
		parsed, err := parseOptions(t, pcsWithRoute(fragment))
		if err != nil {
			t.Fatalf("%s: %v", fragment, err)
		}
		if parsed.Options.PCS == nil {
			t.Fatal("pcs missing")
		}
	}
	top, err := parseOptions(t, pcsWithRoute(`"route_set":true,"destination":255,"source":0`))
	if err != nil || top.Options.PCS.Destination != 255 || top.Options.PCS.Source != 0 {
		t.Fatalf("bounds %+v %v", top.Options.PCS, err)
	}
	refusals := []struct{ options, needle string }{
		{pcsWithRoute(`"route_set":true,"destination":242,"source":2,"nope":1`), "unknown field"},
		{pcsWithRoute(`"route_set":true,"destination":242,"source":2,"source":3`), "pcs.source is duplicated"},
		{pcsWithRoute(`"route_set":true,"destination":242,"source":2,"Source":3`), "pcs.source is duplicated"},
		{pcsWithRoute(`"route_set":true,"destination":242,"Destination":1,"source":2`), "pcs.destination is duplicated"},
		{pcsWithRoute(`"route_set":true,"Route_Set":false,"destination":242,"source":2`), "pcs.route_set is duplicated"},
		{pcsWithRoute(`"route_set":true,"destination":242,"source":null`), "pcs.source is null"},
		{pcsWithRoute(`"route_set":true,"destination":null,"source":2`), "pcs.destination is null"},
		{pcsWithRoute(`"route_set":null,"destination":242,"source":2`), "pcs.route_set is null"},
		{pcsWithRoute(`"route_set":true,"destination":242,"source":"2"`), "source"},
		{pcsWithRoute(`"route_set":true,"destination":242,"source":1.5`), "source"},
		{pcsWithRoute(`"route_set":true,"destination":242,"source":true`), "source"},
		{pcsWithRoute(`"route_set":true,"destination":"242","source":2`), "destination"},
		{pcsWithRoute(`"route_set":1,"destination":242,"source":2`), "route_set"},
		{pcsWithRoute(`"route_set":"true","destination":242,"source":2`), "route_set"},
		{pcsWithRoute(`"route_set":true,"destination":242,"source":256`), "source"},
		{pcsWithRoute(`"route_set":true,"destination":242,"source":-1`), "source"},
		{pcsWithRoute(`"route_set":true,"destination":256,"source":2`), "destination"},
		{pcsWithRoute(`"route_set":true,"destination":-1,"source":2`), "destination"},
	}
	for _, tc := range refusals {
		_, err := parseOptions(t, tc.options)
		if err == nil || !strings.Contains(err.Error(), tc.needle) {
			t.Fatalf("%s: got %v, want %q", tc.needle, err, tc.needle)
		}
		if tc.needle == "source" || tc.needle == "destination" || tc.needle == "route_set" {
			if !strings.Contains(err.Error(), "cannot unmarshal") && !strings.Contains(err.Error(), "is mistyped") && !strings.Contains(err.Error(), "outside 0..255") {
				t.Fatalf("%s: %v", tc.needle, err)
			}
		}
	}
}

// TestExtendedPCSPlanRequiresTheRoute covers route_set, source and
// destination. Treating an omitted or false route as set, or an omitted
// source or destination as zero, would plan the extended instance and admit
// its clock command.
func TestExtendedPCSPlanRequiresTheRoute(t *testing.T) {
	body := strings.Replace(pcsSelectionJSON, `"flavor":"pcs-standard"`, `"flavor":"pcs-extended19"`, 1)
	omitted := `{"profile":"growatt-bms-can-pcs","cache_age":1000000000,"pcs":` + body + `,"context":[` + openText(1) + `]}`
	refuseRoute(t, omitted, "route")
	explicit := strings.Replace(body, `"epoch":4`, `"route_set":false,"destination":242,"source":2,"epoch":4`, 1)
	refuseRoute(t, `{"profile":"growatt-bms-can-pcs","cache_age":1000000000,"pcs":`+explicit+`,"context":[`+openText(1)+`]}`, "route")
	for _, fragment := range []string{
		`"route_set":true,"destination":242`,
		`"route_set":true,"source":2`,
	} {
		partial := strings.Replace(body, `"epoch":4`, fragment+`,"epoch":4`, 1)
		refuseRoute(t, `{"profile":"growatt-bms-can-pcs","cache_age":1000000000,"pcs":`+partial+`,"context":[`+openText(1)+`]}`, "route")
	}
	inst := planRoute(t, "extended-route-set", extendedRouteSelection())
	if inst.config.Options.PCS == nil || !inst.config.Options.PCS.RouteSet {
		t.Fatal("route was not kept")
	}
	standard := standardPCS()
	if _, err := parseOptions(t, pcsOptions("1000000000", "["+openText(1)+"]")); err != nil {
		t.Fatal(err)
	}
	standard.RouteSet = false
	if err := requireExtendedPCSRoute(standard, nil); err != nil {
		t.Fatal(err)
	}
}

func sameNatives(t *testing.T, got, want map[string]roweval.Evaluation) {
	t.Helper()
	if len(got) != len(want) || len(want) == 0 {
		t.Fatalf("rows %d, evaluator %d", len(got), len(want))
	}
	for id, ev := range want {
		gotEv, ok := got[id]
		if !ok || !reflect.DeepEqual(gotEv.Native, ev.Native) {
			t.Fatalf("%s native differs", id)
		}
	}
}

func assertNothing(t *testing.T, inst *instance, evidence canbusreg.Evidence) {
	t.Helper()
	rows, reason, err := inst.evaluatePCS(evidence)
	if err != nil || reason != "" || len(rows) != 0 {
		t.Fatalf("rows %d reason %q err %v", len(rows), reason, err)
	}
}

func directInput(t *testing.T, inst *instance, evidence canbusreg.Evidence) (canbusreg.Selection, canbusreg.LINKInput) {
	t.Helper()
	id, err := inst.config.receiverIdentity()
	if err != nil {
		t.Fatal(err)
	}
	sel, err := NewPCSSelection(id, *inst.config.Options.PCS)
	if err != nil {
		t.Fatal(err)
	}
	return sel, pcsInput(sel, evidence, inst.contextAt(0)).LINKInput
}

// TestExtendedPCSRowsFollowTheRoute covers destination and source. Ignoring
// destination, or ignoring source, in the selection would still return rows
// for a frame that changes only that byte. A standard or parallel flavor
// would return those rows if the extended evaluations were used for it.
func TestExtendedPCSRowsFollowTheRoute(t *testing.T) {
	payload := []byte{0x34, 0x12, 0x00, 0x00, 0x78, 0x56, 0xe8, 0x03}
	evidence := nsEvidence(t, "can0", 1, 1, time.Millisecond, 0x1902F202, true, payload)
	raw, err := marshalProject(Options{Profile: ProfilePCS, CacheAge: time.Second, PCS: ptrSelection(extendedRouteSelection())})
	if err != nil {
		t.Fatal(err)
	}
	inst, reg := registerPlanned(t, "extended-rows", "can0", string(raw))
	rows, reason, err := inst.evaluatePCS(evidence)
	if err != nil || reason != "" {
		t.Fatalf("reason %q err %v", reason, err)
	}
	sel, in := directInput(t, inst, evidence)
	want, wantReason, wantErr := pcs.EvaluateExtended(sel, in)
	if wantErr != nil || wantReason != "" {
		t.Fatalf("evaluator reason %q err %v", wantReason, wantErr)
	}
	sameNatives(t, rows, want.Rows)
	if _, ok := rows[packVoltageRow]; !ok || rows[packVoltageRow].Candidate == nil {
		t.Fatal("pack voltage was not published")
	}
	facts := publishFacts(t, inst, evidence)
	assertQuantity(t, facts, "storage.pack.voltage", "unit.volt", "466")
	for _, fact := range facts {
		if fact.Key.FactID == "storage.pack.voltage" && (fact.FreshnessPolicy.FreshForNS != "1000000000" || fact.FreshnessPolicy.RetainForNS != "1000000001") {
			t.Fatalf("window %+v", fact.FreshnessPolicy)
		}
	}
	inst.observeNamespace(evidence)
	body := readReading(t, reg, packVoltageRow)
	text, ok := nativeText(want.Rows[packVoltageRow].Native.Value)
	if !ok || body.Value == nil || *body.Value != text || body.Unit != want.Rows[packVoltageRow].Native.Unit {
		t.Fatalf("namespace %+v, want %s %s", body, text, want.Rows[packVoltageRow].Native.Unit)
	}
	sourceOnly := extendedRouteSelection()
	sourceOnly.Source = 3
	assertNothing(t, planRoute(t, "extended-source", sourceOnly), evidence)
	destinationOnly := extendedRouteSelection()
	destinationOnly.Destination = 0xF3
	assertNothing(t, planRoute(t, "extended-destination", destinationOnly), evidence)
	standard := extendedRouteSelection()
	standard.Flavor = "pcs-standard"
	assertNothing(t, planRoute(t, "extended-on-standard", standard), evidence)
	parallel := extendedRouteSelection()
	parallel.Flavor = "pcs-parallel"
	parallel.Bank = "parallel"
	parallel.Release = "0011"
	assertNothing(t, planRoute(t, "extended-on-parallel", parallel), evidence)
}

func ptrSelection(sel PCSSelection) *PCSSelection { return &sel }

// TestExtendedPCSFaultRowsFollowTheRoute covers the same destination and
// source fields on a fault frame. Returning the observation rows for this
// frame, or rows when only one route byte differs, would pass a comparison
// that used the observation evaluator.
func TestExtendedPCSFaultRowsFollowTheRoute(t *testing.T) {
	payload := []byte{0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00}
	evidence := nsEvidence(t, "can0", 1, 1, time.Millisecond, 0x1907F202, true, payload)
	inst := planRoute(t, "extended-faults", extendedRouteSelection())
	rows, reason, err := inst.evaluatePCS(evidence)
	if err != nil || reason != "" {
		t.Fatalf("reason %q err %v", reason, err)
	}
	sel, in := directInput(t, inst, evidence)
	want, wantReason, wantErr := pcs.EvaluateExtendedFaults(sel, in)
	if wantErr != nil || wantReason != "" {
		t.Fatalf("evaluator reason %q err %v", wantReason, wantErr)
	}
	sameNatives(t, rows, want.Rows)
	if _, ok := rows[packVoltageRow]; ok {
		t.Fatal("fault frame returned the pack voltage row")
	}
	if facts := publishFacts(t, inst, evidence); len(facts) != 0 {
		t.Fatalf("fault frame published %#v", facts)
	}
	sourceOnly := extendedRouteSelection()
	sourceOnly.Source = 3
	assertNothing(t, planRoute(t, "fault-source", sourceOnly), evidence)
	destinationOnly := extendedRouteSelection()
	destinationOnly.Destination = 0xF3
	assertNothing(t, planRoute(t, "fault-destination", destinationOnly), evidence)
	standard := extendedRouteSelection()
	standard.Flavor = "pcs-standard"
	assertNothing(t, planRoute(t, "fault-on-standard", standard), evidence)
	parallel := extendedRouteSelection()
	parallel.Flavor = "pcs-parallel"
	parallel.Bank = "parallel"
	parallel.Release = "0011"
	assertNothing(t, planRoute(t, "fault-on-parallel", parallel), evidence)
}

// TestStandardAndParallelIgnoreRouteMembers covers route_set, destination and
// source on the evaluations that already exist. Copying any of the three into
// the standard or parallel result would make the two calls differ.
func TestStandardAndParallelIgnoreRouteMembers(t *testing.T) {
	payload := []byte{0x14, 0xBE, 0xFF, 0xF6, 0xFF, 0xF6, 0x55, 0x63}
	evidence := nsEvidence(t, "can0", 1, 1, time.Millisecond, 0x313, false, payload)
	standard := planRoute(t, "standard-route", standardPCS())
	base, reason, err := standard.evaluatePCS(evidence)
	if err != nil || reason != "" || len(base) == 0 {
		t.Fatalf("standard rows %d reason %q err %v", len(base), reason, err)
	}
	for _, mutate := range []func(*PCSSelection){
		func(s *PCSSelection) { s.RouteSet = true },
		func(s *PCSSelection) {
			s.RouteSet = true
			s.Destination = 0xF2
			s.Source = 0x11
		},
		func(s *PCSSelection) {
			s.RouteSet = true
			s.Destination = 0x11
			s.Source = 0xF2
		},
	} {
		sel := standardPCS()
		mutate(&sel)
		standard.config.Options.PCS = &sel
		got, gotReason, gotErr := standard.evaluatePCS(evidence)
		if gotErr != nil || gotReason != reason || !reflect.DeepEqual(got, base) {
			t.Fatal("standard evaluation changed with the route")
		}
	}
	parallelSel := standardPCS()
	parallelSel.Flavor = "pcs-parallel"
	parallelSel.Bank = "parallel"
	parallelSel.Release = "0011"
	parallel := planRoute(t, "parallel-route", parallelSel)
	parallelBase, parallelReason, err := parallel.evaluatePCS(evidence)
	if err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*PCSSelection){
		func(s *PCSSelection) { s.RouteSet = true },
		func(s *PCSSelection) {
			s.RouteSet = true
			s.Destination = 0xF2
			s.Source = 0x11
		},
		func(s *PCSSelection) {
			s.RouteSet = true
			s.Destination = 0x11
			s.Source = 0xF2
		},
	} {
		sel := parallelSel
		mutate(&sel)
		parallel.config.Options.PCS = &sel
		got, gotReason, gotErr := parallel.evaluatePCS(evidence)
		if gotErr != nil || gotReason != parallelReason || !reflect.DeepEqual(got, parallelBase) {
			t.Fatal("parallel evaluation changed with the route")
		}
	}
}

func contractOf(cfg InstanceConfig) (pcs.ExtendedContract, bool) {
	return (&Path{config: cfg}).extendedContract()
}

// TestZeroSourceExtendedClockSubmitsNothing covers a local selection with
// route_set, destination 242 and source 0. The registered clock would submit
// if a zero source counted as a route. The extended decoder rejects every
// frame on that source, so the recording sender stays empty.
func TestZeroSourceExtendedClockSubmitsNothing(t *testing.T) {
	sel := extendedRouteSelection()
	sel.Source = 0
	if sel.ProjectCode != "QAAA" || sel.Release != "0006" || sel.Scope != "local" || !sel.RouteSet || sel.Destination != 242 || sel.Source != 0 {
		t.Fatalf("selection %+v", sel)
	}
	_, reg, rec := startRecordingPCS(t, "pcs-zero-source-clock", sel)
	method := pcs.ExtendedCommands()[0].ID
	if !reg.hasMethod(method) {
		t.Fatal("extended clock is not registered")
	}
	if _, err := reg.call(method, []byte(`{"contract":"legacy-extended-19","year":26,"month":11,"day":26,"hour":13,"minute":45,"second":30}`)); err == nil || len(rec.sent()) != 0 {
		t.Fatalf("source zero err=%v sent=%d", err, len(rec.sent()))
	}
}

// TestZeroDestinationExtendedClockSubmitsNothing covers a local QAAA/0006
// selection with route_set, source 2 and destination 0. The registered clock
// would submit 0x190BDFF2 if a zero destination counted as a route. The
// extended decoder rejects every frame on that destination, so the recording
// sender stays empty.
func TestZeroDestinationExtendedClockSubmitsNothing(t *testing.T) {
	sel := extendedRouteSelection()
	sel.Destination = 0
	if sel.ProjectCode != "QAAA" || sel.Release != "0006" || sel.Scope != "local" || !sel.RouteSet || sel.Destination != 0 || sel.Source != 2 {
		t.Fatalf("selection %+v", sel)
	}
	_, reg, rec := startRecordingPCS(t, "pcs-zero-destination-clock", sel)
	method := pcs.ExtendedCommands()[0].ID
	if !reg.hasMethod(method) {
		t.Fatal("extended clock is not registered")
	}
	if _, err := reg.call(method, []byte(`{"contract":"legacy-extended-19","year":26,"month":11,"day":26,"hour":13,"minute":45,"second":30}`)); err == nil || len(rec.sent()) != 0 {
		id := uint32(0)
		if sent := rec.sent(); len(sent) > 0 {
			id = sent[0].ID().Value()
		}
		t.Fatalf("destination zero err=%v sent=%d id=%#x", err, len(rec.sent()), id)
	}
}

// TestRejectedDestinationExtendedClockSubmitsNothing covers a local QAAA/0006
// selection with route_set, source 2 and destination 0xF3. The registered
// clock would submit 0x190BDFF2 if that destination still counted as a route.
// The extended decoder rejects every frame on it, so the recording sender
// stays empty.
func TestRejectedDestinationExtendedClockSubmitsNothing(t *testing.T) {
	sel := extendedRouteSelection()
	sel.Destination = 0xF3
	if sel.ProjectCode != "QAAA" || sel.Release != "0006" || sel.Scope != "local" || !sel.RouteSet || sel.Destination != 0xF3 || sel.Source != 2 {
		t.Fatalf("selection %+v", sel)
	}
	_, reg, rec := startRecordingPCS(t, "pcs-rejected-destination-clock", sel)
	method := pcs.ExtendedCommands()[0].ID
	if !reg.hasMethod(method) {
		t.Fatal("extended clock is not registered")
	}
	if _, err := reg.call(method, []byte(`{"contract":"legacy-extended-19","year":26,"month":11,"day":26,"hour":13,"minute":45,"second":30}`)); err == nil || len(rec.sent()) != 0 {
		id := uint32(0)
		if sent := rec.sent(); len(sent) > 0 {
			id = sent[0].ID().Value()
		}
		t.Fatalf("destination rejected err=%v sent=%d id=%#x", err, len(rec.sent()), id)
	}
}

// TestExtendedContractNeedsTheRoute covers route_set and the release. Admitting
// the contract when route_set is false, or when the release leaves the group
// empty, would report a contract for a selection that has neither.
func TestExtendedContractNeedsTheRoute(t *testing.T) {
	inst := planRoute(t, "extended-contract", extendedRouteSelection())
	got, ok := contractOf(inst.config)
	if !ok || got != pcs.ContractLegacyExtended19 {
		t.Fatalf("contract %q ok %v", got, ok)
	}
	unset := extendedRouteSelection()
	unset.RouteSet = false
	cfg := InstanceConfig{Interface: "can0", Options: Options{Profile: ProfilePCS, CacheAge: time.Second, PCS: &unset}, Context: []associationContext{{InterfaceIndex: 1}}}
	if _, ok := contractOf(cfg); ok {
		t.Fatal("unset route admitted a contract")
	}
	unknown := extendedRouteSelection()
	unknown.Release = "0011"
	unknownInst := planRoute(t, "extended-unknown-release", unknown)
	if _, ok := contractOf(unknownInst.config); ok {
		t.Fatal("unknown release admitted a contract")
	}
	standard := standardPCS()
	standard.RouteSet = true
	standard.Destination = 0xF2
	standard.Source = 2
	if _, ok := contractOf(planRoute(t, "standard-contract", standard).config); ok {
		t.Fatal("standard flavor admitted a contract")
	}
}

// TestPCSContextDoesNotRepeatTheRoute covers source and destination. Accepting
// either key in the association context would repeat a member of the typed
// selection. Two plans that differ only in those members must keep one context.
func TestPCSContextDoesNotRepeatTheRoute(t *testing.T) {
	withSource := strings.Replace(openText(1), `"interface_index":`, `"source":2,"interface_index":`, 1)
	refuseRoute(t, pcsOptions("1000000000", "["+withSource+"]"), "context[0].source is unknown")
	withDestination := strings.Replace(openText(1), `"interface_index":`, `"destination":242,"interface_index":`, 1)
	refuseRoute(t, pcsOptions("1000000000", "["+withDestination+"]"), "context[0].destination is unknown")
	left := planRoute(t, "context-route-left", extendedRouteSelection())
	other := extendedRouteSelection()
	other.Source = 9
	other.Destination = 0x11
	right := planRoute(t, "context-route-right", other)
	if !reflect.DeepEqual(left.config.Context, right.config.Context) {
		t.Fatal("source or destination was repeated in the association context")
	}
	if left.config.Options.PCS.Source != 2 || left.config.Options.PCS.Destination != 0xF2 || right.config.Options.PCS.Source != 9 || right.config.Options.PCS.Destination != 0x11 {
		t.Fatal("pcs member did not carry source and destination")
	}
}

// TestRepeatedPCSMemberIsRefused covers the top-level pcs member: its spelling,
// the earlier and later values, and the profile. Matching the name byte for
// byte admits "PCS" and "Pcs"; lowercasing it admits the long s spelling the
// decoder also binds to pcs. Counting only objects admits a null beside an
// object. Comparing only route members admits an empty later object, a later
// object that replaces the bank and two equal objects. Checking the route
// first reports a route member of an object that is refused as a whole.
func TestRepeatedPCSMemberIsRefused(t *testing.T) {
	const route = `"route_set":true,"destination":242,"source":2`
	complete := strings.Replace(pcsSelectionJSON, `"epoch":4`, route+`,"epoch":4`, 1)
	respell := func(later string) string {
		return strings.Replace(pcsMerged(route, `{}`), `"PCS":`, later+`:`, 1)
	}
	for name, options := range map[string]string{
		"same spelling":            respell(`"pcs"`),
		"upper case":               respell(`"PCS"`),
		"mixed case":               respell(`"Pcs"`),
		"long s":                   respell("\"pc\u017f\""),
		"equal objects":            pcsMerged(route, complete),
		"later bank":               pcsMerged(route, `{"bank":"parallel"}`),
		"later source":             pcsMerged(route, `{"Source":3}`),
		"earlier duplicate source": pcsMerged(route+`,"Source":3`, `{}`),
		"earlier null source":      pcsMerged(`"route_set":true,"destination":242,"source":null`, `{}`),
		"later null":               pcsMerged(route, `null`),
		"null between objects":     pcsNullThenComplete(route, "3"),
		"two nulls on another profile": `{"profile":"growatt-bms-can-v104","cache_age":1000000000,` +
			`"pcs":null,"PCS":null}`,
	} {
		_, err := parseOptions(t, options)
		if err == nil || err.Error() != "options: pcs is duplicated" {
			t.Errorf("%s: got %v", name, err)
		}
	}
	single := strings.Replace(pcsWithRoute(route), `"pcs":`, "\"pc\u017f\":", 1)
	cfg, err := parseOptions(t, single)
	if err != nil || cfg.Options.PCS == nil || cfg.Options.PCS.Source != 2 {
		t.Fatalf("one member %+v %v", cfg.Options.PCS, err)
	}
}
