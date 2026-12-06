package driver

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"math"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus"
	"github.com/Project-Helianthus/helianthus-canbus/receiver"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/roweval"

	canbusreg "github.com/Project-Helianthus/helianthus-canbusreg"
)

const pcsSelectionJSON = `{"flavor":"pcs-standard","project_code":"QAAA","release":"0006","direction":"bms-to-pcs","scope":"local","bank":"ordinary","endpoint":"coordinator","group":"0","slot":"1","epoch":4}`

func pcsOptions(cache, contexts string) string {
	return `{"profile":"growatt-bms-can-pcs","cache_age":` + cache + `,"pcs":` + pcsSelectionJSON + `,"context":` + contexts + `}`
}

func linkOptions(sources, contexts string) string {
	return `{"profile":"growatt-bms-can-link","cache_age":1000000000,"sources":` + sources + `,"context":` + contexts + `}`
}

func gateText(configured, valid bool, status, age string) string {
	return `{"configured":` + boolText(configured) + `,"valid":` + boolText(valid) + `,"status":"` + status + `","age":"` + age + `"}`
}

func boolText(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

func fourGates(one, two, three, four string) string {
	return "[" + one + "," + two + "," + three + "," + four + "]"
}

func vectorText(count int, valid bool, gates string) string {
	return `{"count":` + itoa(count) + `,"count_valid":` + boolText(valid) + `,"gates":` + gates + `}`
}

func itoa(n int) string {
	return jsonNumber(n)
}

func jsonNumber(n int) string {
	raw, _ := json.Marshal(n)
	return string(raw)
}

func closedGates(age string) string {
	g := gateText(false, false, "", age)
	return fourGates(g, g, g, g)
}

func contextText(index, serial, nativeSlot, nativeGroup int, serialValid, slotValid, groupValid, publisher, measurement, temperature, topology bool, fieldAge, cells, sensors string) string {
	return `{"interface_index":` + itoa(index) +
		`,"serial_slot":` + itoa(serial) + `,"serial_slot_valid":` + boolText(serialValid) +
		`,"native_slot":` + itoa(nativeSlot) + `,"native_group":` + itoa(nativeGroup) +
		`,"slot_valid":` + boolText(slotValid) + `,"group_valid":` + boolText(groupValid) +
		`,"publisher_resolved":` + boolText(publisher) + `,"measurement_valid":` + boolText(measurement) +
		`,"temperature_valid":` + boolText(temperature) + `,"topology_associated":` + boolText(topology) +
		`,"field_age":"` + fieldAge + `","cells":` + cells + `,"sensors":` + sensors + `}`
}

func openText(index int) string {
	closed := vectorText(0, false, closedGates("0s"))
	return contextText(index, 0, 0, 0, false, false, false, true, true, false, false, "0s", closed, closed)
}

func variedText() string {
	cells := vectorText(16, true, fourGates(
		gateText(true, true, "", "1s"),
		gateText(true, false, "absent", "2s"),
		gateText(true, false, "invalid", "3s"),
		gateText(true, false, "unsupported", "4s"),
	))
	sensors := vectorText(8, true, fourGates(
		gateText(true, false, "stale", "5s"),
		gateText(true, false, "conflict", "6s"),
		gateText(false, false, "", "7s"),
		gateText(true, true, "", "8s"),
	))
	return contextText(4, 11, 22, 6, true, true, true, true, true, true, true, "9s", cells, sensors)
}

func acceptedGates() string {
	g := gateText(true, true, "", "0s")
	return fourGates(g, g, g, g)
}

func acceptedContext() string {
	return contextText(1, 0, 0, 0, false, false, false, true, true, true, false, "0s",
		vectorText(2, true, acceptedGates()), vectorText(2, true, acceptedGates()))
}

func summaryGateContext(maximumStatus string) string {
	rest := gateText(true, true, "", "0s")
	sensors := vectorText(2, true, fourGates(gateText(true, false, maximumStatus, "0s"), rest, rest, rest))
	return contextText(1, 0, 0, 0, false, false, false, true, true, true, false, "0s",
		vectorText(2, true, acceptedGates()), sensors)
}

func withheldContext() string {
	g := gateText(true, false, "absent", "0s")
	absent := fourGates(g, g, g, g)
	return contextText(1, 0, 0, 0, false, false, false, true, true, false, false, "0s",
		vectorText(0, false, acceptedGates()), vectorText(0, false, absent))
}

func fineSourceList() string {
	return `[{"pcs_flavor":"pcs-standard","project_code":"QAAA","release":"0011","direction":"module-to-coordinator","scope":"local","bank":"ordinary","endpoint":"02","route_set":true,"destination":244,"source":2,"epoch":7},{"pcs_flavor":"pcs-standard","project_code":"QAAa","release":"9011","choice":"release11","direction":"module-to-coordinator","scope":"local","bank":"ordinary","endpoint":"01","route_set":true,"destination":244,"source":1,"epoch":7}]`
}

func parseOptions(t *testing.T, options string) (InstanceConfig, error) {
	t.Helper()
	return ParseConfig(json.RawMessage(`{"interface":"can0"}`), json.RawMessage(options))
}

func requireOptionError(t *testing.T, options, needle string) {
	t.Helper()
	_, err := parseOptions(t, options)
	if err == nil || !strings.Contains(err.Error(), needle) {
		t.Fatalf("%s: got %v, want %q", options, err, needle)
	}
}

func cloneObject(t *testing.T, raw string) map[string]any {
	t.Helper()
	var obj map[string]any
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		t.Fatal(err)
	}
	return obj
}

func marshalOne(t *testing.T, obj map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	return "[" + string(raw) + "]"
}

func objectChild(t *testing.T, obj map[string]any, key string) map[string]any {
	t.Helper()
	child, ok := obj[key].(map[string]any)
	if !ok {
		t.Fatalf("%s is %T", key, obj[key])
	}
	return child
}

func gateChild(t *testing.T, obj map[string]any, vector string, n int) map[string]any {
	t.Helper()
	gates, ok := objectChild(t, obj, vector)["gates"].([]any)
	if !ok {
		t.Fatalf("%s gates", vector)
	}
	gate, ok := gates[n].(map[string]any)
	if !ok {
		t.Fatalf("%s gate %d", vector, n)
	}
	return gate
}

