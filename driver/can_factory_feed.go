package driver

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"sync"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/roweval"

	canbusreg "github.com/Project-Helianthus/helianthus-canbusreg"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/certification"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/bms"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/link"
	references "github.com/Project-Helianthus/helianthus-canbusreg/driverdata/certification"
)

// packCoordinate is the row slot whose text is the pack subject. The rows name
// this slot; a frame does not carry a separate pack anchor.
// certificationVendor is the vendor of every profile this driver configures.
const certificationVendor = "Growatt"

const packCoordinate = "pack-resource"

// The candidate contract requires a positive fresh window that retention
// exceeds. No received frame carries a lifetime, so the staged record uses the
// minimum the contract admits and leaves the age class unknown. The runtime
// classifies freshness; this window is not a protocol lifetime.
const (
	feedPolicyID         semreg.PolicyID        = "policy.can.growatt.bms"
	feedFreshForNS       semreg.Uint64          = "1"
	feedRetainForNS      semreg.Uint64          = "2"
	feedWallUncertainty  semreg.Uint64          = "0"
	feedPolicyVersion    semreg.SemanticVersion = "1.0.0"
	feedEvidenceContract semreg.ContractVersion = "native.can/v1"
)

// publishReceived evaluates the configured profile's rows for one admitted
// frame and stages the bound candidates, with the withdrawal of each published
// candidate that this frame, or an earlier one whose withdrawal the publisher
// refused, leaves without a value. A nil session, a withdrawn instance, a frame
// with neither and a publisher that refuses all stage nothing.
// Malformed records never reach this path. No frame carries an accuracy; a certification
// reference is staged only when the held identity matches an entry.
func (i *instance) publishReceived(ctx context.Context, session semdriver.Session, evidence canbusreg.Evidence) {
	i.publishing.Lock()
	defer i.publishing.Unlock()
	if session == nil || session.Publisher() == nil || i.withdrawn() {
		return
	}
	evals, err := i.boundEvaluations(evidence)
	samples := i.takeGreeSamples()
	if err != nil {
		return
	}
	unplaced := i.placeCells(evidence, evals)
	i.holdReadSubjects(evals)
	i.declareGrowattQuality(evals)
	facts := orderedFacts(evals)
	ended := append(bms.Unstated(i.template(evidence).CandidateID, evals), unplaced...)
	unstated := i.dueWithdrawals(append(ended, i.greeUnstated()...), facts)
	if len(facts) == 0 && len(unstated) == 0 && !i.greeStructureReady() {
		// A record can give native values only, such as a PCS gauge frame, or
		// values without a scope. It admits the instance's declaration as any
		// other record does.
		if givesNativeValue(evals) || i.givesUnscopedValue(evidence) {
			i.publishOwners(ctx, session)
		}
		return
	}
	project := i.config.Options.Profile == ProfileLINK || i.config.Options.Profile == ProfilePCS
	if project {
		facts, samples = i.projectPublication(session, facts, evals)
	} else {
		samples = greeSamplesFor(facts, samples)
	}
	committed := i.stage(ctx, session, evidence, facts, unstated, samples)
	if project {
		facts = committed
	}
	i.certify(ctx, session, evidence, facts)
}

var (
	certificationOnce sync.Once
	certificationData *references.Registry
)

func certificationReferences() *references.Registry {
	certificationOnce.Do(func() {
		if registry, err := references.LoadEmbedded(); err == nil {
			certificationData = registry
		}
	})
	return certificationData
}

// certify stages the certification references that match the identity this
// instance holds: its driver, the vendor and the flavor of its profile. No
// profile decodes a model or a firmware release, so both are absent, no entry
// matches and nothing is published for a live instance.
func (i *instance) certify(ctx context.Context, session semdriver.Session, evidence canbusreg.Evidence, facts []semreg.FactCandidate) {
	registry := certificationReferences()
	native := session.Native()
	if registry == nil || native == nil {
		return
	}
	root := native.Root()
	identity := certification.Identity{Driver: string(Kind), Vendor: certificationVendor, Flavor: string(i.config.Options.Profile)}
	_ = certification.Publish(ctx, session.Publisher(), session.Prepare, registry, identity, certification.Context{
		Template: i.template(evidence), Producer: root,
		Subject: func(string) (semdriver.NodeRef, bool) { return root, true },
	}, facts)
}

