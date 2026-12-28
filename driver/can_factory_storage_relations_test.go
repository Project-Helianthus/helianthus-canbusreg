package driver_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	semhost "github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"

	"github.com/Project-Helianthus/helianthus-canbusreg/driver"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/bms"
)

// storageTestLimit bounds the hosts that one test step opens.
const storageTestLimit = time.Minute

const (
	oneStorageAssetPath    = "can/asset/470f9665aa84413eca8ce34305a8c539e021077492a837f2045f301d22f4f808"
	sharedStorageAssetPath = "can/asset/578c4eca3b0ca7d72388718e7f8cb97ce418d87b24484fa6d316c838821a28ab"
)

func storageAssetPath(asset semreg.AssetID) string {
	return fmt.Sprintf("can/asset/%x", sha256.Sum256([]byte(asset)))
}

func instanceStorageAssetPath(t *testing.T, instance string) string {
	t.Helper()
	asset, err := hostAsset(instance)
	if err != nil {
		t.Fatal(err)
	}
	return storageAssetPath(asset)
}

// storageCase is one profile with the synthetic record that admits its pack.
type storageCase struct {
	name, options, pack string
	record              []byte
}

func storageCases(t *testing.T) []storageCase {
	t.Helper()
	link := recordedProjectOptions(t, driver.Options{
		Profile: driver.ProfileLINK, CacheAge: time.Second,
		Sources: []driver.LINKSourceSelection{{
			PCSFlavor: "pcs-standard", ProjectCode: "QAAa", Release: "9011", Choice: "release11",
			Direction: "module-to-coordinator", Scope: "local", Bank: "ordinary", Endpoint: "02",
			RouteSet: true, Destination: 0xF4, Source: 2, Epoch: 7,
		}},
	}, 1)
	measurement := socketRecord(0x313, 0x14, 0xbe, 0xff, 0xf6, 0xff, 0xf6, 85, 99)
	return []storageCase{
		{"bms-v104", `{"profile":"growatt-bms-can-v104","cache_age":1000000000}`, "battery", measurement},
		{"bms-v108", `{"profile":"growatt-bms-can-v108"}`, "battery", measurement},
		{"pcs", string(recordedPCSOptions(t, 1)), "pack", measurement},
		{"link", string(link), "pack.02", socketRecord(0x80000000|0x1807F402, 0x10, 0, 2, 3, 0x55, 3, 0x55, 7)},
	}
}

// withOwners adds the operator's storage members to the options.
func withOwners(options, members string) string {
	if members == "" {
		return options
	}
	return strings.TrimSuffix(options, "}") + "," + members + "}"
}

// storageInstance is one configured instance on its own recorded interface.
type storageInstance struct {
	key, options string
	disabled     bool
	unopened     bool
	records      [][]byte
	asset        semreg.AssetID
}

// storageSite is a host whose every open of an interface has its own recording.
type storageSite struct {
	*semhost.Site
	opened map[string]chan *controlledRecording
}

// feed offers the records to the next recording opened on the interface. Each
// one is processed before the return.
func (s storageSite) feed(t *testing.T, ctx context.Context, name string, records [][]byte) {
	t.Helper()
	select {
	case input := <-s.opened[name]:
		awaitRecording(t, ctx, input.waiting)
		for sequence, raw := range records {
			offerRecording(t, ctx, input, syntheticRecord{raw, uint64(sequence + 1), time.Duration(sequence+1) * time.Millisecond})
		}
	case <-ctx.Done():
		t.Fatalf("%s was not opened: %v", name, ctx.Err())
	}
}

// openStorageSite opens one host over the state directory and feeds the records
// of every instance.
func openStorageSite(t *testing.T, ctx context.Context, stateDir string, instances ...storageInstance) storageSite {
	t.Helper()
	site := openStorageSiteWith(t, ctx, stateDir, func(f *driver.Factory) semdriver.Factory { return f }, instances...)
	for n, one := range instances {
		if name := fmt.Sprintf("can%d", n); site.opened[name] != nil {
			site.feed(t, ctx, name, one.records)
		}
	}
	return site
}

// openStorageSiteWith opens the host with the wrapped factory and feeds nothing.
func openStorageSiteWith(t *testing.T, ctx context.Context, stateDir string, wrap func(*driver.Factory) semdriver.Factory, instances ...storageInstance) storageSite {
	t.Helper()
	origin := time.Unix(100, 0).UTC()
	opened := map[string]chan *controlledRecording{}
	var configs []semhost.InstanceConfig
	for n, one := range instances {
		name := fmt.Sprintf("can%d", n)
		if !one.unopened && !one.disabled {
			opened[name] = make(chan *controlledRecording, 2)
		}
		configs = append(configs, semhost.InstanceConfig{
			Kind: driver.Kind, Instance: semdriver.InstanceKey(one.key), Enabled: !one.disabled,
			Transport: json.RawMessage(`{"interface":"` + name + `"}`), Options: json.RawMessage(one.options),
			AssetID: one.asset,
		})
	}
	factory, err := driver.NewFactoryWithRecordedSource(origin, func(name string) (int, driver.RecordedReceive, func() error, error) {
		recordings, ok := opened[name]
		if !ok {
			return 0, nil, nil, fmt.Errorf("no recording for %s", name)
		}
		input := newControlledRecording()
		recordings <- input
		return 1, input.receive, input.close, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	calendar := "UTC"
	site, err := semhost.Open(ctx, semhost.Config{
		InstallationKey: "installation.synthetic", BridgeID: "bridge.synthetic", StateDir: stateDir,
		Clock: projectClock{at: origin.Add(time.Second)}, Calendar: &calendar, Instances: configs,
	}, wrap(factory))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = site.Close(context.Background()) })
	if err := site.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := site.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	return storageSite{Site: site, opened: opened}
}

