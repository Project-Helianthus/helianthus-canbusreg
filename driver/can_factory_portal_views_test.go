package driver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-canbusreg/driver/replay"
	semhost "github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

type portalTestLabel struct{ Key, Default string }

type portalTestView struct {
	ID, Group, Renderer, Slot, Lens string
	Label                           portalTestLabel
	FieldIDs                        []string `json:"field_ids"`
	DiagnosticIDs                   []string `json:"diagnostic_ids"`
	Order                           int
}

func TestPortalSelectsFieldsForPublishedResources(t *testing.T) {
	const circuitOptions = `{"profile":"gree-vrf-can","cache_age":30000000000,"units":[
		{"anchor":"source","unit":8,"refrigerant_circuit":{"circuit":"loop","basis":"synthetic","priority":1}}]}`
	const ownedOptions = `{"profile":"growatt-bms-can-v104","cache_age":2000000000,"system":"plant","battery":"bank"}`
	pcs := standardPCS()
	cases := []struct {
		key, options, suffix string
		frames               []replay.Frame
		memberLens           semreg.DefinitionID
		overview, inLens     []semreg.DefinitionID
	}{
		{"bare", profileMeasurement, "battery", []replay.Frame{measurementFrame()},
			"lens.equipment_composition", []semreg.DefinitionID{"storage.pack.current", "storage.pack.power", "storage.pack.voltage", "storage.state.soc"}, nil},
		{"owned", ownedOptions, "battery", []replay.Frame{measurementFrame()},
			"lens.equipment_composition", []semreg.DefinitionID{"storage.pack.current", "storage.pack.power", "storage.pack.voltage", "storage.state.soc"}, nil},
		{"pcs", indexedOptions(t, 3, Options{Profile: ProfilePCS, PCS: &pcs}), "pack",
			[]replay.Frame{measurementFrame()}, "lens.equipment_composition", []semreg.DefinitionID{"storage.pack.voltage"}, nil},
		{"link", indexedOptions(t, 4, Options{Profile: ProfileLINK, Sources: localModules()}), "pack.01",
			[]replay.Frame{extReplayFrame(0x1807F401, 0x10, 0, 2, 3, 0x55, 3, 0x55, 7)},
			"lens.equipment_composition", []semreg.DefinitionID{"storage.state.soc"}, nil},
		{"v108", profileEvents, "battery", []replay.Frame{stdReplayFrame(0x313, 0x13, 0x88, 0xff, 0x83, 0x00, 0xfb, 80, 95)},
			"lens.equipment_composition", []semreg.DefinitionID{"storage.pack.voltage"}, []semreg.DefinitionID{"storage.temperature.pack"}},
		{"gree", circuitOptions, "refrigerant-circuit/loop", []replay.Frame{
			greeClass(8, 0x30, 0x60), extReplayFrame(greeDataID(8, 0x20), 0x51, 148, 104),
			extReplayFrame(greeDataID(8, 0x31), 0x91, 0xa3, 0x09), extReplayFrame(greeDataID(8, 0x31), 0x93, 0x59, 0x01),
		}, "lens.hydraulic", nil, []semreg.DefinitionID{
			"thermal.measurement.refrigerant_condensing_temperature", "thermal.measurement.refrigerant_evaporating_temperature",
			"thermal.measurement.refrigerant_high_side_pressure", "thermal.measurement.refrigerant_low_side_pressure",
		}},
	}
	scripts := make(map[string]replay.Script)
	instances := make([]semhost.InstanceConfig, 0, len(cases))
	for n, tc := range cases {
		iface := fmt.Sprintf("can%d", n)
		scripts[iface] = scriptOf(iface, n+1, tc.frames...)
		instances = append(instances, hostInstance(tc.key, iface, tc.options))
	}
	site, tracked, sources := openHost(t, time.Unix(100, 0), scripts, instances)
	for n, tc := range cases {
		waitReplay(t, sources[fmt.Sprintf("can%d", n)], tracked.take(tc.key))
	}
	input := site.Tree().SemanticInput(semdriver.Filter{})
	cut, err := input.Capture(context.Background(), semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.key, func(t *testing.T) {
			resource := semreg.ResourceID("can/" + tc.key + "/" + tc.suffix)
			lens := tc.memberLens
			roots := graph.EntryPoint{Kind: graph.EntryLensRoots, Lens: lens}
			members := readPortalTestLens(t, input, cut.Ref, lens, roots, graph.DirectionOutgoing)
			if !slices.ContainsFunc(members.Resources, func(row graph.LensResource) bool { return row.Resource.ResourceID == resource }) {
				t.Fatalf("%s does not hold %s from its roots", lens, resource)
			}
			held := make(map[semreg.DefinitionID]bool)
			for _, snapshot := range cut.Snapshots {
				for _, fact := range snapshot.Facts {
					for _, candidate := range fact.Candidates {
						if subjectOf(candidate) == string(resource) && candidate.Value != nil {
							held[candidate.Key.FactID] = true
						}
					}
				}
			}
			overviewFields, lensFields := portalFieldsForResource(t, tracked.Factory, tc.key, resource, lens)
			// The Portal reads both directions from the lens roots for a lens card.
			result := readPortalTestLens(t, input, cut.Ref, lens, roots, graph.DirectionBoth)
			hasLensFact := func(id semreg.DefinitionID) bool {
				return slices.ContainsFunc(result.Facts, func(fact graph.LensFact) bool {
					return fact.Subject == resource && fact.Definition.ID == id
				})
			}
			for _, id := range tc.inLens {
				if !slices.Contains(lensFields, id) || !hasLensFact(id) {
					t.Errorf("no selected field and lens fact for %s on %s in %s", id, resource, result.Lens)
				}
			}
			for _, id := range lensFields {
				if held[id] && !hasLensFact(id) {
					t.Errorf("lens card for %s renders held field %s as unknown in %s", resource, id, lens)
				}
			}
			for _, id := range tc.overview {
				if !slices.Contains(overviewFields, id) || !held[id] {
					t.Errorf("no selected field and snapshot value for %s on %s in the overview", id, resource)
				}
			}
		})
	}
}