func (i *instance) withdrawn() bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.fenced
}

func (i *instance) boundEvaluations(evidence canbusreg.Evidence) (map[string]roweval.Evaluation, error) {
	frame := evidence.Frame
	switch i.config.Options.Profile {
	case ProfileV104:
		bindings := bms.V104PublicationBindings()
		acquired := i.withCellRole(i.acquired(evidence, bindings), bindings)
		acquired.Observation = acquired.Template.Evidence[0]
		return bms.EvaluateV104Publication(frame, acquired)
	case ProfileV108:
		bindings := bms.V108PublicationBindings()
		acquired := i.withCellRole(i.acquired(evidence, bindings), bindings)
		acquired.Observation = acquired.Template.Evidence[0]
		return bms.EvaluateV108Publication(frame, acquired, &i.conditions)
	case ProfileCommon:
		table := bms.CommonTable(i.commonScope())
		evals, _, err := bms.EvaluateCommonFrame(i.commonScope(), frame, i.acquired(evidence, table.Bindings))
		return evals, err
	case ProfileMonitor:
		table := bms.MonitorTable(frame.ID().Value())
		evals, _, err := bms.EvaluateMonitorFrame(frame, i.acquired(evidence, table.Bindings))
		return evals, err
	default:
		return i.profileFacts(evidence)
	}
}

// givesNativeValue reports whether a row of the frame has a good native value.
func givesNativeValue(evals map[string]roweval.Evaluation) bool {
	for _, ev := range evals {
		if ev.Native != nil && nativeValidity(ev.Native, ev.Native.Value != nil) == "good" {
			return true
		}
	}
	return false
}

// givesUnscopedValue reports whether the common projection without a selection
// decodes values from the record. Its scope is unknown, so no row evaluates them.
// The projection rejects a record of another interface than the opened one.
func (i *instance) givesUnscopedValue(evidence canbusreg.Evidence) bool {
	i.mu.Lock()
	bound := i.bound
	i.mu.Unlock()
	return evidence.Interface == bound && i.config.Options.Profile == ProfileCommon && i.commonScope() == "" &&
		bms.CommonFrameDisposition(evidence.Frame) == ""
}

func orderedFacts(evals map[string]roweval.Evaluation) []semreg.FactCandidate {
	facts := make([]semreg.FactCandidate, 0, len(evals))
	for _, ev := range evals {
		if ev.Candidate != nil {
			facts = append(facts, *ev.Candidate)
		}
	}
	sort.Slice(facts, func(a, b int) bool { return facts[a].CandidateID < facts[b].CandidateID })
	return facts
}

// commonScope is the publisher scope of a separately selected common
// projection: local is member and aggregate is aggregate. An absent selection
// has no row scope, matching the projection's unknown scope, and publishes no
// semantic candidate.
func (i *instance) commonScope() string {
	if i.config.Options.Selection == nil {
		return ""
	}
	switch i.config.Options.Selection.Scope {
	case "local":
		return bms.ScopeMember
	case "aggregate":
		return bms.ScopeAggregate
	default:
		return ""
	}
}

func (i *instance) acquired(evidence canbusreg.Evidence, bindings []roweval.BindingRow) roweval.Acquired[bms.Selector] {
	template := i.template(evidence)
	capability := semreg.CapabilityInstanceID("capability." + string(i.key) + ".pack")
	return roweval.Acquired[bms.Selector]{
		Template:    template,
		Roles:       packRoles(i.key, capability, bindings),
		Receipt:     roweval.Receipt{ReceivedAt: template.Times.ReceivedAt, Monotonic: template.Times.ReceiptMonotonic},
		Coordinates: map[string]string{packCoordinate: packSubject(i.key)},
	}
}

func packRoles(instance semdriver.InstanceKey, capability semreg.CapabilityInstanceID, bindings []roweval.BindingRow) roweval.Roles {
	return roweval.Roles{
		Subjects: map[string]roweval.RoleBinding{
			"pack": {ServiceInstance: semreg.ServiceInstanceID("service." + string(instance) + ".pack"), CapabilityInstance: &capability},
		},
		Catalog: roleCatalog(bindings),
	}
}