func TestLowVoltageFreshnessWindow(t *testing.T) {
	refusals := []struct{ options, needle string }{
		{`{"profile":"growatt-bms-can-v104"}`, "cache_age is required"},
		{`{"profile":"growatt-bms-can-v104","cache_age":0}`, "cache_age is required"},
		{`{"profile":"growatt-bms-can-v104","cache_age":-1}`, "cache_age is required"},
		{`{"profile":"growatt-bms-can-v104","cache_age":2500000000,"cache_age":null}`, "cache_age is duplicated"},
		{`{"profile":"growatt-bms-can-v104","cache_age":2500000000,"Cache_Age":1000000000}`, "cache_age is duplicated"},
		{`{"profile":"growatt-bms-can-v104","cache_age":9223372036854775807}`, "cache_age cannot be retained"},
		{`{"profile":"growatt-bms-can-v108","cache_age":1}`, "cache_age applies only to the V1.04, PCS, LINK and Gree profiles"},
		{`{"profile":"growatt-bms-can-v108","cache_age":0}`, "cache_age applies only to the V1.04, PCS, LINK and Gree profiles"},
		{`{"profile":"growatt-bms-can-v108","cache_age":null}`, "cache_age applies only to the V1.04, PCS, LINK and Gree profiles"},
		{`{"profile":"growatt-bms-can-common","cache_age":1}`, "cache_age applies only to the V1.04, PCS, LINK and Gree profiles"},
		{`{"profile":"growatt-bms-can-common","cache_age":0}`, "cache_age applies only to the V1.04, PCS, LINK and Gree profiles"},
		{`{"profile":"growatt-bms-can-common","cache_age":null}`, "cache_age applies only to the V1.04, PCS, LINK and Gree profiles"},
		{`{"profile":"growatt-bms-can-monitor","cache_age":1}`, "cache_age applies only to the V1.04, PCS, LINK and Gree profiles"},
		{`{"profile":"growatt-bms-can-monitor","cache_age":0}`, "cache_age applies only to the V1.04, PCS, LINK and Gree profiles"},
		{`{"profile":"growatt-bms-can-monitor","cache_age":null}`, "cache_age applies only to the V1.04, PCS, LINK and Gree profiles"},
		{`{"profile":"gree-vrf-can"}`, "cache_age is required"},
		{`{"profile":"gree-vrf-can","cache_age":0}`, "cache_age is required"},
		{`{"profile":"gree-vrf-can","cache_age":null}`, "cache_age is required"},
		{`{"profile":"growatt-bms-can-v104","cache_age":1,"context":[]}`, "context applies only to the PCS and LINK profiles"},
	}
	for _, tc := range refusals {
		requireOptionError(t, tc.options, tc.needle)
	}
	gree, err := parseOptions(t, `{"profile":"gree-vrf-can","cache_age":2500000000}`)
	if err != nil || gree.Options.CacheAge != 2500*time.Millisecond {
		t.Fatalf("Gree cache_age = %s, error %v", gree.Options.CacheAge, err)
	}
	pub := &recordingPublisher{}
	_, recv := startFeed(t, "low-voltage", "can0", 3, `{"profile":"growatt-bms-can-v104","cache_age":2500000000}`, pub)
	recv.push(1, 0x313, false, 0, 1, 0, 2, 0, 0, 50, 90)
	facts := waitBatches(t, pub, 1)[0].FactUpserts
	if factByID(facts, "storage.state.soc") == nil {
		t.Fatal("state of charge was not published")
	}
	for _, fact := range facts {
		if fact.FreshnessPolicy.FreshForNS != "2500000000" || fact.FreshnessPolicy.RetainForNS != "2500000001" {
			t.Fatalf("window %+v", fact.FreshnessPolicy)
		}
	}
}

func TestDuplicateContextMemberIsRefused(t *testing.T) {
	// A second context member must not replace the first. publisher_resolved
	// false in the first entry would otherwise become the true of the second
	// before strict context validation runs.
	first := strings.Replace(openText(1), `"publisher_resolved":true`, `"publisher_resolved":false`, 1)
	// The second key differs only by case. The decoder still binds it to context,
	// so the later true would replace publisher_resolved false.
	body := `{"profile":"growatt-bms-can-pcs","cache_age":1000000000,"pcs":` + pcsSelectionJSON + `,"context":[` + first + `],"Context":[` + openText(1) + `]}`
	requireOptionError(t, body, "context is duplicated")
}

func TestGaugeCellCountIsNotTheSensorCount(t *testing.T) {
	// QAAA0002 selects contract group L0, so frame 0x316 carries cell positions
	// 5 to 8 and the gauge count is the cell count. A valid sensor count of 8
	// must not admit those cells when the cell count is 2. An invalid sensor
	// count must not withhold them when the cell count is 8.
	selection := strings.Replace(pcsSelectionJSON, `"release":"0006"`, `"release":"0002"`, 1)
	narrow := contextText(1, 0, 0, 0, false, false, false, true, true, true, false, "0s",
		vectorText(2, true, acceptedGates()), vectorText(8, true, acceptedGates()))
	wide := contextText(1, 0, 0, 0, false, false, false, true, true, true, false, "0s",
		vectorText(8, true, acceptedGates()), vectorText(0, false, closedGates("0s")))
	payload := []byte{0x0C, 0x80, 0x0C, 0x81, 0x0C, 0x82, 0x0C, 0x83}
	evidence := nsEvidence(t, "can0", 1, 1, time.Millisecond, 0x316, false, payload)
	held := gaugeCells(t, "pcs-gauge-narrow", selection, narrow, evidence)
	open := gaugeCells(t, "pcs-gauge-wide", selection, wide, evidence)
	for n, want := range []string{"3200", "3201", "3202", "3203"} {
		id := "growatt.bms.pcs.standard.316.cell_" + itoa(n+5)
		if ev := held[id]; ev.Native != nil && ev.Native.Value != nil {
			t.Fatalf("%s admitted from the sensor count", id)
		}
		assertNativeQuantity(t, open[id], want)
	}
}

func gaugeCells(t *testing.T, key, selection, ctx string, evidence canbusreg.Evidence) map[string]roweval.Evaluation {
	t.Helper()
	inst := plannedNamespace(t, key, "can0", `{"profile":"growatt-bms-can-pcs","cache_age":1000000000,"pcs":`+selection+`,"context":[`+ctx+`]}`)
	rows, reason, err := inst.evaluatePCS(evidence)
	if err != nil || reason != "" {
		t.Fatalf("%s: %q %v", key, reason, err)
	}
	return rows
}