// storageGraph is the graph and the fact elements one instance's asset holds.
type storageGraph struct {
	resources map[string]semreg.Resource
	relations []semreg.RelationInstance
	absences  []semreg.RelationAbsence
	facts     map[string]string
}

func captureStorageGraph(t *testing.T, ctx context.Context, site storageSite, instance string) storageGraph {
	t.Helper()
	asset, err := hostAsset(instance)
	if err != nil {
		t.Fatal(err)
	}
	return captureStorageAsset(t, ctx, site, asset)
}

// owners is "state revision" of each storage system and battery by identifier.
func (g storageGraph) owners() map[string]string {
	out := map[string]string{}
	for id, resource := range g.resources {
		if resource.Kind == "resource.storage_system" || resource.Kind == "resource.battery" {
			out[id] = string(resource.State) + " " + string(resource.Revision)
		}
	}
	return out
}

func (g storageGraph) requirePack(t *testing.T, id string) {
	t.Helper()
	if pack := g.resources[id]; pack.Kind != "resource.battery_pack" || pack.State != semreg.ResourceCurrent || pack.Anchor.Parent != nil {
		t.Errorf("pack %s = %+v", id, pack)
	}
	if g.facts["storage.state.soc"] != id {
		t.Errorf("the state of charge is on %q, want %q", g.facts["storage.state.soc"], id)
	}
}

func (g storageGraph) requireOwners(t *testing.T, want map[string]string) {
	t.Helper()
	if got := g.owners(); !maps.Equal(got, want) {
		t.Errorf("storage systems and batteries\n got %v\nwant %v", got, want)
	}
}

// requireRelations compares every relation of the asset, so an edge that names
// a pack, or an edge of another definition, fails.
func (g storageGraph) requireRelations(t *testing.T, want ...[2]string) {
	t.Helper()
	var got [][2]string
	for _, relation := range g.relations {
		if relation.Definition.ID != "storage.relation.system_battery" || relation.State != semreg.LinkQualified {
			t.Errorf("relation %+v", relation)
		}
		got = append(got, [2]string{string(relation.From), string(relation.To)})
	}
	if !slices.Equal(got, want) {
		t.Errorf("relations %v, want %v", got, want)
	}
}

func requireSystemBattery(t *testing.T, g storageGraph, system, battery, systemLabel, batteryLabel string) {
	t.Helper()
	g.requireRelations(t, [2]string{system, battery})
	if t.Failed() {
		return
	}
	pack := semreg.PackRef{ID: "helianthus.pack.storage", Version: "1.1.0"}
	want := semreg.PackElement(semreg.DefinitionRef{Pack: pack, ID: "storage.relation.system_battery", Version: "1.1.0"})
	r := g.relations[0]
	if r.Definition != want || r.BasisClass != semreg.RelationConfiguration || r.Origin.Kind != semreg.OriginOperator ||
		r.Origin.BindingID != nil || r.Revision != "1" || len(r.Basis) != 1 || r.Basis[0].Kind != "evidence.configuration" {
		t.Errorf("relation %+v", r)
	}
	for _, end := range []struct {
		id, label string
		kind      semreg.DefinitionID
		class     semreg.AnchorClass
	}{
		{system, systemLabel, "resource.storage_system", semreg.AnchorFunction},
		{battery, batteryLabel, "resource.battery", semreg.AnchorEquipment},
	} {
		got := g.resources[end.id]
		wantSlot := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(end.id)))
		if got.Kind != end.kind || got.State != semreg.ResourceCurrent || got.Anchor.Class != end.class ||
			got.Anchor.Basis != semreg.AnchorOperatorSlot || got.Anchor.Parent != nil ||
			got.Anchor.Slot == nil || *got.Anchor.Slot != wantSlot || !strings.HasSuffix(end.id, "/@"+end.label) ||
			got.Origin.Kind != semreg.OriginOperator {
			t.Errorf("endpoint %s = %+v", end.id, got)
		}
	}
}

// TestDeclaredStorageSystemGroupsItsBattery runs two instances of each profile
// through the managed host. They share the system label and, in the second
// round, the battery label too: each asset still holds one edge between its own
// two resources. Later records, a new generation and a reopened host leave the edge as it is.
func TestDeclaredStorageSystemGroupsItsBattery(t *testing.T) {
	for _, c := range storageCases(t) {
		for _, second := range []string{"stack-b", "stack-a"} {
			t.Run(c.name+"/"+second, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), storageTestLimit)
				defer cancel()
				declared := map[string]string{"one": "stack-a", "two": second}
				instance := func(key string) storageInstance {
					return storageInstance{key: key, options: withOwners(c.options, `"system":"home","battery":"`+declared[key]+`"`),
						records: [][]byte{c.record, c.record}}
				}
				state := t.TempDir()
				site := openStorageSite(t, ctx, state, instance("one"), instance("two"))
				check := func(site storageSite) {
					t.Helper()
					for key, label := range declared {
						g := captureStorageGraph(t, ctx, site, key)
						path := instanceStorageAssetPath(t, key)
						system, battery := path+"/storage-system/@home", path+"/storage-battery/@"+label
						requireSystemBattery(t, g, system, battery, "home", label)
						g.requireOwners(t, map[string]string{system: "current 1", battery: "current 1"})
						g.requirePack(t, "can/"+key+"/"+c.pack)
					}
				}
				check(site)
				ref := life.Ref{Driver: driver.Kind, Instance: "one"}
				changeRecordedDesired(t, ctx, site.Site, ref, life.MethodStop, life.ObservedStopped)
				stopped := captureStorageGraph(t, ctx, site, "one")
				stopped.requireRelations(t, [2]string{oneStorageAssetPath + "/storage-system/@home", oneStorageAssetPath + "/storage-battery/@stack-a"})
				if len(stopped.facts) != 0 {
					t.Errorf("facts after the stop: %v", stopped.facts)
				}
				changeRecordedDesired(t, ctx, site.Site, ref, life.MethodStart, life.ObservedRunning)
				site.feed(t, ctx, "can0", [][]byte{c.record})
				check(site)
				if err := site.Close(ctx); err != nil {
					t.Fatal(err)
				}
				check(openStorageSite(t, ctx, state, instance("one"), instance("two")))
			})
		}
	}
}

