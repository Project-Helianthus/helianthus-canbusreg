package driver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/catalog"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"

	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/bms"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/growattlowvoltage"
)

type storageGate struct {
	MappingID string `json:"mapping_id"`
	Pack      struct {
		ID      string `json:"id"`
		Version string `json:"version"`
	} `json:"pack"`
	Profiles []struct {
		ID       string `json:"id"`
		Selector string `json:"selector"`
		Fields   []struct {
			Source      string `json:"source"`
			Frame       string `json:"frame"`
			Element     string `json:"element"`
			Dimension   string `json:"dimension"`
			Disposition string `json:"disposition"`
			Emitted     bool   `json:"emitted"`
			Reason      string `json:"reason"`
		} `json:"fields"`
	} `json:"profiles"`
}

func readRepositoryFile(t *testing.T, parts ...string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(append([]string{"..", "driverdata", "families"}, parts...)...))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func committedFamily(t *testing.T, name string) catalog.Family {
	t.Helper()
	var f catalog.Family
	dec := json.NewDecoder(bytes.NewReader(readRepositoryFile(t, name)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		t.Fatal(err)
	}
	return f
}

func committedGate(t *testing.T) storageGate {
	t.Helper()
	var g storageGate
	if err := json.Unmarshal(readRepositoryFile(t, "mapping-gates", "growatt-bms-can-storage.json"), &g); err != nil {
		t.Fatal(err)
	}
	return g
}

func (g storageGate) selectorOf(id string) (string, error) {
	var found []string
	for _, p := range g.Profiles {
		if p.ID == id {
			found = append(found, p.Selector)
		}
	}
	if len(found) != 1 {
		return "", fmt.Errorf("gate holds %d profiles with id %q, want 1", len(found), id)
	}
	return found[0], nil
}

// coversGate reports whether the descriptor declares exactly one family with
// the given identifier and whether that family's public packs include the
// gate's exact pack identifier and version. Other families and other packs
// are admitted.
func coversGate(d semdriver.Descriptor, familyID string, g storageGate) error {
	if err := d.Validate(); err != nil {
		return err
	}
	var declared []catalog.Family
	for _, f := range d.Families {
		if f.FamilyID == familyID {
			declared = append(declared, f)
		}
	}
	if len(declared) != 1 {
		return fmt.Errorf("descriptor declares %d families %q, want 1", len(declared), familyID)
	}
	want := g.Pack.ID + "@" + g.Pack.Version
	for _, p := range declared[0].Packs() {
		if p == want {
			return nil
		}
	}
	return fmt.Errorf("family %q packs %v do not include %q", familyID, declared[0].Packs(), want)
}

func TestFactoryDescriptorDeclaresGrowattFamilyFromCommittedDocument(t *testing.T) {
	d := NewFactory().Descriptor()
	if err := d.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(d.Kinds) != 1 || d.Kinds[0] != Kind {
		t.Fatalf("descriptor kinds %v, want [%s]", d.Kinds, Kind)
	}
	var got []catalog.Family
	for _, f := range d.Families {
		if f.FamilyID == string(ProfileV104) {
			got = append(got, f)
		}
	}
	if len(got) != 1 {
		t.Fatalf("descriptor declares %d families %q, want 1", len(got), ProfileV104)
	}
	f := got[0]
	if want := committedFamily(t, "growatt-bms-can-v104.json"); !reflect.DeepEqual(f, want) {
		t.Fatalf("declared family differs from the committed document:\n got %+v\nwant %+v", f, want)
	}
	if f.State != "qualified" || f.Reason != catalog.ReasonDeclaredBySpecification ||
		f.Composition != catalog.CompositionNotComposed || f.CompositionVerified ||
		f.Verification != catalog.VerificationNotTestedOnHardware || f.Module != "" || f.Version != "" ||
		f.NativeOwner != "Project-Helianthus/helianthus-canbusreg" || len(f.Evidence) == 0 {
		t.Fatalf("declaration metadata changed: %+v", f)
	}
}

func TestFactoryDescriptorMutationByCallerDoesNotChangeLaterDescriptors(t *testing.T) {
	f := NewFactory()
	want, err := json.Marshal(f.Descriptor())
	if err != nil {
		t.Fatal(err)
	}
	first := f.Descriptor()
	first.Kinds[0] = "mutated"
	for i := range first.Families {
		family := &first.Families[i]
		for i := range family.Packs() {
			family.Packs()[i] = "mutated"
		}
		family.FamilyID = "mutated"
		family.SemanticPack = "mutated"
		for i := range family.FurtherSemanticPacks {
			family.FurtherSemanticPacks[i] = "mutated"
		}
		family.FurtherSemanticPacks = append(family.FurtherSemanticPacks, "mutated")
		for i := range family.Evidence {
			family.Evidence[i] = catalog.Evidence{Owner: "mutated", Kind: "mutated", Locator: "mutated", Statement: "mutated"}
		}
	}
	first.Families = append(first.Families, catalog.Family{FamilyID: "mutated"})
	for name, d := range map[string]semdriver.Descriptor{"same factory": f.Descriptor(), "new factory": NewFactory().Descriptor()} {
		got, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("%s descriptor changed after caller mutation:\n got %s\nwant %s", name, got, want)
		}
	}
}

