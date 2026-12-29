package driver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus"
	"github.com/Project-Helianthus/helianthus-canbus/receiver"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/replay"
	semhost "github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	semruntime "github.com/Project-Helianthus/helianthus-semreg/semreg/runtime"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	thermal "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/thermal"
)

const v104PayloadProfile = `{"profile":"growatt-bms-can-v104","cache_age":1}`

// recordingPublisher stores the batches a feed commits. beginErr, stageErr and
// commitErr refuse that step and record nothing.
type recordingPublisher struct {
	mu        sync.Mutex
	batches   []semreg.PublicationBatch
	sources   []semdriver.Source
	samples   []semdriver.Sample
	beginErr  error
	stageErr  error
	commitErr error
}

func (p *recordingPublisher) Begin(context.Context) (semdriver.PublicationTransaction, error) {
	p.mu.Lock()
	err := p.beginErr
	p.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return &recordingTx{pub: p}, nil
}

func (p *recordingPublisher) snapshot() []semreg.PublicationBatch {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]semreg.PublicationBatch(nil), p.batches...)
}

type recordingTx struct {
	pub     *recordingPublisher
	batch   semreg.PublicationBatch
	sources []semdriver.Source
	samples []semdriver.Sample
	links   []semdriver.LinkClaim
}

func (t *recordingTx) OperatorLinks([]semreg.NativeBinding) []semreg.IdentityLink { return nil }
func (t *recordingTx) AdmitManufacturerSerial(semdriver.ManufacturerSerialClaim) error {
	return nil
}
func (t *recordingTx) DeclareSource(s semdriver.Source) error {
	t.sources = append(t.sources, s)
	return nil
}
func (t *recordingTx) DeclareSettingRoute(semdriver.SettingRoute) error { return nil }
func (t *recordingTx) StageSample(s semdriver.Sample) error {
	t.samples = append(t.samples, s)
	return nil
}

func (t *recordingTx) StageLink(l semdriver.LinkClaim) error {
	t.links = append(t.links, l)
	return nil
}

func (t *recordingTx) Abort(context.Context) error { return nil }

func (t *recordingTx) Stage(batch semreg.PublicationBatch) error {
	t.pub.mu.Lock()
	err := t.pub.stageErr
	t.pub.mu.Unlock()
	if err != nil {
		return err
	}
	t.batch = batch
	return nil
}

func (t *recordingTx) Commit(context.Context) error {
	t.pub.mu.Lock()
	defer t.pub.mu.Unlock()
	if t.pub.commitErr != nil {
		return t.pub.commitErr
	}
	t.pub.batches = append(t.pub.batches, t.batch)
	t.pub.sources = append(t.pub.sources, t.sources...)
	t.pub.samples = append(t.pub.samples, t.samples...)
	return nil
}

type feedSession struct{ pub semdriver.Publisher }

func (s feedSession) Native() semdriver.NativeRegistry             { return nil }
func (s feedSession) SemanticInput() semdriver.SemanticInput       { return nil }
func (s feedSession) ScopedOperations() semdriver.ScopedOperations { return nil }
func (s feedSession) Calendar() semdriver.Calendar                 { return nil }
func (s feedSession) Publisher() semdriver.Publisher               { return s.pub }
func (s feedSession) Prepare(mutate func(*semreg.PublicationBatch)) (semreg.PublicationBatch, error) {
	var batch semreg.PublicationBatch
	mutate(&batch)
	return batch, nil
}
func (s feedSession) RegisterExecutor(semdriver.SettingRoute, semdriver.Executor) (func(), error) {
	return func() {}, nil
}

func newQualityInputs(t *testing.T, interfaces int) (qualitySite, *Factory) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), qualityLimit)
	t.Cleanup(cancel)
	opened := map[string]chan *qualityInput{}
	for n := range interfaces {
		opened[fmt.Sprintf("can%d", n)] = make(chan *qualityInput, 2)
	}
	factory, err := NewFactoryWithSource(func(name string) (receiver.Receiver, error) {
		inputs, ok := opened[name]
		if !ok {
			return nil, errors.New("unexpected interface")
		}
		var index int
		if _, err := fmt.Sscanf(name, "can%d", &index); err != nil {
			return nil, err
		}
		identity, err := canbus.NewInterfaceIdentity(name, index+1)
		if err != nil {
			return nil, err
		}
		input := &qualityInput{identity: identity, records: make(chan receiver.Record), waiting: make(chan struct{})}
		inputs <- input
		return input, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	clock := &freshnessClock{steadyClock: steadyClock{at: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)}}
	factory.receiveOrigin = clock.at
	clock.elapsed.Store(int64(time.Second))
	return qualitySite{ctx: ctx, clock: clock, opened: opened}, factory
}

func openQualitySite(t *testing.T, instances ...semhost.InstanceConfig) qualitySite {
	t.Helper()
	site, factory := newQualityInputs(t, len(instances))
	site.Site, _ = openConfiguredHostWithClock(t, site.clock, factory, instances)
	site.semantic = site.Tree().SemanticInput(semdriver.Filter{})
	return site
}

