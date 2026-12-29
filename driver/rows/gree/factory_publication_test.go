package gree_test

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus"
	"github.com/Project-Helianthus/helianthus-canbus/receiver"
	candriver "github.com/Project-Helianthus/helianthus-canbusreg/driver"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/replay"
	semhost "github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestFactoryPublishesCertifiedOperationForPositiveCapacity(t *testing.T) {
	const field = "thermal.status.heat_generator_operation"
	options := fmt.Sprintf(`{"profile":%q,"cache_age":30000000000,"units":[{"anchor":"module-a","unit":8},{"anchor":"module-b","unit":9}]}`, candriver.ProfileGree)
	positive := frame(4, 9, 0x31, 0x85, 1, 0)
	identity := frame(5, 9, 0x10, 4, 0x30, 0x60)
	site, batches := openFactory(t, options, []replay.Frame{
		frame(1, 8, 0x10, 4, 0x30, 0x60),
		frame(2, 8, 0x31, 0x85, 0, 0),
		frame(3, 9, 0x31, 0x85, 0),
		positive,
		identity,
	})
	var declarations int
	batch := waitForBatch(t, batches, field, func(batch semreg.PublicationBatch) {
		for _, source := range batch.SourceUpserts {
			declarations++
			want := replayWall(identity.Monotonic)
			if source.StartedAt != want || batch.ObservedAt != want {
				t.Fatalf("source start = %+v, batch observation = %+v, want %+v", source.StartedAt, batch.ObservedAt, want)
			}
		}
	})
	if declarations != 1 {
		t.Fatalf("source declarations = %d, want 1", declarations)
	}
	if len(batch.FactUpserts) != 1 {
		t.Fatalf("operation candidates = %+v, want only the positive module", batch.FactUpserts)
	}
	fact := batch.FactUpserts[0]
	const module = "can/gree-test/gree-equipment/module-b"
	if fact.Value == nil || fact.Value.Symbol == nil || fact.Value.Symbol.Token != field+".active" ||
		subject(fact, "heat_generator") != module || fact.Times.ReceiptMonotonic.Nanoseconds != "4000000" {
		t.Fatalf("module operation = %+v", fact)
	}
	wall := replayWall(positive.Monotonic)
	if fact.Times.ReceivedAt != wall || fact.Times.EvaluatedAt != wall {
		t.Fatalf("operation wall points = %+v, want %+v", fact.Times, wall)
	}
	assertProvenance(t, fact, semreg.OriginDeclared, positive,
		"Gree VRF module 31:85 above zero establishes module operation")
	if !slices.ContainsFunc(batch.ResourceUpserts, func(r semreg.Resource) bool {
		return r.ResourceID == module && r.Kind == "resource.heat_generator"
	}) {
		t.Fatal("operation subject missing from published resources")
	}
	t.Run("semantic cut", func(t *testing.T) {
		cut := captureCut(t, site)
		if len(cutFacts(cut, field)) != 1 || len(cutFacts(cut, "thermal.status.operation")) != 0 {
			t.Fatal("unexpected operation candidates in the semantic cut")
		}
	})
}