func TestFactoryDescriptorFamilyPacksCoverAcceptedStorageGate(t *testing.T) {
	gate := committedGate(t)
	if gate.MappingID != "storage.mapping.growatt.can.low_voltage" {
		t.Fatalf("gate mapping %q", gate.MappingID)
	}
	if gate.Pack.ID != "helianthus.pack.storage" || gate.Pack.Version != "1.1.0" {
		t.Fatalf("gate pack %s@%s", gate.Pack.ID, gate.Pack.Version)
	}
	selector, err := gate.selectorOf("v1_04")
	if err != nil {
		t.Fatal(err)
	}
	for name, profile := range map[string]string{"bms rows": bms.Profile, "low-voltage rows": growattlowvoltage.V104Profile} {
		if profile != selector {
			t.Fatalf("%s select %q, gate v1_04 selector is %q", name, profile, selector)
		}
	}
	if ProfileV104 != "growatt-bms-can-v104" {
		t.Fatalf("configured profile %q", ProfileV104)
	}
	if err := coversGate(NewFactory().Descriptor(), string(ProfileV104), gate); err != nil {
		t.Fatal(err)
	}
}

func TestFamilyPackCoverageCheckCatchesMissingFamilyPackAndVersionAndAdmitsOtherPacks(t *testing.T) {
	gate := committedGate(t)
	id := string(ProfileV104)
	base := committedFamily(t, "growatt-bms-can-v104.json")
	with := func(mutate func(f *catalog.Family)) semdriver.Descriptor {
		f := base
		f.Evidence = append([]catalog.Evidence(nil), base.Evidence...)
		mutate(&f)
		return semdriver.Descriptor{Families: []catalog.Family{f}, Kinds: []semdriver.DriverKind{Kind}}
	}
	for name, tc := range map[string]struct {
		d    semdriver.Descriptor
		want string
	}{
		"no families": {semdriver.Descriptor{Kinds: []semdriver.DriverKind{Kind}}, "declares 0 families"},
		"other family only": {with(func(f *catalog.Family) {
			f.FamilyID = "gree-vrf-can"
		}), "declares 0 families"},
		"family declared twice": {func() semdriver.Descriptor {
			d := with(func(*catalog.Family) {})
			d.Families = append(d.Families, d.Families[0])
			return d
		}(), "declares 2 families"},
		"required pack missing": {with(func(f *catalog.Family) {
			f.SemanticPack = "helianthus.pack.thermal@1.0.0"
		}), "do not include"},
		"older version": {with(func(f *catalog.Family) {
			f.SemanticPack = "helianthus.pack.storage@1.0.0"
		}), "do not include"},
		"newer version": {with(func(f *catalog.Family) {
			f.SemanticPack = "helianthus.pack.storage@1.1.1"
		}), "do not include"},
		"duplicate pack": {with(func(f *catalog.Family) {
			f.FurtherSemanticPacks = []string{f.SemanticPack}
		}), "equals semantic_pack"},
		"version only in further packs": {with(func(f *catalog.Family) {
			f.SemanticPack = "helianthus.pack.storage@1.0.0"
			f.FurtherSemanticPacks = []string{"helianthus.pack.thermal@1.0.0"}
		}), "do not include"},
		"invalid descriptor": {with(func(f *catalog.Family) {
			f.State = "invented"
		}), "not allowed"},
	} {
		err := coversGate(tc.d, id, gate)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %v, want %q", name, err, tc.want)
		}
	}
	for name, d := range map[string]semdriver.Descriptor{
		"further pack after the primary": with(func(f *catalog.Family) {
			f.FurtherSemanticPacks = []string{"helianthus.pack.thermal@1.0.0"}
		}),
		"required pack as a further pack": with(func(f *catalog.Family) {
			f.SemanticPack = "helianthus.pack.alpha@1.0.0"
			f.FurtherSemanticPacks = []string{"helianthus.pack.storage@1.1.0"}
		}),
		"other valid family beside it": func() semdriver.Descriptor {
			d := with(func(*catalog.Family) {})
			other := d.Families[0]
			other.FamilyID = "other-valid-family"
			other.SemanticPack = "helianthus.pack.thermal@1.0.0"
			d.Families = append([]catalog.Family{other}, d.Families...)
			return d
		}(),
	} {
		if err := coversGate(d, id, gate); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := coversGate(NewFactory().Descriptor(), id, storageGate{}); err == nil {
		t.Error("an empty gate must not be covered")
	}
}

// declaredProfiles reads every Profile constant of the factory configuration,
// so a profile added there is compared without a change here.
func declaredProfiles(t *testing.T) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "can_factory_config.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	ast.Inspect(file, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		if kind, ok := spec.Type.(*ast.Ident); !ok || kind.Name != "Profile" {
			return true
		}
		for _, value := range spec.Values {
			text, err := strconv.Unquote(value.(*ast.BasicLit).Value)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, text)
		}
		return true
	})
	slices.Sort(out)
	return out
}

func TestEveryAcceptedProfileHasOneDescriptorFamily(t *testing.T) {
	profiles := declaredProfiles(t)
	if len(profiles) == 0 {
		t.Fatal("no profile constants")
	}
	families := map[string]int{}
	d := NewFactory().Descriptor()
	if err := d.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, f := range d.Families {
		families[f.FamilyID]++
		if want := committedFamily(t, f.FamilyID+".json"); !reflect.DeepEqual(f, want) {
			t.Errorf("family %q differs from its committed document", f.FamilyID)
		}
	}
	got := make([]string, 0, len(families))
	for id := range families {
		got = append(got, id)
	}
	slices.Sort(got)
	if !slices.Equal(got, profiles) {
		t.Fatalf("descriptor families %v, accepted profiles %v", got, profiles)
	}
	for _, profile := range profiles {
		if families[profile] != 1 {
			t.Errorf("profile %q has %d families", profile, families[profile])
		}
		options := fmt.Sprintf(`{"profile":%q}`, profile)
		_, err := ParseConfig(json.RawMessage(`{"interface":"can0"}`), json.RawMessage(options))
		if err != nil && strings.Contains(err.Error(), "unsupported profile") {
			t.Errorf("factory does not accept the declared profile %q: %v", profile, err)
		}
	}
}
