package driver

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	semhost "github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"

	"github.com/Project-Helianthus/helianthus-canbusreg/driver/replay"
)

// readRecord is one current read service with its capability. definitions is
// "service capability" and binding is the driver's own binding identifier,
// without the stamp of the session.
type readRecord struct {
	definitions, binding string
	service              semreg.ServiceInstance
	capability           semreg.CapabilityInstance
}

// reads is every current read service of the host by its resource. It checks
// what holds for each one: a current resource and binding, the epoch and
// generation of that binding, a current source, and exactly one read capability.
func (s qualitySite) reads(t *testing.T) map[string]readRecord {
	t.Helper()
	cut, err := s.semantic.Capture(s.ctx, semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]readRecord{}
	for _, snap := range cut.Snapshots {
		capabilities := map[semreg.ServiceInstanceID][]semreg.CapabilityInstance{}
		for _, capability := range snap.Capabilities {
			if capability.Availability != semreg.AvailabilityWithdrawn {
				capabilities[capability.ServiceInstance] = append(capabilities[capability.ServiceInstance], capability)
			}
		}
		for _, service := range snap.Services {
			if service.Availability == semreg.AvailabilityWithdrawn {
				continue
			}
			if service.Resource == nil || len(capabilities[service.InstanceID]) != 1 {
				t.Fatalf("service %+v has the capabilities %+v, want one", service, capabilities[service.InstanceID])
			}
			resource, capability := string(*service.Resource), capabilities[service.InstanceID][0]
			delete(capabilities, service.InstanceID)
			if other, ok := out[resource]; ok {
				t.Fatalf("%s has the services %+v and %+v", resource, other.service, service)
			}
			requireReadPath(t, snap, service, capability)
			binding, _, _ := strings.Cut(string(service.BindingID), "@")
			out[resource] = readRecord{
				definitions: string(service.Definition.ID) + " " + string(capability.Definition.ID),
				binding:     binding, service: service, capability: capability,
			}
		}
		if len(capabilities) != 0 {
			t.Fatalf("capabilities without a current service: %+v", capabilities)
		}
	}
	return out
}

func requireReadPath(t *testing.T, snap semreg.Snapshot, service semreg.ServiceInstance, capability semreg.CapabilityInstance) {
	t.Helper()
	if !slices.ContainsFunc(snap.Resources, func(one semreg.Resource) bool {
		return one.ResourceID == *service.Resource && one.State == semreg.ResourceCurrent
	}) {
		t.Errorf("%s is on no current resource", service.InstanceID)
	}
	at := slices.IndexFunc(snap.Bindings, func(one semreg.NativeBinding) bool { return one.BindingID == service.BindingID })
	if at < 0 {
		t.Fatalf("%s names no binding of the snapshot", service.InstanceID)
	}
	binding := snap.Bindings[at]
	if binding.State != semreg.BindingCurrent || service.SourceEpochID != binding.SourceEpochID || service.DriverGeneration != binding.DriverGeneration {
		t.Errorf("service %+v is not on the path of %+v", service, binding)
	}
	if !slices.ContainsFunc(snap.Sources, func(one semreg.SourceDescriptor) bool {
		return one.SourceID == binding.SourceID && one.SourceEpochID == service.SourceEpochID && one.State == semreg.SourceCurrent
	}) {
		t.Errorf("%s has no current source", service.InstanceID)
	}
	if capability.BindingID != service.BindingID || capability.SourceEpochID != service.SourceEpochID || capability.DriverGeneration != service.DriverGeneration ||
		capability.AssetID != service.AssetID || service.AssetID != snap.AssetID {
		t.Errorf("capability %+v is not on the path of %+v", capability, service)
	}
	if !strings.Contains(string(capability.Definition.ID), ".capability.read.") || len(capability.Constraints) != 0 ||
		!slices.Equal(capability.ActivationEvidence, []semreg.EvidenceRef{binding.NativeResource}) {
		t.Errorf("capability %+v is not a plain read on its binding", capability)
	}
	if service.Qualification != semreg.QualificationQualified || service.Availability != semreg.AvailabilityAvailable || service.Revision != "1" || capability.Revision != "1" {
		t.Errorf("service %+v and capability %+v, want the first qualified revision", service, capability)
	}
	for _, envelope := range snap.Facts {
		for _, fact := range envelope.Candidates {
			// An inference names no source path of its own.
			if subjectOf(fact) == string(*service.Resource) && fact.BindingID != nil && (*fact.BindingID != service.BindingID ||
				*fact.SourceEpochID != service.SourceEpochID || *fact.DriverGeneration != service.DriverGeneration) {
				t.Errorf("%s is not read through %s", fact.CandidateID, service.InstanceID)
			}
		}
	}
}

