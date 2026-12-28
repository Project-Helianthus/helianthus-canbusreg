package driver_test

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"

	"github.com/Project-Helianthus/helianthus-canbusreg/driver"
)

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
