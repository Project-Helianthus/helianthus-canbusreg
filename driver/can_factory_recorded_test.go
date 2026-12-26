package driver_test

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	semhost "github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/tree"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"

	"github.com/Project-Helianthus/helianthus-canbusreg/driver"
)

type syntheticRecord struct {
	raw       []byte
	sequence  uint64
	monotonic time.Duration
}

func socketRecord(id uint32, data ...byte) []byte {
	raw := make([]byte, 16)
	binary.NativeEndian.PutUint32(raw, id)
	raw[4] = byte(len(data))
	copy(raw[8:], data)
	return raw
}

type controlledRecording struct {
	records  chan syntheticRecord
	waiting  chan struct{}
	canceled chan struct{}
	closes   atomic.Int32
	closeErr error
}

func newControlledRecording() *controlledRecording {
	return &controlledRecording{
		records: make(chan syntheticRecord, 1), waiting: make(chan struct{}, 1), canceled: make(chan struct{}),
	}
}

func (s *controlledRecording) receive(ctx context.Context) ([]byte, uint64, time.Duration, error) {
	s.waiting <- struct{}{}
	select {
	case record := <-s.records:
		return record.raw, record.sequence, record.monotonic, nil
	case <-ctx.Done():
		close(s.canceled)
		return nil, 0, 0, ctx.Err()
	}
}

func (s *controlledRecording) close() error {
	s.closes.Add(1)
	return s.closeErr
}