// requireReads compares the resources that have a read service, each with its
// binding, and returns the records.
func (s qualitySite) requireReads(t *testing.T, want map[string]string) map[string]readRecord {
	t.Helper()
	records, got := s.reads(t), map[string]string{}
	for resource, record := range records {
		got[resource] = record.binding
	}
	if !maps.Equal(got, want) {
		t.Fatalf("read services\n got %v\nwant %v", got, want)
	}
	return records
}

// pageGroups is the one service and capability that the page of the instance
// names for each group, by resource.
func pageGroups(t *testing.T, factory *Factory, key string) map[string]string {
	t.Helper()
	raw, err := factory.PortalContribution(semdriver.InstanceKey(key))
	if err != nil {
		t.Fatal(err)
	}
	var page portalTestPage
	if err := json.Unmarshal(raw, &page); err != nil {
		t.Fatal(err)
	}
	resources, out := map[string]string{}, map[string]string{}
	for _, group := range page.Groups {
		resources[group.ID] = group.Resource
	}
	for _, field := range page.Fields {
		resource, definitions := resources[field.Group], string(field.Service.ID)+" "+string(field.Cap.ID)
		if held, ok := out[resource]; ok && held != definitions {
			t.Fatalf("%s names %q and %q", resource, held, definitions)
		}
		out[resource] = definitions
	}
	return out
}

const (
	readZone    = "thermal.service.zone thermal.capability.read.zone"
	readSystem  = "thermal.service.system thermal.capability.read.system"
	readCircuit = "thermal.service.refrigerant_circuit thermal.capability.read.refrigerant_circuit"
	readPack    = "storage.service.pack storage.capability.read.pack"
)