func TestSharedStorageSystemKeepsEachBatteryDeclaration(t *testing.T) {
	const (
		shared = semreg.AssetID("asset:synthetic:shared")
		other  = semreg.AssetID("asset:synthetic:other")
		system = sharedStorageAssetPath + "/storage-system/@home"
		a      = sharedStorageAssetPath + "/storage-battery/@stack-a"
		b      = sharedStorageAssetPath + "/storage-battery/@stack-b"
	)
	for _, c := range storageCases(t) {
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), storageTestLimit)
			defer cancel()
			state := t.TempDir()
			one := storageInstance{key: "one", asset: shared, options: withOwners(c.options, `"system":"home","battery":"stack-a"`), records: [][]byte{c.record}}
			two := storageInstance{key: "two", asset: shared, options: withOwners(c.options, `"system":"home","battery":"stack-b"`), records: [][]byte{c.record}}
			three := storageInstance{key: "three", asset: other, options: one.options, records: one.records}
			site := openStorageSite(t, ctx, state, one, two, three)
			full := captureStorageAsset(t, ctx, site, shared)
			if len(full.relations) != 2 {
				t.Fatalf("shared asset has %d relations, want both battery declarations", len(full.relations))
			}
			full.requireRelations(t, [2]string{system, a}, [2]string{system, b})
			full.requireOwners(t, map[string]string{system: "current 2", a: "current 1", b: "current 1"})
			ref := life.Ref{Driver: driver.Kind, Instance: "one"}
			changeRecordedDesired(t, ctx, site.Site, ref, life.MethodStop, life.ObservedStopped)
			captureStorageAsset(t, ctx, site, shared).requireRelations(t, [2]string{system, a}, [2]string{system, b})
			changeRecordedDesired(t, ctx, site.Site, ref, life.MethodStart, life.ObservedRunning)
			site.feed(t, ctx, "can0", one.records)
			captureStorageAsset(t, ctx, site, shared).requireRelations(t, [2]string{system, a}, [2]string{system, b})
			isolated := captureStorageAsset(t, ctx, site, other)
			otherPath := storageAssetPath(other)
			otherSystem, otherBattery := otherPath+"/storage-system/@home", otherPath+"/storage-battery/@stack-a"
			requireSystemBattery(t, isolated, otherSystem, otherBattery, "home", "stack-a")
			for _, pair := range [][2]string{{system, otherSystem}, {a, otherBattery}} {
				left, right := full.resources[pair[0]].Anchor.Slot, isolated.resources[pair[1]].Anchor.Slot
				if left == nil || right == nil || *left == *right {
					t.Errorf("the parentless slots for %q and %q must be distinct", pair[0], pair[1])
				}
			}
			if err := site.Close(ctx); err != nil {
				t.Fatal(err)
			}
			one.options, one.records = c.options, nil
			two.records, three.records = nil, nil
			site = openStorageSite(t, ctx, state, one, two, three)
			remaining := captureStorageAsset(t, ctx, site, shared)
			remaining.requireRelations(t, [2]string{system, b})
			if remaining.resources[system].State != semreg.ResourceCurrent ||
				remaining.resources[a].State != semreg.ResourceWithdrawn || remaining.resources[b].State != semreg.ResourceCurrent {
				t.Errorf("shared asset owners after withdrawal: %v", remaining.owners())
			}
			captureStorageAsset(t, ctx, site, other).requireRelations(t, [2]string{otherSystem, otherBattery})
		})
	}
}

func TestSharedStorageRelationSurvivesWithdrawalOfOneDeclaration(t *testing.T) {
	const (
		asset   = semreg.AssetID("asset:synthetic:shared")
		system  = sharedStorageAssetPath + "/storage-system/@home"
		battery = sharedStorageAssetPath + "/storage-battery/@stack-a"
	)
	ctx, cancel := context.WithTimeout(context.Background(), storageTestLimit)
	defer cancel()
	state := t.TempDir()
	options := `{"profile":"growatt-bms-can-v108","system":"home","battery":"stack-a"}`
	record := socketRecord(0x313, 0x14, 0xbe, 0xff, 0xf6, 0xff, 0xf6, 85, 99)
	one := storageInstance{key: "one", asset: asset, options: options}
	two := storageInstance{key: "two", asset: asset, options: options}
	check := func(site storageSite, revision semreg.Uint64, claims int) {
		t.Helper()
		g := captureStorageAsset(t, ctx, site, asset)
		g.requireRelations(t, [2]string{system, battery})
		if len(g.relations) != 1 || g.relations[0].Revision != revision || len(g.relations[0].Basis) != claims {
			t.Errorf("relation at revision %s with %d claims: %+v", revision, claims, g.relations)
		}
		g.requireOwners(t, map[string]string{system: "current " + string(revision), battery: "current " + string(revision)})
	}
	site := openStorageSiteWith(t, ctx, state, func(f *driver.Factory) semdriver.Factory { return f }, one, two)
	var inputs []*controlledRecording
	for _, name := range []string{"can0", "can1"} {
		select {
		case input := <-site.opened[name]:
			awaitRecording(t, ctx, input.waiting)
			inputs = append(inputs, input)
		case <-ctx.Done():
			t.Fatalf("%s was not opened: %v", name, ctx.Err())
		}
	}
	for _, input := range inputs {
		input.records <- syntheticRecord{record, 1, time.Millisecond}
	}
	for _, input := range inputs {
		awaitRecording(t, ctx, input.waiting)
	}
	check(site, "2", 2)
	if err := site.Close(ctx); err != nil {
		t.Fatal(err)
	}
	one.options = `{"profile":"growatt-bms-can-v108"}`
	site = openStorageSite(t, ctx, state, one, two)
	check(site, "3", 1)
	if err := site.Close(ctx); err != nil {
		t.Fatal(err)
	}
	two.options = one.options
	site = openStorageSite(t, ctx, state, one, two)
	g := captureStorageAsset(t, ctx, site, asset)
	g.requireRelations(t)
	g.requireOwners(t, map[string]string{system: "withdrawn 4", battery: "withdrawn 4"})
}