func portalFieldsForResource(t *testing.T, f portalDescriber, key string, resource semreg.ResourceID, lens semreg.DefinitionID) (overview, inLens []semreg.DefinitionID) {
	t.Helper()
	raw, err := f.PortalContribution(semdriver.InstanceKey(key))
	if err != nil {
		t.Fatal(err)
	}
	var page portalTestPage
	if err := json.Unmarshal(raw, &page); err != nil {
		t.Fatal(err)
	}
	for _, group := range page.Groups {
		if group.Resource != string(resource) {
			continue
		}
		for _, raw := range page.Views {
			var view portalTestView
			if err := json.Unmarshal(raw, &view); err != nil {
				t.Fatal(err)
			}
			if view.Group != group.ID {
				continue
			}
			for _, field := range page.Fields {
				if field.Group != group.ID || !slices.Contains(view.FieldIDs, field.ID) {
					continue
				}
				overview = append(overview, field.Ref.ID)
				if view.Slot == "lens" && view.Lens == string(lens) {
					inLens = append(inLens, field.Ref.ID)
				}
			}
		}
		if len(overview) == 0 {
			t.Fatalf("no view selects fields for %s", resource)
		}
		return overview, inLens
	}
	t.Fatalf("no group for %s", resource)
	return nil, nil
}