func TestContextRoundTripVariesEveryField(t *testing.T) {
	// Each stored field differs from the zero value and from its neighbours.
	// Dropping interface_index would keep 1, not 4. Dropping serial_slot,
	// native_slot or native_group would keep 0, not 11, 22 or 6. Dropping a
	// validity or assertion bool would keep false. Dropping field_age would
	// keep 0, not 9s. Dropping a count would keep 0, not 16 or 8, and dropping
	// count_valid would keep false. Swapping two gate ages or statuses fails
	// the gate that owns that pair.
	cfg, err := parseOptions(t, pcsOptions("1000000000", "["+variedText()+"]"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Context) != 1 || cfg.ConfiguredAt <= 0 {
		t.Fatalf("context %+v at %s", cfg.Context, cfg.ConfiguredAt)
	}
	got := cfg.Context[0]
	if got.InterfaceIndex != 4 || got.SerialSlot != 11 || !got.SerialSlotValid || got.NativeSlot != 22 || got.NativeGroup != 6 || !got.SlotValid || !got.GroupValid {
		t.Fatalf("identity %+v", got)
	}
	if !got.PublisherResolved || !got.MeasurementValid || !got.TemperatureValid || !got.TopologyAssociated || got.FieldAge != 9*time.Second {
		t.Fatalf("assertions %+v", got)
	}
	if got.Cells.Count != 16 || !got.Cells.CountValid || got.Sensors.Count != 8 || !got.Sensors.CountValid {
		t.Fatalf("counts %+v %+v", got.Cells, got.Sensors)
	}
	assertGates(t, "cells", got.Cells.Gates, []measurementGate{
		{true, true, "", time.Second},
		{true, false, "absent", 2 * time.Second},
		{true, false, "invalid", 3 * time.Second},
		{true, false, "unsupported", 4 * time.Second},
	})
	assertGates(t, "sensors", got.Sensors.Gates, []measurementGate{
		{true, false, "stale", 5 * time.Second},
		{true, false, "conflict", 6 * time.Second},
		{false, false, "", 7 * time.Second},
		{true, true, "", 8 * time.Second},
	})
	raw, err := json.Marshal([]associationContext{openContext(4)})
	if err != nil {
		t.Fatal(err)
	}
	again, err := parseContexts(raw)
	if err != nil || len(again) != 1 || again[0] != openContext(4) {
		t.Fatalf("open context %v %+v", err, again)
	}
}

func TestSlotAndGroupValidityRoundTripIndependently(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		slotValid, groupValid bool
	}{
		{"slot-only", true, false},
		{"group-only", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := strings.Replace(variedText(), `"slot_valid":true`, `"slot_valid":`+boolText(tc.slotValid), 1)
			body = strings.Replace(body, `"group_valid":true`, `"group_valid":`+boolText(tc.groupValid), 1)
			cfg, err := parseOptions(t, pcsOptions("1000000000", "["+body+"]"))
			if err != nil {
				t.Fatal(err)
			}
			if got := cfg.Context[0]; got.SlotValid != tc.slotValid || got.GroupValid != tc.groupValid {
				t.Fatalf("parsed slot_valid=%t group_valid=%t, want %t %t", got.SlotValid, got.GroupValid, tc.slotValid, tc.groupValid)
			}
			raw, err := json.Marshal(cfg.Context)
			if err != nil {
				t.Fatal(err)
			}
			again, err := parseContexts(raw)
			if err != nil {
				t.Fatal(err)
			}
			if again[0].SlotValid != tc.slotValid || again[0].GroupValid != tc.groupValid {
				t.Fatalf("marshaled context %s, want slot_valid=%t group_valid=%t", raw, tc.slotValid, tc.groupValid)
			}
		})
	}
}

func assertGates(t *testing.T, name string, got [4]measurementGate, want []measurementGate) {
	t.Helper()
	for n, gate := range want {
		if got[n] != gate {
			t.Fatalf("%s gate %d = %+v, want %+v", name, n, got[n], gate)
		}
	}
}

func TestContextRejectsOmittedKeys(t *testing.T) {
	// Omitting a key must name that key. A mutation that supplies zero or
	// false for a missing key would assert a value the caller did not give.
	body := variedText()
	for _, key := range []string{
		"interface_index", "serial_slot", "serial_slot_valid", "native_slot", "native_group",
		"slot_valid", "group_valid", "publisher_resolved", "measurement_valid", "temperature_valid",
		"topology_associated", "field_age", "cells", "sensors",
	} {
		t.Run(key, func(t *testing.T) {
			obj := cloneObject(t, body)
			delete(obj, key)
			requireOptionError(t, pcsOptions("1000000000", marshalOne(t, obj)), "context[0]."+key+" is required")
		})
	}
	for _, vector := range []string{"cells", "sensors"} {
		for _, key := range []string{"count", "count_valid", "gates"} {
			t.Run(vector+"."+key, func(t *testing.T) {
				obj := cloneObject(t, body)
				delete(objectChild(t, obj, vector), key)
				requireOptionError(t, pcsOptions("1000000000", marshalOne(t, obj)), "context[0]."+vector+"."+key+" is required")
			})
		}
	}
	for _, key := range []string{"configured", "valid", "status", "age"} {
		t.Run("cells.gates[2]."+key, func(t *testing.T) {
			obj := cloneObject(t, body)
			delete(gateChild(t, obj, "cells", 2), key)
			requireOptionError(t, pcsOptions("1000000000", marshalOne(t, obj)), "context[0].cells.gates[2]."+key+" is required")
		})
		t.Run("sensors.gates[3]."+key, func(t *testing.T) {
			obj := cloneObject(t, body)
			delete(gateChild(t, obj, "sensors", 3), key)
			requireOptionError(t, pcsOptions("1000000000", marshalOne(t, obj)), "context[0].sensors.gates[3]."+key+" is required")
		})
	}
}