// TestPartialStorageDeclarationStatesNoRelation: an owner that is named alone
// is declared and has no edge. The pack and its facts do not depend on it.
func TestPartialStorageDeclarationStatesNoRelation(t *testing.T) {
	for _, c := range storageCases(t) {
		for name, d := range map[string]struct {
			members string
			owners  map[string]string
		}{
			"none":    {"", map[string]string{}},
			"empty":   {`"system":"","battery":""`, map[string]string{}},
			"battery": {`"battery":"stack-a"`, map[string]string{oneStorageAssetPath + "/storage-battery/@stack-a": "current 1"}},
			"system":  {`"system":"home"`, map[string]string{oneStorageAssetPath + "/storage-system/@home": "current 1"}},
		} {
			t.Run(c.name+"/"+name, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), storageTestLimit)
				defer cancel()
				site := openStorageSite(t, ctx, t.TempDir(), storageInstance{key: "one", options: withOwners(c.options, d.members), records: [][]byte{c.record}})
				g := captureStorageGraph(t, ctx, site, "one")
				g.requireRelations(t)
				g.requireOwners(t, d.owners)
				g.requirePack(t, "can/one/"+c.pack)
			})
		}
	}
}

// TestInstanceWithoutAnAdmittedPackStatesNoRelation runs beside a peer with the
// same labels. The peer keeps its own edge, and never one to a foreign battery.
func TestInstanceWithoutAnAdmittedPackStatesNoRelation(t *testing.T) {
	for _, c := range storageCases(t) {
		both := withOwners(c.options, `"system":"home","battery":"stack-a"`)
		malformed := append(slices.Clone(c.record), 0)
		for name, other := range map[string]storageInstance{
			"disabled":       {disabled: true},
			"unopened":       {unopened: true},
			"no record":      {},
			"malformed":      {records: [][]byte{malformed}},
			"foreign record": {records: [][]byte{socketRecord(0x7FF, 1, 2, 3, 4, 5, 6, 7, 8)}},
		} {
			t.Run(c.name+"/"+name, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), storageTestLimit)
				defer cancel()
				other.key, other.options = "other", both
				site := openStorageSite(t, ctx, t.TempDir(), storageInstance{key: "one", options: both, records: [][]byte{c.record}}, other)
				silent := captureStorageGraph(t, ctx, site, "other")
				silent.requireRelations(t)
				silent.requireOwners(t, map[string]string{})
				peer := captureStorageGraph(t, ctx, site, "one")
				peer.requireRelations(t, [2]string{oneStorageAssetPath + "/storage-system/@home", oneStorageAssetPath + "/storage-battery/@stack-a"})
				peer.requirePack(t, "can/one/"+c.pack)
			})
		}
	}
}

// TestChangedStorageDeclarationWithdrawsTheEarlierRelation reopens one state
// directory with other declarations. An edge that the operator no longer states
// leaves the graph with its endpoints, also when the battery stays.
func TestChangedStorageDeclarationWithdrawsTheEarlierRelation(t *testing.T) {
	const (
		home, cabin = oneStorageAssetPath + "/storage-system/@home", oneStorageAssetPath + "/storage-system/@cabin"
		a, b        = oneStorageAssetPath + "/storage-battery/@stack-a", oneStorageAssetPath + "/storage-battery/@stack-b"
	)
	for _, c := range storageCases(t) {
		t.Run(c.name, func(t *testing.T) {
			state := t.TempDir()
			for _, step := range []struct {
				members   string
				relations [][2]string
				owners    map[string]string
			}{
				{`"system":"home","battery":"stack-a"`, [][2]string{{home, a}}, map[string]string{home: "current 1", a: "current 1"}},
				{`"system":"cabin","battery":"stack-a"`, [][2]string{{cabin, a}}, map[string]string{home: "withdrawn 2", cabin: "current 1", a: "current 1"}},
				{`"system":"cabin","battery":"stack-b"`, [][2]string{{cabin, b}}, map[string]string{home: "withdrawn 2", cabin: "current 1", a: "withdrawn 2", b: "current 1"}},
				{`"battery":"stack-b"`, nil, map[string]string{home: "withdrawn 2", cabin: "withdrawn 2", a: "withdrawn 2", b: "current 1"}},
				{``, nil, map[string]string{home: "withdrawn 2", cabin: "withdrawn 2", a: "withdrawn 2", b: "withdrawn 2"}},
				{`"system":"home","battery":"stack-a"`, [][2]string{{home, a}}, map[string]string{home: "current 3", cabin: "withdrawn 2", a: "current 3", b: "withdrawn 2"}},
			} {
				ctx, cancel := context.WithTimeout(context.Background(), storageTestLimit)
				site := openStorageSite(t, ctx, state, storageInstance{key: "one", options: withOwners(c.options, step.members), records: [][]byte{c.record, c.record}})
				g := captureStorageGraph(t, ctx, site, "one")
				g.requireRelations(t, step.relations...)
				g.requireOwners(t, step.owners)
				g.requirePack(t, "can/one/"+c.pack)
				err := site.Close(ctx)
				cancel()
				if err != nil {
					t.Fatal(err)
				}
				if t.Failed() {
					t.Fatalf("after %s", step.members)
				}
			}
		})
	}
}

// sessionFactory runs the real factory and gives the test each session, so that
// the test can be another publisher of the instance's asset.
type sessionFactory struct {
	*driver.Factory
	sessions chan semdriver.Session
}