func roleCatalog(bindings []roweval.BindingRow) []semreg.DefinitionIndex {
	order := make([]semreg.PackRef, 0, 1)
	buckets := map[semreg.PackRef]*semreg.DefinitionIndex{}
	ensure := func(pack semreg.PackRef) *semreg.DefinitionIndex {
		if bucket, ok := buckets[pack]; ok {
			return bucket
		}
		bucket := &semreg.DefinitionIndex{Pack: pack, Fields: []semreg.DefinitionRef{}, Services: []semreg.DefinitionRef{}, Capabilities: []semreg.DefinitionRef{}}
		buckets[pack] = bucket
		order = append(order, pack)
		return bucket
	}
	for _, binding := range bindings {
		if binding.Read == nil {
			continue
		}
		ensure(binding.Service.Pack).Services = append(buckets[binding.Service.Pack].Services, binding.Service)
		if binding.Capability != (semreg.DefinitionRef{}) {
			ensure(binding.Capability.Pack).Capabilities = append(buckets[binding.Capability.Pack].Capabilities, binding.Capability)
		}
		ensure(binding.Read.Fact.Pack).Fields = append(buckets[binding.Read.Fact.Pack].Fields, binding.Read.Fact)
	}
	out := make([]semreg.DefinitionIndex, 0, len(order))
	for _, pack := range order {
		out = append(out, *buckets[pack])
	}
	return out
}

func freshFor(o Options) semreg.Uint64 {
	if fresh, _, ok := configuredFreshness(o); ok {
		return semreg.Uint64(fresh)
	}
	return feedFreshForNS
}

func retainFor(o Options) semreg.Uint64 {
	if _, retain, ok := configuredFreshness(o); ok {
		return semreg.Uint64(retain)
	}
	return feedRetainForNS
}

func (i *instance) template(evidence canbusreg.Evidence) semreg.FactCandidate {
	key := string(i.key)
	binding := semreg.NativeBindingID("binding." + key)
	source := semreg.SourceID("source." + key)
	epoch := semreg.SourceEpochID("epoch." + key)
	generation := semreg.Uint64("1")
	revision := semreg.Uint64(strconv.FormatUint(evidence.Sequence, 10))
	evidenceRef := frameEvidence(evidence.RawRecord[:])
	point := i.transportPoint(evidence.Monotonic)
	return semreg.FactCandidate{
		CandidateID: semreg.CandidateID("candidate." + key),
		Revision:    revision,
		Quality: semreg.Quality{
			Assertion: semreg.AssertionObserved, Qualification: semreg.QualificationCandidate,
			Promotion: semreg.PromotionUnpromoted, Validity: semreg.ValidityGood,
			Availability: semreg.AvailabilityAvailable, Freshness: semreg.FreshnessUnknown,
			Reasons: []semreg.DefinitionID{},
		},
		Times: semreg.Times{
			ReceivedAt: point.wall, ReceiptMonotonic: point.mono,
			EvaluatedAt: point.wall, EvaluateMonotonic: point.mono,
		},
		FreshnessPolicy: semreg.FreshnessPolicy{
			PolicyID: feedPolicyID, Version: feedPolicyVersion,
			FreshForNS: freshFor(i.config.Options), RetainForNS: retainFor(i.config.Options), MaxWallUncertaintyNS: feedWallUncertainty,
		},
		BindingID: &binding, SourceEpochID: &epoch, DriverGeneration: &generation,
		Evidence: []semreg.EvidenceRef{evidenceRef},
		Origin: semreg.OriginRef{
			OriginID: semreg.OriginID("origin." + key), Kind: semreg.OriginNativeObservation,
			SourceID: &source, SourceEpochID: &epoch, BindingID: &binding,
			Evidence: []semreg.EvidenceRef{evidenceRef},
		},
	}
}

type transportTimes struct {
	wall semreg.TimePoint
	mono semreg.MonotonicPoint
}

