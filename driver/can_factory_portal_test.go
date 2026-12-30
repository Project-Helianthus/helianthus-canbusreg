package driver

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-canbusreg/driver/replay"
	semhost "github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs"
)

type portalDescriber interface {
	PortalContribution(semdriver.InstanceKey) ([]byte, error)
}

type portalTestField struct {
	ID, Group string
	Order     int
	Ref       semreg.DefinitionRef
	Service   semreg.DefinitionRef `json:"service_ref"`
	Cap       semreg.DefinitionRef `json:"capability_ref"`
	Unit      semreg.DefinitionRef `json:"unit_ref"`
}

type portalTestPage struct {
	Contract        string
	ManifestVersion string `json:"manifest_version"`
	Contributor     struct {
		Driver string `json:"driver_id"`
	}
	Groups []struct {
		ID       string
		Resource string `json:"resource_context"`
		Label    portalTestLabel
		Order    int
	}
	Fields                      []portalTestField
	Actions, Diagnostics, Views []json.RawMessage
}

func planPortalInstance(t *testing.T, f *Factory, key, iface, options string) {
	t.Helper()
	plans, err := f.Plan(semdriver.Config{Instance: key, Enabled: true,
		Transport: json.RawMessage(fmt.Sprintf(`{"interface":%q}`, iface)), Options: json.RawMessage(options)})
	if err != nil || len(plans) != 1 {
		t.Fatalf("plan %s: %v, %v", key, plans, err)
	}
}

func describePortal(t *testing.T, f portalDescriber, key string, want map[string][]string) map[string]string {
	t.Helper()
	raw, err := f.PortalContribution(semdriver.InstanceKey(key))
	if err != nil {
		t.Fatal(err)
	}
	var page portalTestPage
	if err := json.Unmarshal(raw, &page); err != nil {
		t.Fatal(err)
	}
	version := "1.0.1"
	for _, fields := range want {
		if len(fields) != 0 && strings.HasPrefix(fields[0], "storage.") {
			version = "1.0.2"
			break
		}
	}
	if page.Contract != "helianthus.gateway.portal-contribution/v1" || page.ManifestVersion != version || page.Contributor.Driver != key {
		t.Fatalf("page header: %+v", page)
	}
	for _, empty := range [][]json.RawMessage{page.Actions, page.Diagnostics} {
		if empty == nil || len(empty) != 0 {
			t.Fatalf("expected an explicit empty collection: %s", raw)
		}
	}
	if len(page.Views) == 0 {
		t.Fatalf("Portal selects no views for %s although the page supplies %d fields", key, len(page.Fields))
	}
	resources, labels := map[string]string{}, map[string]string{}
	for _, group := range page.Groups {
		resources[group.ID] = group.Resource
		labels[group.Resource] = group.Label.Default
	}
	if len(resources) != len(want) || len(labels) != len(want) {
		t.Fatalf("groups %+v, want %v", page.Groups, want)
	}
	catalog, err := packs.NewMetadataRegistry()
	if err != nil {
		t.Fatal(err)
	}
	fields := map[string][]string{}
	for i, field := range page.Fields {
		canonical, ok := catalog.CanonicalUnit(field.Ref)
		if !ok || field.Unit != canonical || !catalog.FieldMatches(field.Ref, field.Service, field.Cap) ||
			!catalog.ServiceOwnsCapability(field.Service, field.Cap) {
			t.Fatalf("invalid catalog references: %+v", field)
		}
		resource, ok := resources[field.Group]
		if !ok || field.ID != field.Group+"."+string(field.Ref.ID) || field.Order != i {
			t.Fatalf("field identity, group or order: %+v", field)
		}
		fields[resource] = append(fields[resource], string(field.Ref.ID))
	}
	if !reflect.DeepEqual(fields, want) {
		t.Fatalf("fields %v, want %v", fields, want)
	}
	assertPortalViews(t, page, want)
	assertPortalDeterministic(t, f, key, raw)
	t.Logf("portal-manifest %s", raw)
	return labels
}