// TestEachPageGroupHasOneReadServiceOnItsOwnResource replays one Gree instance
// with sibling zones, circuits and a system. The hall is read only by the wired
// remote, whose humidity is a certified inference without a binding of its own.
// An unranked relation and an undeclared unit give no group and no service.
func TestEachPageGroupHasOneReadServiceOnItsOwnResource(t *testing.T) {
	site, factory := newQualityInputs(t, 1)
	var tracked *hostFactory
	site.Site, tracked = openConfiguredHostWithClock(t, site.clock, factory, []semhost.InstanceConfig{hostInstance("vrf", "can0", `{"profile":"gree-vrf-can","cache_age":2000000000,"units":[
		{"anchor":"a","unit":32,"zones":[{"zone":"studio","basis":"s","priority":1},{"zone":"unranked","basis":"s"}]},
		{"anchor":"b","unit":33,"zones":[{"zone":"atrium","basis":"s","priority":1}]},
		{"anchor":"c","unit":34,"wired_remote_humidity_zone":{"zone":"hall","basis":"s","priority":1}},
		{"anchor":"master","unit":8,"system":{"system":"plant","basis":"s","priority":1},"refrigerant_circuit":{"circuit":"north","basis":"s","priority":1}},
		{"anchor":"module","unit":9,"refrigerant_circuit":{"circuit":"south","basis":"s","priority":1}}]}`)})
	site.semantic = site.Tree().SemanticInput(semdriver.Filter{})
	input := site.input(t, "can0")
	site.feed(t, input, greeClass(32, 0x40, 0x60), greeClass(33, 0x40, 0x60), greeClass(34, 0x40, 0x60), greeClass(8, 0x30, 0x60), greeClass(9, 0x30, 0x60))
	site.requireReads(t, map[string]string{})

	site.feed(t, input,
		extReplayFrame(greeDataID(32, 0x20), 0, 123), extReplayFrame(greeDataID(33, 0x20), 0, 126), extReplayFrame(greeDataID(34, 0x20), 0x18, 155),
		extReplayFrame(greeDataID(8, 0x20), 0x50, 95, 148), extReplayFrame(greeDataID(9, 0x20), 0x69, 140), extReplayFrame(greeDataID(40, 0x20), 0, 123))
	want := map[string]string{
		"can/vrf/thermal-system/studio": readZone, "can/vrf/thermal-system/atrium": readZone, "can/vrf/thermal-system/hall": readZone,
		"can/vrf/vrf-system/plant": readSystem, "can/vrf/refrigerant-circuit/north": readCircuit, "can/vrf/refrigerant-circuit/south": readCircuit,
	}
	if groups := pageGroups(t, tracked.Factory, "vrf"); !maps.Equal(groups, want) {
		t.Fatalf("page groups %v, want %v", groups, want)
	}
	records := site.requireReads(t, map[string]string{
		"can/vrf/thermal-system/studio": "binding.vrf.zone.studio", "can/vrf/thermal-system/atrium": "binding.vrf.zone.atrium",
		"can/vrf/thermal-system/hall": "binding.vrf.zone.hall", "can/vrf/vrf-system/plant": "binding.vrf.system.plant",
		"can/vrf/refrigerant-circuit/north": "binding.vrf.circuit.north", "can/vrf/refrigerant-circuit/south": "binding.vrf.circuit.south",
	})
	for resource, record := range records {
		if record.definitions != want[resource] {
			t.Errorf("%s has %q, want %q", resource, record.definitions, want[resource])
		}
	}
	hall := site.graph(t)["can/vrf/thermal-system/hall thermal.measurement.humidity"].fact
	if hall.BindingID != nil || hall.Origin.Kind != semreg.OriginDeclared {
		t.Errorf("the inferred humidity has the binding %v and the origin %+v", hall.BindingID, hall.Origin)
	}

	// The equipment is no group of the page. A running capacity is an inference
	// too, and it is the only fact of the module.
	site.feed(t, input, extReplayFrame(greeDataID(9, 0x31), 0x85, 100, 0), extReplayFrame(greeDataID(33, 0x1e), 0, 1))
	records = site.reads(t)
	for resource, record := range map[string]readRecord{
		"can/vrf/gree-equipment/module": {definitions: "thermal.service.heat_generator thermal.capability.read.heat_generator", binding: "binding.vrf.equipment.module"},
		"can/vrf/gree-equipment/b":      {definitions: "thermal.service.terminal_unit thermal.capability.read.terminal_unit", binding: "binding.vrf.equipment.b"},
	} {
		if got := records[resource]; got.definitions != record.definitions || got.binding != record.binding {
			t.Errorf("%s has %+v, want %+v", resource, got, record)
		}
	}
	if len(records) != len(want)+2 {
		t.Errorf("%d read services, want those of %d groups and 2 units", len(records), len(want))
	}
}

// TestReadServiceTakesTheEpochAndGenerationOfItsBinding uses a session that
// keeps the driver's own identifiers. The host of the other tests writes the
// epoch and the generation into each record itself.
func TestReadServiceTakesTheEpochAndGenerationOfItsBinding(t *testing.T) {
	site := openQualityReplay(t, qualityGree)
	site.feed(t, site.input(t, "can0"), greeClass(32, 0x40, 0x60), extReplayFrame(greeDataID(32, 0x20), 0, 123))
	record := site.requireReads(t, map[string]string{"can/one/thermal-system/room": "binding.one.zone.room"})["can/one/thermal-system/room"]
	if record.service.SourceEpochID != "epoch.one" || record.service.DriverGeneration != "1" || record.service.AssetID != "asset.one" || record.definitions != readZone {
		t.Errorf("service %+v, want the path of the driver's binding", record.service)
	}
}