// openQualityReplay runs the frame-order matrices against SemReg's in-memory
// publication service. The hosted tests separately exercise durable lifecycle.
func openQualityReplay(t *testing.T, options string) qualitySite {
	t.Helper()
	site, factory := newQualityInputs(t, 1)
	const key = "one"
	plans, err := factory.Plan(config(key, `{"interface":"can0"}`, options))
	if err != nil || len(plans) != 1 {
		t.Fatalf("replay plan: %v, got %d plans, want one", err, len(plans))
	}
	inst, err := factory.Construct(site.ctx, plans[0])
	if err != nil {
		t.Fatal(err)
	}
	service, err := semruntime.NewCutService(semruntime.Options{
		Incarnation: "incarnation.replay", Clock: site.clock,
		EvaluateMonotonic: semreg.MonotonicPoint{ClockEpochID: "clock-epoch.replay", Nanoseconds: "1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	publication, err := service.OpenSession(semruntime.SessionSpec{
		Driver: Kind, Instance: key, Asset: "asset.one", Source: "source.one", Epoch: "epoch.one", Generation: "1",
		Validators: []semreg.PackValidator{thermal.New()}, Graph: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	session := qualityReplaySession{nativeSession: nativeSession{reg: &memRegistry{}}, Session: publication}
	if err := inst.Start(site.ctx, session); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if report := inst.Stop(context.Background()); !report.Confirmed || report.Err != nil {
			t.Errorf("close replay: %+v", report)
		}
	})
	site.semantic = publication.Input()
	return site
}

type qualityReplaySession struct {
	nativeSession
	*semruntime.Session
}

func (s qualityReplaySession) Prepare(mutate func(*semreg.PublicationBatch)) (semreg.PublicationBatch, error) {
	return s.Session.Prepare(mutate)
}

func (s qualityReplaySession) Publisher() semdriver.Publisher { return s }

func (s qualityReplaySession) Begin(ctx context.Context) (semdriver.PublicationTransaction, error) {
	tx, err := s.Session.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return qualityReplayTransaction{PublicationTransaction: tx, session: s.Session}, nil
}

type qualityReplayTransaction struct {
	semdriver.PublicationTransaction
	session *semruntime.Session
}

func (t qualityReplayTransaction) Stage(batch semreg.PublicationBatch) error {
	// This session uses the driver's own identifiers. SemReg still supplies the
	// transaction sequence and expected revision of the committed graph.
	staged, err := t.session.Prepare(func(base *semreg.PublicationBatch) {
		batch.BatchID, batch.Sequence, batch.ExpectedSemanticRevision = base.BatchID, base.Sequence, base.ExpectedSemanticRevision
		*base = batch
	})
	if err != nil {
		return err
	}
	return t.PublicationTransaction.Stage(staged)
}

func TestGreeReplayCommitsOnItsInMemoryPublication(t *testing.T) {
	const key = "can/one/thermal-system/room thermal.measurement.air_temperature"
	site := openQualityReplay(t, qualityGree)
	input := site.input(t, "can0")
	site.feed(t, input, greeClass(32, 0x40, 0x60), extReplayFrame(greeDataID(32, 0x20), 0, 123))
	graph := site.graph(t)
	requireEligible(t, graph, key)
	if got := graph[key].member.AssetID; got != "asset.one" {
		t.Fatalf("replay publication asset = %q, want asset.one", got)
	}
}

func openGreeOrder(t *testing.T, options string, known int) qualitySite {
	t.Helper()
	// Each scenario also runs with the class known from the start on a real host.
	if known == 0 {
		return openQualitySite(t, hostInstance("one", "can0", options))
	}
	return openQualityReplay(t, options)
}

func startFeed(t *testing.T, key, iface string, index int, options string, pub *recordingPublisher) (*instance, *fakeReceiver) {
	t.Helper()
	r := newFakeReceiver(t, iface, index)
	f := factoryWith(r, nil)
	plans, err := f.Plan(config(key, `{"interface":"`+iface+`"}`, options))
	if err != nil || len(plans) != 1 {
		t.Fatalf("plan: %v %v", plans, err)
	}
	built, err := f.Construct(context.Background(), plans[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := built.Start(context.Background(), feedSession{pub: pub}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { built.Stop(context.Background()) })
	return built.(*instance), r
}

func waitBatches(t *testing.T, pub *recordingPublisher, n int) []semreg.PublicationBatch {
	t.Helper()
	waitFor(t, "batches", func() bool { return len(pub.snapshot()) >= n })
	got := pub.snapshot()
	if len(got) != n {
		t.Fatalf("batches = %d, want %d", len(got), n)
	}
	return got
}

func factByID(facts []semreg.FactCandidate, id string) *semreg.FactCandidate {
	for i := range facts {
		if string(facts[i].Key.FactID) == id {
			return &facts[i]
		}
	}
	return nil
}

func decimalRat(t *testing.T, number semreg.Decimal) *big.Rat {
	t.Helper()
	got, ok := new(big.Rat).SetString(number.Coefficient + "e" + strconv.FormatInt(int64(number.Exponent10), 10))
	if !ok {
		t.Fatalf("decimal %q exponent %d", number.Coefficient, number.Exponent10)
	}
	return got
}

func assertQuantity(t *testing.T, facts []semreg.FactCandidate, id, unit, value string) {
	t.Helper()
	fact := factByID(facts, id)
	if fact == nil || fact.Value == nil || fact.Value.Quantity == nil {
		t.Fatalf("%s missing: %+v", id, fact)
	}
	want, ok := new(big.Rat).SetString(value)
	if !ok {
		t.Fatal(value)
	}
	if string(fact.Value.Quantity.Unit) != unit || decimalRat(t, fact.Value.Quantity.Number).Cmp(want) != 0 {
		t.Fatalf("%s = %s %s, want %s %s", id, fact.Value.Quantity.Number.Coefficient, fact.Value.Quantity.Unit, value, unit)
	}
	if fact.Value.Kind != semreg.ValueQuantity || fact.Value.Boolean != nil || fact.Value.Text != nil || fact.Value.Symbol != nil || fact.Value.Time != nil {
		t.Fatalf("%s value is not a bare quantity: %+v", id, fact.Value)
	}
}

func assertNoAccuracy(t *testing.T, facts []semreg.FactCandidate) {
	t.Helper()
	raw, err := json.Marshal(facts)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("accuracy")) {
		t.Fatalf("staged facts carry accuracy: %s", raw)
	}
}

func subjectText(t *testing.T, fact semreg.FactCandidate) string {
	t.Helper()
	if len(fact.Key.Dimensions) != 1 || fact.Key.Dimensions[0].Value.Text == nil {
		t.Fatalf("dimension: %+v", fact.Key.Dimensions)
	}
	if string(fact.Key.Dimensions[0].ID) != "storage.dimension.pack" {
		t.Fatalf("dimension id %s", fact.Key.Dimensions[0].ID)
	}
	return *fact.Key.Dimensions[0].Value.Text
}

func TestReceivedFrameStagesBoundRowUnits(t *testing.T) {
	pub := &recordingPublisher{}
	_, r := startFeed(t, "a", "can0", 3, v104PayloadProfile, pub)
	r.push(1, 0x313, false, 0, 1, 0, 2, 0, 0, 50, 90)
	batch := waitBatches(t, pub, 1)[0]
	if err := batch.Validate(); err != nil {
		t.Fatal(err)
	}
	assertQuantity(t, batch.FactUpserts, "storage.state.soc", "unit.ratio", "0.5")
	assertQuantity(t, batch.FactUpserts, "storage.pack.voltage", "unit.volt", "0.01")
	assertQuantity(t, batch.FactUpserts, "storage.pack.current", "unit.ampere", "0.2")
	if factByID(batch.FactUpserts, "storage.state.soh") != nil {
		t.Fatal("SOH staged while its validity bit is clear")
	}
	assertQuantity(t, batch.FactUpserts, "storage.pack.power", "unit.watt", "0.002")
	if len(batch.FactUpserts) != 4 {
		t.Fatalf("facts = %d, want voltage, current, SOC and power", len(batch.FactUpserts))
	}
	assertNoAccuracy(t, batch.FactUpserts)
	for _, fact := range batch.FactUpserts {
		if fact.Quality.Freshness != semreg.FreshnessUnknown {
			t.Fatalf("freshness %s", fact.Quality.Freshness)
		}
		if subjectText(t, fact) != "can/a/battery" {
			t.Fatalf("subject %s", subjectText(t, fact))
		}
	}
	record := evidenceOf(t, r, 1, 0x313, false, []byte{0, 1, 0, 2, 0, 0, 50, 90}).RawRecord
	sum := sha256.Sum256(record[:])
	got := batch.FactUpserts[0].Evidence[0].Digest
	if got != semreg.Digest("sha256:"+hex.EncodeToString(sum[:])) {
		t.Fatalf("evidence digest %s", got)
	}
	power := factByID(batch.FactUpserts, "storage.pack.power")
	if power.Origin.Kind != semreg.OriginDerived || power.Quality.Assertion != semreg.AssertionInferred ||
		power.Derivation == nil || len(power.Derivation.Inputs) != 2 || len(power.Derivation.Evidence) != 1 ||
		power.Derivation.Evidence[0].Digest != got || len(power.Evidence) != 1 || power.Evidence[0].Digest != got {
		t.Fatalf("power provenance %+v", power)
	}
	for n, id := range []string{"storage.pack.current", "storage.pack.voltage"} {
		input := power.Derivation.Inputs[n]
		operand := factByID(batch.FactUpserts, id)
		wantPath := semreg.SourcePathRef{
			BindingID: *operand.BindingID, SourceID: *operand.Origin.SourceID,
			SourceEpochID: *operand.SourceEpochID, DriverGeneration: *operand.DriverGeneration,
		}
		if input.CandidateID != operand.CandidateID || input.CandidateRevision != operand.Revision ||
			len(input.SourcePaths) != 1 || input.SourcePaths[0] != wantPath ||
			power.Times.ReceiptMonotonic != operand.Times.ReceiptMonotonic || power.Times.ReceivedAt != operand.Times.ReceivedAt {
			t.Fatalf("power input %+v does not identify %s", input, id)
		}
	}
}

func TestLinkFeedPublishesFineSOCOverTheWholeEstimate(t *testing.T) {
	raw, err := marshalProject(Options{Profile: ProfileLINK, CacheAge: time.Second, Sources: twoSources()})
	if err != nil {
		t.Fatal(err)
	}
	scripts := map[string]replay.Script{
		"can0": scriptOf("can0", 1, replay.Frame{ID: 0x1807F402, Extended: true,
			Data: []byte{0, 0, 0, 0, 0xF5, 0x01, 45, 0}, Monotonic: time.Millisecond}),
		"can1": scriptOf("can1", 1, measurementFrame()),
	}
	instances := []semhost.InstanceConfig{
		hostInstance("module-soc", "can0", string(raw)),
		hostInstance("bank-soc", "can1", pcsOptions("1000000000", "["+openText(1)+"]")),
	}
	site, tracked, sources := openHost(t, time.Unix(0, 0), scripts, instances)
	waitReplay(t, sources["can0"], tracked.take("module-soc"))
	waitReplay(t, sources["can1"], tracked.take("bank-soc"))
	const modulePack = "can/module-soc/pack.02"
	capture := publishedLines(t, site)
	requirePublished(t, capture, modulePack, "storage.state.soc", "unit.ratio", "0.501")
	requirePublished(t, capture, "can/bank-soc/pack", "storage.state.soc", "unit.ratio", "0.5")
	service := hostRuntimeService(site)
	view, err := service.CaptureView(context.Background(), semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	var links int
	for _, source := range view.Sources {
		if source.For.Key.FactID != "storage.state.soc" {
			continue
		}
		if source.For.Subject.ID == modulePack {
			links++
			if source.Priority != 200 || source.PathKey != "growatt.bms.link.1807.b4" {
				t.Fatalf("LINK authority %+v", source)
			}
			state := service.Element(source.For, view)
			if state.Value == nil || state.Value.Quantity == nil ||
				decimalRat(t, state.Value.Quantity.Number).Cmp(big.NewRat(501, 1000)) != 0 {
				t.Fatalf("LINK authority sample %+v", state)
			}
		}
	}
	if links != 1 {
		t.Fatalf("LINK SOC sources = %d", links)
	}
}

func TestLinkPublicationRejectsTiedSourcesWithoutDroppingOtherFacts(t *testing.T) {
	raw, err := marshalProject(Options{Profile: ProfileLINK, CacheAge: time.Second, Sources: twoSources()})
	if err != nil {
		t.Fatal(err)
	}
	inst := plannedNamespace(t, "tied-soc", "can0", string(raw))
	r := newFakeReceiver(t, "can0", 1)
	evidence := evidenceOf(t, r, 1, 0x1807F402, true, []byte{0, 0, 0, 0, 0xF5, 0x01, 45, 0})
	pub := &recordingPublisher{}
	session := nativeSession{feedSession: feedSession{pub: pub}, reg: &memRegistry{}}
	evals, err := inst.boundEvaluations(evidence)
	if err != nil {
		t.Fatal(err)
	}
	direct, overlap := inst.projectPublication(session, orderedFacts(evals), evals)
	if len(direct) != 0 {
		t.Fatalf("LINK SOC bypassed source authority: %+v", direct)
	}
	if len(overlap) != 2 || overlap[0].From.PathKey == overlap[1].From.PathKey ||
		overlap[0].From.Priority == overlap[1].From.Priority {
		t.Fatalf("expected two ranked LINK sources: %+v", overlap)
	}
	overlap[1].From.Priority = overlap[0].From.Priority
	other := overlap[0]
	other.Candidate.CandidateID += ".other"
	other.Candidate.Key.FactID = "storage.state.soh"
	other.From.For.Key = other.Candidate.Key
	other.From.PathKey = "other.source"
	inst.stage(context.Background(), session, evidence, nil, nil, append(overlap, other))
	batches := pub.snapshot()
	if len(batches) != 1 || len(batches[0].FactUpserts) != 1 ||
		batches[0].FactUpserts[0].CandidateID != other.Candidate.CandidateID {
		t.Fatalf("tied SOC must leave the unrelated fact intact: %+v", batches)
	}
	if len(pub.sources) != 1 || pub.sources[0].PathKey != other.From.PathKey ||
		len(pub.samples) != 1 || pub.samples[0].Candidate.CandidateID != other.Candidate.CandidateID {
		t.Fatalf("transaction recorded sources %+v and samples %+v", pub.sources, pub.samples)
	}
}

func TestProjectAuthorityKeepsDistinctElementKeysSeparate(t *testing.T) {
	const (
		packID      = "can/module-soc/pack.02"
		storagePack = "helianthus.pack.storage"
		version     = "1.1.0"
		soc         = "storage.state.soc"
	)
	subject := semdriver.NodeRef{Bridge: "bridge.synthetic", ID: packID}
	// Text "true" and Boolean true must stay distinct if all other fields match.
	pack, peerPack, yes := "true", "can/module-soc/pack.03", true
	packValue := semreg.Value{Kind: semreg.ValueText, Text: &pack}
	dimensions := []semreg.Dimension{{ID: "storage.dimension.pack", Value: packValue}}
	tests := []struct {
		name       string
		subject    semdriver.NodeRef
		packID     semreg.DefinitionID
		version    semreg.SemanticVersion
		factID     semreg.DefinitionID
		dimensions []semreg.Dimension
	}{
		{"subject bridge", semdriver.NodeRef{Bridge: "bridge.other", ID: packID}, storagePack, version, soc, dimensions},
		{"subject resource", semdriver.NodeRef{Bridge: subject.Bridge, ID: "can/peer/pack.02"}, storagePack, version, soc, dimensions},
		{"pack definition", subject, "helianthus.pack.synthetic", version, soc, dimensions},
		{"pack version", subject, storagePack, "1.2.0", soc, dimensions},
		{"fact definition", subject, storagePack, version, "storage.state.soh", dimensions},
		{"dimension definition", subject, storagePack, version, soc, []semreg.Dimension{
			{ID: "storage.dimension.module", Value: packValue},
		}},
		{"dimension presence", subject, storagePack, version, soc, []semreg.Dimension{}},
		{"dimension value", subject, storagePack, version, soc, []semreg.Dimension{
			{ID: "storage.dimension.pack", Value: semreg.Value{Kind: semreg.ValueText, Text: &peerPack}},
		}},
		{"dimension kind", subject, storagePack, version, soc, []semreg.Dimension{
			{ID: "storage.dimension.pack", Value: semreg.Value{Kind: semreg.ValueBoolean, Boolean: &yes}},
		}},
	}
	base := semdriver.Element{
		Subject: subject,
		Key: semreg.FactKey{
			PackID: storagePack, PackVersion: version, FactID: soc, Dimensions: dimensions,
		},
	}
	first := semdriver.Sample{
		From:      semdriver.Source{For: base, PathKey: "fine", Priority: 200},
		Candidate: semreg.FactCandidate{CandidateID: "candidate.fine", Key: base.Key},
	}
	for _, tc := range tests {
		second := first
		second.From.For = semdriver.Element{
			Subject: tc.subject,
			Key: semreg.FactKey{
				PackID: tc.packID, PackVersion: tc.version, FactID: tc.factID, Dimensions: tc.dimensions,
			},
		}
		second.From.PathKey = "other"
		second.Candidate.CandidateID = "candidate.other"
		second.Candidate.Key = second.From.For.Key
		got := authoritativeProjectSamples([]semdriver.Sample{first, second})
		if len(got) != 2 || got[0].Candidate.CandidateID != first.Candidate.CandidateID ||
			got[1].Candidate.CandidateID != second.Candidate.CandidateID {
			t.Errorf("%s: two equal priorities on distinct elements must not contend: %+v", tc.name, got)
		}
	}
}

func TestV104HostPublishesSignedPowerAndWithholdsRejectedObservations(t *testing.T) {
	const key = "signed-power"
	good := replay.Frame{ID: 0x313, Data: []byte{0x14, 0x01, 0xFF, 0x9C, 0, 0, 50, 90}, Monotonic: time.Millisecond}
	bad := replay.Frame{ID: 0x313, Data: []byte{0x12, 0x34, 0, 0x7B, 0, 0, 101, 90}, Monotonic: 2 * time.Millisecond}
	scripts := map[string]replay.Script{"can0": scriptOf("can0", 1, good, bad)}
	site, tracked, sources := openHost(t, time.Unix(0, 0), scripts, []semhost.InstanceConfig{
		hostInstance(key, "can0", profileMeasurement),
	})
	waitReplay(t, sources["can0"], tracked.take(key))
	requirePublished(t, publishedLines(t, site), "can/"+key+"/battery", "storage.pack.power", "unit.watt", "-512.1")

	inst := plannedNamespace(t, "missing-voltage", "can0", v104PayloadProfile)
	r := newFakeReceiver(t, "can0", 1)
	rejectedVoltage := evidenceOf(t, r, 2, 0x313, false, []byte{0xFF, 0xFF, 0, 0x7B, 0, 0, 50, 90})
	publishFacts(t, inst, evidenceOf(t, r, 1, good.ID, false, good.Data))
	facts := publishFacts(t, inst, rejectedVoltage)
	assertQuantity(t, facts, "storage.pack.current", "unit.ampere", "12.3")
	if factByID(facts, "storage.pack.power") != nil || factByID(facts, "storage.pack.voltage") != nil {
		t.Fatal("a refused voltage supplied an operand")
	}
}

func TestV104StatusUsesOnlyAdmittedFrameDispositions(t *testing.T) {
	tests := []struct {
		name string
		id   uint32
		data []byte
		want map[semreg.DefinitionID]string
	}{
		{"soft start", 0x311, []byte{2, 58, 0, 123, 1, 89, 0xDF, 0xFC}, nil},
		{"standby", 0x311, []byte{2, 58, 0, 123, 1, 89, 0xDF, 0xFD}, map[semreg.DefinitionID]string{"storage.status.operating": "standby"}},
		{"charging", 0x311, []byte{0, 0, 0, 0, 0, 0, 0, 2}, map[semreg.DefinitionID]string{"storage.status.operating": "active"}},
		{"discharging", 0x311, []byte{0, 0, 0, 0, 0, 0, 0, 3}, map[semreg.DefinitionID]string{"storage.status.operating": "active"}},
		{"protection only", 0x312, []byte{0, 4, 0x21, 8, 1, 0, 0, 16}, map[semreg.DefinitionID]string{"storage.status.protection": "active", "storage.status.warning": "clear"}},
		{"warning only", 0x312, []byte{0, 3, 0x21, 1, 1, 0, 0, 16}, map[semreg.DefinitionID]string{"storage.status.protection": "clear", "storage.status.warning": "present"}},
		{"first byte of both groups", 0x312, []byte{0x80, 3, 0x23, 8, 1, 0, 0, 16}, map[semreg.DefinitionID]string{"storage.status.protection": "active", "storage.status.warning": "present"}},
		{"reserved bits only", 0x312, []byte{0, 3, 0x21, 8, 1, 0, 0, 16}, map[semreg.DefinitionID]string{"storage.status.protection": "clear", "storage.status.warning": "clear"}},
		{"rejected pack count", 0x312, []byte{0, 0, 0, 0, 0, 0, 0, 16}, nil},
		{"rejected cell count", 0x312, []byte{0, 0, 0, 0, 1, 0, 0, 255}, nil},
	}
	inst := plannedNamespace(t, "status", "can0", v104PayloadProfile)
	r := newFakeReceiver(t, "can0", 1)
	for n, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			evidence := evidenceOf(t, r, uint64(n+1), tc.id, false, tc.data)
			facts := publishFacts(t, inst, evidence)
			lists := 0
			if tc.id == 0x312 && tc.want != nil {
				lists = 2
			}
			// A 0x311 frame also gives its two current limits and, outside
			// standby, the charge direction of its operating state.
			other := 0
			if tc.id == 0x311 {
				other = 2
				if tc.data[7]&3 != 1 {
					other = 3
				}
			}
			if len(facts) != len(tc.want)+lists+other {
				t.Fatalf("published %d facts, want %d", len(facts), len(tc.want)+lists+other)
			}
			for _, fact := range facts {
				id := fact.Key.FactID
				switch id {
				case "storage.status.faults", "storage.status.charge_faults",
					"storage.status.charge_direction", "storage.limit.charge_current", "storage.limit.discharge_current":
					continue
				}
				token, ok := tc.want[id]
				if !ok || fact.Value == nil || fact.Value.Symbol == nil ||
					*fact.Value.Symbol != (semreg.Symbol{Namespace: id, Token: string(id) + "." + token, Known: true}) {
					t.Fatalf("%s symbol %+v", id, fact.Value)
				}
				if fact.Times.ReceiptMonotonic.Nanoseconds != semreg.Uint64(strconv.FormatInt(evidence.Monotonic.Nanoseconds(), 10)) ||
					fact.Times.SourceAt != nil || fact.Times.PhenomenonAt != nil ||
					len(fact.Evidence) != 1 || fact.Evidence[0] != frameEvidence(evidence.RawRecord[:]) {
					t.Fatalf("%s observation time or evidence: %+v", id, fact)
				}
			}
		})
	}
}