func TestPortalDescribesConfiguredGreeZonesIndependently(t *testing.T) {
	f := NewFactory()
	planPortalInstance(t, f, "west", "can0", `{"profile":"gree-vrf-can","cache_age":30000000000,"units":[
		{"anchor":"terminal","unit":32,"zones":[{"zone":"studio","basis":"synthetic","priority":1,"setting_owner":true},
		{"zone":"unranked","basis":"synthetic"}]}]}`)
	planPortalInstance(t, f, "east", "can1", `{"profile":"gree-vrf-can","cache_age":30000000000,"units":[
		{"anchor":"terminal","unit":33,"humidity_sensor_zone":{"zone":"atrium","basis":"synthetic","priority":2}}]}`)
	west := describePortal(t, f, "west", map[string][]string{
		"can/west/thermal-system/studio": {"thermal.measurement.air_temperature", "thermal.setpoint.temperature_setpoint"},
	})
	east := describePortal(t, f, "east", map[string][]string{
		"can/east/thermal-system/atrium": {"thermal.measurement.humidity"},
	})
	if !maps.Equal(west, map[string]string{"can/west/thermal-system/studio": "studio"}) ||
		!maps.Equal(east, map[string]string{"can/east/thermal-system/atrium": "atrium"}) {
		t.Fatalf("zone labels %v and %v", west, east)
	}
}

