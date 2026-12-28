package driver_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus"
	"github.com/Project-Helianthus/helianthus-canbus/receiver"
	semhost "github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"

	"github.com/Project-Helianthus/helianthus-canbusreg/driver"
)

// TestStorageDeclarationIsRefusedWhenItsIdentifierIsTooLong: the instance key is
// a part of the identifier. The longest identifier that the host takes is
// published, and one more byte in the key is refused with the configuration.
// The common projection is the profile that runs with a key of this length.
func TestStorageDeclarationIsRefusedWhenItsIdentifierIsTooLong(t *testing.T) {
	const most, common = 256, `{"profile":"growatt-bms-can-common"}`
	label := strings.Repeat("b", 128)
	plan := func(key, options string) error {
		_, err := driver.NewFactory().Plan(semdriver.Config{Instance: key, Enabled: true,
			Transport: json.RawMessage(`{"interface":"can0"}`), Options: json.RawMessage(options)})
		return err
	}
	for member, kind := range map[string]string{"system": "storage-system", "battery": "storage-battery"} {
		t.Run(member, func(t *testing.T) {
			members := `"` + member + `":"` + label + `"`
			key := strings.Repeat("k", most-len("can//"+kind+"/@"+label))
			for _, c := range append(storageCases(t), storageCase{name: "common", options: common}) {
				if err := errors.Join(plan(key, withOwners(c.options, members)), plan(key+"k", c.options)); err != nil {
					t.Errorf("%s: %v", c.name, err)
				}
				if err := plan(key+"k", withOwners(c.options, members)); err == nil || !strings.Contains(err.Error(), label) {
					t.Errorf("%s: an identifier of %d bytes: %v", c.name, most+1, err)
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), storageTestLimit)
			defer cancel()
			site := openStorageSite(t, ctx, t.TempDir(), storageInstance{key: key, options: withOwners(common, members),
				records: [][]byte{socketRecord(0x313, 0x14, 0xbe, 0xff, 0xf6, 0xff, 0xf6, 85, 99)}})
			captureStorageGraph(t, ctx, site, key).requireOwners(t, map[string]string{"can/" + key + "/" + kind + "/@" + label: "current 1"})
		})
	}
}

// TestUnscopedCommonRecordStatesTheDeclaration: the common projection without a
// selection decodes a record and publishes no fact, because its scope is
// unknown. The record still publishes the declaration. A record that the
// projection does not decode does not.
func TestUnscopedCommonRecordStatesTheDeclaration(t *testing.T) {
	const home, battery = "can/one/storage-system/@home", "can/one/storage-battery/@stack-a"
	ctx, cancel := context.WithTimeout(context.Background(), storageTestLimit)
	defer cancel()
	keep := func(f *driver.Factory) semdriver.Factory { return f }
	site := openStorageSiteWith(t, ctx, t.TempDir(), keep,
		storageInstance{key: "one", options: `{"profile":"growatt-bms-can-common","system":"home","battery":"stack-a"}`})
	input := <-site.opened["can0"]
	awaitRecording(t, ctx, input.waiting)
	for n, raw := range [][]byte{
		socketRecord(0x7FF, 1, 2, 3, 4, 5, 6, 7, 8),
		socketRecord(0x313, 0x14, 0xbe, 0xff, 0xf6, 0xff, 0xf6, 85),
		socketRecord(0x313, 0x14, 0xbe, 0xff, 0xf6, 0xff, 0xf6, 85, 99),
	} {
		offerRecording(t, ctx, input, syntheticRecord{raw, uint64(n + 1), time.Duration(n+1) * time.Millisecond})
		g := captureStorageGraph(t, ctx, site, "one")
		if len(g.facts) != 0 {
			t.Fatalf("record %d gave the facts %v", n, g.facts)
		}
		if n < 2 {
			g.requireRelations(t)
			g.requireOwners(t, map[string]string{})
			continue
		}
		requireSystemBattery(t, g, home, battery, "home", "stack-a")
		g.requireOwners(t, map[string]string{home: "current 1", battery: "current 1"})
	}
}

// handedReceiver gives each record that the test hands over. A handover returns
// when the instance has processed the record before it.
type handedReceiver struct {
	identity canbus.InterfaceIdentity
	records  chan receiver.Record
}

func (r handedReceiver) Identity() canbus.InterfaceIdentity { return r.identity }

func (r handedReceiver) Receive(ctx context.Context) (receiver.Record, error) {
	select {
	case record := <-r.records:
		return record, nil
	case <-ctx.Done():
		return receiver.Record{}, ctx.Err()
	}
}