func readPortalTestLens(t *testing.T, input semdriver.SemanticInput, cut graph.CutRef, lens semreg.DefinitionID, entry graph.EntryPoint, direction graph.TraversalDirection) graph.LensResult {
	t.Helper()
	catalog, err := graph.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	lenses := catalog.Lenses()
	index := slices.IndexFunc(lenses, func(candidate graph.Lens) bool { return candidate.ID == lens })
	if index < 0 {
		t.Fatalf("unknown catalog lens %s", lens)
	}
	result, err := input.RetrieveLens(context.Background(), cut, graph.LensRequest{
		Lens: lens, Entry: entry, Direction: direction, Depth: lenses[index].MaxDepth, PageSize: graph.MaxPageSize,
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func assertPortalViews(t *testing.T, page portalTestPage, want map[string][]string) {
	t.Helper()
	var expected []portalTestView
	resources := make([]string, 0, len(want))
	for resource := range want {
		resources = append(resources, resource)
	}
	slices.Sort(resources)
	for order, resource := range resources {
		group := page.Groups[order]
		groupID := fmt.Sprintf("group-%d", order+1)
		if group.ID != groupID || group.Resource != resource || group.Label.Key != resource || group.Order != order {
			t.Fatalf("group %d for %q: %+v", order, resource, group)
		}
		var lens string
		switch {
		case strings.Contains(resource, "/refrigerant-circuit/"):
			lens = "lens.hydraulic"
		case strings.Contains(resource, "/thermal-system/"), strings.Contains(resource, "/vrf-system/"):
			lens = "lens.thermal"
		default:
			lens = "lens.equipment_composition"
		}
		var lensFields, overviewFields []string
		for _, field := range want[resource] {
			id := groupID + "." + field
			if strings.HasPrefix(field, "storage.") && field != "storage.temperature.pack" {
				overviewFields = append(overviewFields, id)
			} else {
				lensFields = append(lensFields, id)
			}
		}
		if len(lensFields) != 0 {
			expected = append(expected, portalTestView{
				ID: groupID + ".readings", Group: groupID, Label: group.Label, Renderer: "field_table", Slot: "lens", Lens: lens,
				FieldIDs: lensFields, DiagnosticIDs: []string{}, Order: len(expected),
			})
		}
		if len(overviewFields) != 0 {
			expected = append(expected, portalTestView{
				ID: groupID + ".overview", Group: groupID, Label: group.Label, Renderer: "field_table", Slot: "native_diagnostics",
				FieldIDs: overviewFields, DiagnosticIDs: []string{}, Order: len(expected),
			})
		}
	}
	if len(page.Views) != len(expected) {
		t.Fatalf("got %d views, want %d", len(page.Views), len(expected))
	}
	for i, wantView := range expected {
		var view portalTestView
		dec := json.NewDecoder(bytes.NewReader(page.Views[i]))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&view); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(view, wantView) {
			t.Fatalf("view %d: got %+v, want %+v", i, view, wantView)
		}
	}
}

func assertPortalDeterministic(t *testing.T, f portalDescriber, key string, want []byte) {
	t.Helper()
	for range 4 {
		got, err := f.PortalContribution(semdriver.InstanceKey(key))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("description for %q changed across reads: %v", key, err)
		}
	}
}

func TestPortalKeepsViewsWithinManifestLimits(t *testing.T) {
	const field = "thermal.measurement.air_temperature"
	pack := semreg.PackRef{ID: "helianthus.pack.thermal", Version: "1.0.0"}
	groups := make(portalReadGroups)
	add := func(resource, label string) {
		groups.add(resource, label, "lens.thermal", portalDefinition(pack, field), portalDefinition(pack, "thermal.service.zone"),
			portalDefinition(pack, "thermal.capability.read.zone"), "unit.kelvin")
	}
	for i := range 64 {
		add(fmt.Sprintf("can/limits/thermal-system/zone-%02d", i), "Zone")
	}
	raw, err := groups.marshal("limits", ProfileGree)
	if err != nil {
		t.Fatal(err)
	}
	var page portalTestPage
	if err := json.Unmarshal(raw, &page); err != nil || len(page.Groups) != 64 || len(page.Views) != 64 {
		t.Fatalf("at group/view limit: %d groups, %d views, %v", len(page.Groups), len(page.Views), err)
	}
	add("can/limits/thermal-system/overflow", "Overflow")
	assertPortalMarshalRefused(t, groups, "collection limits")

	groups = make(portalReadGroups)
	resource := "can/limits/thermal-system/zone"
	add(resource, "Zone")
	group := groups[resource]
	first := group.fields[field]
	for i := range 512 {
		id := semreg.DefinitionID(fmt.Sprintf("thermal.measurement.synthetic_%03d", i))
		group.fields[id] = first
	}
	assertPortalMarshalRefused(t, groups, "collection limits")

	groups = make(portalReadGroups)
	add(strings.Repeat("a", 128), "Zone")
	if _, err := groups.marshal("limits", ProfileGree); err != nil {
		t.Fatalf("at resource identifier limit: %v", err)
	}
	add(strings.Repeat("a", 129), "Zone")
	assertPortalMarshalRefused(t, groups, "resource context")

	groups = make(portalReadGroups)
	add(resource, "X")
	raw, err = groups.marshal("limits", ProfileGree)
	if err != nil {
		t.Fatal(err)
	}
	// The label occurs in both the group and the view. Fill to within one byte of the limit.
	group = groups[resource]
	group.label = strings.Repeat("X", 1+((256<<10)-len(raw))/2)
	groups[resource] = group
	if data, err := groups.marshal("limits", ProfileGree); err != nil || len(data) < (256<<10)-1 || len(data) > 256<<10 {
		t.Fatalf("at manifest size limit: %d bytes, %v", len(data), err)
	}
	group.label += "X"
	groups[resource] = group
	assertPortalMarshalRefused(t, groups, "manifest size limit")
}

func assertPortalMarshalRefused(t *testing.T, groups portalReadGroups, reason string) {
	t.Helper()
	if data, err := groups.marshal("limits", ProfileGree); len(data) != 0 || err == nil || !strings.Contains(err.Error(), reason) {
		t.Fatalf("expected %q refusal: got %d bytes, %v", reason, len(data), err)
	}
}

func TestPortalKeepsAllStorageFieldsWhenLensTablesWouldExceedTheViewLimit(t *testing.T) {
	const lens = "lens.equipment_composition"
	pack := semreg.PackRef{ID: "helianthus.pack.storage", Version: "1.1.0"}
	service := portalDefinition(pack, "storage.service.pack")
	capability := portalDefinition(pack, "storage.capability.read.pack")
	groups := make(portalReadGroups)
	for n := range 33 {
		resource := fmt.Sprintf("can/limits/pack.%02d", n)
		groups.add(resource, "Battery pack", lens, portalDefinition(pack, "storage.pack.voltage"), service, capability, "unit.volt")
		groups.add(resource, "Battery pack", lens, portalDefinition(pack, "storage.temperature.pack"), service, capability, "unit.kelvin")
	}
	raw, err := groups.marshal("limits", ProfileLINK)
	if err != nil {
		t.Fatal(err)
	}
	var page portalTestPage
	if err := json.Unmarshal(raw, &page); err != nil || len(page.Groups) != 33 || len(page.Views) != 33 || len(page.Fields) != 66 {
		t.Fatalf("mixed pack groups lost fields or views: %d groups, %d views, %d fields, %v", len(page.Groups), len(page.Views), len(page.Fields), err)
	}
	for i, raw := range page.Views {
		var view portalTestView
		if err := json.Unmarshal(raw, &view); err != nil {
			t.Fatal(err)
		}
		group := page.Groups[i].ID
		want := []string{group + ".storage.pack.voltage", group + ".storage.temperature.pack"}
		if view.Group != group || view.Slot != "native_diagnostics" || view.Lens != "" || !slices.Equal(view.FieldIDs, want) {
			t.Fatalf("overview for %s: %+v", group, view)
		}
	}
}