func TestRefusedAndMalformedFramesStageNothing(t *testing.T) {
	t.Run("state of charge above the row gate", func(t *testing.T) {
		pub := &recordingPublisher{}
		inst, r := startFeed(t, "a", "can0", 3, v104PayloadProfile, pub)
		r.push(1, 0x313, false, 0, 1, 0, 2, 0, 0, 101, 90)
		r.push(2, 0x313, false, 0, 1, 0, 2, 0, 0, 50, 90)
		batch := waitBatches(t, pub, 1)[0]
		assertQuantity(t, batch.FactUpserts, "storage.state.soc", "unit.ratio", "0.5")
		waitFor(t, "both frames", func() bool { n, _, _ := inst.counts(); return n == 2 })
	})
	t.Run("malformed record", func(t *testing.T) {
		pub := &recordingPublisher{}
		inst, r := startFeed(t, "a", "can0", 3, v104PayloadProfile, pub)
		r.records <- receiver.Record{Interface: r.identity, Raw: []byte{1, 2, 3}, Sequence: 1}
		r.push(2, 0x313, false, 0, 1, 0, 2, 0, 0, 50, 90)
		waitBatches(t, pub, 1)
		waitFor(t, "valid frame", func() bool {
			n, skipped, _ := inst.counts()
			return n == 1 && skipped == 1
		})
		if len(pub.snapshot()) != 1 {
			t.Fatalf("batches = %d", len(pub.snapshot()))
		}
	})
}