// indexedOptions gives the project options the receiver index of the interface.
func indexedOptions(t *testing.T, index int, o Options) string {
	t.Helper()
	return strings.ReplaceAll(projectOptions(t, o), `"interface_index":1,`, `"interface_index":`+itoa(index)+`,`)
}

// TestEachStoragePackHasOneReadService runs every storage profile as its own
// instance on one host. The packs that a page describes are the packs with a
// service; the coordinator of the LINK instance has neither.
func TestEachStoragePackHasOneReadService(t *testing.T) {
	legacy := standardPCS()
	modern := legacy
	modern.Release = "0011"
	extended := extendedRouteSelection()
	measurement := stdReplayFrame(0x313, 0x14, 0xBE, 0x00, 0x64, 0x00, 0xF0, 85, 0x80|99)
	module := func(source uint32) replay.Frame {
		return extReplayFrame(0x1807F400|source, 0x10, 0, 2, 3, 0x55, 3, 0x55, 7)
	}
	cases := []struct {
		key, options string
		frames       []replay.Frame
		want         map[string]string
	}{
		{"v104", profileMeasurement, []replay.Frame{measurement}, map[string]string{"can/v104/battery": "binding.v104"}},
		{"v108", profileEvents, []replay.Frame{measurement}, map[string]string{"can/v108/battery": "binding.v108"}},
		{"common", profileLocal, []replay.Frame{measurement}, map[string]string{"can/common/battery": "binding.common"}},
		{"monitor", profileWatch, []replay.Frame{extReplayFrame(0x04010001, 0x64, 0, 0x3a, 0x75, 0, 0, 0, 0)}, map[string]string{"can/monitor/battery": "binding.monitor"}},
		{"pcs", indexedOptions(t, 5, Options{Profile: ProfilePCS, PCS: &legacy}), []replay.Frame{measurement}, map[string]string{"can/pcs/pack": "binding.pcs"}},
		{"pcs-modern", indexedOptions(t, 6, Options{Profile: ProfilePCS, PCS: &modern}), []replay.Frame{measurement}, map[string]string{"can/pcs-modern/pack": "binding.pcs-modern"}},
		{"pcs-extended", indexedOptions(t, 7, Options{Profile: ProfilePCS, PCS: &extended}), []replay.Frame{extReplayFrame(0x1902F202, 0x34, 0x12, 0, 0, 0x78, 0x56, 0xE8, 3)},
			map[string]string{"can/pcs-extended/pack": "binding.pcs-extended"}},
		{"link", indexedOptions(t, 8, Options{Profile: ProfileLINK, Sources: append(localModules(), coordinatorEntry())}), []replay.Frame{module(1), module(0x0A), module(0xF4)},
			map[string]string{"can/link/pack.01": "binding.link.01", "can/link/pack.0A": "binding.link.0A"}},
	}
	instances, all := []semhost.InstanceConfig{}, map[string]string{}
	for n, tc := range cases {
		instances = append(instances, hostInstance(tc.key, "can"+itoa(n), tc.options))
		maps.Copy(all, tc.want)
	}
	site, factory := newQualityInputs(t, len(cases))
	var tracked *hostFactory
	site.Site, tracked = openConfiguredHostWithClock(t, site.clock, factory, instances)
	site.semantic = site.Tree().SemanticInput(semdriver.Filter{})
	inputs := make([]*qualityInput, len(cases))
	for n, tc := range cases {
		inputs[n] = site.input(t, "can"+itoa(n))
		site.feed(t, inputs[n], tc.frames...)
	}
	// The host takes the next readings with the same declarations.
	site.clock.elapsed.Add(int64(time.Millisecond))
	for n, tc := range cases {
		site.feed(t, inputs[n], tc.frames...)
	}
	for name, one := range site.graph(t) {
		if one.fact.Revision != "2" {
			t.Errorf("%s has the revision %s, want the second", name, one.fact.Revision)
		}
	}
	records := site.requireReads(t, all)
	epochs := map[semreg.SourceEpochID]string{}
	for _, tc := range cases {
		groups := pageGroups(t, tracked.Factory, tc.key)
		if len(groups) != len(tc.want) {
			t.Errorf("%s: page groups %v, want those of %v", tc.key, groups, tc.want)
		}
		for resource := range tc.want {
			if record := records[resource]; record.definitions != readPack || groups[resource] != readPack {
				t.Errorf("%s has %q and its page names %q, want %q", resource, record.definitions, groups[resource], readPack)
			}
			epoch := records[resource].service.SourceEpochID
			if other, ok := epochs[epoch]; ok && other != tc.key {
				t.Errorf("%s and %s share the epoch %s", other, tc.key, epoch)
			}
			epochs[epoch] = tc.key
		}
	}
}