func (f sessionFactory) Construct(ctx context.Context, plan semdriver.InstancePlan) (semdriver.Instance, error) {
	built, err := f.Factory.Construct(ctx, plan)
	return sessionInstance{built, f.sessions}, err
}

type sessionInstance struct {
	semdriver.Instance
	sessions chan semdriver.Session
}

func (i sessionInstance) Start(ctx context.Context, session semdriver.Session) error {
	i.sessions <- session
	return i.Instance.Start(ctx, session)
}

// stateIndependently publishes what the options of a CAN instance cannot state,
// with the evidence and the origin of another operator statement.
func stateIndependently(t *testing.T, ctx context.Context, session semdriver.Session, state func(*semreg.PublicationBatch, []semreg.EvidenceRef, semreg.OriginRef)) {
	t.Helper()
	evidence := []semreg.EvidenceRef{{
		Owner: "test.operator", Kind: "evidence.configuration", Digest: semreg.Digest("sha256:" + strings.Repeat("1", 64)),
		Contract: "helianthus.configuration/v1", Access: semreg.EvidenceAccessPublic, Redaction: semreg.RedactionNone,
	}}
	origin := semreg.OriginRef{OriginID: "origin.operator.independent", Kind: semreg.OriginOperator, Evidence: evidence}
	batch, err := session.Prepare(func(b *semreg.PublicationBatch) { state(b, evidence, origin) })
	if err != nil {
		t.Fatal(err)
	}
	tx, err := session.Publisher().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(tx.Stage(batch), tx.Commit(ctx)); err != nil {
		t.Fatal(err)
	}
}

// stateInverter publishes an inverter and its relation from the storage system.
func stateInverter(t *testing.T, ctx context.Context, session semdriver.Session, system, inverter semreg.ResourceID) {
	t.Helper()
	slot := "inverter"
	stateIndependently(t, ctx, session, func(b *semreg.PublicationBatch, evidence []semreg.EvidenceRef, origin semreg.OriginRef) {
		b.ResourceUpserts = []semreg.Resource{{
			ResourceID: inverter, Kind: "resource.inverter", State: semreg.ResourceCurrent, Origin: origin, Revision: "1",
			Anchor: semreg.ResourceAnchor{Class: semreg.AnchorEquipment, Basis: semreg.AnchorOperatorSlot, Slot: &slot, Evidence: evidence},
		}}
		b.RelationUpserts = []semreg.RelationInstance{{
			Definition: semreg.CoreElement("relation.storage_system_inverter", "1.0.0"),
			From:       system, To: inverter, State: semreg.LinkQualified, BasisClass: semreg.RelationConfiguration,
			Basis: evidence, Origin: origin, Revision: "1",
		}}
	})
}