func TestContextRejectsMalformedValues(t *testing.T) {
	one := "[" + openText(1) + "]"
	two := "[" + openText(1) + "," + openText(1) + "]"
	closed := vectorText(0, false, closedGates("0s"))
	sources, err := json.Marshal(twoSources())
	if err != nil {
		t.Fatal(err)
	}
	missing := `{"profile":"growatt-bms-can-pcs","cache_age":1000000000,"pcs":` + pcsSelectionJSON + `}`
	cases := []struct{ options, needle string }{
		{missing, "context is required"},
		{pcsOptions("1000000000", "null"), "context is null"},
		{pcsOptions("1000000000", "{}"), "context is mistyped"},
		{pcsOptions("1000000000", "[null]"), "context[0] is null"},
		{pcsOptions("1000000000", two), "context requires one entry"},
		{linkOptions(string(sources), one), "context requires one entry per source"},
		{linkOptions(string(sources), "["+openText(1)+","+openText(2)+"]"), "context[1].interface_index differs from context[0]"},
		{pcsOptions("1000000000", strings.Replace(one, `"interface_index":1`, `"interface_index":1,"Interface_Index":1`, 1)), "context[0].Interface_Index is unknown"},
		{pcsOptions("1000000000", strings.Replace(one, `"field_age":`, `"extra":1,"field_age":`, 1)), "context[0].extra is unknown"},
		{pcsOptions("1000000000", strings.Replace(one, `"count":`, `"count":1,"count":`, 1)), "context[0].cells.count is duplicated"},
		{pcsOptions("1000000000", strings.Replace(one, `"configured":`, `"configured":true,"configured":`, 1)), "context[0].cells.gates[0].configured is duplicated"},
		{pcsOptions("1000000000", strings.Replace(one, `"field_age":"0s"`, `"field_age":"0s","field_age":"1s"`, 1)), "context[0].field_age is duplicated"},
		{pcsOptions("1000000000", strings.Replace(one, `"publisher_resolved":true`, `"publisher_resolved":null`, 1)), "publisher_resolved is null"},
		{pcsOptions("1000000000", strings.Replace(one, `"cells":`+closed, `"cells":null`, 1)), "context[0].cells is null"},
		{pcsOptions("1000000000", strings.Replace(one, `"gates":`+closedGates("0s"), `"gates":null`, 1)), "context[0].cells.gates is null"},
		{pcsOptions("1000000000", strings.Replace(one, `"gates":`+closedGates("0s"), `"gates":[`+gateText(false, false, "", "0s")+`]`, 1)), "context[0].cells.gates requires four entries"},
		{pcsOptions("1000000000", strings.Replace(one, `"publisher_resolved":true`, `"publisher_resolved":1`, 1)), "publisher_resolved is mistyped"},
		{pcsOptions("1000000000", strings.Replace(one, `"interface_index":1`, `"interface_index":"1"`, 1)), "interface_index is mistyped"},
		{pcsOptions("1000000000", strings.Replace(one, `"interface_index":1`, `"interface_index":1.0`, 1)), "interface_index is mistyped"},
		{pcsOptions("1000000000", strings.Replace(one, `"interface_index":1`, `"interface_index":1e2`, 1)), "interface_index is mistyped"},
		{pcsOptions("1000000000", strings.Replace(one, `"field_age":"0s"`, `"field_age":0`, 1)), "field_age is mistyped"},
		{pcsOptions("1000000000", strings.Replace(one, `"field_age":"0s"`, `"field_age":"-1s"`, 1)), "field_age is negative"},
		{pcsOptions("1000000000", strings.Replace(one, `"status":"","age":"0s"`, `"status":"","age":"-1ns"`, 1)), "gates[0].age is negative"},
		{pcsOptions("1000000000", strings.Replace(one, `"status":""`, `"status":"accepted"`, 1)), "status is not a measurement status"},
		{pcsOptions("1000000000", strings.Replace(one, `"interface_index":1`, `"interface_index":0`, 1)), "interface_index must be positive"},
		{pcsOptions("1000000000", strings.Replace(one, `"serial_slot":0`, `"serial_slot":256`, 1)), "serial_slot is outside 0..255"},
		{pcsOptions("1000000000", strings.Replace(one, `"native_slot":0`, `"native_slot":-1`, 1)), "native_slot is outside 0..255"},
		{pcsOptions("1000000000", strings.Replace(one, `"native_group":0`, `"native_group":256`, 1)), "native_group is outside 0..255"},
		{pcsOptions("1000000000", strings.Replace(one, `"cells":{"count":0`, `"cells":{"count":17`, 1)), "cells.count is outside 0..16"},
		{pcsOptions("1000000000", strings.Replace(one, `"sensors":{"count":0`, `"sensors":{"count":9`, 1)), "sensors.count is outside 0..8"},
		{pcsOptions("1000000000", strings.Replace(one, `"cells":{"count":0,"count_valid":false`, `"cells":{"count":0,"count_valid":true`, 1)), "cells.count_valid requires a positive count"},
		{pcsOptions("1000000000", strings.Replace(one, `"sensors":{"count":0,"count_valid":false`, `"sensors":{"count":0,"count_valid":true`, 1)), "sensors.count_valid requires a positive count"},
	}
	for _, tc := range cases {
		_, err := parseOptions(t, tc.options)
		if err == nil || !strings.Contains(err.Error(), tc.needle) {
			t.Errorf("got %v, want %q", err, tc.needle)
		}
	}
	if _, err := parseContexts(json.RawMessage(one + " true")); err == nil || !strings.Contains(err.Error(), "trailing data") {
		t.Fatalf("context trailing: %v", err)
	}
	if _, err := parseObject(json.RawMessage(openText(1)+" true"), "context[0]"); err == nil || !strings.Contains(err.Error(), "trailing data") {
		t.Fatalf("object trailing: %v", err)
	}
	if _, err := parseOptions(t, pcsOptions("1000000000", one)+" true"); err == nil || !strings.Contains(err.Error(), "trailing") {
		t.Fatalf("options trailing: %v", err)
	}
	shared, err := parseOptions(t, linkOptions(string(sources), "["+openText(1)+","+strings.Replace(openText(1), `"publisher_resolved":true`, `"publisher_resolved":false`, 1)+"]"))
	if err != nil || len(shared.Context) != 2 || !shared.Context[0].PublisherResolved || shared.Context[1].PublisherResolved {
		t.Fatalf("per-source assertion %v %+v", err, shared.Context)
	}
}