func TestPortalDescribesStoragePackReadingsByProfile(t *testing.T) {
	f := NewFactory()
	legacyPCS := Options{Profile: ProfilePCS, CacheAge: time.Second, PCS: &PCSSelection{
		Flavor: "pcs-standard", ProjectCode: "QAAA", Release: "0006", Direction: "bms-to-pcs",
		Scope: "local", Bank: "ordinary", Endpoint: "coordinator", Group: "0", Slot: "1", Epoch: 4,
	}}
	pcsOptions, err := marshalProject(legacyPCS)
	if err != nil {
		t.Fatal(err)
	}
	linkOptions, err := marshalProject(Options{Profile: ProfileLINK, CacheAge: time.Second,
		Sources: []LINKSourceSelection{moduleEntry(2, "02", "QAAA", "0006", "")}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		key, options, suffix string
		fields               []string
	}{
		{"bms", profileMeasurement, "battery", []string{
			"storage.capacity.full_charge", "storage.capacity.remaining", "storage.limit.charge_current", "storage.limit.discharge_current",
			"storage.pack.current", "storage.pack.power", "storage.pack.voltage", "storage.state.cycle_count", "storage.state.soc", "storage.state.soh",
		}},
		{"bms-v108", profileEvents, "battery", []string{
			"storage.capacity.full_charge", "storage.capacity.remaining", "storage.limit.charge_current", "storage.limit.discharge_current",
			"storage.pack.current", "storage.pack.power", "storage.pack.voltage", "storage.state.cycle_count", "storage.state.soc", "storage.state.soh", "storage.temperature.pack",
		}},
		{"common", profileLocal, "battery", []string{"storage.limit.charge_current", "storage.limit.discharge_current", "storage.pack.current", "storage.pack.voltage", "storage.state.soc", "storage.state.soh"}},
		{"monitor", profileWatch, "battery", []string{"storage.capacity.full_charge", "storage.capacity.remaining", "storage.limit.charge_current", "storage.limit.discharge_current", "storage.pack.current", "storage.pack.voltage", "storage.state.cycle_count"}},
		{"pcs", string(pcsOptions), "pack", []string{"storage.pack.current", "storage.pack.voltage", "storage.state.soc", "storage.state.soh"}},
		{"link", string(linkOptions), "pack.02", []string{"storage.capacity.full_charge", "storage.capacity.remaining", "storage.pack.current", "storage.pack.voltage", "storage.state.cycle_count"}},
	} {
		t.Run(tc.key, func(t *testing.T) {
			planPortalInstance(t, f, tc.key, "can0", tc.options)
			resource := "can/" + tc.key + "/" + tc.suffix
			if got := describePortal(t, f, tc.key, map[string][]string{resource: tc.fields})[resource]; got != "Battery pack ("+tc.key+")" {
				t.Fatalf("pack label %q", got)
			}
		})
	}
}

func TestPortalRefusesMissingInvalidAndUnsupportedInstances(t *testing.T) {
	f := NewFactory()
	planPortalInstance(t, f, "unscoped", "can0", `{"profile":"growatt-bms-can-common"}`)
	planPortalInstance(t, f, "no-association", "can0", `{"profile":"gree-vrf-can","cache_age":30000000000,"units":[{"anchor":"terminal","unit":32}]}`)
	for _, config := range []semdriver.Config{
		{Instance: "disabled", Transport: json.RawMessage(`{"interface":"can0"}`), Options: json.RawMessage(profileMeasurement)},
		{Instance: "invalid", Enabled: true, Transport: json.RawMessage(`{"interface":"bad interface"}`), Options: json.RawMessage(profileMeasurement)},
		{Instance: "foreign", Enabled: true, Transport: json.RawMessage(`{"other":"synthetic"}`), Options: json.RawMessage(`{"profile":"foreign"}`)},
	} {
		if plans, err := f.Plan(config); len(plans) != 0 || (err != nil) != (config.Instance == "invalid") {
			t.Fatalf("plan %s: %v, %v", config.Instance, plans, err)
		}
	}
	for _, key := range strings.Fields("missing invalid foreign disabled unscoped no-association") {
		if data, err := f.PortalContribution(semdriver.InstanceKey(key)); len(data) != 0 || err == nil {
			t.Errorf("unexpected description for %q: %s, %v", key, data, err)
		}
	}
}

func TestPortalMatchesTheResourcesOfTwoAcquiredGreeInstances(t *testing.T) {
	options := func(zone string, unit int) string {
		return fmt.Sprintf(`{"profile":"gree-vrf-can","cache_age":30000000000,"units":[
			{"anchor":"terminal","unit":%d,"zones":[{"zone":%q,"basis":"synthetic","priority":1}]}]}`, unit, zone)
	}
	const left, right = "left", "right"
	inputs := []semhost.InstanceConfig{
		hostInstance(left, "can0", options("studio", 32)),
		hostInstance(right, "can1", options("atrium", 33)),
	}
	site, tracked, sources := openHost(t, time.Unix(100, 0), map[string]replay.Script{
		"can0": scriptOf("can0", 1, greeClass(32, 0x40, 0x60), extReplayFrame(greeDataID(32, 0x20), 0, 123)),
		"can1": scriptOf("can1", 2, greeClass(33, 0x40, 0x60), extReplayFrame(greeDataID(33, 0x20), 0, 119)),
	}, inputs)
	waitReplay(t, sources["can0"], tracked.take(left))
	waitReplay(t, sources["can1"], tracked.take(right))
	const field = "thermal.measurement.air_temperature"
	const setpoint = "thermal.setpoint.temperature_setpoint"
	const studio = "can/left/thermal-system/studio"
	const atrium = "can/right/thermal-system/atrium"
	describePortal(t, tracked.Factory, left, map[string][]string{studio: {field, setpoint}})
	describePortal(t, tracked.Factory, right, map[string][]string{atrium: {field, setpoint}})
	cut, err := site.Tree().SemanticInput(semdriver.Filter{}).Capture(context.Background(), semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	observations := map[string]string{}
	for _, snapshot := range cut.Snapshots {
		for _, envelope := range snapshot.Facts {
			for _, candidate := range envelope.Candidates {
				if candidate.Key.FactID == field {
					observations[subjectOf(candidate)] = storageText(t, candidate.Value)
				}
			}
		}
	}
	if !maps.Equal(observations, map[string]string{studio: "296.15 unit.kelvin", atrium: "292.15 unit.kelvin"}) {
		t.Fatalf("acquired observations: %v", observations)
	}
}

func TestPortalMatchesPCSSelectionAndMeasurementAdmission(t *testing.T) {
	legacy := standardPCS()
	modern := legacy
	modern.Release = "0011"
	extended := legacy
	extended.Flavor, extended.RouteSet, extended.Destination, extended.Source = "pcs-extended19", true, 0xf2, 2
	wrongRoute := extended
	wrongRoute.Destination = 0xf3
	parallel := modern
	parallel.Flavor, parallel.Bank = "pcs-parallel", "parallel"
	f := NewFactory()
	for _, tc := range []struct {
		key       string
		selection PCSSelection
		withheld  string
		fields    []string
	}{
		{key: "release11", selection: modern, fields: []string{
			"storage.pack.current", "storage.state.soc", "storage.state.soh", "storage.temperature.pack",
		}},
		{key: "no-temperature", selection: modern, withheld: "temperature_valid", fields: []string{
			"storage.pack.current", "storage.state.soc", "storage.state.soh",
		}},
		{key: "no-sensor-count", selection: modern, withheld: "sensor count", fields: []string{
			"storage.pack.current", "storage.state.soc", "storage.state.soh",
		}},
		{key: "extended", selection: extended, fields: []string{"storage.pack.current", "storage.pack.voltage", "storage.state.soc"}},
		{key: "wrong-route", selection: wrongRoute},
		{key: "parallel", selection: parallel},
		{key: "no-publisher", selection: legacy, withheld: "publisher_resolved"},
		{key: "no-measurement", selection: legacy, withheld: "measurement_valid"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			ctx := openContext(1)
			ctx.PublisherResolved = tc.withheld != "publisher_resolved"
			ctx.MeasurementValid = tc.withheld != "measurement_valid"
			ctx.TemperatureValid = tc.withheld != "temperature_valid"
			ctx.Sensors.Count, ctx.Sensors.CountValid = 1, tc.withheld != "sensor count"
			contextJSON, err := json.Marshal([]associationContext{ctx})
			if err != nil {
				t.Fatal(err)
			}
			options, err := json.Marshal(Options{Profile: ProfilePCS, CacheAge: time.Second, PCS: &tc.selection, Context: contextJSON})
			if err != nil {
				t.Fatal(err)
			}
			planPortalInstance(t, f, tc.key, "can0", string(options))
			if tc.fields == nil {
				if data, err := f.PortalContribution(semdriver.InstanceKey(tc.key)); len(data) != 0 || err == nil {
					t.Fatalf("unexpected page: %s, %v", data, err)
				}
				return
			}
			describePortal(t, f, tc.key, map[string][]string{"can/" + tc.key + "/pack": tc.fields})
		})
	}
}

func TestPortalDescribesLinkModulesWithTheirOwnFieldGroups(t *testing.T) {
	f := NewFactory()
	options, err := marshalProject(Options{Profile: ProfileLINK, CacheAge: time.Second, Sources: []LINKSourceSelection{
		moduleEntry(3, "03", "QAAA", "0011", ""), coordinatorEntry(), moduleEntry(2, "02", "QAAA", "0006", ""),
	}})
	if err != nil {
		t.Fatal(err)
	}
	planPortalInstance(t, f, "modules", "can0", string(options))
	describePortal(t, f, "modules", map[string][]string{
		"can/modules/pack.02": {"storage.capacity.full_charge", "storage.capacity.remaining", "storage.pack.current", "storage.pack.voltage", "storage.state.cycle_count"},
		"can/modules/pack.03": {"storage.pack.current", "storage.pack.voltage", "storage.state.soc"},
	})
}

func TestPortalDescribesOnlyDeclaredGreeOutdoorSubjects(t *testing.T) {
	f := NewFactory()
	planPortalInstance(t, f, "outdoor", "can0", `{"profile":"gree-vrf-can","cache_age":30000000000,"units":[
		{"anchor":"source","unit":8,"system":{"system":"plant","basis":"synthetic","priority":1},
		"refrigerant_circuit":{"circuit":"loop","basis":"synthetic","priority":2}},
		{"anchor":"unranked","unit":9,"system":{"system":"unranked","basis":"synthetic"}}]}`)
	describePortal(t, f, "outdoor", map[string][]string{
		"can/outdoor/vrf-system/plant": {"thermal.measurement.outdoor_air_temperature"},
		"can/outdoor/refrigerant-circuit/loop": {"thermal.measurement.refrigerant_condensing_temperature", "thermal.measurement.refrigerant_evaporating_temperature",
			"thermal.measurement.refrigerant_high_side_pressure", "thermal.measurement.refrigerant_low_side_pressure"},
	})
}

// TestPortalDescribesASystemOnlyWithItsMasterUnit replays the same outdoor
// frames from the master and from another module: the page has a system group
// exactly where the replay gives the system a fact.
func TestPortalDescribesASystemOnlyWithItsMasterUnit(t *testing.T) {
	const master, sibling = "master", "sibling"
	options := func(unit int) string {
		return fmt.Sprintf(`{"profile":"gree-vrf-can","cache_age":30000000000,"units":[
			{"anchor":"module","unit":%d,"system":{"system":"plant","basis":"synthetic","priority":1}},
			{"anchor":"terminal","unit":32,"zones":[{"zone":"studio","basis":"synthetic","priority":1}]}]}`, unit)
	}
	frames := func(unit uint32) []replay.Frame {
		return []replay.Frame{
			greeClass(unit, 0x30, 0x60), greeClass(32, 0x40, 0x60),
			extReplayFrame(greeDataID(unit, 0x20), 0x50, 120), extReplayFrame(greeDataID(32, 0x20), 0, 123),
		}
	}
	site, tracked, sources := openHost(t, time.Unix(100, 0), map[string]replay.Script{
		"can0": scriptOf("can0", 1, frames(8)...), "can1": scriptOf("can1", 2, frames(9)...),
	}, []semhost.InstanceConfig{hostInstance(master, "can0", options(8)), hostInstance(sibling, "can1", options(9))})
	waitReplay(t, sources["can0"], tracked.take(master))
	waitReplay(t, sources["can1"], tracked.take(sibling))
	const air, outdoorAir = "thermal.measurement.air_temperature", "thermal.measurement.outdoor_air_temperature"
	zone := []string{air, "thermal.setpoint.temperature_setpoint"}
	describePortal(t, tracked.Factory, master, map[string][]string{
		"can/master/thermal-system/studio": zone, "can/master/vrf-system/plant": {outdoorAir},
	})
	describePortal(t, tracked.Factory, sibling, map[string][]string{"can/sibling/thermal-system/studio": zone})
	cut, err := site.Tree().SemanticInput(semdriver.Filter{}).Capture(context.Background(), semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	observed := map[string]string{}
	for _, snapshot := range cut.Snapshots {
		for _, envelope := range snapshot.Facts {
			for _, candidate := range envelope.Candidates {
				if id := string(candidate.Key.FactID); id == air || id == outdoorAir {
					observed[subjectOf(candidate)] = id
				}
			}
		}
	}
	if want := map[string]string{
		"can/master/thermal-system/studio": air, "can/master/vrf-system/plant": outdoorAir, "can/sibling/thermal-system/studio": air,
	}; !maps.Equal(observed, want) {
		t.Fatalf("acquired observations %v, want %v", observed, want)
	}
}

func TestPortalOmitsGreeSubjectsOutsideTheUnitCoordinate(t *testing.T) {
	const system = `"system":{"system":"plant","basis":"synthetic","priority":1}`
	const circuit = `"refrigerant_circuit":{"circuit":"loop","basis":"synthetic","priority":1}`
	const zones = `"zones":[{"zone":"studio","basis":"synthetic","priority":1}]`
	const humidity = `"humidity_sensor_zone":{"zone":"studio","basis":"synthetic","priority":1}`
	f := NewFactory()
	for _, tc := range []struct {
		key, relation string
		unit          int
	}{
		{"system-on-another-module", system, 9},
		{"system-on-an-indoor-unit", system, 32},
		{"circuit-on-an-indoor-unit", circuit, 32},
		{"zone-on-an-outdoor-unit", zones, 8},
		{"humidity-without-a-class", humidity, 5},
	} {
		planPortalInstance(t, f, tc.key, "can0", fmt.Sprintf(
			`{"profile":"gree-vrf-can","cache_age":30000000000,"units":[{"anchor":"unit","unit":%d,%s}]}`, tc.unit, tc.relation))
		if data, err := f.PortalContribution(semdriver.InstanceKey(tc.key)); len(data) != 0 || err == nil {
			t.Errorf("unexpected description for %s: %s, %v", tc.key, data, err)
		}
	}
	planPortalInstance(t, f, "circuit-on-another-module", "can0",
		`{"profile":"gree-vrf-can","cache_age":30000000000,"units":[{"anchor":"unit","unit":9,`+circuit+`}]}`)
	describePortal(t, f, "circuit-on-another-module", map[string][]string{
		"can/circuit-on-another-module/refrigerant-circuit/loop": {"thermal.measurement.refrigerant_condensing_temperature", "thermal.measurement.refrigerant_evaporating_temperature",
			"thermal.measurement.refrigerant_high_side_pressure", "thermal.measurement.refrigerant_low_side_pressure"},
	})
}