func (i *instance) transportPoint(monotonic time.Duration) transportTimes {
	origin := i.receiveOrigin
	if origin.IsZero() {
		origin = transportReceiveOrigin
	}
	clockID := semreg.DefinitionID("clock.transport")
	// Only profiles with a configured window can be aged by the host wall clock.
	if i.config.Options.CacheAge > 0 {
		clockID = "clock.utc"
	}
	return transportTimes{
		wall: semreg.TimePoint{
			UnixNanoseconds: semreg.Int64(strconv.FormatInt(origin.Add(monotonic).UnixNano(), 10)),
			ClockID:         clockID, UncertaintyNS: "0",
		},
		mono: semreg.MonotonicPoint{
			ClockEpochID: semreg.ClockEpochID("clock-epoch.transport." + string(i.key)),
			Nanoseconds:  semreg.Uint64(strconv.FormatInt(monotonic.Nanoseconds(), 10)),
		},
	}
}

func frameEvidence(raw []byte) semreg.EvidenceRef {
	sum := sha256.Sum256(raw)
	return semreg.EvidenceRef{
		Owner: "driver.canbusreg", Kind: "evidence.can.frame",
		Digest:   semreg.Digest(fmt.Sprintf("sha256:%x", sum)),
		Contract: feedEvidenceContract, Access: semreg.EvidenceAccessPublic, Redaction: semreg.RedactionNone,
	}
}

// packSubject is the stable pack text of one instance: the battery identity
// path of that instance, without a bridge. It does not use arrival order, a
// counter or the interface name.
func packSubject(instance semdriver.InstanceKey) string {
	return "can/" + string(instance) + "/battery"
}

func greeSamplesFor(facts []semreg.FactCandidate, samples []semdriver.Sample) []semdriver.Sample {
	byID := make(map[semreg.CandidateID]semreg.FactCandidate, len(facts))
	for _, fact := range facts {
		byID[fact.CandidateID] = fact
	}
	out := make([]semdriver.Sample, 0, len(samples))
	for _, sample := range samples {
		fact, ok := byID[sample.Candidate.CandidateID]
		if !ok {
			continue
		}
		sample.Candidate = fact
		out = append(out, sample)
	}
	return out
}