func TestPublisherAndMeasurementGatesWithholdRows(t *testing.T) {
	payload := []byte{0x14, 0xBE, 0xFF, 0xF6, 0xFF, 0xF6, 0x55, 0x63}
	both := plannedNamespace(t, "pcs-open", "can0", pcsOptions("2500000000", "["+openText(1)+"]"))
	evidence := nsEvidence(t, "can0", 1, 1, time.Millisecond, 0x313, false, payload)
	facts := publishFacts(t, both, evidence)
	assertQuantity(t, facts, "storage.state.soc", "unit.ratio", "0.85")
	assertQuantity(t, facts, "storage.state.soh", "unit.ratio", "0.99")
	assertQuantity(t, facts, "storage.pack.current", "unit.ampere", "-1")
	assertQuantity(t, facts, "storage.pack.voltage", "unit.volt", "53.1")
	for _, fact := range facts {
		if fact.FreshnessPolicy.FreshForNS != "2500000000" || fact.FreshnessPolicy.RetainForNS != "2500000001" {
			t.Fatalf("window %+v", fact.FreshnessPolicy)
		}
	}
	openRows, _, err := both.evaluatePCS(evidence)
	if err != nil || openRows["growatt.bms.pcs.standard.313.soc"].Candidate == nil || openRows["growatt.bms.pcs.standard.313.soh_status"].Native == nil || openRows["growatt.bms.pcs.standard.313.soh_status"].Native.Value == nil {
		t.Fatalf("open rows: %v", err)
	}
	explicit := plannedNamespace(t, "pcs-explicit", "can0", pcsOptions("2500000000", "["+openText(1)+"]"))
	if ids := factIDSet(publishFacts(t, explicit, evidence)); ids != factIDSet(facts) {
		t.Fatalf("explicit %v, open %v", ids, factIDSet(facts))
	}
	unpublished := plannedNamespace(t, "pcs-publisher", "can0", pcsOptions("2500000000", "["+strings.Replace(openText(1), `"publisher_resolved":true`, `"publisher_resolved":false`, 1)+"]"))
	if got := publishFacts(t, unpublished, evidence); len(got) != 0 {
		t.Fatalf("publisher unresolved published %d facts", len(got))
	}
	rows, reason, err := unpublished.evaluatePCS(evidence)
	if err != nil || reason != "conflict" || len(rows) != 0 {
		t.Fatalf("publisher rows %d reason %q err %v", len(rows), reason, err)
	}
	unmeasured := plannedNamespace(t, "pcs-measurement", "can0", pcsOptions("2500000000", "["+strings.Replace(openText(1), `"measurement_valid":true`, `"measurement_valid":false`, 1)+"]"))
	measured := publishFacts(t, unmeasured, evidence)
	for _, id := range []string{"storage.state.soc", "storage.state.soh", "storage.pack.current", "storage.pack.voltage"} {
		if factByID(measured, id) != nil {
			t.Fatalf("%s published without measurement", id)
		}
	}
	held, _, err := unmeasured.evaluatePCS(evidence)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"growatt.bms.pcs.standard.313.soc", "growatt.bms.pcs.standard.313.soh", "growatt.bms.pcs.standard.313.current", "growatt.bms.pcs.standard.313.legacy.voltage"} {
		ev := held[id]
		if ev.Candidate != nil || ev.Native == nil || ev.Native.Value != nil {
			t.Fatalf("%s still published: %+v", id, ev.Native)
		}
	}
	if held["growatt.bms.pcs.standard.313.soh_status"].Native == nil || held["growatt.bms.pcs.standard.313.soh_status"].Native.Value == nil {
		t.Fatal("raw status row was withheld with the measurement")
	}
}

func factIDSet(facts []semreg.FactCandidate) string {
	ids := make([]string, 0, len(facts))
	for _, fact := range facts {
		ids = append(ids, string(fact.Key.FactID))
	}
	return strings.Join(ids, ",")
}

func publishFacts(t *testing.T, inst *instance, evidence canbusreg.Evidence) []semreg.FactCandidate {
	t.Helper()
	pub := &recordingPublisher{}
	inst.publishReceived(context.Background(), feedSession{pub: pub}, evidence)
	switch len(pub.snapshot()) {
	case 0:
		return nil
	case 1:
		return pub.snapshot()[0].FactUpserts
	default:
		t.Fatalf("batches %d", len(pub.snapshot()))
		return nil
	}
}

func TestLinkContextReachesEachSource(t *testing.T) {
	// The first context belongs to source 02 and the second to source 01.
	// Indexing by the source address would give source 02 an empty context.
	// Cell gates match; only the counts differ, so a count that is ignored
	// would accept every cell of source 02 and would not mark source 01 absent.
	// Sensor gate status differs, so a shared empty summary would leave both
	// fine maxima raw.
	inst := plannedNamespace(t, "link-context", "can0", linkOptions(fineSourceList(), "["+acceptedContext()+","+withheldContext()+"]"))
	fine := []byte{0x30, 0x02, 0x08, 0x02, 0x1c, 0x02, 0x00, 0x00}
	cells := []byte{0x80, 0x0c, 0x81, 0x0c, 0x82, 0x0c, 0x83, 0x0c}
	openFine := linkEval(t, inst, 0x1862F402, fine)
	heldFine := linkEval(t, inst, 0x1862F401, fine)
	assertNativeQuantity(t, openFine["growatt.bms.link.1862.maximum.02"], "30")
	assertNativeQuantity(t, openFine["growatt.bms.link.1862.minimum.02"], "25")
	if openFine["growatt.bms.link.1862.mean.02"].Native == nil || openFine["growatt.bms.link.1862.mean.02"].Native.Disposition == "accepted" {
		t.Fatal("mean was accepted without contributor fields")
	}
	if heldFine["growatt.bms.link.1862.maximum.01"].Native == nil || heldFine["growatt.bms.link.1862.maximum.01"].Native.Disposition != "absent" {
		t.Fatalf("withheld maximum %+v", heldFine["growatt.bms.link.1862.maximum.01"].Native)
	}
	openCells := linkEval(t, inst, 0x1810F402, cells)
	heldCells := linkEval(t, inst, 0x1810F401, cells)
	assertNativeQuantity(t, openCells["growatt.bms.link.cell_voltage_1.02"], "3200")
	assertNativeQuantity(t, openCells["growatt.bms.link.cell_voltage_2.02"], "3201")
	assertDisposition(t, openCells["growatt.bms.link.cell_voltage_3.02"], "unconfigured")
	assertDisposition(t, openCells["growatt.bms.link.cell_voltage_4.02"], "unconfigured")
	assertDisposition(t, heldCells["growatt.bms.link.cell_voltage_1.01"], "absent")
	assertDisposition(t, heldCells["growatt.bms.link.cell_voltage_2.01"], "absent")
	// The registered namespace must keep those dispositions. A reason on the
	// withheld row would otherwise serialize both cells as invalid.
	reg := &memRegistry{}
	if err := inst.registerNamespace(reg); err != nil {
		t.Fatal(err)
	}
	inst.observeNamespace(nsEvidence(t, "can0", 1, 2, 2*time.Millisecond, 0x1810F402, true, cells))
	inst.observeNamespace(nsEvidence(t, "can0", 1, 3, 3*time.Millisecond, 0x1810F401, true, cells))
	assertReadingValidity(t, reg, "growatt.bms.link.cell_voltage_3.02", "unconfigured")
	assertReadingValidity(t, reg, "growatt.bms.link.cell_voltage_1.01", "absent")
	accepted := readReading(t, reg, "growatt.bms.link.cell_voltage_1.02")
	if accepted.Value == nil || *accepted.Value != "32e2" || accepted.Unit != "mV" || accepted.Validity != "good" {
		shown := ""
		if accepted.Value != nil {
			shown = *accepted.Value
		}
		t.Fatalf("accepted cell value %q unit %s validity %s", shown, accepted.Unit, accepted.Validity)
	}
	openSensors := linkEval(t, inst, 0x1830F402, fine)
	assertNativeQuantity(t, openSensors["growatt.bms.link.temperature_1.02"], "30")
	assertNativeQuantity(t, openSensors["growatt.bms.link.temperature_2.02"], "25")
	assertDisposition(t, openSensors["growatt.bms.link.temperature_3.02"], "unconfigured")
	assertDisposition(t, linkEval(t, inst, 0x1830F401, fine)["growatt.bms.link.temperature_1.01"], "absent")
	// The sensor count and channel gates stay valid. Only temperature_valid flips,
	// and that alone must leave the 0x1830 readings without typed values.
	inst.config.Context[0].TemperatureValid = false
	cold := linkEval(t, inst, 0x1830F402, fine)
	for _, id := range []string{
		"growatt.bms.link.temperature_1.02",
		"growatt.bms.link.temperature_2.02",
		"growatt.bms.link.temperature_3.02",
		"growatt.bms.link.temperature_4.02",
	} {
		if cold[id].Native == nil || cold[id].Native.Value != nil {
			t.Fatalf("%s carries a typed value %+v", id, cold[id].Native)
		}
	}
}