func TestCommonProjectionStagesOnlyASelectedScope(t *testing.T) {
	payload := []byte{0, 1, 0, 2, 0, 0, 50, 90}
	const selectionPrefix = `{"profile":"growatt-bms-can-common","selection":{"scope":"`
	const selectionSuffix = `","flavor":"pcs-standard","project_code":"QAAA","release":"0006","direction":"bms-to-pcs","bank":"ordinary","endpoint":"coordinator","epoch":1}}`
	t.Run("unknown scope", func(t *testing.T) {
		pub := &recordingPublisher{}
		inst, r := startFeed(t, "a", "can0", 3, `{"profile":"growatt-bms-can-common"}`, pub)
		r.push(1, 0x313, false, payload...)
		waitFor(t, "frame", func() bool { n, _, _ := inst.counts(); return n == 1 })
		time.Sleep(20 * time.Millisecond)
		if len(pub.snapshot()) != 0 {
			t.Fatal("unknown scope staged a candidate")
		}
	})
	for _, scope := range []string{"local", "aggregate"} {
		t.Run(scope, func(t *testing.T) {
			pub := &recordingPublisher{}
			_, r := startFeed(t, "a", "can0", 3, selectionPrefix+scope+selectionSuffix, pub)
			r.push(1, 0x313, false, payload...)
			batch := waitBatches(t, pub, 1)[0]
			assertQuantity(t, batch.FactUpserts, "storage.state.soc", "unit.ratio", "0.5")
			assertQuantity(t, batch.FactUpserts, "storage.pack.voltage", "unit.volt", "0.01")
			assertQuantity(t, batch.FactUpserts, "storage.pack.current", "unit.ampere", "0.2")
			assertNoAccuracy(t, batch.FactUpserts)
		})
	}
	t.Run("short frame", func(t *testing.T) {
		pub := &recordingPublisher{}
		inst, r := startFeed(t, "a", "can0", 3, selectionPrefix+"local"+selectionSuffix, pub)
		r.push(1, 0x311, false, 1, 2, 3)
		waitFor(t, "frame", func() bool { _, _, latest := inst.counts(); return latest != nil })
		time.Sleep(20 * time.Millisecond)
		if len(pub.snapshot()) != 0 {
			t.Fatal("short frame staged a candidate")
		}
	})
}