func TestFactoryFaultPairsAgeWithTheirEarlierObservation(t *testing.T) {
	const options = `{"profile":"gree-vrf-can","cache_age":2000000000,"units":[` +
		`{"anchor":"module","unit":8,"system":{"system":"main","basis":"commissioning","priority":1}}]}`
	for _, point := range []struct {
		field         semreg.DefinitionID
		overall, flag byte
	}{
		{"thermal.status.heat_generator_fault", 0x83, 0x8b},
		{"thermal.status.fault", 0x4a, 0x52},
	} {
		for flag, state := range []string{"clear", "present"} {
			t.Run(string(point.field)+"/"+state, func(t *testing.T) {
				site, batches := openFactory(t, options, []replay.Frame{
					frame(1, 8, 0x10, 4, 0x30, 0x60),
					frame(1000, 8, 0x1e, point.flag, byte(flag)),
					frame(2000, 8, 0x1e, point.overall, 0),
				})
				waitForBatch(t, batches, point.field)
				cut := captureCut(t, site)
				facts := cutFacts(cut, point.field)
				if len(facts) != 1 || facts[0].Value == nil || facts[0].Value.Symbol == nil || facts[0].Value.Symbol.Token != string(point.field)+"."+state {
					t.Fatalf("got %+v, want one %s fault state", facts, state)
				}
				fact := facts[0]
				if fact.Times.ReceiptMonotonic.Nanoseconds != "2000000000" || fact.FreshnessPolicy.FreshForNS != "1000000000" || fact.FreshnessPolicy.RetainForNS != "1000000001" {
					t.Fatalf("receipt %+v and freshness %+v must age from the flag without changing the overall bit's receipt", fact.Times, fact.FreshnessPolicy)
				}
			})
		}
	}
}

func TestFactoryUsesOnlyTheDeclaredZoneForEachHumidityPoint(t *testing.T) {
	const field = "thermal.measurement.humidity"
	const sensor = `,"humidity_sensor_zone":{"zone":"sensor-room","basis":"sensor-mount","priority":3}`
	const remote = `,"wired_remote_humidity_zone":{"zone":"remote-room","basis":"remote-mount","priority":4}`
	sensorFrame := frame(3, 32, 0x20, 9, 156)
	remoteFrame := frame(4, 32, 0x20, 0x18, 142)
	for _, tc := range []struct {
		name, associations string
		sensor, remote     bool
	}{
		{"generic air supply alone", "", false, false},
		{"sensor alone", sensor, true, false},
		{"wired remote alone", remote, false, true},
		{"both locations", sensor + remote, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			options := fmt.Sprintf(`{"profile":%q,"cache_age":30000000000,"units":[
				{"anchor":"unit-a","unit":32,"zones":[{"zone":"supply-room","basis":"supply","priority":1}]%s},
				{"anchor":"unit-b","unit":33}]}`, candriver.ProfileGree, tc.associations)
			site, batches := openFactory(t, options, []replay.Frame{
				frame(1, 32, 0x10, 4, 0x40, 0x60),
				frame(2, 33, 0x10, 4, 0x41, 0x60),
				sensorFrame, remoteFrame,
				frame(5, 33, 0x20, 9, 172),
				frame(6, 33, 0x20, 0x18, 181),
				frame(7, 32, 0x20, 0, 123),
			})
			var facts []semreg.FactCandidate
			waitForBatch(t, batches, "thermal.measurement.air_temperature", func(batch semreg.PublicationBatch) {
				for _, fact := range batch.FactUpserts {
					if fact.Key.FactID == field {
						facts = append(facts, fact)
					}
				}
			})
			var want int
			if tc.sensor {
				want++
				assertHumidity(t, facts, "sensor-room", "56", "sensor-mount", sensorFrame)
			}
			if tc.remote {
				want++
				assertHumidity(t, facts, "remote-room", "42", "remote-mount", remoteFrame)
			}
			if len(facts) != want {
				t.Fatalf("published %d humidity candidates, want %d", len(facts), want)
			}
			t.Run("semantic cut", func(t *testing.T) {
				if got := len(cutFacts(captureCut(t, site), field)); got != want {
					t.Fatalf("semantic cut has %d humidity candidates, want %d", got, want)
				}
			})
		})
	}
}