func TestLinkInvalidMaximumKeepsAcceptedTemperature(t *testing.T) {
	// The first 1862 maximum is 30 C, stored as 3e1. The next maximum word is
	// FFFF, which the evaluator marks invalid by disposition and leaves without
	// a reason. The namespace must keep 3e1 C and the first receipt, report the
	// rejection, and keep the second frame.
	sources := `[{"pcs_flavor":"pcs-standard","project_code":"QAAA","release":"0011","direction":"module-to-coordinator","scope":"local","bank":"ordinary","endpoint":"02","route_set":true,"destination":244,"source":2,"epoch":7}]`
	inst, reg := registerPlanned(t, "link-invalid-maximum", "can0", linkOptions(sources, "["+acceptedContext()+"]"))
	const local = "growatt.bms.link.1862.maximum.02"
	text := func(body readingBody) string {
		if body.Value == nil {
			return ""
		}
		return *body.Value
	}
	accepted := []byte{0x30, 0x02, 0x08, 0x02, 0x1c, 0x02, 0x00, 0x00}
	rejected := []byte{0xff, 0xff, 0x08, 0x02, 0x1c, 0x02, 0x00, 0x00}
	inst.observeNamespace(nsEvidence(t, "can0", 1, 1, 4*time.Millisecond, 0x1862F402, true, accepted))
	first := readReading(t, reg, local)
	if text(first) != "3e1" || first.Unit != "C" || first.Validity != "good" || first.ReceivedAt != "4000000" {
		t.Fatalf("accepted maximum value %s unit %s validity %s received %s", text(first), first.Unit, first.Validity, first.ReceivedAt)
	}
	inst.observeNamespace(nsEvidence(t, "can0", 1, 2, 9*time.Millisecond, 0x1862F402, true, rejected))
	kept := readReading(t, reg, local)
	if text(kept) != "3e1" || kept.Unit != "C" || kept.Validity != "invalid" || kept.ReceivedAt != first.ReceivedAt {
		t.Fatalf("invalid maximum value %s unit %s validity %s received %s", text(kept), kept.Unit, kept.Validity, kept.ReceivedAt)
	}
	// The minimum word is unchanged and still accepted, so its receipt moves.
	minimum := readReading(t, reg, "growatt.bms.link.1862.minimum.02")
	if text(minimum) != "25" || minimum.Unit != "C" || minimum.Validity != "good" || minimum.ReceivedAt != "9000000" {
		t.Fatalf("minimum value %s unit %s validity %s received %s", text(minimum), minimum.Unit, minimum.Validity, minimum.ReceivedAt)
	}
	var docs []struct {
		Identifier uint32 `json:"identifier"`
		Data       []int  `json:"data"`
	}
	readJSON(t, reg, "raw.documents", &docs)
	if len(docs) != 2 || docs[1].Identifier != 0x1862F402 || len(docs[1].Data) < 2 || docs[1].Data[0] != 255 || docs[1].Data[1] != 255 {
		t.Fatalf("raw documents %+v", docs)
	}
}

func TestLinkStaleMaximumIsNotAGoodReading(t *testing.T) {
	// temperature_valid stays true. The maximum gate is a refusal and the
	// 1862 maximum word is 0x0230, the raw code 560. The fine evaluator keeps
	// that code and copies the gate status onto the disposition without a
	// reason, which publishes 560 as a good reading. Each refusal is invalid
	// instead. The minimum word on the same frame stays the accepted 25 C.
	// After an accepted maximum, a stale gate keeps that temperature and its
	// receipt rather than replacing them with 560.
	sources := `[{"pcs_flavor":"pcs-standard","project_code":"QAAA","release":"0011","direction":"module-to-coordinator","scope":"local","bank":"ordinary","endpoint":"02","route_set":true,"destination":244,"source":2,"epoch":7}]`
	const local = "growatt.bms.link.1862.maximum.02"
	frame := []byte{0x30, 0x02, 0x08, 0x02, 0x1c, 0x02, 0x00, 0x00}
	text := func(body readingBody) string {
		if body.Value == nil {
			return ""
		}
		return *body.Value
	}
	for _, status := range []string{"stale", "absent", "unsupported", "conflict"} {
		t.Run(status, func(t *testing.T) {
			inst, reg := registerPlanned(t, "link-gate-"+status, "can0", linkOptions(sources, "["+summaryGateContext(status)+"]"))
			inst.observeNamespace(nsEvidence(t, "can0", 1, 1, 4*time.Millisecond, 0x1862F402, true, frame))
			got := readReading(t, reg, local)
			if got.Validity != "invalid" {
				t.Fatalf("%s maximum value %s unit %s validity %s, want a rejection of raw code 560", status, text(got), got.Unit, got.Validity)
			}
			minimum := readReading(t, reg, "growatt.bms.link.1862.minimum.02")
			if text(minimum) != "25" || minimum.Unit != "C" || minimum.Validity != "good" {
				t.Fatalf("%s minimum value %s unit %s validity %s", status, text(minimum), minimum.Unit, minimum.Validity)
			}
			reserved := readReading(t, reg, "growatt.bms.link.1862.reserved.02")
			if text(reserved) != "0" || reserved.Validity != "good" {
				t.Fatalf("%s reserved value %s validity %s", status, text(reserved), reserved.Validity)
			}
		})
	}
	t.Run("keeps-accepted", func(t *testing.T) {
		inst, reg := registerPlanned(t, "link-stale-after-good", "can0", linkOptions(sources, "["+acceptedContext()+"]"))
		inst.observeNamespace(nsEvidence(t, "can0", 1, 1, 4*time.Millisecond, 0x1862F402, true, frame))
		first := readReading(t, reg, local)
		if text(first) != "3e1" || first.Unit != "C" || first.Validity != "good" || first.ReceivedAt != "4000000" {
			t.Fatalf("accepted maximum value %s unit %s validity %s received %s", text(first), first.Unit, first.Validity, first.ReceivedAt)
		}
		inst.config.Context[0].Sensors.Gates[0].Status = "stale"
		inst.config.Context[0].Sensors.Gates[0].Valid = false
		inst.observeNamespace(nsEvidence(t, "can0", 1, 2, 9*time.Millisecond, 0x1862F402, true, frame))
		kept := readReading(t, reg, local)
		if text(kept) != "3e1" || kept.Unit != "C" || kept.Validity != "invalid" || kept.ReceivedAt != first.ReceivedAt {
			t.Fatalf("stale maximum value %s unit %s validity %s received %s", text(kept), kept.Unit, kept.Validity, kept.ReceivedAt)
		}
		minimum := readReading(t, reg, "growatt.bms.link.1862.minimum.02")
		if text(minimum) != "25" || minimum.Unit != "C" || minimum.Validity != "good" || minimum.ReceivedAt != "9000000" {
			t.Fatalf("minimum value %s unit %s validity %s received %s", text(minimum), minimum.Unit, minimum.Validity, minimum.ReceivedAt)
		}
	})
}