// TestRestartKeepsARelationOfAnotherPublisher: the storage system has an
// inverter that the CAN options do not state. That relation stays over a restart
// for as long as the options state the system. It leaves the graph with the
// system, because the host keeps no relation to a withdrawn resource.
func TestRestartKeepsARelationOfAnotherPublisher(t *testing.T) {
	const home, battery, inverter = oneStorageAssetPath + "/storage-system/@home", oneStorageAssetPath + "/storage-battery/@stack-a", "test/inverter"
	for _, c := range storageCases(t) {
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), storageTestLimit)
			defer cancel()
			state := t.TempDir()
			for n, step := range []struct {
				members string
				edges   []string
				owners  map[string]string
			}{
				{`"system":"home","battery":"stack-a"`, []string{battery, inverter}, map[string]string{home: "current 1", battery: "current 1"}},
				{`"system":"home","battery":"stack-a"`, []string{battery, inverter}, map[string]string{home: "current 1", battery: "current 1"}},
				{`"system":"home"`, []string{inverter}, map[string]string{home: "current 1", battery: "withdrawn 2"}},
				{``, nil, map[string]string{home: "withdrawn 2", battery: "withdrawn 2"}},
			} {
				sessions := make(chan semdriver.Session, 1)
				site := openStorageSiteWith(t, ctx, state, func(f *driver.Factory) semdriver.Factory { return sessionFactory{f, sessions} },
					storageInstance{key: "one", options: withOwners(c.options, step.members)})
				site.feed(t, ctx, "can0", [][]byte{c.record})
				if n == 0 {
					stateInverter(t, ctx, <-sessions, home, inverter)
				}
				g := captureStorageGraph(t, ctx, site, "one")
				var edges []string
				for _, relation := range g.relations {
					if relation.From != home || relation.State != semreg.LinkQualified {
						t.Errorf("relation %+v", relation)
					}
					edges = append(edges, string(relation.To))
				}
				slices.Sort(edges)
				if !slices.Equal(edges, step.edges) {
					t.Fatalf("step %d: relations from the system to %v, want %v", n, edges, step.edges)
				}
				g.requireOwners(t, step.owners)
				g.requirePack(t, "can/one/"+c.pack)
				if err := site.Close(ctx); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// TestNativeOnlyRecordStatesTheDeclaration: a PCS gauge record gives native
// values and no fact. It publishes the declaration, also after a refusal.
func TestNativeOnlyRecordStatesTheDeclaration(t *testing.T) {
	const home, battery = oneStorageAssetPath + "/storage-system/@home", oneStorageAssetPath + "/storage-battery/@stack-a"
	gauge := socketRecord(0x316, 0x13, 0x88, 0, 0x2a, 0, 0x35, 0, 0x43)
	ctx, cancel := context.WithTimeout(context.Background(), storageTestLimit)
	defer cancel()
	refusals := &atomic.Int32{}
	refusals.Store(1)
	site := openStorageSiteWith(t, ctx, t.TempDir(), func(f *driver.Factory) semdriver.Factory { return refusingFactory{f, refusals} },
		storageInstance{key: "one", options: withOwners(string(recordedPCSOptions(t, 1)), `"system":"home","battery":"stack-a"`)})
	input := <-site.opened["can0"]
	awaitRecording(t, ctx, input.waiting)
	for n, want := range []map[string]string{{}, {home: "current 1", battery: "current 1"}, {home: "current 1", battery: "current 1"}} {
		offerRecording(t, ctx, input, syntheticRecord{gauge, uint64(n + 1), time.Duration(n+1) * time.Millisecond})
		g := captureStorageGraph(t, ctx, site, "one")
		if len(g.facts) != 0 {
			t.Fatalf("the gauge record gave the facts %v", g.facts)
		}
		g.requireOwners(t, want)
		if n == 0 {
			g.requireRelations(t)
			continue
		}
		requireSystemBattery(t, g, home, battery, "home", "stack-a")
	}
}

// TestNativeOnlyRecordStatesARenamedSystemAfterARefusedWithdrawal: the start
// withdrawal of the earlier label is refused, so the only record, which gives no
// fact, withdraws it together with the new declaration. The identifier of the
// new label sorts before the earlier one, and the host takes only sorted batches.
func TestNativeOnlyRecordStatesARenamedSystemAfterARefusedWithdrawal(t *testing.T) {
	const (
		home, cabin = oneStorageAssetPath + "/storage-system/@home", oneStorageAssetPath + "/storage-system/@cabin"
		battery     = oneStorageAssetPath + "/storage-battery/@stack-a"
	)
	ctx, cancel := context.WithTimeout(context.Background(), storageTestLimit)
	defer cancel()
	state, pcs := t.TempDir(), string(recordedPCSOptions(t, 1))
	records := [][]byte{socketRecord(0x316, 0x13, 0x88, 0, 0x2a, 0, 0x35, 0, 0x43)}
	site := openStorageSite(t, ctx, state, storageInstance{key: "one", options: withOwners(pcs, `"system":"home","battery":"stack-a"`), records: records})
	captureStorageGraph(t, ctx, site, "one").requireRelations(t, [2]string{home, battery})
	if err := site.Close(ctx); err != nil {
		t.Fatal(err)
	}
	refusals := &atomic.Int32{}
	refusals.Store(1)
	site = openStorageSiteWith(t, ctx, state, func(f *driver.Factory) semdriver.Factory { return refusingFactory{f, refusals} },
		storageInstance{key: "one", options: withOwners(pcs, `"system":"cabin","battery":"stack-a"`)})
	site.feed(t, ctx, "can0", records)
	if refusals.Load() > 0 {
		t.Fatal("the start withdrawal was not refused")
	}
	g := captureStorageGraph(t, ctx, site, "one")
	g.requireRelations(t, [2]string{cabin, battery})
	g.requireOwners(t, map[string]string{home: "withdrawn 2", cabin: "current 1", battery: "current 1"})
}

// TestSilentRestartWithdrawsTheEarlierRelation reopens one state directory with
// other options on an interface that gives no record. What the options no longer
// state is withdrawn before the first record, also when the instance has another
// profile now. A new label waits for a record, as on a first start.
func TestSilentRestartWithdrawsTheEarlierRelation(t *testing.T) {
	const (
		home, cabin = oneStorageAssetPath + "/storage-system/@home", oneStorageAssetPath + "/storage-system/@cabin"
		battery     = oneStorageAssetPath + "/storage-battery/@stack-a"
		gree        = `{"profile":"gree-vrf-can","cache_age":1000000000,"units":[{"anchor":"terminal","unit":32}]}`
	)
	for _, c := range storageCases(t) {
		for name, next := range map[string]struct {
			options        string
			silent, spoken map[string]string
			relations      [][2]string
		}{
			"no battery": {withOwners(c.options, `"system":"home"`),
				map[string]string{home: "current 1", battery: "withdrawn 2"}, map[string]string{home: "current 1", battery: "withdrawn 2"}, nil},
			"no labels": {c.options,
				map[string]string{home: "withdrawn 2", battery: "withdrawn 2"}, map[string]string{home: "withdrawn 2", battery: "withdrawn 2"}, nil},
			"other system": {withOwners(c.options, `"system":"cabin","battery":"stack-a"`),
				map[string]string{home: "withdrawn 2", battery: "current 1"},
				map[string]string{home: "withdrawn 2", cabin: "current 1", battery: "current 1"}, [][2]string{{cabin, battery}}},
			"gree": {gree, map[string]string{home: "withdrawn 2", battery: "withdrawn 2"}, nil, nil},
		} {
			t.Run(c.name+"/"+name, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), storageTestLimit)
				defer cancel()
				state := t.TempDir()
				site := openStorageSite(t, ctx, state, storageInstance{key: "one",
					options: withOwners(c.options, `"system":"home","battery":"stack-a"`), records: [][]byte{c.record}})
				captureStorageGraph(t, ctx, site, "one").requireRelations(t, [2]string{home, battery})
				if err := site.Close(ctx); err != nil {
					t.Fatal(err)
				}
				keep := func(f *driver.Factory) semdriver.Factory { return f }
				site = openStorageSiteWith(t, ctx, state, keep, storageInstance{key: "one", options: next.options})
				input := <-site.opened["can0"]
				awaitRecording(t, ctx, input.waiting)
				silent := captureStorageGraph(t, ctx, site, "one")
				silent.requireRelations(t)
				silent.requireOwners(t, next.silent)
				if next.spoken == nil {
					return
				}
				offerRecording(t, ctx, input, syntheticRecord{c.record, 1, time.Millisecond})
				spoken := captureStorageGraph(t, ctx, site, "one")
				spoken.requireRelations(t, next.relations...)
				spoken.requireOwners(t, next.spoken)
				spoken.requirePack(t, "can/one/"+c.pack)
			})
		}
	}
}