func awaitRecording(t *testing.T, ctx context.Context, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func offerRecording(t *testing.T, ctx context.Context, s *controlledRecording, record syntheticRecord) {
	t.Helper()
	s.records <- record
	// The driver calls Receive again after processing the previous record.
	awaitRecording(t, ctx, s.waiting)
}

func TestRecordedInputFeedsRegisteredCoolingAndStorage(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	origin := time.Unix(100, 0).UTC()
	cooling, storage, replacement := newControlledRecording(), newControlledRecording(), newControlledRecording()
	var storageOpens atomic.Int32
	factory, err := driver.NewFactoryWithRecordedSource(origin, func(name string) (int, func(context.Context) ([]byte, uint64, time.Duration, error), func() error, error) {
		switch name {
		case "can0":
			return 7, cooling.receive, cooling.close, nil
		case "can1":
			switch storageOpens.Add(1) {
			case 1:
				return 11, storage.receive, storage.close, nil
			case 2:
				return 11, replacement.receive, replacement.close, nil
			}
		}
		return 0, nil, nil, fmt.Errorf("unexpected open %q", name)
	})
	if err != nil {
		t.Fatal(err)
	}
	site := startRecordedSite(t, ctx, factory, origin.Add(time.Second),
		semhost.InstanceConfig{Kind: driver.Kind, Instance: "cooling", Enabled: true,
			Transport: json.RawMessage(`{"interface":"can0"}`),
			Options: json.RawMessage(`{"profile":"gree-vrf-can","cache_age":30000000000,"units":[
				{"anchor":"terminal","unit":32,"zones":[{"zone":"room","basis":"synthetic","priority":1,"setting_owner":true}]}]}`)},
		semhost.InstanceConfig{Kind: driver.Kind, Instance: "storage", Enabled: true,
			Transport: json.RawMessage(`{"interface":"can1"}`), Options: recordedPCSOptions(t, 11)})
	awaitRecording(t, ctx, cooling.waiting)
	awaitRecording(t, ctx, storage.waiting)

	id := syntheticRecord{socketRecord(0x80000000|greeHostID(32, 0x10), 0, 1, 0, 1, 0, 0x40, 0x60), 21, 100 * time.Millisecond}
	fault := syntheticRecord{socketRecord(0x80000000|greeHostID(32, 0x1e), 0, 1), 22, 200 * time.Millisecond}
	fault.raw[15] = 0xc3 // outside DLC, still part of the received evidence
	charge := syntheticRecord{socketRecord(0x313, 0x14, 0xbe, 0xff, 0xf6, 0xff, 0xf6, 85, 99), 31, 300 * time.Millisecond}
	offerRecording(t, ctx, cooling, id)
	offerRecording(t, ctx, cooling, fault)
	offerRecording(t, ctx, storage, syntheticRecord{append(append([]byte(nil), charge.raw...), 0), 30, 250 * time.Millisecond})
	requireRecordedDocuments(t, ctx, site, "storage", "can1")
	requireRecordedDocuments(t, ctx, site, "cooling", "can0", id, fault)
	requireRecordedFact(t, ctx, site, "cooling", "thermal.status.terminal_unit_fault", "thermal.status.terminal_unit_fault.present", origin, fault)
	offerRecording(t, ctx, storage, charge)
	requireRecordedDocuments(t, ctx, site, "storage", "can1", charge)
	requireRecordedFact(t, ctx, site, "storage", "storage.state.soc", "17/20", origin, charge)
	requireRecordedAge(t, ctx, site, origin.Add(charge.monotonic))

	storageRef := life.Ref{Driver: driver.Kind, Instance: "storage"}
	coolingRef := life.Ref{Driver: driver.Kind, Instance: "cooling"}
	peer, peerChanged, err := site.Watch(coolingRef)
	if err != nil {
		t.Fatal(err)
	}
	previous, err := site.Snapshot(storageRef)
	if err != nil {
		t.Fatal(err)
	}
	changeRecordedDesired(t, ctx, site, storageRef, life.MethodStop, life.ObservedStopped)
	awaitRecording(t, ctx, storage.canceled)
	if storage.closes.Load() != 1 || cooling.closes.Load() != 0 {
		t.Fatalf("close counts after storage stop: storage %d, cooling %d", storage.closes.Load(), cooling.closes.Load())
	}
	running := changeRecordedDesired(t, ctx, site, storageRef, life.MethodStart, life.ObservedRunning)
	if (running.Epoch == previous.Epoch && running.Generation == previous.Generation) || storageOpens.Load() != 2 {
		t.Fatalf("storage opens %d, lifecycle before %+v and after %+v", storageOpens.Load(), previous, running)
	}
	awaitRecording(t, ctx, replacement.waiting)
	requireRecordedDocuments(t, ctx, site, "storage", "can1")
	late := syntheticRecord{socketRecord(0x313, 0x14, 0xbe, 0xff, 0xf6, 0xff, 0xf6, 12, 99), 32, 400 * time.Millisecond}
	storage.records <- late
	// The same interface may start its sequence over in the new generation.
	next := syntheticRecord{socketRecord(0x313, 0x14, 0xbe, 0xff, 0xf6, 0xff, 0xf6, 74, 99), 1, 500 * time.Millisecond}
	offerRecording(t, ctx, replacement, next)
	requireRecordedDocuments(t, ctx, site, "storage", "can1", next)
	requireRecordedFact(t, ctx, site, "storage", "storage.state.soc", "37/50", origin, next)
	requireRecordedDocuments(t, ctx, site, "cooling", "can0", id, fault)
	if len(storage.records) != 1 {
		t.Fatal("late record was consumed from the closed input")
	}
	select {
	case <-peerChanged:
		t.Fatal("cooling lifecycle changed while storage was replaced")
	default:
		if peer.ObservedState != life.ObservedRunning || cooling.closes.Load() != 0 {
			t.Fatalf("cooling state %s, closes %d", peer.ObservedState, cooling.closes.Load())
		}
	}
}

func recordedPCSOptions(t *testing.T, index int) json.RawMessage {
	t.Helper()
	return recordedProjectOptions(t, driver.Options{
		Profile: driver.ProfilePCS, CacheAge: time.Second,
		PCS: &driver.PCSSelection{
			Flavor: "pcs-standard", ProjectCode: "QAAA", Release: "0006", Direction: "bms-to-pcs",
			Scope: "local", Bank: "ordinary", Endpoint: "coordinator", Group: "0", Slot: "1", Epoch: 4,
		},
	}, index)
}

func startRecordedSite(t *testing.T, ctx context.Context, factory *driver.Factory, at time.Time, instances ...semhost.InstanceConfig) *semhost.Site {
	t.Helper()
	calendar := "UTC"
	site, err := semhost.Open(ctx, semhost.Config{
		InstallationKey: "installation.synthetic", BridgeID: "bridge.synthetic",
		StateDir: t.TempDir(), Clock: projectClock{at: at}, Calendar: &calendar, Instances: instances,
	}, factory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := site.Close(closeCtx); err != nil {
			t.Error(err)
		}
	})
	if err := site.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := site.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	return site
}