// dueWithdrawals adds the ended candidates to those due for withdrawal and
// returns the due ones that the frame gives no value. Only a candidate that an
// earlier batch of this instance published can be withdrawn. One that the frame
// gives a value stays due until the publisher takes that value, because the host
// holds the earlier value until then.
func (i *instance) dueWithdrawals(ended []semreg.CandidateID, facts []semreg.FactCandidate) []semreg.CandidateID {
	h := greeHoldOf(i)
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, id := range ended {
		if _, ok := i.published[id]; ok {
			h.due[id] = true
		}
	}
	var out []semreg.CandidateID
	for id := range h.due {
		if !slices.ContainsFunc(facts, func(fact semreg.FactCandidate) bool { return fact.CandidateID == id }) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// settleWithdrawals ends what a committed batch settles: the withdrawals it
// carried, and those of candidates it gave a new value.
func (i *instance) settleWithdrawals(withdrawn []semreg.CandidateID, facts []semreg.FactCandidate) {
	h := greeHoldOf(i)
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, id := range withdrawn {
		delete(h.due, id)
	}
	for _, fact := range facts {
		delete(h.due, fact.CandidateID)
	}
}

// revised returns the candidates of one publication with the revision the host
// accepts: 1 for a candidate it does not hold and one more than the last
// committed one for a replacement. The frame sequence is not a candidate
// revision. A derived candidate names its operands at those revisions.
func (i *instance) revised(facts []semreg.FactCandidate, samples []semdriver.Sample) ([]semreg.FactCandidate, []semdriver.Sample) {
	revisions := make(map[semreg.CandidateID]semreg.Uint64, len(facts))
	for _, fact := range facts {
		revisions[fact.CandidateID] = nextGreeRevision(i.published[fact.CandidateID])
	}
	revise := func(fact semreg.FactCandidate) semreg.FactCandidate {
		if revision, ok := revisions[fact.CandidateID]; ok {
			fact.Revision = revision
		}
		if fact.Derivation == nil {
			return fact
		}
		derivation := *fact.Derivation
		derivation.Inputs = slices.Clone(derivation.Inputs)
		for n, input := range derivation.Inputs {
			if revision, ok := revisions[input.CandidateID]; ok {
				derivation.Inputs[n].CandidateRevision = revision
			}
		}
		fact.Derivation = &derivation
		return fact
	}
	outFacts := make([]semreg.FactCandidate, len(facts))
	for n, fact := range facts {
		outFacts[n] = revise(fact)
	}
	outSamples := make([]semdriver.Sample, len(samples))
	for n, sample := range samples {
		sample.Candidate = revise(sample.Candidate)
		outSamples[n] = sample
	}
	return outFacts, outSamples
}

// stage publishes the facts and samples of one frame and withdraws the unstated
// candidates. A batch the publisher refuses with a withdrawal is tried once
// without it, so the facts of the frame are not lost with it; the withdrawal
// stays due for the next record.
func (i *instance) stage(ctx context.Context, session semdriver.Session, evidence canbusreg.Evidence, facts []semreg.FactCandidate, unstated []semreg.CandidateID, samples []semdriver.Sample) []semreg.FactCandidate {
	if i.config.Options.Profile == ProfileLINK || i.config.Options.Profile == ProfilePCS {
		samples = authoritativeProjectSamples(samples)
		for _, sample := range samples {
			facts = append(facts, sample.Candidate)
		}
		if len(facts) == 0 && len(unstated) == 0 {
			i.publishOwners(ctx, session)
			return nil
		}
		sort.Slice(facts, func(a, b int) bool { return facts[a].CandidateID < facts[b].CandidateID })
		if session.Native() == nil {
			samples = nil
		}
	}
	// Gree assigns its revisions where it issues its observations.
	if i.config.Options.Profile != ProfileGree {
		facts, samples = i.revised(facts, samples)
	}
	batch, err := i.publicationBatchFor(evidence, facts)
	if err != nil {
		return nil
	}
	if i.config.Options.Profile != ProfileGree {
		batch.ResourceUpserts = i.declareComponents(ctx, session, batch.ResourceUpserts)
	}
	batch.FactWithdrawals = append([]semreg.CandidateID{}, unstated...)
	if batch.BatchDigest, err = batch.ComputedDigest(); err != nil {
		return nil
	}
	if !i.commitOwners(ctx, session, batch, samples) && !commitPublication(ctx, session, batch, samples) {
		if len(unstated) != 0 && len(facts) != 0 {
			return i.stage(ctx, session, evidence, facts, nil, samples)
		}
		return nil
	}
	i.sourcePublished = true
	for _, id := range unstated {
		delete(i.published, id)
	}
	i.settleWithdrawals(unstated, facts)
	i.forgetGree(unstated)
	for _, fact := range facts {
		if i.published == nil {
			i.published = map[semreg.CandidateID]semreg.Uint64{}
		}
		i.published[fact.CandidateID] = fact.Revision
	}
	for _, resource := range batch.ResourceUpserts {
		i.declare(resource)
	}
	i.acceptGreeRevisions(facts)
	return facts
}

// commitPublication stages one batch with its samples and commits it.
func commitPublication(ctx context.Context, session semdriver.Session, batch semreg.PublicationBatch, samples []semdriver.Sample) bool {
	tx, err := session.Publisher().Begin(ctx)
	if err != nil {
		return false
	}
	if err := tx.Stage(batch); err != nil {
		_ = tx.Abort(ctx)
		return false
	}
	for _, sample := range samples {
		if err := tx.DeclareSource(sample.From); err != nil {
			_ = tx.Abort(ctx)
			return false
		}
		if err := tx.StageSample(sample); err != nil {
			_ = tx.Abort(ctx)
			return false
		}
	}
	return tx.Commit(ctx) == nil
}

func (i *instance) projectPublication(session semdriver.Session, facts []semreg.FactCandidate, evals map[string]roweval.Evaluation) ([]semreg.FactCandidate, []semdriver.Sample) {
	profile := i.config.Options.Profile
	priorities := link.SourcePriorities()
	if profile == ProfilePCS {
		priorities = link.PCSSourcePriorities()
	}
	paths := make(map[semreg.CandidateID]string, len(evals))
	for _, ev := range evals {
		if ev.Candidate != nil && ev.Native != nil {
			paths[ev.Candidate.CandidateID] = ev.Native.RowID
		}
	}
	var producer semdriver.NodeRef
	if native := session.Native(); native != nil {
		producer = native.Root()
	}
	var direct []semreg.FactCandidate
	samples := make([]semdriver.Sample, 0, len(facts))
	for _, fact := range qualifyProjectPacks(string(i.key), profile, facts) {
		// A cell has one source, so its fact takes the batch publication
		// path: a value that moves to another cell leaves none behind.
		if cellDimensionText(fact) != "" {
			direct = append(direct, fact)
			continue
		}
		path := paths[fact.CandidateID]
		pack := packDimensionText(fact)
		if pack == "" || path == "" {
			continue
		}
		priority, ranked := projectSourcePriority(priorities, path, fact.Key.FactID)
		if !ranked {
			// A PCS bank has one selected flavor. Its direct bindings have
			// no declared priority and use the batch publication path.
			if profile == ProfilePCS {
				direct = append(direct, fact)
			}
			continue
		}
		samples = append(samples, semdriver.Sample{
			From: semdriver.Source{
				For: semdriver.Element{
					Subject: semdriver.NodeRef{Bridge: producer.Bridge, ID: semreg.ResourceID(pack)},
					Key:     fact.Key,
				},
				Producer: producer, PathKey: path, Priority: priority,
			},
			Candidate: fact,
		})
	}
	return direct, samples
}

func projectSourcePriority(policy []link.SourcePriority, path string, fact semreg.DefinitionID) (int32, bool) {
	for _, source := range policy {
		if source.NativeID == path && source.Fact == fact {
			return source.Priority, true
		}
	}
	return 0, false
}

// authoritativeProjectSamples admits a unique leader per element in this
// transaction. Native rows keep every same-frame representation.
func authoritativeProjectSamples(samples []semdriver.Sample) []semdriver.Sample {
	type element struct {
		subject semdriver.NodeRef
		key     string
	}
	type leader struct {
		index int
		tied  bool
	}
	leaders := make(map[element]leader, len(samples))
	for n, sample := range samples {
		raw, err := semreg.CanonicalJSON(sample.From.For.Key)
		if err != nil {
			continue
		}
		e := element{subject: sample.From.For.Subject, key: string(raw)}
		best, found := leaders[e]
		switch {
		case !found || sample.From.Priority > samples[best.index].From.Priority:
			leaders[e] = leader{index: n}
		case sample.From.Priority == samples[best.index].From.Priority:
			leaders[e] = leader{index: best.index, tied: true}
		}
	}
	out := make([]semdriver.Sample, 0, len(leaders))
	for _, best := range leaders {
		if !best.tied {
			out = append(out, samples[best.index])
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Candidate.CandidateID < out[b].Candidate.CandidateID })
	return out
}

func (i *instance) publicationBatch(evidence canbusreg.Evidence, facts []semreg.FactCandidate) (semreg.PublicationBatch, error) {
	key := string(i.key)
	profile := i.config.Options.Profile
	sequence := semreg.Uint64(strconv.FormatUint(evidence.Sequence, 10))
	point := i.transportPoint(evidence.Monotonic)
	source := semreg.SourceID("source." + key)
	epoch := semreg.SourceEpochID("epoch." + key)
	asset := semreg.AssetID("asset." + key)
	bindings := publicationBindings(key, asset, source, epoch, facts)
	links, resources := publicationGraph(key, asset, bindings, profile, facts)
	batch := semreg.PublicationBatch{
		Contract: semreg.ContractKernelV1,
		BatchID:  semreg.BatchID("batch." + key + "." + string(sequence)),
		AssetID:  asset, SourceID: source,
		SourceEpochID: epoch, DriverGeneration: "1",
		Sequence: sequence, ExpectedSemanticRevision: "0", ObservedAt: point.wall,
		SourceUpserts:       []semreg.SourceDescriptor{},
		SourceRetirements:   []semreg.SourceEpochID{},
		BindingUpserts:      bindings,
		IdentityLinkUpserts: links,
		FactUpserts:         facts, FactWithdrawals: []semreg.CandidateID{},
		ServiceUpserts: []semreg.ServiceInstance{}, ServiceWithdrawals: []semreg.ServiceInstanceID{},
		CapabilityUpserts: []semreg.CapabilityInstance{}, CapabilityWithdrawals: []semreg.CapabilityInstanceID{},
		ResourceUpserts:  resources,
		GenerationFences: []semreg.GenerationFence{},
	}
	if !i.sourcePublished {
		batch.SourceUpserts = append(batch.SourceUpserts, publicationSource(key, profile, source, epoch, point.wall))
	}
	digest, err := batch.ComputedDigest()
	if err != nil {
		return semreg.PublicationBatch{}, err
	}
	batch.BatchDigest = digest
	return batch, nil
}

// publicationSource declares the instance's native source at the time of its
// first committed batch.
func publicationSource(key string, profile Profile, source semreg.SourceID, epoch semreg.SourceEpochID, started semreg.TimePoint) semreg.SourceDescriptor {
	return semreg.SourceDescriptor{
		SourceID: source, SourceEpochID: epoch,
		ProtocolID: "protocol.can", ProfileID: semreg.DefinitionID(profile), ProfileVersion: semreg.VersionLabel(feedPolicyVersion),
		RegistryEvidence: frameEvidence([]byte("source." + key)),
		StartedAt:        started, State: semreg.SourceCurrent, Revision: "1",
	}
}

// publicationBindings names each binding the candidates already carry. The
// native resource is the binding, not the frame, so a later frame does not
// look like a different resource on the same binding.
func publicationBindings(key string, asset semreg.AssetID, source semreg.SourceID, epoch semreg.SourceEpochID, facts []semreg.FactCandidate) []semreg.NativeBinding {
	seen := map[semreg.NativeBindingID]struct{}{}
	ids := make([]semreg.NativeBindingID, 0, 1)
	for _, fact := range facts {
		if fact.BindingID == nil {
			continue
		}
		if _, ok := seen[*fact.BindingID]; ok {
			continue
		}
		seen[*fact.BindingID] = struct{}{}
		ids = append(ids, *fact.BindingID)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	out := make([]semreg.NativeBinding, 0, len(ids))
	for _, id := range ids {
		out = append(out, semreg.NativeBinding{
			BindingID: id, AssetID: asset, SourceID: source, SourceEpochID: epoch,
			DriverGeneration: "1",
			NativeResource:   frameEvidence([]byte("binding." + key + "." + string(id))),
			State:            semreg.BindingCurrent, Revision: "1",
		})
	}
	return out
}

// publicationGraph is the pack the candidates name. A PCS or LINK fact
// dimension is that pack's resource identifier and carries the instance key,
// so two instances that share a label stay distinct in one cut. A LINK
// instance uses one pack per module source. The other profiles name the
// instance battery resource. Each binding observes the pack its facts name.
// The record of one pack stays the same on every frame. The cells the facts
// name, and their modules, are declared below the packs.
func publicationGraph(key string, asset semreg.AssetID, bindings []semreg.NativeBinding, profile Profile, facts []semreg.FactCandidate) ([]semreg.IdentityLink, []semreg.Resource) {
	links, resources := packGraph(key, asset, bindings, profile, facts)
	return links, append(resources, cellResources(key, facts)...)
}

func packGraph(key string, asset semreg.AssetID, bindings []semreg.NativeBinding, profile Profile, facts []semreg.FactCandidate) ([]semreg.IdentityLink, []semreg.Resource) {
	if profile == ProfileLINK {
		// A batch that only withdraws names no module, so it declares no pack.
		if len(facts) == 0 {
			return []semreg.IdentityLink{}, []semreg.Resource{}
		}
		return linkGraph(key, asset, bindings, facts)
	}
	subject := packSubject(semdriver.InstanceKey(key))
	if profile == ProfilePCS {
		subject = projectPackID(key, "pack")
		if packs := distinctPacks(facts); len(packs) > 0 {
			subject = packs[0]
		}
	}
	return onePackGraph(key, asset, bindings, subject)
}

// projectPackID is the PCS or LINK resource identifier of one pack label.
func projectPackID(key, label string) string {
	return "can/" + key + "/" + label
}

// qualifyProjectPacks copies PCS and LINK candidates with the pack dimension
// set to the instance resource identifier. Other profiles are unchanged.
func qualifyProjectPacks(key string, profile Profile, facts []semreg.FactCandidate) []semreg.FactCandidate {
	if profile != ProfilePCS && profile != ProfileLINK {
		return facts
	}
	out := append([]semreg.FactCandidate(nil), facts...)
	for i := range out {
		dims := append([]semreg.Dimension(nil), out[i].Key.Dimensions...)
		for j := range dims {
			if dims[j].ID != "storage.dimension.pack" || dims[j].Value.Text == nil {
				continue
			}
			text := projectPackID(key, *dims[j].Value.Text)
			dims[j].Value.Text = &text
		}
		out[i].Key.Dimensions = dims
	}
	return out
}

func onePackGraph(key string, asset semreg.AssetID, bindings []semreg.NativeBinding, subject string) ([]semreg.IdentityLink, []semreg.Resource) {
	resource := packResource(key, subject)
	id := resource.ResourceID
	links := make([]semreg.IdentityLink, 0, len(bindings))
	for _, binding := range bindings {
		links = append(links, semreg.IdentityLink{
			AssetID: asset, BindingID: binding.BindingID, State: semreg.LinkQualified,
			Basis: resource.Anchor.Evidence, Revision: "1", Resource: &id,
		})
	}
	return links, []semreg.Resource{resource}
}

func linkGraph(key string, asset semreg.AssetID, bindings []semreg.NativeBinding, facts []semreg.FactCandidate) ([]semreg.IdentityLink, []semreg.Resource) {
	subjects := distinctPacks(facts)
	if len(subjects) == 0 {
		subjects = []string{projectPackID(key, "pack")}
	}
	resources := make([]semreg.Resource, 0, len(subjects))
	index := map[string]semreg.ResourceID{}
	for _, subject := range subjects {
		resource := packResource(key, subject)
		index[subject] = resource.ResourceID
		resources = append(resources, resource)
	}
	ids := make([]semreg.ResourceID, len(bindings))
	links := make([]semreg.IdentityLink, 0, len(bindings))
	evidence := resources[0].Anchor.Evidence
	for i, binding := range bindings {
		subject := packOfBinding(facts, binding.BindingID)
		if subject == "" {
			subject = subjects[0]
		}
		ids[i] = index[subject]
		links = append(links, semreg.IdentityLink{
			AssetID: asset, BindingID: binding.BindingID, State: semreg.LinkQualified,
			Basis: evidence, Revision: "1", Resource: &ids[i],
		})
	}
	return links, resources
}

func packResource(key, subject string) semreg.Resource {
	slot := subject
	evidence := frameEvidence([]byte("resource." + key))
	return semreg.Resource{
		ResourceID: semreg.ResourceID(subject), Kind: "resource.battery_pack",
		Anchor: semreg.ResourceAnchor{
			Class: semreg.AnchorEquipment, Basis: semreg.AnchorOperatorSlot,
			Slot: &slot, Evidence: []semreg.EvidenceRef{evidence},
		},
		State: semreg.ResourceCurrent,
		Origin: semreg.OriginRef{
			OriginID: semreg.OriginID("origin.operator." + key), Kind: semreg.OriginOperator,
			Evidence: []semreg.EvidenceRef{evidence},
		},
		Revision: "1",
	}
}

func distinctPacks(facts []semreg.FactCandidate) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, 1)
	for _, fact := range facts {
		text := subjectPack(fact)
		if text == "" {
			continue
		}
		if _, ok := seen[text]; ok {
			continue
		}
		seen[text] = struct{}{}
		out = append(out, text)
	}
	sort.Strings(out)
	return out
}

func packOfBinding(facts []semreg.FactCandidate, id semreg.NativeBindingID) string {
	for _, fact := range facts {
		if fact.BindingID != nil && *fact.BindingID == id {
			if text := subjectPack(fact); text != "" {
				return text
			}
		}
	}
	return ""
}

func packDimensionText(fact semreg.FactCandidate) string {
	for _, dim := range fact.Key.Dimensions {
		if dim.ID == "storage.dimension.pack" && dim.Value.Text != nil {
			return *dim.Value.Text
		}
	}
	return ""
}