// TestInstanceKeyThatContinuesAnotherKeepsItsOwnRelation exercises two instance
// keys with a common prefix. A withdrawal in one asset leaves the other alone.
func TestInstanceKeyThatContinuesAnotherKeepsItsOwnRelation(t *testing.T) {
	const longer = "one/storage-system/@aux"
	for _, c := range storageCases(t) {
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), storageTestLimit)
			defer cancel()
			state, records := t.TempDir(), [][]byte{c.record}
			both := withOwners(c.options, `"system":"home","battery":"stack-a"`)
			edge := func(key string) [2]string {
				path := instanceStorageAssetPath(t, key)
				return [2]string{path + "/storage-system/@home", path + "/storage-battery/@stack-a"}
			}
			site := openStorageSite(t, ctx, state, storageInstance{key: longer, options: both, records: records},
				storageInstance{key: "one", options: both, records: records})
			for _, key := range []string{longer, "one"} {
				g := captureStorageGraph(t, ctx, site, key)
				g.requireRelations(t, edge(key))
				g.requireOwners(t, map[string]string{edge(key)[0]: "current 1", edge(key)[1]: "current 1"})
				g.requirePack(t, "can/"+key+"/"+c.pack)
			}
			if err := site.Close(ctx); err != nil {
				t.Fatal(err)
			}
			site = openStorageSite(t, ctx, state, storageInstance{key: longer, options: both}, storageInstance{key: "one", options: c.options})
			kept := captureStorageGraph(t, ctx, site, longer)
			kept.requireRelations(t, edge(longer))
			kept.requireOwners(t, map[string]string{edge(longer)[0]: "current 1", edge(longer)[1]: "current 1"})
			changed := captureStorageGraph(t, ctx, site, "one")
			changed.requireRelations(t)
			changed.requireOwners(t, map[string]string{edge("one")[0]: "withdrawn 2", edge("one")[1]: "withdrawn 2"})
		})
	}
}

// refusingFactory runs the real factory behind a publisher that refuses the
// first batches that state a storage system or battery.
type refusingFactory struct {
	*driver.Factory
	refusals *atomic.Int32
}

func (f refusingFactory) Construct(ctx context.Context, plan semdriver.InstancePlan) (semdriver.Instance, error) {
	built, err := f.Factory.Construct(ctx, plan)
	return refusedInstance{built, f.refusals}, err
}

type refusedInstance struct {
	semdriver.Instance
	refusals *atomic.Int32
}

func (i refusedInstance) Start(ctx context.Context, session semdriver.Session) error {
	return i.Instance.Start(ctx, refusedSession{session, i.refusals})
}

type refusedSession struct {
	semdriver.Session
	refusals *atomic.Int32
}

func (s refusedSession) Publisher() semdriver.Publisher {
	return refusedPublisher{s.Session.Publisher(), s.refusals}
}

type refusedPublisher struct {
	semdriver.Publisher
	refusals *atomic.Int32
}

func (p refusedPublisher) Begin(ctx context.Context) (semdriver.PublicationTransaction, error) {
	tx, err := p.Publisher.Begin(ctx)
	return refusedTransaction{tx, p.refusals}, err
}

type refusedTransaction struct {
	semdriver.PublicationTransaction
	refusals *atomic.Int32
}

func (x refusedTransaction) Stage(batch semreg.PublicationBatch) error {
	states := len(batch.RelationUpserts) != 0 || slices.ContainsFunc(batch.ResourceUpserts, func(r semreg.Resource) bool {
		return r.Kind == "resource.storage_system" || r.Kind == "resource.battery"
	})
	if states && x.refusals.Add(-1) >= 0 {
		return errors.New("synthetic refusal")
	}
	return x.PublicationTransaction.Stage(batch)
}

// TestRefusedStorageDeclarationKeepsThePackFacts: the facts of a record are
// published when the host refuses the declaration with them, and the
// declaration is published with the next record that the host takes.
func TestRefusedStorageDeclarationKeepsThePackFacts(t *testing.T) {
	for _, c := range storageCases(t) {
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), storageTestLimit)
			defer cancel()
			refusals := &atomic.Int32{}
			refusals.Store(1)
			instance := storageInstance{key: "one", options: withOwners(c.options, `"system":"home","battery":"stack-a"`)}
			site := openStorageSiteWith(t, ctx, t.TempDir(), func(f *driver.Factory) semdriver.Factory { return refusingFactory{f, refusals} }, instance)
			input := <-site.opened["can0"]
			awaitRecording(t, ctx, input.waiting)
			offerRecording(t, ctx, input, syntheticRecord{c.record, 1, time.Millisecond})
			refused := captureStorageGraph(t, ctx, site, "one")
			refused.requireRelations(t)
			refused.requireOwners(t, map[string]string{})
			refused.requirePack(t, "can/one/"+c.pack)
			offerRecording(t, ctx, input, syntheticRecord{c.record, 2, 2 * time.Millisecond})
			taken := captureStorageGraph(t, ctx, site, "one")
			taken.requireRelations(t, [2]string{oneStorageAssetPath + "/storage-system/@home", oneStorageAssetPath + "/storage-battery/@stack-a"})
			taken.requirePack(t, "can/one/"+c.pack)
		})
	}
}