func TestLinkMaximumRequiresTemperatureValidity(t *testing.T) {
	sources := `[{"pcs_flavor":"pcs-standard","project_code":"QAAA","release":"0011","direction":"module-to-coordinator","scope":"local","bank":"ordinary","endpoint":"02","route_set":true,"destination":244,"source":2,"epoch":7}]`
	frame := nsEvidence(t, "can0", 1, 1, 4*time.Millisecond, 0x1862F402, true, []byte{0x30, 0x02, 0x08, 0x02, 0x1c, 0x02, 0x00, 0x00})
	const maximum = "growatt.bms.link.1862.maximum.02"
	for _, valid := range []bool{true, false} {
		t.Run(boolText(valid), func(t *testing.T) {
			ctx := strings.Replace(acceptedContext(), `"temperature_valid":true`, `"temperature_valid":`+boolText(valid), 1)
			inst, reg := registerPlanned(t, "link-maximum", "can0", linkOptions(sources, "["+ctx+"]"))
			inst.observeNamespace(frame)
			got := readReading(t, reg, maximum)
			if valid {
				if got.Validity != "good" || got.Value == nil || *got.Value != "3e1" || got.Unit != "C" {
					t.Fatalf("maximum %+v, want good at 30 C", got)
				}
			} else if got.Validity != "invalid" {
				t.Fatalf("maximum validity %q, want invalid for raw code 560", got.Validity)
			}
		})
	}
}

func linkEval(t *testing.T, inst *instance, id uint32, payload []byte) map[string]roweval.Evaluation {
	t.Helper()
	ev, reason, err := inst.evaluateLINK(nsEvidence(t, "can0", 1, 1, time.Millisecond, id, true, payload))
	if err != nil || reason != "" {
		t.Fatalf("%#x: %q %v", id, reason, err)
	}
	return ev
}

func assertReadingValidity(t *testing.T, reg *memRegistry, local, want string) {
	t.Helper()
	got := readReading(t, reg, local)
	if got.Validity != want || got.Value != nil {
		t.Fatalf("%s validity %s value %v, want %s and no value", local, got.Validity, got.Value, want)
	}
}

func assertDisposition(t *testing.T, ev roweval.Evaluation, want string) {
	t.Helper()
	if ev.Native == nil || ev.Native.Disposition != want || ev.Native.Value != nil {
		t.Fatalf("disposition %+v, want %s", ev.Native, want)
	}
}

func assertNativeQuantity(t *testing.T, ev roweval.Evaluation, want string) {
	t.Helper()
	if ev.Native == nil || ev.Native.Disposition != "accepted" || ev.Native.Value == nil || ev.Native.Value.Quantity == nil {
		t.Fatalf("native %+v", ev.Native)
	}
	got := decimalRat(t, ev.Native.Value.Quantity.Number)
	w, ok := new(big.Rat).SetString(want)
	if !ok || got.Cmp(w) != 0 {
		t.Fatalf("quantity %s, want %s", got, want)
	}
}

func TestContextAgesAdvanceFromConfiguration(t *testing.T) {
	inst := plannedNamespace(t, "pcs-age", "can0", pcsOptions("1000000000", "["+variedText()+"]"))
	base := inst.config.Context[0]
	configured := inst.config.ConfiguredAt
	time.Sleep(20 * time.Millisecond)
	first := inst.contextAt(0)
	delta := first.FieldAge - base.FieldAge
	if delta <= 0 {
		t.Fatalf("field age advanced %s", delta)
	}
	assertSameAdvance(t, "field", first.FieldAge, base.FieldAge, delta)
	for n := range base.Cells.Gates {
		assertSameAdvance(t, "cell", first.Cells.Gates[n].Age, base.Cells.Gates[n].Age, delta)
		assertSameAdvance(t, "sensor", first.Sensors.Gates[n].Age, base.Sensors.Gates[n].Age, delta)
	}
	evidence := nsEvidence(t, "can0", 4, 1, time.Millisecond, 0x313, false, []byte{0x14, 0xBE, 0xFF, 0xF6, 0xFF, 0xF6, 0x55, 0x63})
	if _, _, err := inst.evaluatePCS(evidence); err != nil {
		t.Fatal(err)
	}
	if inst.config.Context[0].FieldAge != base.FieldAge || inst.config.ConfiguredAt != configured {
		t.Fatal("traffic renewed the configured age")
	}
	for n := range base.Cells.Gates {
		if inst.config.Context[0].Cells.Gates[n].Age != base.Cells.Gates[n].Age || inst.config.Context[0].Sensors.Gates[n].Age != base.Sensors.Gates[n].Age {
			t.Fatal("traffic renewed a gate age")
		}
	}
	time.Sleep(20 * time.Millisecond)
	second := inst.contextAt(0)
	if second.FieldAge-base.FieldAge <= delta {
		t.Fatalf("later age %s, first advance %s", second.FieldAge-base.FieldAge, delta)
	}
	if back := base.aged(-time.Second); back.FieldAge != base.FieldAge || back.Cells.Gates[0].Age != base.Cells.Gates[0].Age {
		t.Fatal("negative elapsed decreased an age")
	}
	inst.config.ConfiguredAt = receiver.MonotonicAt(time.Now()) + time.Hour
	if held := inst.contextAt(0); held.FieldAge != base.FieldAge || held.Sensors.Gates[3].Age != base.Sensors.Gates[3].Age {
		t.Fatal("a future configuration decreased an age")
	}
}