// TestRecordWithoutAnAdmittedReadingDeclaresNoService: a record that gives no
// fact declares nothing, and a module that sends declares only its own pack.
func TestRecordWithoutAnAdmittedReadingDeclaresNoService(t *testing.T) {
	unresolved := strings.Replace(indexedOptions(t, 2, Options{Profile: ProfilePCS, PCS: ptrSelection(standardPCS())}), `"publisher_resolved":true`, `"publisher_resolved":false`, 1)
	if !strings.Contains(unresolved, `"publisher_resolved":false`) {
		t.Fatal("the options have no publisher assertion")
	}
	measurement := stdReplayFrame(0x313, 0x14, 0xBE, 0x00, 0x64, 0x00, 0xF0, 85, 0x80|99)
	site := openQualitySite(t, hostInstance("bms", "can0", profileMeasurement), hostInstance("pcs", "can1", unresolved),
		hostInstance("plain", "can2", profileCommon), hostInstance("link", "can3", indexedOptions(t, 4, Options{Profile: ProfileLINK, Sources: localModules()})))
	bms, pcs, plain, modules := site.input(t, "can0"), site.input(t, "can1"), site.input(t, "can2"), site.input(t, "can3")
	site.feed(t, bms, stdReplayFrame(0x313, 0x14, 0xBE), stdReplayFrame(0x7F0, 1, 2, 3, 4, 5, 6, 7, 8))
	site.feed(t, pcs, measurement)
	site.feed(t, plain, measurement)
	site.requireReads(t, map[string]string{})
	site.feed(t, modules, extReplayFrame(0x1807F40A, 0x10, 0, 2, 3, 0x55, 3, 0x55, 7))
	site.requireReads(t, map[string]string{"can/link/pack.0A": "binding.link.0A"})
}