func TestV108PublishesSOHTheV104GateWithholds(t *testing.T) {
	pub := &recordingPublisher{}
	_, r := startFeed(t, "a", "can0", 3, `{"profile":"growatt-bms-can-v108"}`, pub)
	r.push(1, 0x313, false, 0, 1, 0, 2, 0, 0, 50, 90)
	batch := waitBatches(t, pub, 1)[0]
	assertQuantity(t, batch.FactUpserts, "storage.state.soh", "unit.ratio", "0.9")
	assertQuantity(t, batch.FactUpserts, "storage.state.soc", "unit.ratio", "0.5")
	assertNoAccuracy(t, batch.FactUpserts)
}

func TestStagedFreshnessStaysUnknown(t *testing.T) {
	pub := &recordingPublisher{}
	_, r := startFeed(t, "a", "can0", 3, v104PayloadProfile, pub)
	r.push(1, 0x313, false, 0, 1, 0, 2, 0, 0, 50, 90)
	r.push(5000, 0x313, false, 0, 1, 0, 2, 0, 0, 40, 90)
	batches := waitBatches(t, pub, 2)
	for i, batch := range batches {
		fact := factByID(batch.FactUpserts, "storage.state.soc")
		if fact == nil {
			t.Fatalf("batch %d has no state of charge", i)
		}
		if fact.Quality.Freshness != semreg.FreshnessUnknown || fact.FreshnessPolicy.FreshForNS != "1" || fact.FreshnessPolicy.RetainForNS != "2" {
			t.Fatalf("batch %d freshness %+v policy %+v", i, fact.Quality.Freshness, fact.FreshnessPolicy)
		}
	}
	if batches[0].FactUpserts[0].Times.ReceiptMonotonic == batches[1].FactUpserts[0].Times.ReceiptMonotonic {
		t.Fatal("monotonic receipt did not follow the transport record")
	}
	assertQuantity(t, batches[1].FactUpserts, "storage.state.soc", "unit.ratio", "0.4")
}