func (handedReceiver) Close() error { return nil }

// TestUnscopedRecordOfAnotherInterfaceStatesNothing: the common projection
// rejects a record that has the identity of another interface, so the record does
// not publish the declaration. The same record of the opened interface does.
func TestUnscopedRecordOfAnotherInterfaceStatesNothing(t *testing.T) {
	const home, battery = "can/one/storage-system/@home", "can/one/storage-battery/@stack-a"
	ctx, cancel := context.WithTimeout(context.Background(), storageTestLimit)
	defer cancel()
	identity := func(name string, index int) canbus.InterfaceIdentity {
		id, err := canbus.NewInterfaceIdentity(name, index)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	opened := identity("can0", 1)
	input := handedReceiver{opened, make(chan receiver.Record)}
	factory, err := driver.NewFactoryWithSource(func(string) (receiver.Receiver, error) { return input, nil })
	if err != nil {
		t.Fatal(err)
	}
	calendar := "UTC"
	host, err := semhost.Open(ctx, semhost.Config{
		InstallationKey: "installation.synthetic", BridgeID: "bridge.synthetic", StateDir: t.TempDir(),
		Clock: projectClock{at: time.Now().Add(time.Second)}, Calendar: &calendar,
		Instances: []semhost.InstanceConfig{{Kind: driver.Kind, Instance: "one", Enabled: true,
			Transport: json.RawMessage(`{"interface":"can0"}`),
			Options:   json.RawMessage(`{"profile":"growatt-bms-can-common","system":"home","battery":"stack-a"}`)}},
	}, factory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = host.Close(context.Background()) })
	if err := errors.Join(host.Start(ctx), host.WaitInitial(ctx)); err != nil {
		t.Fatal(err)
	}
	sequence := uint64(0)
	hand := func(from canbus.InterfaceIdentity, raw []byte) {
		sequence++
		select {
		case input.records <- receiver.Record{Interface: from, Raw: raw, Sequence: sequence, Monotonic: time.Duration(sequence) * time.Millisecond}:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	for _, step := range []struct {
		from  canbus.InterfaceIdentity
		wants bool
	}{{identity("can1", 1), false}, {identity("can0", 2), false}, {opened, true}} {
		hand(step.from, socketRecord(0x313, 0x14, 0xbe, 0xff, 0xf6, 0xff, 0xf6, 85, 99))
		hand(opened, socketRecord(0x7FF, 1, 2, 3, 4, 5, 6, 7, 8))
		g := captureStorageGraph(t, ctx, storageSite{Site: host}, "one")
		if step.wants {
			requireSystemBattery(t, g, home, battery, "home", "stack-a")
			continue
		}
		g.requireRelations(t)
		g.requireOwners(t, map[string]string{})
	}
}

// TestRestartWithdrawsAnAbsenceWithItsStorageSystem: another publisher states
// that the storage system has no inverter. The statement stays over a restart
// for as long as the options state the system. It leaves the graph with the
// system, also on a silent interface, and does not hold up the withdrawal.
func TestRestartWithdrawsAnAbsenceWithItsStorageSystem(t *testing.T) {
	const home, battery = "can/one/storage-system/@home", "can/one/storage-battery/@stack-a"
	for _, c := range storageCases(t) {
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), storageTestLimit)
			defer cancel()
			state := t.TempDir()
			for n, step := range []struct {
				members  string
				records  [][]byte
				absences int
				owners   map[string]string
			}{
				{`"system":"home","battery":"stack-a"`, [][]byte{c.record}, 1, map[string]string{home: "current 1", battery: "current 1"}},
				{`"system":"home"`, [][]byte{c.record}, 1, map[string]string{home: "current 1", battery: "withdrawn 2"}},
				{``, nil, 0, map[string]string{home: "withdrawn 2", battery: "withdrawn 2"}},
			} {
				sessions := make(chan semdriver.Session, 1)
				site := openStorageSiteWith(t, ctx, state, func(f *driver.Factory) semdriver.Factory { return sessionFactory{f, sessions} },
					storageInstance{key: "one", options: withOwners(c.options, step.members)})
				site.feed(t, ctx, "can0", step.records)
				if n == 0 {
					stateIndependently(t, ctx, <-sessions, func(b *semreg.PublicationBatch, evidence []semreg.EvidenceRef, origin semreg.OriginRef) {
						b.AbsenceUpserts = []semreg.RelationAbsence{{
							Definition: semreg.CoreElement("relation.storage_system_inverter", "1.0.0"), Resource: home,
							Side: semreg.AbsenceFrom, State: semreg.LinkQualified, BasisClass: semreg.RelationConfiguration,
							Basis: evidence, Origin: origin, Revision: "1",
						}}
					})
				}
				g := captureStorageGraph(t, ctx, site, "one")
				if len(g.absences) != step.absences {
					t.Errorf("step %d: absence statements %+v, want %d", n, g.absences, step.absences)
				}
				g.requireOwners(t, step.owners)
				if n == 0 {
					g.requireRelations(t, [2]string{home, battery})
				} else {
					g.requireRelations(t)
				}
				if err := site.Close(ctx); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// captureStorageAsset is the graph of an asset that the host does not name after
// one instance.
func captureStorageAsset(t *testing.T, ctx context.Context, site storageSite, asset semreg.AssetID) storageGraph {
	t.Helper()
	cut, err := site.Tree().SemanticInput(semdriver.Filter{Assets: []semreg.AssetID{asset}}).Capture(ctx, semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	out := storageGraph{resources: map[string]semreg.Resource{}, facts: map[string]string{}}
	for _, snapshot := range cut.Snapshots {
		for _, resource := range snapshot.Resources {
			out.resources[string(resource.ResourceID)] = resource
		}
		out.relations = append(out.relations, snapshot.Relations...)
		out.absences = append(out.absences, snapshot.RelationAbsences...)
		for _, envelope := range snapshot.Facts {
			for _, candidate := range envelope.Candidates {
				if len(candidate.Key.Dimensions) == 1 && candidate.Key.Dimensions[0].Value.Text != nil {
					out.facts[string(candidate.Key.FactID)] = *candidate.Key.Dimensions[0].Value.Text
				}
			}
		}
	}
	return out
}

// meteredFactory runs the real factory. The instance "meter" publishes a native
// meter relation to the storage system before the other instance starts.
type meteredFactory struct {
	*driver.Factory
	metered chan error
}

func (f meteredFactory) Construct(ctx context.Context, plan semdriver.InstancePlan) (semdriver.Instance, error) {
	built, err := f.Factory.Construct(ctx, plan)
	return meteredInstance{built, plan.Instance == "meter", f.metered}, err
}

type meteredInstance struct {
	semdriver.Instance
	meter   bool
	metered chan error
}

func (i meteredInstance) Start(ctx context.Context, session semdriver.Session) error {
	if i.meter {
		i.metered <- stateMeter(ctx, session)
		return i.Instance.Start(ctx, session)
	}
	select {
	case err := <-i.metered:
		if err != nil {
			return err
		}
		return i.Instance.Start(ctx, session)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// stateMeter publishes a meter that measures the storage system of the instance
// "one", on a binding of the session's own source.
func stateMeter(ctx context.Context, session semdriver.Session) error {
	evidence := []semreg.EvidenceRef{{
		Owner: "test.meter", Kind: "evidence.can.frame", Digest: semreg.Digest("sha256:" + strings.Repeat("2", 64)),
		Contract: "native.can/v1", Access: semreg.EvidenceAccessPublic, Redaction: semreg.RedactionNone,
	}}
	meter, slot, binding := semreg.ResourceID("test/meter"), "meter", semreg.NativeBindingID("binding.meter.test")
	batch, err := session.Prepare(func(b *semreg.PublicationBatch) {
		source, epoch := b.SourceID, b.SourceEpochID
		b.SourceUpserts = []semreg.SourceDescriptor{{
			SourceID: source, SourceEpochID: epoch, ProtocolID: "protocol.can", ProfileID: "profile.meter",
			ProfileVersion: "1.0.0", RegistryEvidence: evidence[0], StartedAt: b.ObservedAt, State: semreg.SourceCurrent, Revision: "1",
		}}
		b.BindingUpserts = []semreg.NativeBinding{{
			BindingID: binding, AssetID: b.AssetID, SourceID: source, SourceEpochID: epoch,
			DriverGeneration: b.DriverGeneration, NativeResource: evidence[0], State: semreg.BindingCurrent, Revision: "1",
		}}
		b.IdentityLinkUpserts = []semreg.IdentityLink{{
			AssetID: b.AssetID, BindingID: binding, State: semreg.LinkQualified, Basis: evidence, Revision: "1", Resource: &meter,
		}}
		b.ResourceUpserts = []semreg.Resource{{
			ResourceID: meter, Kind: "resource.meter", State: semreg.ResourceCurrent, Revision: "1",
			Origin: semreg.OriginRef{OriginID: "origin.operator.meter", Kind: semreg.OriginOperator, Evidence: evidence},
			Anchor: semreg.ResourceAnchor{Class: semreg.AnchorEquipment, Basis: semreg.AnchorOperatorSlot, Slot: &slot, Evidence: evidence},
		}}
		b.RelationUpserts = []semreg.RelationInstance{{
			Definition: semreg.CoreElement("relation.meter_measures", "1.0.0"), From: meter, To: "can/one/storage-system/@home",
			State: semreg.LinkQualified, BasisClass: semreg.RelationGateRule, Basis: evidence, Revision: "1",
			Origin: semreg.OriginRef{OriginID: "origin.meter", Kind: semreg.OriginNativeObservation,
				SourceID: &source, SourceEpochID: &epoch, BindingID: &binding, Evidence: evidence},
		}}
	})
	if err != nil {
		return err
	}
	tx, err := session.Publisher().Begin(ctx)
	if err != nil {
		return err
	}
	if err := tx.Stage(batch); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// TestNativeRelationOfAnotherSourceDoesNotKeepTheEarlierRelation: a second
// source of the asset measures the storage system. Only that source can withdraw
// its relation, so the system stays with it when the options no longer state the
// system. The relation to the battery leaves the graph before the first record,
// and the system leaves it after the other source has stopped.
func TestNativeRelationOfAnotherSourceDoesNotKeepTheEarlierRelation(t *testing.T) {
	const (
		home, cabin = "can/one/storage-system/@home", "can/one/storage-system/@cabin"
		battery     = "can/one/storage-battery/@stack-a"
		measured    = "test/meter " + home
		asset       = semreg.AssetID("asset:synthetic:shared")
	)
	requireEdges := func(t *testing.T, g storageGraph, want ...string) {
		t.Helper()
		var got []string
		for _, relation := range g.relations {
			got = append(got, string(relation.From)+" "+string(relation.To))
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("relations %v, want %v", got, want)
		}
	}
	for _, c := range storageCases(t) {
		for name, next := range map[string]struct {
			members        string
			silent, spoken map[string]string
			grouped        []string
		}{
			"no system": {`"battery":"stack-a"`, map[string]string{home: "current 1", battery: "current 1"},
				map[string]string{home: "current 1", battery: "current 1"}, nil},
			"no labels": {``, map[string]string{home: "current 1", battery: "withdrawn 2"},
				map[string]string{home: "current 1", battery: "withdrawn 2"}, nil},
			"other system": {`"system":"cabin","battery":"stack-a"`, map[string]string{home: "current 1", battery: "current 1"},
				map[string]string{home: "current 1", cabin: "current 1", battery: "current 1"}, []string{cabin + " " + battery}},
		} {
			t.Run(c.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				ctx, cancel := context.WithTimeout(context.Background(), storageTestLimit)
				defer cancel()
				state := t.TempDir()
				other := storageInstance{key: "meter", options: `{"profile":"growatt-bms-can-common"}`, asset: asset}
				site := openStorageSite(t, ctx, state, other, storageInstance{key: "one", asset: asset,
					options: withOwners(c.options, `"system":"home","battery":"stack-a"`), records: [][]byte{c.record}})
				requireEdges(t, captureStorageAsset(t, ctx, site, asset), home+" "+battery)
				if err := site.Close(ctx); err != nil {
					t.Fatal(err)
				}
				metered := make(chan error, 1)
				site = openStorageSiteWith(t, ctx, state, func(f *driver.Factory) semdriver.Factory { return meteredFactory{f, metered} },
					other, storageInstance{key: "one", asset: asset, options: withOwners(c.options, next.members)})
				input := <-site.opened["can1"]
				awaitRecording(t, ctx, input.waiting)
				silent := captureStorageAsset(t, ctx, site, asset)
				requireEdges(t, silent, measured)
				silent.requireOwners(t, next.silent)
				offerRecording(t, ctx, input, syntheticRecord{c.record, 1, time.Millisecond})
				spoken := captureStorageAsset(t, ctx, site, asset)
				requireEdges(t, spoken, append([]string{measured}, next.grouped...)...)
				spoken.requireOwners(t, next.spoken)
				spoken.requirePack(t, "can/one/"+c.pack)
				changeRecordedDesired(t, ctx, site.Site, life.Ref{Driver: driver.Kind, Instance: "meter"}, life.MethodStop, life.ObservedStopped)
				ended := captureStorageAsset(t, ctx, site, asset)
				for ended.owners()[home] == "current 1" {
					time.Sleep(20 * time.Millisecond)
					ended = captureStorageAsset(t, ctx, site, asset)
				}
				requireEdges(t, ended, next.grouped...)
				next.spoken[home] = "withdrawn 2"
				ended.requireOwners(t, next.spoken)
			})
		}
	}
}