func assertSameAdvance(t *testing.T, name string, got, was, delta time.Duration) {
	t.Helper()
	if got-was != delta || got < was {
		t.Fatalf("%s advanced %s, want %s", name, got-was, delta)
	}
}

func TestContextAgesSaturate(t *testing.T) {
	inst := plannedNamespace(t, "pcs-saturate", "can0", pcsOptions("1000000000", "["+openText(1)+"]"))
	inst.config.ConfiguredAt = 1
	ceiling := time.Duration(math.MaxInt64)
	inst.config.Context[0].FieldAge = ceiling - 1
	for n := range inst.config.Context[0].Cells.Gates {
		inst.config.Context[0].Cells.Gates[n].Age = ceiling - time.Duration(n+2)
		inst.config.Context[0].Sensors.Gates[n].Age = ceiling - time.Duration(n+6)
	}
	stored := inst.config.Context[0]
	got := inst.contextAt(0)
	if got.FieldAge != ceiling || got.FieldAge < 0 {
		t.Fatalf("field age %s", got.FieldAge)
	}
	for n := range got.Cells.Gates {
		if got.Cells.Gates[n].Age != ceiling || got.Sensors.Gates[n].Age != ceiling || got.Cells.Gates[n].Age < 0 {
			t.Fatalf("gate %d cell %s sensor %s", n, got.Cells.Gates[n].Age, got.Sensors.Gates[n].Age)
		}
	}
	if inst.config.Context[0] != stored {
		t.Fatal("saturation rewrote the configured ages")
	}
	rows, reason, err := inst.evaluatePCS(nsEvidence(t, "can0", 1, 1, time.Millisecond, 0x313, false, []byte{0x14, 0xBE, 0xFF, 0xF6, 0xFF, 0xF6, 0x55, 0x63}))
	if err != nil || reason != "" || rows["growatt.bms.pcs.standard.313.soc"].Candidate == nil {
		t.Fatalf("saturated evaluation reason %q err %v", reason, err)
	}
	recv := newFakeReceiver(t, "can0", 1)
	factory := factoryWith(recv, nil)
	factory.write = nil
	plans, err := factory.Plan(config("pcs-stop", `{"interface":"can0"}`, pcsOptions("1000000000", "["+openText(1)+"]")))
	if err != nil || len(plans) != 1 {
		t.Fatal(err)
	}
	built, err := factory.Construct(context.Background(), plans[0])
	if err != nil {
		t.Fatal(err)
	}
	started := built.(*instance)
	before := started.config.ConfiguredAt
	if before <= 0 {
		t.Fatal("configuration has no monotonic time")
	}
	if err := started.Start(context.Background(), feedSession{pub: &recordingPublisher{}}); err != nil {
		t.Fatal(err)
	}
	started.Stop(context.Background())
	if started.config.ConfiguredAt != before || started.config.Context[0].FieldAge != 0 {
		t.Fatal("stop renewed the configured age")
	}
}

func TestForeignInterfacePublishesNothing(t *testing.T) {
	options := pcsOptions("1000000000", "["+openText(1)+"]")
	match := []byte{0x14, 0xBE, 0xFF, 0xF6, 0xFF, 0xF6, 0x55, 0x63}
	named := []byte{0x14, 0xBE, 0xFF, 0xF6, 0xFF, 0xF6, 0x32, 0x63}
	indexed := []byte{0x14, 0xBE, 0xFF, 0xF6, 0xFF, 0xF6, 0x28, 0x63}
	direct := plannedNamespace(t, "pcs-direct", "can0", options)
	if got := publishFacts(t, direct, nsEvidence(t, "can1", 1, 1, time.Millisecond, 0x313, false, named)); len(got) != 0 {
		t.Fatalf("foreign name published %d facts", len(got))
	}
	if got := publishFacts(t, direct, nsEvidence(t, "can0", 2, 2, 2*time.Millisecond, 0x313, false, indexed)); len(got) != 0 {
		t.Fatalf("foreign index published %d facts", len(got))
	}
	assertQuantity(t, publishFacts(t, direct, nsEvidence(t, "can0", 1, 3, 3*time.Millisecond, 0x313, false, match)), "storage.state.soc", "unit.ratio", "0.85")
	recv := newFakeReceiver(t, "can0", 1)
	factory := factoryWith(recv, nil)
	factory.write = nil
	plans, err := factory.Plan(config("pcs-live", `{"interface":"can0"}`, options))
	if err != nil || len(plans) != 1 {
		t.Fatal(err)
	}
	built, err := factory.Construct(context.Background(), plans[0])
	if err != nil {
		t.Fatal(err)
	}
	pub := &recordingPublisher{}
	if err := built.Start(context.Background(), feedSession{pub: pub}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { built.Stop(context.Background()) })
	foreignName, err := canbus.NewInterfaceIdentity("can1", 1)
	if err != nil {
		t.Fatal(err)
	}
	foreignIndex, err := canbus.NewInterfaceIdentity("can0", 2)
	if err != nil {
		t.Fatal(err)
	}
	sendRecord(recv, foreignName, 1, named)
	sendRecord(recv, foreignIndex, 2, indexed)
	recv.push(3, 0x313, false, match...)
	waitReceived(t, built.(*instance), 3)
	waitFor(t, "publication", func() bool { return len(pub.snapshot()) >= 1 })
	time.Sleep(30 * time.Millisecond)
	batches := pub.snapshot()
	if len(batches) != 1 {
		t.Fatalf("batches %d", len(batches))
	}
	assertQuantity(t, batches[0].FactUpserts, "storage.state.soc", "unit.ratio", "0.85")
}

func sendRecord(recv *fakeReceiver, idn canbus.InterfaceIdentity, sequence uint64, data []byte) {
	raw := make([]byte, canbus.SocketCANRecordSize)
	binary.NativeEndian.PutUint32(raw[:4], 0x313)
	raw[4] = byte(len(data))
	copy(raw[8:], data)
	recv.records <- receiver.Record{Interface: idn, Raw: raw, Sequence: sequence, Monotonic: time.Duration(sequence) * time.Millisecond}
}