func assertHumidity(t *testing.T, facts []semreg.FactCandidate, zone, coefficient, basis string, f replay.Frame) {
	t.Helper()
	for _, fact := range facts {
		if subject(fact, "zone") != "can/gree-test/thermal-system/"+zone {
			continue
		}
		want := semreg.Quantity{Number: semreg.Decimal{Coefficient: coefficient, Exponent10: -2}, Unit: "unit.ratio"}
		if fact.Value == nil || fact.Value.Quantity == nil || *fact.Value.Quantity != want {
			t.Fatalf("humidity in %s = %+v, want %+v", zone, fact.Value, want)
		}
		origin, certificate := semreg.OriginNativeObservation, ""
		if zone == "remote-room" {
			origin = semreg.OriginDeclared
			certificate = "Gree VRF wired remote 20:18 measures the zone where the installer declares it located"
		}
		assertProvenance(t, fact, origin, f, certificate)
		association := fmt.Sprintf("unit-a|32|20:%02x|%s|%s", f.Data[0], zone, basis)
		assertEvidence(t, fact, "evidence.configuration.gree_humidity_zone", []byte(association))
		return
	}
	t.Fatalf("humidity for %s not found", zone)
}

func assertProvenance(t *testing.T, fact semreg.FactCandidate, origin semreg.OriginKind, f replay.Frame, certificate string) {
	t.Helper()
	assertion := semreg.AssertionObserved
	if origin == semreg.OriginDeclared {
		assertion = semreg.AssertionInferred
		assertEvidence(t, fact, semreg.EvidenceKindCertification, []byte(certificate))
		if fact.BindingID != nil || fact.Derivation != nil {
			t.Fatalf("declared candidate carries an unrelated source path or derivation: %+v", fact)
		}
	}
	if fact.Origin.Kind != origin || fact.Quality.Assertion != assertion {
		t.Fatalf("candidate origin and assertion = %s/%s, want %s/%s", fact.Origin.Kind, fact.Quality.Assertion, origin, assertion)
	}
	raw := make([]byte, canbus.SocketCANRecordSize)
	binary.NativeEndian.PutUint32(raw[:4], f.ID|0x80000000)
	raw[4] = byte(len(f.Data))
	copy(raw[8:], f.Data)
	assertEvidence(t, fact, "evidence.can.frame", raw)
}

func assertEvidence(t *testing.T, fact semreg.FactCandidate, kind semreg.DefinitionID, data []byte) {
	t.Helper()
	digest := semreg.Digest(fmt.Sprintf("sha256:%x", sha256.Sum256(data)))
	match := func(ref semreg.EvidenceRef) bool { return ref.Kind == kind && ref.Digest == digest }
	if !slices.ContainsFunc(fact.Origin.Evidence, match) || !slices.ContainsFunc(fact.Evidence, match) {
		t.Fatalf("candidate lacks %s evidence %s: %+v", kind, digest, fact.Origin)
	}
}

func subject(fact semreg.FactCandidate, role string) string {
	for _, dim := range fact.Key.Dimensions {
		if dim.ID == semreg.DefinitionID("thermal.dimension."+role) && dim.Value.Text != nil {
			return *dim.Value.Text
		}
	}
	return ""
}

func frame(ms int, unit, typ uint32, data ...byte) replay.Frame {
	return replay.Frame{ID: 0x1effc000 | unit<<7 | typ, Extended: true, Data: data, Monotonic: time.Duration(ms) * time.Millisecond}
}

func replayWall(offset time.Duration) semreg.TimePoint {
	reference := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	receipt := reference.Add(offset - receiver.MonotonicAt(reference))
	return semreg.TimePoint{
		UnixNanoseconds: semreg.Int64(strconv.FormatInt(receipt.UnixNano(), 10)),
		ClockID:         "clock.utc", UncertaintyNS: "0",
	}
}

func cutFacts(cut semdriver.SemanticCut, id semreg.DefinitionID) []semreg.FactCandidate {
	var out []semreg.FactCandidate
	for _, snap := range cut.Snapshots {
		for _, env := range snap.Facts {
			if env.Key.FactID == id {
				out = append(out, env.Candidates...)
			}
		}
	}
	return out
}