func changeRecordedDesired(t *testing.T, ctx context.Context, site *semhost.Site, ref life.Ref, method life.Method, target life.ObservedState) life.Status {
	t.Helper()
	before, err := site.Snapshot(ref)
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err = site.SetDesired(ctx, ref, method, before.DesiredRevision); err == nil {
			break
		}
		// STOPPED can be visible while the host prunes its terminal transition.
		var refusal *life.Refusal
		if method != life.MethodStart || !errors.As(err, &refusal) || refusal.Code != life.RefusalTransitionBusy {
			t.Fatal(err)
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
	for {
		status, changed, err := site.Watch(ref)
		if err != nil {
			t.Fatal(err)
		}
		if status.ObservedState == target {
			return status
		}
		awaitRecording(t, ctx, changed)
	}
}

func requireRecordedDocuments(t *testing.T, ctx context.Context, site *semhost.Site, instance semdriver.InstanceKey, name string, records ...syntheticRecord) {
	t.Helper()
	cut, err := site.Tree().Capture(ctx, tree.CutOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cut.Close() }()
	node := tree.NodePath{Installation: "installation.synthetic", Driver: driver.Kind, Instance: instance,
		Transport: semdriver.NodeID(name), Devices: []semdriver.NodeID{"native"}}
	ref := tree.NodeRef{Bridge: "bridge.synthetic", ID: node.NodeID()}
	members, err := cut.List(ctx, ref, tree.Page{Size: 1024})
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range members.Entries {
		if member.Local != "raw.documents" {
			continue
		}
		value, err := cut.Read(ctx, member.Ref, tree.ReadOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var documents []struct {
			Interface string
			Sequence  string
			Monotonic string `json:"monotonic_nanos"`
			Data      []int
		}
		if err := json.Unmarshal(value.Encoded, &documents); err != nil {
			t.Fatalf("raw documents: %s (%v)", value.Encoded, err)
		}
		if len(documents) != len(records) {
			t.Fatalf("%s native records = %s, want %d", instance, value.Encoded, len(records))
		}
		for n, record := range records {
			document := documents[n]
			var data []int
			for _, b := range record.raw[8 : 8+int(record.raw[4])] {
				data = append(data, int(b))
			}
			if document.Interface != name || document.Sequence != fmt.Sprint(record.sequence) ||
				document.Monotonic != fmt.Sprint(record.monotonic.Nanoseconds()) || !reflect.DeepEqual(document.Data, data) {
				t.Fatalf("%s native record %d = %+v, want interface %s sequence %d receipt %s data %v",
					instance, n, document, name, record.sequence, record.monotonic, data)
			}
		}
		return
	}
	t.Fatal("raw.documents was not registered")
}

func requireRecordedAge(t *testing.T, ctx context.Context, site *semhost.Site, received time.Time) {
	t.Helper()
	cut, err := site.Tree().Capture(ctx, tree.CutOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cut.Close() }()
	list := func(node tree.NodeRef) []tree.Descriptor {
		t.Helper()
		page, err := cut.List(ctx, node, tree.Page{Size: 1024})
		if err != nil {
			t.Fatal(err)
		}
		return page.Entries
	}
	root := tree.NodePath{Installation: "installation.synthetic", Driver: driver.Kind, Instance: "storage"}
	for _, point := range list(tree.NodeRef{Bridge: "bridge.synthetic", ID: root.NodeID()}) {
		if point.Contract != "canreg.retained_point" {
			continue
		}
		node := tree.NodeRef{Bridge: "bridge.synthetic", ID: semreg.ResourceID(strings.TrimPrefix(string(point.Ref), "/"))}
		for _, member := range list(node) {
			if member.Local != "soc" {
				continue
			}
			minimum := time.Since(received)
			value, err := cut.Read(ctx, member.Ref, tree.ReadOptions{})
			maximum := time.Since(received)
			if err != nil || value.Age == nil {
				t.Fatalf("read retained SOC age: %+v (%v)", value, err)
			}
			age, err := strconv.ParseInt(string(*value.Age), 10, 64)
			if err != nil || time.Duration(age) < minimum || time.Duration(age) > maximum || value.Freshness != semreg.FreshnessStale {
				t.Fatalf("retained SOC age = %q, freshness = %s, want stale with age in [%s, %s]", *value.Age, value.Freshness, minimum, maximum)
			}
			return
		}
	}
	t.Fatal("retained SOC was not registered")
}

func requireRecordedFact(t *testing.T, ctx context.Context, site *semhost.Site, instance string, factID semreg.DefinitionID, want string, origin time.Time, record syntheticRecord) {
	t.Helper()
	asset, err := hostAsset(instance)
	if err != nil {
		t.Fatal(err)
	}
	scoped := site.Tree().SemanticInput(semdriver.Filter{Assets: []semreg.AssetID{asset}})
	cut, err := scoped.Capture(ctx, semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, snapshot := range cut.Snapshots {
		for _, envelope := range snapshot.Facts {
			for _, fact := range envelope.Candidates {
				if fact.Key.FactID != factID || fact.Value == nil {
					continue
				}
				var value string
				if fact.Value.Symbol != nil {
					value = string(fact.Value.Symbol.Token)
				} else if fact.Value.Quantity != nil {
					number := fact.Value.Quantity.Number
					if ratio, ok := new(big.Rat).SetString(fmt.Sprintf("%se%d", number.Coefficient, number.Exponent10)); ok {
						value = ratio.RatString()
					}
				}
				if value != want || fact.Times.ReceivedAt.UnixNanoseconds != semreg.Int64(fmt.Sprint(origin.Add(record.monotonic).UnixNano())) ||
					fact.Times.ReceiptMonotonic.Nanoseconds != semreg.Uint64(fmt.Sprint(record.monotonic.Nanoseconds())) {
					t.Fatalf("%s %s = %q with receipt %+v, want %q at offset %s", instance, factID, value, fact.Times, want, record.monotonic)
				}
				digest := semreg.Digest(fmt.Sprintf("sha256:%x", sha256.Sum256(record.raw)))
				for _, evidence := range fact.Evidence {
					if evidence.Digest == digest {
						return
					}
				}
				t.Fatalf("%s %s lost exact raw record evidence: %+v", instance, factID, fact.Evidence)
			}
		}
	}
	t.Fatalf("%s did not publish %s (%d snapshots)\n%s", instance, factID, len(cut.Snapshots), greeHostDump(cut))
}

func TestRecordedInputConfirmsCloseAndPreservesCloseError(t *testing.T) {
	closeErr := errors.New("synthetic close error")
	for _, tc := range []struct {
		name string
		err  error
	}{{"confirmed", nil}, {"failed close", closeErr}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			t.Cleanup(cancel)
			source := newControlledRecording()
			source.closeErr = tc.err
			factory, err := driver.NewFactoryWithRecordedSource(time.Unix(100, 0), func(string) (int, func(context.Context) ([]byte, uint64, time.Duration, error), func() error, error) {
				return 13, source.receive, source.close, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			instance := planRecordedInstance(t, ctx, factory, json.RawMessage(`{"profile":"growatt-bms-can-v104","cache_age":1000000000}`))
			if err := instance.Start(ctx, nil); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { instance.Stop(ctx) })
			awaitRecording(t, ctx, source.waiting)
			for range 2 {
				report := instance.Stop(ctx)
				if report.Confirmed != (tc.err == nil) || !errors.Is(report.Err, tc.err) {
					t.Fatalf("close report %+v, want %v", report, tc.err)
				}
			}
			awaitRecording(t, ctx, source.canceled)
			if got := source.closes.Load(); got != 1 {
				t.Fatalf("close callback ran %d times", got)
			}
		})
	}
}

func TestRecordedInputRefusesMismatchedInterfaceIndex(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	source := newControlledRecording()
	factory, err := driver.NewFactoryWithRecordedSource(time.Unix(100, 0), func(string) (int, func(context.Context) ([]byte, uint64, time.Duration, error), func() error, error) {
		return 17, source.receive, source.close, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	instance := planRecordedInstance(t, ctx, factory, recordedPCSOptions(t, 19))
	if err := instance.Start(ctx, nil); err == nil || !strings.Contains(err.Error(), "receiver bound index 17, configured index 19") {
		t.Fatalf("start error = %v", err)
	}
	if report := instance.Stop(ctx); !report.Confirmed || source.closes.Load() != 1 || len(source.waiting) != 0 {
		t.Fatalf("refused input: stop %+v, closes %d, receives %d", report, source.closes.Load(), len(source.waiting))
	}
}

func planRecordedInstance(t *testing.T, ctx context.Context, factory *driver.Factory, options json.RawMessage) semdriver.Instance {
	t.Helper()
	plans, err := factory.Plan(semdriver.Config{
		Instance: "recording", Enabled: true, Transport: json.RawMessage(`{"interface":"can2"}`), Options: options,
	})
	if err != nil || len(plans) != 1 {
		t.Fatalf("plans %v: %v", plans, err)
	}
	instance, err := factory.Construct(ctx, plans[0])
	if err != nil {
		t.Fatal(err)
	}
	return instance
}