// TestRefusedWithdrawalIsSentAgain refuses the withdrawal at the start of a
// reopened host. The earlier relation leaves the graph on a silent interface, and
// beside the records of an instance that is a Gree instance now.
func TestRefusedWithdrawalIsSentAgain(t *testing.T) {
	const home, battery = oneStorageAssetPath + "/storage-system/@home", oneStorageAssetPath + "/storage-battery/@stack-a"
	gree := `{"profile":"gree-vrf-can","cache_age":30000000000,"units":[{"anchor":"terminal","unit":32,"zones":[{"zone":"room","basis":"synthetic","priority":1,"setting_owner":true}]}]}`
	for _, c := range storageCases(t) {
		for name, next := range map[string]struct {
			options string
			records [][]byte
		}{
			"silent":      {c.options, nil},
			"gree silent": {gree, nil},
			"gree records": {gree, [][]byte{
				socketRecord(0x80000000|greeHostID(32, 0x10), 0, 1, 0, 1, 0, 0x40, 0x60), socketRecord(0x80000000|greeHostID(32, 0x1e), 0, 1),
			}},
		} {
			t.Run(c.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				ctx, cancel := context.WithTimeout(context.Background(), storageTestLimit)
				defer cancel()
				state := t.TempDir()
				site := openStorageSite(t, ctx, state, storageInstance{key: "one",
					options: withOwners(c.options, `"system":"home","battery":"stack-a"`), records: [][]byte{c.record}})
				if err := site.Close(ctx); err != nil {
					t.Fatal(err)
				}
				refusals := &atomic.Int32{}
				refusals.Store(1)
				site = openStorageSiteWith(t, ctx, state, func(f *driver.Factory) semdriver.Factory { return refusingFactory{f, refusals} },
					storageInstance{key: "one", options: next.options})
				site.feed(t, ctx, "can0", next.records)
				if refusals.Load() > 0 {
					t.Fatal("the first withdrawal was not refused")
				}
				g := captureStorageGraph(t, ctx, site, "one")
				if _, ok := g.facts["thermal.status.terminal_unit_fault"]; len(next.records) != 0 && !ok {
					t.Error("the records gave no fact beside the refused withdrawal")
				}
				grouped := func(relation semreg.RelationInstance) bool {
					return relation.Definition.ID == "storage.relation.system_battery"
				}
				for slices.ContainsFunc(g.relations, grouped) {
					time.Sleep(20 * time.Millisecond)
					g = captureStorageGraph(t, ctx, site, "one")
				}
				g.requireOwners(t, map[string]string{home: "withdrawn 2", battery: "withdrawn 2"})
			})
		}
	}
}

// TestOwnerLabelNeverNamesThePackOfAnotherInstance uses a pack name as an owner
// label and checks the reserved owner segment in an unfiltered cut.
func TestOwnerLabelNeverNamesThePackOfAnotherInstance(t *testing.T) {
	for _, c := range storageCases(t) {
		for kind, members := range map[string]string{
			"storage-system":  `"system":"` + c.pack + `","battery":"stack-a"`,
			"storage-battery": `"system":"home","battery":"` + c.pack + `"`,
		} {
			t.Run(c.name+"/"+kind, func(t *testing.T) {
				t.Parallel()
				ctx, cancel := context.WithTimeout(context.Background(), storageTestLimit)
				defer cancel()
				longer, records := "one/"+kind, [][]byte{c.record}
				site := openStorageSite(t, ctx, t.TempDir(), storageInstance{key: "one", options: withOwners(c.options, members), records: records},
					storageInstance{key: longer, options: c.options, records: records})
				cut, err := site.Tree().SemanticInput(semdriver.Filter{}).Capture(ctx, semdriver.Filter{})
				if err != nil {
					t.Fatal(err)
				}
				if len(cut.Ref.NotIncluded) != 0 {
					t.Errorf("assets left out of the cut: %+v", cut.Ref.NotIncluded)
				}
				wantOwner := oneStorageAssetPath + "/" + kind + "/@" + c.pack
				packs, ownerFound, relations := map[string]bool{}, false, 0
				for _, snapshot := range cut.Snapshots {
					relations += len(snapshot.Relations)
					for _, resource := range snapshot.Resources {
						ownerFound = ownerFound || string(resource.ResourceID) == wantOwner
						if resource.Kind == "resource.battery_pack" {
							packs[string(resource.ResourceID)] = true
						}
					}
				}
				if !ownerFound || !packs["can/one/"+c.pack] || !packs["can/"+longer+"/"+c.pack] || relations != 1 {
					t.Errorf("the cut has the packs %v and %d relations, owner %q found: %t", packs, relations, wantOwner, ownerFound)
				}
			})
		}
	}
}

func TestStorageDeclarationIsRefusedWhenItIsNotOneLabelEach(t *testing.T) {
	for _, member := range []string{"system", "battery"} {
		for name, members := range map[string]string{
			"repeated":     `"` + member + `":"a","` + member + `":"b"`,
			"case variant": `"` + member + `":"a","` + strings.ToUpper(member) + `":"b"`,
			"separator":    `"` + member + `":"a/b"`,
			"space":        `"` + member + `":" "`,
			"too long":     `"` + member + `":"` + strings.Repeat("x", 129) + `"`,
			"list":         `"` + member + `":["a"]`,
		} {
			for _, c := range storageCases(t) {
				_, err := driver.ParseConfig(json.RawMessage(`{"interface":"can0"}`), json.RawMessage(withOwners(c.options, members)))
				if err == nil || !strings.Contains(err.Error(), member) {
					t.Errorf("%s %s %s: %v", c.name, member, name, err)
				}
			}
		}
		gree := `{"profile":"gree-vrf-can","cache_age":1,"units":[{"anchor":"terminal","unit":32}]}`
		if _, err := driver.ParseConfig(json.RawMessage(`{"interface":"can0"}`), json.RawMessage(gree)); err != nil {
			t.Fatal(err)
		}
		if _, err := driver.ParseConfig(json.RawMessage(`{"interface":"can0"}`), json.RawMessage(withOwners(gree, `"`+member+`":"a"`))); err == nil || !strings.Contains(err.Error(), member) {
			t.Errorf("gree %s: %v", member, err)
		}
	}
}

// TestPublishedStorageRelationIsTheStatedDefinition ties the edge of the tests
// above to the row the driver publishes from.
func TestPublishedStorageRelationIsTheStatedDefinition(t *testing.T) {
	var stated []semreg.DefinitionID
	for _, row := range bms.RelationRows() {
		if row.Stated {
			stated = append(stated, row.Definition.ID)
		}
	}
	if !slices.Equal(stated, []semreg.DefinitionID{"storage.relation.system_battery"}) {
		t.Fatalf("stated relations %v", stated)
	}
}