func captureCut(t *testing.T, site *semhost.Site) (cut semdriver.SemanticCut) {
	t.Helper()
	defer func() {
		if err := recover(); err != nil {
			t.Fatalf("semantic cut panicked: %v", err)
		}
	}()
	cut, err := site.Tree().SemanticInput(semdriver.Filter{}).Capture(context.Background(), semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	return cut
}

func waitForBatch(t *testing.T, batches <-chan semreg.PublicationBatch, marker semreg.DefinitionID, observe ...func(semreg.PublicationBatch)) semreg.PublicationBatch {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case batch := <-batches:
			for _, callback := range observe {
				callback(batch)
			}
			for _, fact := range batch.FactUpserts {
				if fact.Key.FactID == marker {
					return batch
				}
			}
		case <-deadline:
			t.Fatalf("factory did not commit %s", marker)
		}
	}
}

func openFactory(t *testing.T, options string, frames []replay.Frame) (*semhost.Site, <-chan semreg.PublicationBatch) {
	t.Helper()
	f, err := candriver.NewFactoryWithSource(func(name string) (receiver.Receiver, error) {
		return replay.Open(replay.Script{Name: name, Interface: name, Index: 1, Frames: frames})
	})
	if err != nil {
		t.Fatal(err)
	}
	batches := make(chan semreg.PublicationBatch, len(frames))
	calendar := "UTC"
	site, err := semhost.Open(context.Background(), semhost.Config{
		InstallationKey: "installation.synthetic", BridgeID: "bridge.synthetic",
		StateDir: t.TempDir(), Calendar: &calendar,
		Instances: []semhost.InstanceConfig{{
			Kind: candriver.Kind, Instance: "gree-test", Enabled: true,
			Transport: json.RawMessage(`{"interface":"synthetic"}`), Options: json.RawMessage(options),
		}},
	}, recordingFactory{Factory: f, batches: batches})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = site.Close(context.Background()) })
	if err := site.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := site.WaitInitial(context.Background()); err != nil {
		t.Fatal(err)
	}
	return site, batches
}

// The recorder forwards publication to the ordinary host and observes only
// successful commits, independently of the consumer read path.
type recordingFactory struct {
	semdriver.Factory
	batches chan<- semreg.PublicationBatch
}

func (f recordingFactory) Construct(ctx context.Context, plan semdriver.InstancePlan) (semdriver.Instance, error) {
	inst, err := f.Factory.Construct(ctx, plan)
	if err != nil {
		return nil, err
	}
	return recordingInstance{Instance: inst, batches: f.batches}, nil
}

type recordingInstance struct {
	semdriver.Instance
	batches chan<- semreg.PublicationBatch
}

func (i recordingInstance) Start(ctx context.Context, session semdriver.Session) error {
	return i.Instance.Start(ctx, recordingSession{Session: session, batches: i.batches})
}

type recordingSession struct {
	semdriver.Session
	batches chan<- semreg.PublicationBatch
}

func (s recordingSession) Publisher() semdriver.Publisher {
	return recordingPublisher{Publisher: s.Session.Publisher(), batches: s.batches}
}

type recordingPublisher struct {
	semdriver.Publisher
	batches chan<- semreg.PublicationBatch
}

func (p recordingPublisher) Begin(ctx context.Context) (semdriver.PublicationTransaction, error) {
	tx, err := p.Publisher.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &recordingTx{PublicationTransaction: tx, batches: p.batches}, nil
}

type recordingTx struct {
	semdriver.PublicationTransaction
	batches chan<- semreg.PublicationBatch
	batch   semreg.PublicationBatch
}

func (tx *recordingTx) Stage(batch semreg.PublicationBatch) error {
	tx.batch = batch
	return tx.PublicationTransaction.Stage(batch)
}

func (tx *recordingTx) Commit(ctx context.Context) error {
	if err := tx.PublicationTransaction.Commit(ctx); err != nil {
		return err
	}
	if len(tx.batch.FactUpserts) > 0 || len(tx.batch.SourceUpserts) > 0 {
		tx.batches <- tx.batch
	}
	return nil
}