func TestPackSubjectFollowsTheInstanceKey(t *testing.T) {
	// Subject text is can/<instance>/battery. Each comparison catches one
	// production mutation:
	//   - instance key replaced by the interface name, a counter or the other instance
	//   - kind replaced by pack, module or cell
	//   - an anchor, slot or sequence appended
	// CandidateID, BindingID, SourceID, SourceEpochID and OriginID each include
	// the instance and stay put when only the transport sequence changes. Folding
	// those identifiers together, or putting the sequence into the candidate
	// identity, fails the comparison of the two frames on the left instance.
	leftPub, rightPub := &recordingPublisher{}, &recordingPublisher{}
	leftRx, rightRx := newFakeReceiver(t, "can0", 3), newFakeReceiver(t, "can1", 4)
	f := NewFactory()
	f.open = func(name string) (receiver.Receiver, error) {
		if name == "can1" {
			return rightRx, nil
		}
		return leftRx, nil
	}
	start := func(key, iface string, pub *recordingPublisher) {
		t.Helper()
		plans, err := f.Plan(config(key, `{"interface":"`+iface+`"}`, v104PayloadProfile))
		if err != nil || len(plans) != 1 {
			t.Fatalf("plan %s: %v %v", key, plans, err)
		}
		built, err := f.Construct(context.Background(), plans[0])
		if err != nil {
			t.Fatal(err)
		}
		if err := built.Start(context.Background(), feedSession{pub: pub}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { built.Stop(context.Background()) })
	}
	start("left", "can0", leftPub)
	start("right", "can1", rightPub)
	leftRx.push(1, 0x313, false, 0, 1, 0, 2, 0, 0, 50, 90)
	rightRx.push(1, 0x313, false, 0, 1, 0, 2, 0, 0, 50, 90)
	leftRx.push(2, 0x313, false, 0, 1, 0, 2, 0, 0, 50, 90)
	left := waitBatches(t, leftPub, 2)
	right := waitBatches(t, rightPub, 1)
	leftFact := factByID(left[0].FactUpserts, "storage.state.soc")
	again := factByID(left[1].FactUpserts, "storage.state.soc")
	rightFact := factByID(right[0].FactUpserts, "storage.state.soc")
	if leftFact == nil || again == nil || rightFact == nil {
		t.Fatal("missing state of charge")
	}
	if subjectText(t, *leftFact) != "can/left/battery" || subjectText(t, *rightFact) != "can/right/battery" {
		t.Fatalf("subjects %s %s", subjectText(t, *leftFact), subjectText(t, *rightFact))
	}
	if leftFact.CandidateID != again.CandidateID || *leftFact.BindingID != *again.BindingID || *leftFact.SourceEpochID != *again.SourceEpochID || leftFact.Origin.OriginID != again.Origin.OriginID || *leftFact.Origin.SourceID != *again.Origin.SourceID {
		t.Fatal("identity changed when only the sequence changed")
	}
	if leftFact.Revision == again.Revision {
		t.Fatal("revision did not follow the transport sequence")
	}
	if leftFact.CandidateID == rightFact.CandidateID || *leftFact.BindingID == *rightFact.BindingID {
		t.Fatal("two instances share an identity")
	}
	ids := []string{string(leftFact.CandidateID), string(*leftFact.BindingID), string(*leftFact.Origin.SourceID), string(*leftFact.SourceEpochID), string(leftFact.Origin.OriginID)}
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] || !bytes.Contains([]byte(id), []byte("left")) {
			t.Fatalf("identifier %q", id)
		}
		seen[id] = true
	}
}

