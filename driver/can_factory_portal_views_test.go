package driver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

type portalTestLabel struct{ Key, Default string }

type portalTestView struct {
	ID, Group, Renderer, Slot, Lens string
	Label                           portalTestLabel
	FieldIDs                        []string `json:"field_ids"`
	DiagnosticIDs                   []string `json:"diagnostic_ids"`
	Order                           int
}

func assertPortalViews(t *testing.T, page portalTestPage, want map[string][]string) {
	t.Helper()
	if len(page.Views) != len(want) {
		t.Fatalf("got %d views for %d expected resources", len(page.Views), len(want))
	}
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
		lens := "lens.thermal"
		if strings.HasPrefix(want[resource][0], "storage.") {
			lens = "lens.electrical"
		}
		fieldIDs := make([]string, 0, len(want[resource]))
		for _, field := range want[resource] {
			fieldIDs = append(fieldIDs, groupID+"."+field)
		}
		expected := portalTestView{
			ID: groupID + ".readings", Group: groupID, Label: group.Label, Renderer: "field_table", Slot: "lens", Lens: lens,
			FieldIDs: fieldIDs, DiagnosticIDs: []string{}, Order: order,
		}
		var view portalTestView
		dec := json.NewDecoder(bytes.NewReader(page.Views[order]))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&view); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(view, expected) {
			t.Fatalf("view for %s: got %+v, want %+v", resource, view, expected)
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
		groups.add(resource, label, portalDefinition(pack, field), portalDefinition(pack, "thermal.service.zone"),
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