// TestWithdrawnReadingLeavesItsServiceOnItsOwnResource: another device takes the
// address of one unit, and the lowest cell of a pack moves. The value leaves the
// resource and goes to no other; the service stays as it was declared, so a later
// reading of the same resource needs no second one.
func TestWithdrawnReadingLeavesItsServiceOnItsOwnResource(t *testing.T) {
	const air = " thermal.measurement.air_temperature"
	site := openQualitySite(t, hostInstance("vrf", "can0", `{"profile":"gree-vrf-can","cache_age":2000000000,"units":[
		{"anchor":"a","unit":32,"zones":[{"zone":"studio","basis":"s","priority":1}]},{"anchor":"b","unit":33,"zones":[{"zone":"atrium","basis":"s","priority":1}]}]}`),
		hostInstance("bms", "can1", profileMeasurement))
	units, pack := site.input(t, "can0"), site.input(t, "can1")
	studioAir := extReplayFrame(greeDataID(32, 0x20), 0, 123)
	site.feed(t, units, greeClass(32, 0x40, 0x60), greeClass(33, 0x40, 0x60), studioAir, extReplayFrame(greeDataID(33, 0x20), 0, 126))
	site.feed(t, pack, extrema319(3450, 3120, 3, 12))
	const studio, atrium, battery = "can/vrf/thermal-system/studio", "can/vrf/thermal-system/atrium", "can/bms/battery"
	want := map[string]string{
		studio: "binding.vrf.zone.studio", atrium: "binding.vrf.zone.atrium",
		battery + "/cell-3": "binding.bms", battery + "/cell-12": "binding.bms",
	}
	before := site.requireReads(t, want)
	requireSame := func(after map[string]readRecord) {
		t.Helper()
		for resource, record := range before {
			if got := after[resource]; *got.service.Resource != *record.service.Resource || got.service.InstanceID != record.service.InstanceID || got.capability.InstanceID != record.capability.InstanceID {
				t.Errorf("%s has %+v, want the earlier %+v", resource, got, record)
			}
		}
	}

	site.feed(t, units, greeClass(32, 0x30, 0x60), studioAir)
	site.feed(t, pack, extrema319(3450, 3110, 3, 5))
	want[battery+"/cell-5"] = "binding.bms"
	requireSame(site.requireReads(t, want))
	graph := site.graph(t)
	for name, value := range map[string]string{
		studio + air: "", atrium + air: "299.15 unit.kelvin",
		battery + "/cell-12 " + cellMin: "", battery + "/cell-5 " + cellMin: "3.11 unit.volt", battery + "/cell-3 " + cellMax: "3.45 unit.volt",
	} {
		got := ""
		if one, ok := graph[name]; ok {
			got = storageText(t, one.fact.Value)
		}
		if got != value {
			t.Errorf("%s = %q, want %q", name, got, value)
		}
	}

	site.feed(t, units, greeClass(32, 0x41, 0x60), extReplayFrame(greeDataID(32, 0x20), 0, 130))
	requireSame(site.requireReads(t, want))
	if text := storageText(t, site.graph(t)[studio+air].fact.Value); text != "303.15 unit.kelvin" {
		t.Errorf("the next studio temperature is %s", text)
	}
}

// TestReadServicesEndWithTheirSession: stopping an instance ends its services
// and leaves those of a peer. The next session declares each again on its own
// epoch, and only from a record that it received itself.
func TestReadServicesEndWithTheirSession(t *testing.T) {
	modules := Options{Profile: ProfileLINK, Sources: localModules()}
	site := openQualitySite(t, hostInstance("one", "can0", indexedOptions(t, 1, modules)), hostInstance("two", "can1", indexedOptions(t, 2, modules)))
	module := func(source uint32) replay.Frame {
		return extReplayFrame(0x1807F400|source, 0x10, 0, 2, 3, 0x55, 3, 0x55, 7)
	}
	site.feed(t, site.input(t, "can0"), module(1), module(0x0A))
	site.feed(t, site.input(t, "can1"), module(1))
	peer := map[string]string{"can/two/pack.01": "binding.two.01"}
	both := maps.Clone(peer)
	both["can/one/pack.01"], both["can/one/pack.0A"] = "binding.one.01", "binding.one.0A"
	before := site.requireReads(t, both)

	disableInstance(t, site.Site, "one")
	site.requireReads(t, peer)
	ref := life.Ref{Driver: Kind, Instance: "one"}
	waitFor(t, "the instance to accept a start", func() bool {
		_, err := site.SetDesired(site.ctx, ref, life.MethodStart, snapshotReceiverStatus(t, site.Site, ref).DesiredRevision)
		return err == nil
	})
	again := site.input(t, "can0")
	site.requireReads(t, peer)
	site.clock.elapsed.Add(int64(time.Millisecond))
	site.feed(t, again, module(0x0A))
	peer["can/one/pack.0A"] = "binding.one.0A"
	after := site.requireReads(t, peer)
	old, renewed := before["can/one/pack.0A"].service, after["can/one/pack.0A"].service
	if renewed.SourceEpochID == old.SourceEpochID || renewed.InstanceID == old.InstanceID || renewed.BindingID == old.BindingID {
		t.Errorf("the next session has %+v after %+v, want its own epoch, binding and identifier", renewed, old)
	}
	if held := after["can/two/pack.01"].service; *held.Resource != *before["can/two/pack.01"].service.Resource || held.SourceEpochID != before["can/two/pack.01"].service.SourceEpochID {
		t.Errorf("the peer has %+v, want the unchanged %+v", held, before["can/two/pack.01"].service)
	}
}