func TestFencedNilAndRefusedPublisherStageNothing(t *testing.T) {
	t.Run("nil session", func(t *testing.T) {
		r := newFakeReceiver(t, "can0", 3)
		inst := startedInstance(t, factoryWith(r, nil), config("a", `{"interface":"can0"}`, v104PayloadProfile))
		r.push(1, 0x313, false, 0, 1, 0, 2, 0, 0, 50, 90)
		waitFor(t, "frame", func() bool { n, _, _ := inst.counts(); return n == 1 })
	})
	t.Run("fenced", func(t *testing.T) {
		pub := &recordingPublisher{}
		inst, r := startFeed(t, "a", "can0", 3, v104PayloadProfile, pub)
		r.push(1, 0x313, false, 0, 1, 0, 2, 0, 0, 50, 90)
		waitBatches(t, pub, 1)
		inst.FenceWithdrawal()
		r.push(2, 0x313, false, 0, 1, 0, 2, 0, 0, 40, 90)
		time.Sleep(20 * time.Millisecond)
		if n, _, _ := inst.counts(); n != 1 || len(pub.snapshot()) != 1 {
			t.Fatalf("received %d batches %d", n, len(pub.snapshot()))
		}
	})
	for _, name := range []string{"begin", "stage", "commit"} {
		t.Run(name, func(t *testing.T) {
			pub := &recordingPublisher{}
			switch name {
			case "begin":
				pub.beginErr = errors.New("begin refused")
			case "stage":
				pub.stageErr = errors.New("stage refused")
			default:
				pub.commitErr = errors.New("commit refused")
			}
			inst, r := startFeed(t, "a", "can0", 3, v104PayloadProfile, pub)
			r.push(1, 0x313, false, 0, 1, 0, 2, 0, 0, 50, 90)
			r.push(2, 0x313, false, 0, 1, 0, 2, 0, 0, 40, 90)
			waitFor(t, "frames", func() bool { n, _, _ := inst.counts(); return n == 2 })
			time.Sleep(20 * time.Millisecond)
			if len(pub.snapshot()) != 0 {
				t.Fatalf("%s recorded %d batches", name, len(pub.snapshot()))
			}
		})
	}
}

func TestMonitorStagesTheBoundVoltageAndCurrent(t *testing.T) {
	pub := &recordingPublisher{}
	_, r := startFeed(t, "a", "can0", 3, `{"profile":"growatt-bms-can-monitor"}`, pub)
	r.push(1, 0x04010001, true, 0x64, 0x00, 0x3a, 0x75, 0, 0, 0, 0)
	batch := waitBatches(t, pub, 1)[0]
	if err := batch.Validate(); err != nil {
		t.Fatal(err)
	}
	assertQuantity(t, batch.FactUpserts, "storage.pack.voltage", "unit.volt", "10")
	assertQuantity(t, batch.FactUpserts, "storage.pack.current", "unit.ampere", "1")
	assertNoAccuracy(t, batch.FactUpserts)
	if subjectText(t, batch.FactUpserts[0]) != "can/a/battery" {
		t.Fatalf("subject %s", subjectText(t, batch.FactUpserts[0]))
	}
}

func TestFactoryDescriptorDeclaresItsKind(t *testing.T) {
	kinds := NewFactory().Descriptor().Kinds
	if len(kinds) != 1 || kinds[0] != Kind {
		t.Fatalf("descriptor kinds %v, want [%s]", kinds, Kind)
	}
}
