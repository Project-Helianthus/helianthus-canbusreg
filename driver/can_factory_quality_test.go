package driver

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus"
	"github.com/Project-Helianthus/helianthus-canbus/periodic"
	"github.com/Project-Helianthus/helianthus-canbus/receiver"
	semhost "github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/sources"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/roweval"

	canbusreg "github.com/Project-Helianthus/helianthus-canbusreg"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/replay"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/bms"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/gree"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/link"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/pcs"
)

const (
	qualityLimit = 30 * time.Second
	qualityV104  = `{"profile":"growatt-bms-can-v104","cache_age":2000000000}`
	qualityGree  = `{"profile":"gree-vrf-can","cache_age":2000000000,"units":[` +
		`{"anchor":"terminal","unit":32,"zones":[{"zone":"room","basis":"supply","priority":1}]},` +
		`{"anchor":"module","unit":8}]}`
)

// qualityInput is one opened interface of the test. Its receiver asks for the
// next record only after the driver has published the one before.
type qualityInput struct {
	identity canbus.InterfaceIdentity
	records  chan receiver.Record
	waiting  chan struct{}
	sequence uint64
}

func (q *qualityInput) Identity() canbus.InterfaceIdentity { return q.identity }
func (q *qualityInput) Close() error                       { return nil }

func (q *qualityInput) Receive(ctx context.Context) (receiver.Record, error) {
	select {
	case q.waiting <- struct{}{}:
	case <-ctx.Done():
		return receiver.Record{}, ctx.Err()
	}
	select {
	case record := <-q.records:
		return record, nil
	case <-ctx.Done():
		return receiver.Record{}, ctx.Err()
	}
}

// qualitySite is a host with the registered factory over one input for each
// open of each interface.
type qualitySite struct {
	*semhost.Site
	ctx    context.Context
	clock  *freshnessClock
	opened map[string]chan *qualityInput
}

func openQualitySite(t *testing.T, instances ...semhost.InstanceConfig) qualitySite {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), qualityLimit)
	t.Cleanup(cancel)
	opened := map[string]chan *qualityInput{}
	for n := range instances {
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
	site, _ := openConfiguredHostWithClock(t, clock, factory, instances)
	return qualitySite{Site: site, ctx: ctx, clock: clock, opened: opened}
}

func (s qualitySite) input(t *testing.T, name string) *qualityInput {
	t.Helper()
	select {
	case input := <-s.opened[name]:
		s.await(t, input)
		return input
	case <-s.ctx.Done():
		t.Fatalf("%s was not opened", name)
		return nil
	}
}

func (s qualitySite) await(t *testing.T, input *qualityInput) {
	t.Helper()
	select {
	case <-input.waiting:
	case <-s.ctx.Done():
		t.Fatalf("%s asks for no record", input.identity.Name())
	}
}

// feed gives the frames to the driver, each received at the current time, and
// returns when the driver has published the last.
func (s qualitySite) feed(t *testing.T, input *qualityInput, frames ...replay.Frame) {
	t.Helper()
	for _, frame := range frames {
		input.sequence++
		select {
		case input.records <- receiver.Record{Interface: input.identity, Raw: rawRecord(frame), Sequence: input.sequence, Monotonic: time.Duration(s.clock.elapsed.Load())}:
		case <-s.ctx.Done():
			t.Fatal("the driver takes no record")
		}
		s.await(t, input)
	}
}

// rawRecord is the SocketCAN record of a frame.
func rawRecord(frame replay.Frame) []byte {
	id := frame.ID
	if frame.Extended {
		id |= 0x80000000
	}
	raw := make([]byte, 16)
	binary.NativeEndian.PutUint32(raw, id)
	raw[4] = byte(len(frame.Data))
	copy(raw[8:], frame.Data)
	return raw
}

func (s qualitySite) change(t *testing.T, instance string, method life.Method, target life.ObservedState) {
	t.Helper()
	ref := life.Ref{Driver: Kind, Instance: semdriver.InstanceKey(instance)}
	before, err := s.Snapshot(ref)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the host to take the lifecycle change", func() bool {
		_, err := s.SetDesired(s.ctx, ref, method, before.DesiredRevision)
		return err == nil
	})
	waitFor(t, "the lifecycle change", func() bool {
		status, err := s.Snapshot(ref)
		return err == nil && status.ObservedState == target
	})
}

// committed is one current candidate of the committed graph.
type committed struct {
	fact       semreg.FactCandidate
	conflict   bool
	alone      bool
	source     semreg.SourceState
	link       semreg.IdentityLink
	evaluation semreg.EvaluatedFact
	member     semreg.Snapshot
	view       semreg.EvaluationView
}

// quality is the part of a candidate this row decides.
func (c committed) quality() string {
	return string(c.fact.Quality.Qualification) + "/" + string(c.fact.Quality.Promotion)
}

// eligible is the unchanged consumer gate: one candidate without a conflict,
// with a value, qualified, promoted and good, and evaluated fresh and
// available.
func (c committed) eligible() bool {
	q := c.fact.Quality
	return c.alone && !c.conflict && c.fact.Value != nil && c.source == semreg.SourceCurrent &&
		q.Qualification == semreg.QualificationQualified && q.Promotion == semreg.PromotionPromoted &&
		q.Validity == semreg.ValidityGood && c.evaluation.Freshness == semreg.FreshnessFresh &&
		c.evaluation.EffectiveAvailability == semreg.AvailabilityAvailable
}

// graph reads the current candidates of the committed graph by subject and
// element, evaluated at the time of the host clock.
func (s qualitySite) graph(t *testing.T) map[string]committed {
	t.Helper()
	cut, err := s.Tree().SemanticInput(semdriver.Filter{}).Capture(s.ctx, semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]committed{}
	for _, snap := range cut.Snapshots {
		for _, envelope := range snap.Facts {
			for _, fact := range envelope.Candidates {
				one := committed{fact: fact, conflict: len(envelope.Conflicts) != 0, alone: len(envelope.Candidates) == 1}
				one.member = snap
				one.evaluation, one.view = s.evaluate(t, snap, fact)
				one.source = semreg.SourceCurrent
				for _, source := range snap.Sources {
					if fact.SourceEpochID != nil && source.SourceEpochID == *fact.SourceEpochID {
						one.source = source.State
					}
				}
				for _, link := range snap.IdentityLinks {
					if fact.BindingID != nil && link.BindingID == *fact.BindingID {
						one.link = link
					}
				}
				out[subjectOf(fact)+" "+string(fact.Key.FactID)] = one
			}
		}
	}
	return out
}

func (s qualitySite) evaluate(t *testing.T, snap semreg.Snapshot, fact semreg.FactCandidate) (semreg.EvaluatedFact, semreg.EvaluationView) {
	t.Helper()
	now := s.clock.elapsed.Load()
	at := fact.Times
	at.EvaluatedAt.UnixNanoseconds = semreg.Int64(fmt.Sprint(s.clock.at.UnixNano() + now))
	at.EvaluateMonotonic.Nanoseconds = semreg.Uint64(fmt.Sprint(now))
	view, err := semreg.EvaluateSnapshot(snap, semreg.EvaluationContext{EvaluatedAt: at.EvaluatedAt, EvaluateMonotonic: at.EvaluateMonotonic})
	if err != nil {
		t.Fatal(err)
	}
	for _, one := range view.Facts {
		if one.CandidateID == fact.CandidateID && one.CandidateRevision == fact.Revision {
			return one, view
		}
	}
	t.Fatalf("%s has no evaluation", fact.CandidateID)
	return semreg.EvaluatedFact{}, view
}

func requireEligible(t *testing.T, graph map[string]committed, want ...string) {
	t.Helper()
	var got []string
	for name, one := range graph {
		if one.eligible() {
			got = append(got, name)
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("consumer-eligible facts\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func qualityProject(t *testing.T, options Options) string {
	t.Helper()
	raw, err := marshalProject(options)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func greeClass(unit uint32, high, low byte) replay.Frame {
	return extReplayFrame(greeDataID(unit, 0x10), 4, high, low)
}

// TestRegisteredSessionPublishesConsumerEligibleFacts follows one documented
// read of each source from its record to the committed graph, and states the
// quality of every other fact that the same records give.
func TestRegisteredSessionPublishesConsumerEligibleFacts(t *testing.T) {
	const declared, held, uncertain = "qualified/promoted", "qualified/unpromoted", "candidate/unpromoted"
	// 53.10 V, +10.0 A, SOC 85 and SOH 99 with its flag.
	measurement := stdReplayFrame(0x313, 0x14, 0xBE, 0x00, 0x64, 0x00, 0xF0, 85, 0x80|99)
	for _, tc := range []struct {
		name, options string
		frames        []replay.Frame
		// read is the index of the frame that carries the documented value.
		read    int
		subject string
		element semreg.DefinitionID
		value   string
		quality map[string]string
	}{
		{
			// 20:00 holds 123, which is 23 degrees Celsius.
			name: "Gree VRF", options: qualityGree,
			frames: []replay.Frame{greeClass(32, 0x40, 0x60), greeClass(8, 0x30, 0x60),
				extReplayFrame(greeDataID(32, 0x20), 0, 123), extReplayFrame(greeDataID(32, 0x1e), 0, 1), extReplayFrame(greeDataID(8, 0x31), 0x85, 1, 0)},
			read: 2, subject: "can/one/thermal-system/room",
			element: "thermal.measurement.air_temperature", value: "296.15 unit.kelvin",
			quality: map[string]string{
				"can/one/thermal-system/room thermal.measurement.air_temperature":       declared,
				"can/one/gree-equipment/module thermal.status.heat_generator_operation": declared,
				"can/one/gree-equipment/terminal thermal.status.terminal_unit_fault":    held,
			},
		},
		{
			name: "Growatt native pack", options: qualityV104,
			frames: []replay.Frame{measurement, stdReplayFrame(0x314, 0x1F, 0x41, 0x27, 0x12, 0, 5, 0, 0x7B), stdReplayFrame(0x319, 0, 0x0D, 0x2F, 0x0D, 0x20, 3, 11, 1)},
			read:   0, subject: "can/one/battery",
			element: "storage.pack.voltage", value: "53.10 unit.volt",
			quality: map[string]string{
				"can/one/battery storage.pack.voltage":                 declared,
				"can/one/battery storage.pack.current":                 declared,
				"can/one/battery storage.pack.power":                   declared,
				"can/one/battery storage.state.soc":                    declared,
				"can/one/battery storage.state.soh":                    declared,
				"can/one/battery storage.state.cycle_count":            declared,
				"can/one/battery storage.capacity.remaining":           held,
				"can/one/battery storage.capacity.full_charge":         held,
				"can/one/battery/cell-3 storage.cell.voltage_maximum":  held,
				"can/one/battery/cell-11 storage.cell.voltage_minimum": held,
			},
		},
		{
			name: "PCS", options: qualityProject(t, Options{Profile: ProfilePCS, CacheAge: 2 * time.Second, PCS: ptrSelection(standardPCS())}),
			frames: []replay.Frame{measurement},
			read:   0, subject: "can/one/pack",
			element: "storage.pack.current", value: "10.00 unit.ampere",
			quality: map[string]string{
				"can/one/pack storage.pack.voltage": declared,
				"can/one/pack storage.pack.current": declared,
				"can/one/pack storage.state.soc":    declared,
				"can/one/pack storage.state.soh":    declared,
			},
		},
		{
			// 1805: pack voltage code 512 and current code 4100. 1807: a fine and a
			// whole estimate of the SOC, both graded Hypothesis.
			name: "LINK", options: qualityProject(t, Options{Profile: ProfileLINK, CacheAge: 2 * time.Second, Sources: twoSources()}),
			frames: []replay.Frame{extReplayFrame(0x1805F402, 0x00, 0x02, 0x01, 0x04, 0, 0, 0, 0), extReplayFrame(0x1807F402, 0x10, 0, 2, 3, 0x55, 3, 0x55, 7)},
			read:   0, subject: "can/one/pack.02",
			element: "storage.pack.voltage", value: "51.20 unit.volt",
			quality: map[string]string{
				"can/one/pack.02 storage.pack.voltage": declared,
				"can/one/pack.02 storage.pack.current": declared,
				"can/one/pack.02 storage.state.soc":    uncertain,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			site := openQualitySite(t, hostInstance("one", "can0", tc.options))
			site.feed(t, site.input(t, "can0"), tc.frames...)
			graph := site.graph(t)
			got := map[string]string{}
			var eligible []string
			for name, one := range graph {
				got[name] = one.quality()
				qualified := one.fact.Quality.Qualification == semreg.QualificationQualified
				if slices.Contains(one.fact.Quality.Reasons, "declared_by_specification") != qualified {
					t.Errorf("%s is %s with the reasons %v", name, one.quality(), one.fact.Quality.Reasons)
				}
			}
			for name, quality := range tc.quality {
				if quality == declared {
					eligible = append(eligible, name)
				}
			}
			if !maps.Equal(got, tc.quality) {
				t.Fatalf("qualities %v\nwant %v", got, tc.quality)
			}
			requireEligible(t, graph, eligible...)

			one := graph[tc.subject+" "+string(tc.element)]
			fact := one.fact
			if text := storageText(t, fact.Value); text != tc.value {
				t.Errorf("value %s, want %s", text, tc.value)
			}
			if len(fact.Evidence) != 1 || fact.Evidence[0] != frameEvidence(rawRecord(tc.frames[tc.read])) {
				t.Errorf("evidence %+v is not that of the record", fact.Evidence)
			}
			if fact.Quality.Assertion != semreg.AssertionObserved || fact.Origin.Kind != semreg.OriginNativeObservation || fact.DriverGeneration == nil {
				t.Errorf("provenance %+v from %+v", fact.Quality, fact.Origin)
			}
			if one.link.State != semreg.LinkQualified || one.link.Resource == nil || string(*one.link.Resource) != tc.subject {
				t.Errorf("binding observes %+v, want %s", one.link, tc.subject)
			}

			// The value leaves current output with its age, not with its quality.
			site.clock.elapsed.Add(int64(3 * time.Second))
			aged := site.graph(t)
			requireEligible(t, aged)
			if aged[tc.subject+" "+string(tc.element)].quality() != declared {
				t.Error("age changed the declared quality")
			}
		})
	}
}

// TestUnstatedDirectionStaysOnADeclaredCurrent: the V1.04 document gives the
// current without a direction. The declared quality keeps that mark.
func TestUnstatedDirectionStaysOnADeclaredCurrent(t *testing.T) {
	site := openQualitySite(t, hostInstance("one", "can0", qualityV104))
	site.feed(t, site.input(t, "can0"), stdReplayFrame(0x313, 0x14, 0xBE, 0xFF, 0xF6, 0, 0, 85, 0))
	for name, one := range site.graph(t) {
		signed := one.fact.Key.FactID == packCurrentFact || one.fact.Key.FactID == packPowerFact
		if one.fact.Quality.DirectionUnstated() != signed {
			t.Errorf("%s has reasons %v", name, one.fact.Quality.Reasons)
		}
		if one.quality() != "qualified/promoted" {
			t.Errorf("%s is %s", name, one.quality())
		}
	}
}

// TestUncertainReadsGiveNoConsumerValue gives records whose mapping is a
// hypothesis, whose subject is not declared or whose form is wrong.
func TestUncertainReadsGiveNoConsumerValue(t *testing.T) {
	undeclared := `{"profile":"gree-vrf-can","cache_age":2000000000,"units":[{"anchor":"terminal","unit":32}]}`
	room := extReplayFrame(greeDataID(32, 0x20), 0, 123)
	for _, tc := range []struct {
		name, options string
		frames        []replay.Frame
		// kept names the facts that stay in the graph as candidates.
		kept []string
	}{
		{"addressed monitor grade", profileWatch, []replay.Frame{extReplayFrame(0x04010001, 0x64, 0, 0x3a, 0x75, 0, 0, 0, 0)},
			[]string{"can/one/battery storage.pack.current", "can/one/battery storage.pack.voltage"}},
		{"release-11 average temperature grade",
			`{"profile":"growatt-bms-can-pcs","cache_age":2000000000,"pcs":` + strings.Replace(pcsSelectionJSON, `"0006"`, `"0011"`, 1) + `,"context":[` + acceptedContext() + `]}`,
			[]replay.Frame{stdReplayFrame(0x313, 0x14, 0xBE, 0, 0x64, 0, 0xF0, 85, 99)},
			[]string{"can/one/pack storage.temperature.pack"}},
		{"malformed length", qualityV104, []replay.Frame{stdReplayFrame(0x313, 0x14, 0xBE, 0, 0x64, 0, 0xF0, 85)}, nil},
		{"no declared zone", undeclared, []replay.Frame{greeClass(32, 0x40, 0x60), room}, nil},
		{"no decoded device class", qualityGree, []replay.Frame{room}, nil},
		{"another unit", qualityGree, []replay.Frame{greeClass(32, 0x40, 0x60), extReplayFrame(greeDataID(33, 0x20), 0, 123)}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			site := openQualitySite(t, hostInstance("one", "can0", tc.options))
			site.feed(t, site.input(t, "can0"), tc.frames...)
			var kept []string
			for name, one := range site.graph(t) {
				if one.quality() == "candidate/unpromoted" {
					kept = append(kept, name)
				} else if one.eligible() && tc.kept == nil {
					t.Errorf("%s reaches the consumer", name)
				}
			}
			slices.Sort(kept)
			if !slices.Equal(kept, tc.kept) {
				t.Fatalf("candidates %v, want %v", kept, tc.kept)
			}
		})
	}
}

// TestDeclaredQualityFollowsItsInstance runs two sources beside each other. A
// stopped one leaves current output alone, its replacement starts without a
// value, and a state that a later record no longer gives is withdrawn.
func TestDeclaredQualityFollowsItsInstance(t *testing.T) {
	const (
		room      = "can/cooling/thermal-system/room thermal.measurement.air_temperature"
		direction = "can/storage/battery storage.status.charge_direction"
		operating = "can/storage/battery storage.status.operating"
		charge    = "can/storage/battery storage.limit.charge_current"
		discharge = "can/storage/battery storage.limit.discharge_current"
	)
	status := func(state byte) replay.Frame {
		return stdReplayFrame(0x311, 0x02, 0x30, 0x01, 0xF5, 0x03, 0xE9, 0x00, state)
	}
	site := openQualitySite(t, hostInstance("cooling", "can0", qualityGree), hostInstance("storage", "can1", qualityV104))
	site.feed(t, site.input(t, "can0"), greeClass(32, 0x40, 0x60), extReplayFrame(greeDataID(32, 0x20), 0, 123))
	storage := site.input(t, "can1")
	site.feed(t, storage, status(2))
	before := site.graph(t)
	requireEligible(t, before, room, operating, charge, discharge)
	requireHeldDirection := func(graph map[string]committed, want string) {
		t.Helper()
		one, ok := graph[direction]
		if !ok || one.quality() != "qualified/unpromoted" || storageText(t, one.fact.Value) != want {
			t.Errorf("direction %+v, want %s without promotion", one, want)
		}
	}
	requireHeldDirection(before, "charging")

	site.feed(t, storage, status(1))
	standby := site.graph(t)
	requireEligible(t, standby, room, operating, charge, discharge)
	if one, ok := standby[direction]; ok {
		t.Errorf("standby leaves the direction %+v", one)
	}

	// Soft start has a direction and no operating status, so the status ends
	// inside its fresh time.
	site.feed(t, storage, status(2))
	requireEligible(t, site.graph(t), room, operating, charge, discharge)
	site.feed(t, storage, status(0))
	starting := site.graph(t)
	requireEligible(t, starting, room, charge, discharge)
	requireHeldDirection(starting, "starting")
	if one, ok := starting[operating]; ok {
		t.Errorf("soft start leaves the operating status %+v", one)
	}

	site.change(t, "storage", life.MethodStop, life.ObservedStopped)
	stopped := site.graph(t)
	requireEligible(t, stopped, room)

	site.change(t, "storage", life.MethodStart, life.ObservedRunning)
	replacement := site.input(t, "can1")
	requireEligible(t, site.graph(t), room)
	site.feed(t, replacement, status(3))
	after := site.graph(t)
	requireEligible(t, after, room, operating, charge, discharge)
	requireHeldDirection(after, "discharging")
	if *after[direction].fact.DriverGeneration == *before[direction].fact.DriverGeneration && *after[direction].fact.SourceEpochID == *before[direction].fact.SourceEpochID {
		t.Error("the replacement publishes under the earlier generation")
	}
	if after[room].fact.Revision != before[room].fact.Revision {
		t.Error("the peer was published again")
	}
}

// boundRow is one binding that the factory evaluates for a gate profile.
type boundRow struct {
	profile string
	binding roweval.BindingRow
}

func boundRows() []boundRow {
	var out []boundRow
	add := func(profile string, bindings ...[]roweval.BindingRow) {
		for _, list := range bindings {
			for _, binding := range list {
				if binding.Read != nil {
					out = append(out, boundRow{profile, binding})
				}
			}
		}
	}
	add("v1_04", bms.V104PublicationBindings(), cellsOf(bms.CellBindings(), bms.Profile+"."))
	add("v1_08", bms.V108PublicationBindings(), cellsOf(bms.CellBindings(), bms.V108Profile+"."))
	add("common", bms.CommonTable(bms.ScopeMember).Bindings)
	add("pcs_standard", pcs.BoundTable().Bindings, cellsOf(link.PCSBindings(), "growatt.bms.pcs.standard.319."), cellsOf(link.PCSBindings(), "growatt.bms.pcs.standard.327."))
	add("pcs_extended", pcs.BoundExtendedTable().Bindings, pcs.ExtendedCellBindings())
	add("pcs_parallel", cellsOf(link.PCSBindings(), "growatt.bms.pcs.parallel.327."))
	add("link", link.Bindings(), link.CellBindings())
	for identifier := uint32(0x04010000); identifier <= 0x04170000; identifier += 0x10000 {
		add("monitor", bms.MonitorTable(identifier).Bindings)
	}
	return out
}

// TestDeclaredRowsFollowTheMappingGate compares each binding with the grade of
// the committed gate for its profile, frame and element. A row that the gate
// does not grade Proven, or that the gate does not know, must not be declared,
// and a declared row must be one the factory binds.
func TestDeclaredRowsFollowTheMappingGate(t *testing.T) {
	var gate struct {
		Profiles []struct {
			ID     string `json:"id"`
			Fields []struct {
				Frame       string `json:"frame"`
				Element     string `json:"element"`
				Grade       string `json:"grade"`
				Disposition string `json:"disposition"`
				Emitted     bool   `json:"emitted"`
			} `json:"fields"`
		} `json:"profiles"`
	}
	if err := json.Unmarshal(readRepositoryFile(t, "mapping-gates", "growatt-bms-can-storage.json"), &gate); err != nil {
		t.Fatal(err)
	}
	type mapped struct{ frame, element string }
	grades := map[string]map[mapped]string{}
	for _, profile := range gate.Profiles {
		grades[profile.ID] = map[mapped]string{}
		for _, field := range profile.Fields {
			if !field.Emitted || field.Disposition != "mapped" {
				continue
			}
			key := mapped{strings.ToUpper(strings.TrimPrefix(field.Frame, "0x")), field.Element}
			if earlier, ok := grades[profile.ID][key]; ok && earlier != field.Grade {
				t.Fatalf("%s grades %v twice", profile.ID, key)
			}
			grades[profile.ID][key] = field.Grade
		}
	}
	// The qualified pack observations have no grade and no frame column.
	observed := map[string]bool{
		"storage.pack.power": true, "storage.status.operating": true, "storage.status.protection": true,
		"storage.status.warning": true, "storage.status.faults": true, "storage.status.charge_faults": true,
	}
	published := gatePublication(t)
	bound := map[string]bool{}
	for _, row := range boundRows() {
		id, element := row.binding.NativeID, string(row.binding.Read.Fact.ID)
		if element == "storage.pack.power" {
			id = strings.TrimSuffix(id, "pack_voltage") + "pack_power"
		}
		bound[id] = true
		grade := ""
		for key, value := range grades[row.profile] {
			if key.element == element && strings.Contains(strings.ToUpper(row.binding.SpecRef), key.frame) {
				grade = value
			}
		}
		if grade == "" && observed[element] && slices.Contains(published[row.profile], element) {
			grade = "Proven"
		}
		if grade == "" {
			t.Errorf("the gate states no grade for %s of %s", element, id)
		}
		if growattDeclaredRows[id] != (grade == "Proven") {
			t.Errorf("%s has the grade %s and is declared %t", id, grade, growattDeclaredRows[id])
		}
	}
	for id := range growattDeclaredRows {
		if !bound[id] {
			t.Errorf("%s is declared and the factory binds no such row", id)
		}
	}
}

// TestDeclaredPointsAreTheGreeReadRows holds the points to the read rows of the
// published thermal correspondence, which has one row for each.
func TestDeclaredPointsAreTheGreeReadRows(t *testing.T) {
	rows := gree.ReadRows()
	for _, row := range rows {
		if !greeDeclaredPoints[row.Point] {
			t.Errorf("read row %s is not declared", row.Point)
		}
	}
	if len(rows) != len(greeDeclaredPoints) {
		t.Errorf("%d declared points for %d read rows", len(greeDeclaredPoints), len(rows))
	}
	other := semreg.FactCandidate{Key: semreg.FactKey{FactID: gree.ZoneHumidity}, Quality: semreg.Quality{
		Qualification: semreg.QualificationCandidate, Promotion: semreg.PromotionUnpromoted}}
	for _, point := range []gree.Coordinate{
		{Type: 0x21, Start: 0x09, Kind: canbusreg.GreeVRFDictionaryByte},
		{Type: 0x20, Start: 0x0a, Kind: canbusreg.GreeVRFDictionaryByte},
		{Type: 0x20, Start: 0x09, Kind: canbusreg.GreeVRFDictionaryBit},
	} {
		if got := declareGreeQuality(point, other); got.Quality.Qualification != semreg.QualificationCandidate || got.Quality.Promotion != semreg.PromotionUnpromoted {
			t.Errorf("point %+v is declared", point)
		}
	}
}

// TestPromotedElementsAreBoundAndTheOthersAreNamed: a new bound element is
// neither promoted nor held without a decision here.
func TestPromotedElementsAreBoundAndTheOthersAreNamed(t *testing.T) {
	bound := map[semreg.DefinitionID]bool{}
	for _, row := range boundRows() {
		bound[row.binding.Read.Fact.ID] = true
	}
	for _, row := range gree.ReadRows() {
		bound[row.Field] = true
	}
	var held []string
	for element := range bound {
		if !promotedElements[element] {
			held = append(held, string(element))
		}
	}
	slices.Sort(held)
	want := []string{
		"storage.capacity.full_charge", "storage.capacity.remaining", "storage.cell.voltage_maximum", "storage.cell.voltage_minimum",
		"storage.status.charge_direction", "thermal.mode.terminal_unit", "thermal.status.terminal_unit_fault", "thermal.status.terminal_unit_operation",
	}
	if !slices.Equal(held, want) {
		t.Errorf("elements without promotion %v, want %v", held, want)
	}
	for element := range promotedElements {
		if !bound[element] {
			t.Errorf("%s is promoted and no row gives it", element)
		}
	}
}

// TestDisagreeingUnitsOfOneZoneGiveNoConsumerValue: two indoor units that the
// installer declares for one zone measure different temperatures. Both stay in
// the graph under an open conflict, and neither is the value of the zone.
func TestDisagreeingUnitsOfOneZoneGiveNoConsumerValue(t *testing.T) {
	site := openQualitySite(t, hostInstance("one", "can0", `{"profile":"gree-vrf-can","cache_age":2000000000,"units":[`+
		`{"anchor":"a","unit":32,"zones":[{"zone":"room","basis":"s","priority":1}]},`+
		`{"anchor":"b","unit":33,"zones":[{"zone":"room","basis":"s","priority":2}]}]}`))
	input := site.input(t, "can0")
	const room = "can/one/thermal-system/room thermal.measurement.air_temperature"
	site.feed(t, input, greeClass(32, 0x40, 0x60), greeClass(33, 0x41, 0x60), extReplayFrame(greeDataID(32, 0x20), 0, 123))
	requireEligible(t, site.graph(t), room)
	site.feed(t, input, extReplayFrame(greeDataID(33, 0x20), 0, 130))
	graph := site.graph(t)
	requireEligible(t, graph)
	if one := graph[room]; one.alone || !one.conflict || one.quality() != "qualified/promoted" {
		t.Errorf("zone temperature %+v, want two declared candidates in conflict", one)
	}
}

// TestGreeValueThatNoLongerHoldsIsWithdrawn: a later record of the same point
// that gives no value, or an identity without a class, takes the earlier value
// at once and not at the end of its age. The other values stay, and a later
// observation is published again. A class holds only in its own unit range, so the
// profile word of an outdoor unit at an indoor address, or the other way round, gives
// no class: the resource keeps its identifier and kind, a late record of the earlier
// unit brings nothing back, and the host still takes the next value of the peer.
func TestGreeValueThatNoLongerHoldsIsWithdrawn(t *testing.T) {
	const (
		options = `{"profile":"gree-vrf-can","cache_age":2000000000,"units":[` +
			`{"anchor":"terminal","unit":32,"zones":[{"zone":"room","basis":"supply","priority":1}]},` +
			`{"anchor":"module","unit":8},{"anchor":"other","unit":9}]}`
		room      = "can/one/thermal-system/room thermal.measurement.air_temperature"
		setpoint  = "can/one/thermal-system/room thermal.setpoint.temperature_setpoint"
		operation = "can/one/gree-equipment/module thermal.status.heat_generator_operation"
		peer      = "can/one/gree-equipment/other thermal.status.heat_generator_operation"
		fault     = "can/one/gree-equipment/module thermal.status.heat_generator_fault"
	)
	indoor, module, other := greeClass(32, 0x40, 0x60), greeClass(8, 0x30, 0x60), greeClass(9, 0x30, 0x60)
	air := extReplayFrame(greeDataID(32, 0x20), 0, 123)
	target := extReplayFrame(greeDataID(32, 0x73), 0, 230, 0)
	for _, tc := range []struct {
		name          string
		first         []replay.Frame
		before        []string
		last          replay.Frame
		after         []string
		again         []replay.Frame
		withdrawnName string
		// late are records after the last one that leave the same values. The
		// final one is a new value of peer.
		late []replay.Frame
		peer string
	}{
		{
			name: "zero running capacity", first: []replay.Frame{module, other, extReplayFrame(greeDataID(8, 0x31), 0x85, 100, 0), extReplayFrame(greeDataID(9, 0x31), 0x85, 100, 0)},
			before: []string{operation, peer}, last: extReplayFrame(greeDataID(8, 0x31), 0x85, 0, 0), after: []string{peer},
			again: []replay.Frame{extReplayFrame(greeDataID(8, 0x31), 0x85, 50, 0)}, withdrawnName: operation,
		},
		{
			name: "zero running capacity in the other family", first: []replay.Frame{module, other, extReplayFrame(greeAddressedID(8, 0x31), 0x85, 100, 0), extReplayFrame(greeDataID(9, 0x31), 0x85, 100, 0)},
			before: []string{operation, peer}, last: extReplayFrame(greeDataID(8, 0x31), 0x85, 0, 0), after: []string{peer},
			again: []replay.Frame{extReplayFrame(greeDataID(8, 0x31), 0x85, 50, 0)}, withdrawnName: operation,
		},
		{
			// The byte from 83 ends at 8a. Its clear state needs the flag at 8b.
			name: "clear fault without its non-halt flag", first: []replay.Frame{module, extReplayFrame(greeDataID(8, 0x31), 0x85, 100, 0), extReplayFrame(greeDataID(8, 0x1e), 0x83, 0x80)},
			before: []string{operation, fault}, last: extReplayFrame(greeDataID(8, 0x1e), 0x83, 0), after: []string{operation},
			again: []replay.Frame{extReplayFrame(greeDataID(8, 0x1e), 0x83, 0x80)}, withdrawnName: fault,
		},
		{
			name: "only indoor unit without a class", first: []replay.Frame{indoor, air},
			before: []string{room}, last: greeClass(32, 0x93, 0x60), after: nil,
			again: []replay.Frame{greeClass(32, 0x41, 0x60), air}, withdrawnName: room,
		},
		{
			name: "indoor unit without a class beside a module", first: []replay.Frame{indoor, module, air, target, extReplayFrame(greeDataID(8, 0x31), 0x85, 100, 0)},
			before: []string{room, setpoint, operation}, last: greeClass(32, 0x93, 0x60), after: []string{operation},
			again: []replay.Frame{greeClass(32, 0x41, 0x60), air, target}, withdrawnName: room,
		},
		{
			name: "outdoor word at an indoor address", first: []replay.Frame{indoor, module, air, extReplayFrame(greeDataID(8, 0x31), 0x85, 100, 0)},
			before: []string{room, operation}, last: greeClass(32, 0x30, 0x60), after: []string{operation},
			late: []replay.Frame{air, extReplayFrame(greeDataID(8, 0x31), 0x85, 50, 0)}, peer: operation,
			again: []replay.Frame{greeClass(32, 0x41, 0x60), air}, withdrawnName: room,
		},
		{
			name: "indoor word at an outdoor address", first: []replay.Frame{indoor, module, air, extReplayFrame(greeDataID(8, 0x31), 0x85, 100, 0)},
			before: []string{room, operation}, last: greeClass(8, 0x40, 0x60), after: []string{room},
			late: []replay.Frame{extReplayFrame(greeDataID(8, 0x31), 0x85, 100, 0), extReplayFrame(greeDataID(32, 0x20), 0, 130)}, peer: room,
			again: []replay.Frame{module, extReplayFrame(greeDataID(8, 0x31), 0x85, 50, 0)}, withdrawnName: operation,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			site := openQualitySite(t, hostInstance("one", "can0", options))
			input := site.input(t, "can0")
			site.feed(t, input, tc.first...)
			before := site.graph(t)
			requireEligible(t, before, tc.before...)
			site.feed(t, input, tc.last)
			graph := site.graph(t)
			requireEligible(t, graph, tc.after...)
			if one, ok := graph[tc.withdrawnName]; ok {
				t.Errorf("%s stays in the graph as %+v", tc.withdrawnName, one)
			}
			if tc.peer != "" {
				held := graph[tc.peer].fact
				if !reflect.DeepEqual(held, before[tc.peer].fact) {
					t.Errorf("the peer has %+v, want the unchanged %+v", held, before[tc.peer].fact)
				}
				site.feed(t, input, tc.late...)
				graph = site.graph(t)
				requireEligible(t, graph, tc.after...)
				if one, ok := graph[tc.withdrawnName]; ok {
					t.Errorf("a late record brings %s back as %+v", tc.withdrawnName, one)
				}
				if reflect.DeepEqual(graph[tc.peer].fact.Evidence, held.Evidence) {
					t.Error("the host does not take the next value of the peer")
				}
				if !reflect.DeepEqual(graph[tc.peer].member.Resources, before[tc.peer].member.Resources) {
					t.Errorf("resources %+v, want the unchanged %+v", graph[tc.peer].member.Resources, before[tc.peer].member.Resources)
				}
			}
			site.feed(t, input, tc.again...)
			requireEligible(t, site.graph(t), tc.before...)
		})
	}
}

// TestGreeReplayGivesWhatAKnownClassGives: the class arrives after the records.
// A running capacity of one family and a later zero of the other give no fact.
// The power bit of one family gives the earlier mode of that family a state,
// although the other family has observed the mode since without a power bit of
// its own. Two modules report their fault bit and its non-halt flag in both
// families: after each record the facts of a class that arrives before, between or
// after the records have the value, receipt, evidence, origin, quality and
// eligibility of a class known from the start.
func TestGreeReplayGivesWhatAKnownClassGives(t *testing.T) {
	site := openQualitySite(t, hostInstance("one", "can0", qualityGree))
	site.feed(t, site.input(t, "can0"),
		extReplayFrame(greeAddressedID(8, 0x31), 0x85, 100, 0), extReplayFrame(greeDataID(8, 0x31), 0x85, 0, 0), greeClass(8, 0x30, 0x60))
	if graph := site.graph(t); len(graph) != 0 {
		t.Errorf("facts %v from a zero capacity", graph)
	}

	const mode = "can/one/gree-equipment/terminal thermal.mode.terminal_unit"
	class := greeClass(32, 0x40, 0x60)
	cool, heat := extReplayFrame(greeAddressedID(32, 0x21), 0, 1), extReplayFrame(greeDataID(32, 0x21), 0, 4)
	power := extReplayFrame(greeAddressedID(32, 0x1f), 0, 1)
	for name, frames := range map[string][]replay.Frame{
		"class first": {class, cool, heat, power},
		"class last":  {cool, heat, power, class},
	} {
		site := openQualitySite(t, hostInstance("one", "can0", qualityGree))
		input := site.input(t, "can0")
		for _, frame := range frames {
			site.clock.elapsed.Add(int64(time.Millisecond))
			site.feed(t, input, frame)
		}
		one, ok := site.graph(t)[mode]
		if !ok {
			t.Errorf("%s: the records give no mode", name)
		} else if got := one.fact.Value.Symbol.Token; got != "thermal.mode.terminal_unit.cool" {
			t.Errorf("%s: mode %q, want cool", name, got)
		}
	}

	const (
		field          = " thermal.status.heat_generator_fault"
		module, other  = "can/one/gree-equipment/module" + field, "can/one/gree-equipment/other" + field
		present, clear = "thermal.status.heat_generator_fault.present", "thermal.status.heat_generator_fault.clear"
		soon, late     = time.Millisecond, 1200 * time.Millisecond
	)
	options := strings.Replace(qualityGree, `{"anchor":"module","unit":8}`, `{"anchor":"module","unit":8},{"anchor":"other","unit":9}`, 1)
	data, addressed := greeDataID(8, 0x1e), greeAddressedID(8, 0x1e)
	otherData, otherAddressed := greeDataID(9, 0x1e), greeAddressedID(9, 0x1e)
	for _, tc := range []struct {
		name    string
		wait    time.Duration
		records []replay.Frame
		want    map[string]string
	}{
		{"set flag of one family, then clear flag of the other", soon, []replay.Frame{
			extReplayFrame(data, 0x83, 0), extReplayFrame(addressed, 0x83, 0, 1), extReplayFrame(data, 0x8b, 1), extReplayFrame(addressed, 0x8b, 0),
		}, map[string]string{module: clear}},
		{"clear flag of one family, then set flag of the other", soon, []replay.Frame{
			extReplayFrame(data, 0x83, 0), extReplayFrame(addressed, 0x83, 0, 1), extReplayFrame(addressed, 0x8b, 0), extReplayFrame(data, 0x8b, 1),
		}, map[string]string{module: present}},
		{"set and clear flags after the fault aged", late, []replay.Frame{
			extReplayFrame(data, 0x83, 0), extReplayFrame(addressed, 0x83, 0, 1), extReplayFrame(data, 0, 0), extReplayFrame(data, 0x8b, 1), extReplayFrame(addressed, 0x8b, 0),
		}, map[string]string{module: present}},
		{"flag without a fault bit of its family", soon, []replay.Frame{
			extReplayFrame(addressed, 0x83, 0, 1), extReplayFrame(data, 0x8b, 1), extReplayFrame(addressed, 0x8b, 0),
		}, map[string]string{module: clear}},
		{"two modules with the opposite order", soon, []replay.Frame{
			extReplayFrame(data, 0x83, 0), extReplayFrame(otherData, 0x83, 0), extReplayFrame(addressed, 0x83, 0, 1), extReplayFrame(otherAddressed, 0x83, 0, 1),
			extReplayFrame(data, 0x8b, 1), extReplayFrame(otherAddressed, 0x8b, 0), extReplayFrame(addressed, 0x8b, 0), extReplayFrame(otherData, 0x8b, 1),
		}, map[string]string{module: clear, other: present}},
	} {
		var first []map[string]string // the facts after each record with a known class
		for known := range len(tc.records) + 1 {
			site := openQualitySite(t, hostInstance("one", "can0", options))
			input := site.input(t, "can0")
			for n := range len(tc.records) + 1 {
				if n > 0 {
					site.clock.elapsed.Add(int64(tc.wait))
					site.feed(t, input, tc.records[n-1])
				}
				if n < known {
					if graph := site.graph(t); len(graph) != 0 {
						t.Errorf("%s: facts %v before the class", tc.name, graph)
					}
					continue
				}
				if n == known {
					site.feed(t, input, greeClass(8, 0x30, 0x60), greeClass(9, 0x30, 0x60))
				}
				state, tokens := map[string]string{}, map[string]string{}
				for name, one := range site.graph(t) {
					// The identifiers name the session of the host, and the revision counts its commits.
					raw, err := json.Marshal([]any{one.fact.Value, one.fact.Times, one.fact.Quality, one.fact.Evidence, one.fact.Origin.Kind, one.fact.Origin.Evidence})
					if err != nil {
						t.Fatal(err)
					}
					state[name] = fmt.Sprintf("%s eligible %t conflict %t source %s", raw, one.eligible(), one.conflict, one.source)
					if one.eligible() {
						tokens[name] = one.fact.Value.Symbol.Token
					}
				}
				if known == 0 {
					first = append(first, state)
				} else if !maps.Equal(state, first[n]) {
					t.Errorf("%s: class after %d, record %d gives\n%v\nwant the facts of a known class\n%v", tc.name, known, n, state, first[n])
				}
				if n == len(tc.records) && !maps.Equal(tokens, tc.want) {
					t.Errorf("%s: class after %d gives %v, want %v", tc.name, known, tokens, tc.want)
				}
			}
		}
	}
}

// TestGreeSupersededFaultStaysWithdrawn: the two identifier families observe the
// overall fault bit of one module. A later non-halt flag of one family gives no
// state from a fault bit that the other family has since observed again, and it
// does not give a later fault the receipt of an earlier observation, which can be
// older than the cache age of 2 s. A set flag after the fault bits have reached that
// age gives a fault with its own receipt. Each state is in current output and cites the
// record with the given index. Its receipt is not older than that of a state before
// it, withdrawn or not: the source table of the host drops an older one. The records give the same state whether the class
// arrives before, between or after them.
func TestGreeSupersededFaultStaysWithdrawn(t *testing.T) {
	const fault = "can/one/gree-equipment/module thermal.status.heat_generator_fault"
	addressed := func(span ...byte) replay.Frame { return extReplayFrame(greeAddressedID(8, 0x1e), span...) }
	broadcast := func(span ...byte) replay.Frame { return extReplayFrame(greeDataID(8, 0x1e), span...) }
	const present, clear = "thermal.status.heat_generator_fault.present", "thermal.status.heat_generator_fault.clear"
	const soon, late, second = time.Millisecond, 1200 * time.Millisecond, time.Second
	other := broadcast(0, 0) // covers neither the fault bit nor its flag
	type step struct {
		frame replay.Frame
		want  string
		cites int
	}
	for _, tc := range []struct {
		name  string
		wait  time.Duration
		steps []step
	}{
		{"earlier fault", soon, []step{
			{addressed(0x83, 0x80), present, 0}, {broadcast(0x83, 0), "", 0}, {addressed(0x8b, 0), "", 0},
		}},
		{"earlier clear state", soon, []step{
			{addressed(0x83, 0), "", 0}, {broadcast(0x83, 0x80), present, 1}, {addressed(0x8b, 0), present, 1},
		}},
		{"non-halt fault and its end", soon, []step{
			{addressed(0x83, 0x80), present, 0}, {broadcast(0x83, 0), "", 0}, {addressed(0x8b, 1), present, 2}, {addressed(0x8b, 0), "", 0},
		}},
		{"one family", soon, []step{
			{addressed(0x83, 0), "", 0}, {addressed(0x8b, 0), clear, 1}, {addressed(0x8b, 1), present, 2},
		}},
		{"stale fault and a later one", late, []step{
			{addressed(0x83, 0x80), present, 0}, {broadcast(0x83, 0x80), present, 1}, {addressed(0x8b, 1), present, 1},
		}},
		{"stale fault and a later non-halt fault", late, []step{
			{addressed(0x83, 0x80), present, 0}, {broadcast(0x83, 0, 1), present, 1}, {addressed(0x8b, 1), present, 1},
		}},
		{"stale clear state and a later fault", late, []step{
			{addressed(0x83, 0), "", 0}, {broadcast(0x83, 0x80), present, 1}, {addressed(0x8b, 1), present, 1},
		}},
		{"non-halt fault after a clear state", soon, []step{
			{addressed(0x83, 0x80), present, 0}, {broadcast(0x83, 0, 0), clear, 1}, {addressed(0x8b, 1), present, 2},
			{addressed(0x8b, 0), "", 0}, {broadcast(0x8b, 0), "", 0}, {broadcast(0x83, 0, 0), clear, 5},
		}},
		{"stale fault and a non-halt fault after a clear state", late, []step{
			{addressed(0x83, 0x80), present, 0}, {broadcast(0x83, 0, 0), clear, 1}, {addressed(0x8b, 1), present, 2},
		}},
		{"non-halt faults of both families after a clear state", soon, []step{
			{addressed(0x83, 0), "", 0}, {broadcast(0x83, 0, 0), clear, 1}, {addressed(0x8b, 1), present, 2},
			{broadcast(0x8b, 1), present, 3}, {addressed(0x8b, 0), present, 3}, {broadcast(0x8b, 0), "", 0}, {broadcast(0x83, 0x80), present, 6},
		}},
		{"non-halt fault after the faults of both families aged", 2 * second, []step{
			{addressed(0x83, 0x80), present, 0}, {broadcast(0x83, 0x80), present, 1}, {addressed(0x8b, 1), present, 2},
			{addressed(0x8b, 1), present, 3}, {addressed(0x8b, 0), "", 0}, {broadcast(0x83, 0x80), present, 5},
		}},
		{"non-halt fault after the fault of its own family aged", 2 * second, []step{
			{addressed(0x83, 0x80), present, 0}, {addressed(0x8b, 1), present, 1}, {addressed(0x83, 0, 0), clear, 2},
		}},
		{"non-halt fault after aged faults and a clear flag of the other family", second, []step{
			{addressed(0x83, 0x80), present, 0}, {broadcast(0x83, 0x80), present, 1}, {other, present, 1},
			{addressed(0x8b, 1), present, 3}, {broadcast(0x8b, 0), present, 3}, {addressed(0x8b, 0), "", 0},
		}},
		{"non-halt faults of both families after aged faults", second, []step{
			{addressed(0x83, 0x80), present, 0}, {broadcast(0x83, 0x80), present, 1}, {other, present, 1},
			{addressed(0x8b, 1), present, 3}, {broadcast(0x8b, 1), present, 4}, {addressed(0x8b, 1), present, 4},
			{addressed(0x8b, 1), present, 6}, {addressed(0x8b, 0), "", 0},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The class arrives after the first known records.
			for known := range len(tc.steps) + 1 {
				site := openQualitySite(t, hostInstance("one", "can0", qualityGree))
				input := site.input(t, "can0")
				var held uint64
				for n := range len(tc.steps) + 1 {
					if n == known {
						site.feed(t, input, greeClass(8, 0x30, 0x60))
					}
					if n > 0 && n >= known {
						step, got := tc.steps[n-1], ""
						if one, ok := site.graph(t)[fault]; ok {
							got = one.fact.Value.Symbol.Token
							receipt, err := strconv.ParseUint(string(one.fact.Times.ReceiptMonotonic.Nanoseconds), 10, 64)
							if err != nil || receipt < held {
								t.Errorf("class after %d, record %d: the host drops the fault %q with the receipt %d (%v) after %d", known, n-1, got, receipt, err, held)
							}
							held = receipt
							if !one.eligible() {
								t.Errorf("class after %d, record %d: the fault %q is not in current output", known, n-1, got)
							}
							if cited := tc.steps[step.cites].frame; !slices.Contains(one.fact.Evidence, frameEvidence(rawRecord(cited))) {
								t.Errorf("class after %d, record %d: evidence %+v leaves out record %d", known, n-1, one.fact.Evidence, step.cites)
							}
						}
						if got != step.want {
							t.Fatalf("class after %d, record %d gives the fault %q, want %q", known, n-1, got, step.want)
						}
					}
					if n < len(tc.steps) {
						site.clock.elapsed.Add(int64(tc.wait))
						site.feed(t, input, tc.steps[n].frame)
					}
				}
			}
		})
	}
}

// TestGreeStandingFaultOfEitherFamily: the overall fault bit of a module is clear in
// both identifier families, and their non-halt flags are set, cleared and aged in
// turn. A clear or aged flag of one family ends no live fault of the other, which
// keeps its own receipt and frames. A flag set while the last bit gives a fresh fault
// adds none, so that bit decides after its own flag clears. Each case runs with
// either family first, and with the class before, between and after the records. A
// source table of the host serves each state that the graph holds.
func TestGreeStandingFaultOfEitherFamily(t *testing.T) {
	const module, fault = "can/one/gree-equipment/module", "thermal.status.heat_generator_fault"
	const present, clear = fault + ".present", fault + ".clear"
	const soon, second = time.Millisecond, time.Second
	const first, other = 0, 1
	node := semdriver.NodeRef{Bridge: "bridge.synthetic", ID: module}
	type step struct {
		family  int
		span    []byte
		wait    time.Duration
		want    string // the token in current output
		receipt int    // the record whose receipt the state has
		cites   []int  // the records whose frames it cites
	}
	bit, set, unset, elsewhere := []byte{0x83, 0}, []byte{0x8b, 1}, []byte{0x8b, 0}, []byte{0, 0}
	for _, tc := range []struct {
		name  string
		steps []step
	}{
		{"a fresh overall bit cannot revive an expired set flag", []step{
			{first, bit, soon, "", 0, nil}, {first, set, 3 * second, present, 1, []int{0, 1}},
			{first, bit, 3 * second, "", 0, nil}, {first, unset, soon, clear, 2, []int{2, 3}},
		}},
		{"a clear flag cannot revive an expired set overall bit", []step{
			{first, []byte{0x83, 0x80}, soon, present, 0, []int{0}}, {first, unset, 3 * second, "", 0, nil},
		}},
		{"a clear flag stops contributing at the cache boundary", []step{
			{first, unset, soon, "", 0, nil}, {first, bit, 2 * second, "", 0, nil},
			{first, []byte{0x83, 0x80}, soon, present, 2, []int{2}},
		}},
		{"the other family can raise a fault after the last bit loses its flag", []step{
			{first, bit, soon, "", 0, nil}, {other, bit, soon, "", 0, nil}, {other, set, soon, present, 1, []int{1, 2}},
			{other, bit, second, present, 3, []int{2, 3}}, {first, set, second, present, 4, []int{0, 4}},
		}},
		{"repeated set of the first, clear of the second", []step{
			{first, bit, soon, "", 0, nil}, {other, bit, soon, "", 0, nil},
			{first, set, soon, present, 2, []int{0, 2}}, {other, set, soon, present, 3, []int{1, 2, 3}},
			{first, set, soon, present, 4, []int{0, 3, 4}}, {other, unset, soon, present, 4, []int{0, 4}},
			{first, unset, soon, "", 0, nil}, {other, bit, soon, clear, 7, []int{5, 7}},
		}},
		{"clear of the later flag, twice", []step{
			{first, bit, soon, "", 0, nil}, {other, bit, soon, "", 0, nil},
			{first, set, soon, present, 2, []int{0, 2}}, {other, set, soon, present, 3, []int{1, 2, 3}},
			{other, unset, soon, present, 2, []int{0, 2}}, {other, set, soon, present, 5, []int{1, 2, 5}},
			{other, unset, soon, present, 2, []int{0, 2}}, {first, unset, soon, "", 0, nil},
			{first, set, soon, present, 8, []int{0, 8}},
		}},
		{"clear of the earlier flag", []step{
			{first, bit, soon, "", 0, nil}, {other, bit, soon, "", 0, nil},
			{first, set, soon, present, 2, []int{0, 2}}, {other, set, soon, present, 3, []int{1, 2, 3}},
			{first, unset, soon, present, 3, []int{1, 3}}, {other, unset, soon, "", 0, nil},
		}},
		{"flag beside a fault of the last bit in one record", []step{
			{first, bit, soon, "", 0, nil}, {other, []byte{0x83, 0, 1}, soon, present, 1, []int{1}},
			{first, set, soon, present, 1, []int{1}}, {other, unset, soon, clear, 1, []int{1, 3}},
		}},
		{"flag beside a fault of the last bit", []step{
			{first, bit, soon, "", 0, nil}, {other, bit, soon, "", 0, nil},
			{other, set, soon, present, 1, []int{1, 2}}, {first, set, soon, present, 1, []int{1, 2}},
			{other, unset, soon, clear, 1, []int{1, 4}}, {first, set, soon, present, 5, []int{0, 5}},
		}},
		{"the last bit ages before its flag clears", []step{
			{first, bit, soon, "", 0, nil}, {other, bit, soon, "", 0, nil},
			{other, set, soon, present, 1, []int{1, 2}}, {first, set, 3 * second / 2, present, 1, []int{1, 2}},
			{other, unset, second, present, 3, []int{0, 3}}, {first, unset, soon, "", 0, nil},
		}},
		{"the flag of the second ages, that of the first was repeated", []step{
			{first, bit, soon, "", 0, nil}, {other, bit, soon, "", 0, nil},
			{first, set, soon, present, 2, []int{0, 2}}, {other, set, soon, present, 3, []int{1, 2, 3}},
			{first, set, 3 * second / 2, present, 4, []int{0, 3, 4}}, {first, elsewhere, second, present, 4, []int{0, 3, 4}},
			{other, unset, soon, present, 4, []int{0, 4}},
		}},
		{"the flag of the first ages before the second clears", []step{
			{first, bit, soon, "", 0, nil}, {other, bit, soon, "", 0, nil},
			{first, set, soon, present, 2, []int{0, 2}}, {other, set, 3 * second / 2, present, 3, []int{1, 2, 3}},
			{first, elsewhere, second, present, 3, []int{1, 2, 3}}, {other, unset, soon, "", 0, nil},
		}},
		{"the earlier flag ages at its own receipt", []step{
			{first, bit, soon, "", 0, nil}, {other, bit, soon, "", 0, nil},
			{first, set, soon, present, 2, []int{0, 2}}, {other, set, 3 * second / 2, present, 3, []int{1, 2, 3}},
			{other, unset, soon, present, 2, []int{0, 2}}, {other, elsewhere, second, "", 0, nil},
		}},
	} {
		for order, ids := range [][2]uint32{{greeAddressedID(8, 0x1e), greeDataID(8, 0x1e)}, {greeDataID(8, 0x1e), greeAddressedID(8, 0x1e)}} {
			for known := range len(tc.steps) + 1 {
				t.Run(fmt.Sprintf("%s/order %d/class after %d", tc.name, order, known), func(t *testing.T) {
					t.Parallel()
					site := openQualitySite(t, hostInstance("one", "can0", qualityGree))
					input := site.input(t, "can0")
					table, err := sources.NewTable(func() semreg.MonotonicPoint {
						return semreg.MonotonicPoint{ClockEpochID: "clock-epoch.host", Nanoseconds: semreg.Uint64(fmt.Sprint(site.clock.elapsed.Load()))}
					})
					if err != nil {
						t.Fatal(err)
					}
					frames, receipts := make([]replay.Frame, len(tc.steps)), make([]string, len(tc.steps))
					for n := range len(tc.steps) + 1 {
						if n > 0 {
							one := tc.steps[n-1]
							frames[n-1] = extReplayFrame(ids[one.family], one.span...)
							receipts[n-1] = fmt.Sprint(site.clock.elapsed.Add(int64(one.wait)))
							site.feed(t, input, frames[n-1])
						}
						if n == known {
							site.feed(t, input, greeClass(8, 0x30, 0x60))
						}
						if n == 0 || n < known {
							continue
						}
						want, got := tc.steps[n-1], ""
						one, held := site.graph(t)[module+" "+fault]
						if held && one.eligible() {
							got = one.fact.Value.Symbol.Token
						}
						if got != want.want {
							t.Fatalf("record %d gives %q, want %q", n-1, got, want.want)
						}
						if got == "" {
							continue
						}
						// The table drops a candidate with an older receipt than the one it
						// took before under the same identifier.
						from := semdriver.Source{For: semdriver.Element{Subject: node, Key: one.fact.Key}, Producer: node, PathKey: "1e.8a"}
						if err := errors.Join(table.Declare(from), table.Admit(semdriver.Sample{From: from, Candidate: one.fact}, one.member)); err != nil {
							t.Fatal(err)
						}
						key := sources.KeyOf(semdriver.SourceRef{For: from.For, Producer: node, PathKey: from.PathKey})
						served := table.Element(from.For, map[sources.SourceKey]sources.MemberEvaluation{key: {Member: one.member, View: one.view}})
						if served.Value == nil || served.Value.Symbol.Token != got {
							t.Errorf("record %d: the host serves %+v, want %q", n-1, served.Value, got)
						}
						if receipt := string(one.fact.Times.ReceiptMonotonic.Nanoseconds); receipt != receipts[want.receipt] {
							t.Errorf("record %d: receipt %s, want %s of record %d", n-1, receipt, receipts[want.receipt], want.receipt)
						}
						var cited []semreg.EvidenceRef
						for _, record := range want.cites {
							cited = append(cited, frameEvidence(rawRecord(frames[record])))
						}
						if cited = citeGreeFrames(nil, cited); !slices.Equal(one.fact.Evidence, cited) || !slices.Equal(one.fact.Origin.Evidence, cited) {
							t.Errorf("record %d: evidence %+v and origin %+v, want the frames of %v", n-1, one.fact.Evidence, one.fact.Origin.Evidence, want.cites)
						}
					}
				})
			}
		}
	}
}

// TestGreeReplacementSuppliesItsOwnReadings: another device takes the address of
// an indoor unit. The readings of the earlier device are not its readings, in
// either identifier family and with or without a time without a class. Only the data
// family shows a replacement: the unit of an addressed frame is its destination, so
// another profile word in it ends no reading and takes no class. The setting path
// follows the last complete word of either family: without an indoor class in it, the
// declared owner of the setting sends nothing.
func TestGreeReplacementSuppliesItsOwnReadings(t *testing.T) {
	const room = "can/one/thermal-system/room thermal.measurement.air_temperature"
	indoor, unknown, other := greeClass(32, 0x40, 0x60), greeClass(32, 0x93, 0x60), greeClass(32, 0x41, 0x60)
	addressedOther := extReplayFrame(greeAddressedID(32, 0x10), 4, 0x41, 0x60)
	addressedAir := extReplayFrame(greeAddressedID(32, 0x20), 0, 123)
	const setpoint = "can/one/thermal-system/room thermal.setpoint.temperature_setpoint"
	for name, word := range map[string][2]byte{"another indoor unit": {0x41, 0x60}, "an outdoor unit": {0x30, 0x60}, "no class": {0x93, 0x60}} {
		t.Log("addressed profile word of ", name)
		site := openQualitySite(t, hostInstance("one", "can0", qualityGree))
		input := site.input(t, "can0")
		site.feed(t, input, indoor, extReplayFrame(greeDataID(32, 0x20), 0, 123), extReplayFrame(greeDataID(32, 0x73), 0, 230, 0))
		requireEligible(t, site.graph(t), room, setpoint)
		site.feed(t, input, extReplayFrame(greeAddressedID(32, 0x10), 4, word[0], word[1]))
		requireEligible(t, site.graph(t), room, setpoint)
		// The unit reports its own word and temperature again, and then another word.
		site.feed(t, input, indoor, extReplayFrame(greeDataID(32, 0x20), 0, 124))
		requireEligible(t, site.graph(t), room, setpoint)
		site.feed(t, input, other)
		requireEligible(t, site.graph(t))

		inst := greeReady(t, GreeUnits{{Anchor: "terminal", Unit: 32, Zones: []GreeZoneRelation{{Zone: "room", Basis: "supply", SettingOwner: true}}}})
		clock := liveClock()
		sender := periodic.NewSimulated(clock.Now)
		path, err := NewPath(inst.config, input.identity, sender, clock)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(path.Stop)
		inst.send = path
		zone, err := ZoneKey(testBridge, inst.key, "room").Ref()
		if err != nil {
			t.Fatal(err)
		}
		for n, record := range []struct {
			id    uint32
			word  [2]byte
			sends bool
		}{
			{greeDataID(32, 0x10), [2]byte{0x40, 0x60}, true},
			{greeAddressedID(32, 0x10), word, name == "another indoor unit"},
			{greeDataID(32, 0x10), [2]byte{0x40, 0x60}, true},
		} {
			before, want := len(sender.Frames()), 0
			if record.sends {
				want = 1
			}
			inst.retainGree(greeFrame(t, uint64(n+1), time.Duration(n+1)*time.Millisecond, record.id, []byte{4, record.word[0], record.word[1]}))
			err := path.SendSetTemperature(zone, kelvinOf("29615", -2), nil)
			if sent := len(sender.Frames()) - before; sent != want || (err == nil) != record.sends {
				t.Errorf("%s, record %d: %d setting frames and the error %v, want %d", name, n, sent, err, want)
			}
		}
	}
	for _, tc := range []struct {
		name    string
		reading replay.Frame
		change  []replay.Frame
	}{
		{"after a time without a class", extReplayFrame(greeDataID(32, 0x20), 0, 123), []replay.Frame{unknown, other}},
		{"a reading of the other family", addressedAir, []replay.Frame{unknown, other}},
		{"an identity of the other family", extReplayFrame(greeDataID(32, 0x20), 0, 123), []replay.Frame{unknown, addressedOther}},
		{"a reading in the time without a class", extReplayFrame(greeDataID(32, 0x20), 0, 123), []replay.Frame{unknown, extReplayFrame(greeDataID(32, 0x20), 0, 124), other}},
		{"the first identifier again", extReplayFrame(greeDataID(32, 0x20), 0, 123), []replay.Frame{unknown, indoor}},
		{"without a time without a class", extReplayFrame(greeDataID(32, 0x20), 0, 123), []replay.Frame{other}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			site := openQualitySite(t, hostInstance("one", "can0", qualityGree))
			input := site.input(t, "can0")
			site.feed(t, input, indoor, tc.reading)
			requireEligible(t, site.graph(t), room)
			for n, frame := range tc.change {
				site.clock.elapsed.Add(int64(time.Millisecond))
				site.feed(t, input, frame)
				if one, ok := site.graph(t)[room]; ok {
					t.Fatalf("record %d of the change leaves the temperature %+v", n, one.fact)
				}
			}
			site.feed(t, input, extReplayFrame(greeDataID(32, 0x20), 0, 130))
			graph := site.graph(t)
			requireEligible(t, graph, room)
			if text := storageText(t, graph[room].fact.Value); text != "303.15 unit.kelvin" {
				t.Errorf("the replacement measures %s", text)
			}
			// The same identifier again is the same device.
			site.feed(t, input, tc.change[len(tc.change)-1])
			requireEligible(t, site.graph(t), room)
		})
	}
}

// TestGreeReplacementReportsItsOwnPower: the mode of a replacement waits for its
// own power bit. The bit of the earlier device, clear or set, gives it no mode.
func TestGreeReplacementReportsItsOwnPower(t *testing.T) {
	const mode = "can/one/gree-equipment/terminal thermal.mode.terminal_unit"
	const off, cool = "thermal.mode.terminal_unit.off", "thermal.mode.terminal_unit.cool"
	running := extReplayFrame(greeDataID(32, 0x21), 0, 1)
	for _, tc := range []struct {
		name          string
		earlier, own  byte
		before, after string
	}{
		{"earlier unit off", 0, 1, off, cool},
		{"earlier unit on", 1, 0, cool, off},
	} {
		t.Run(tc.name, func(t *testing.T) {
			site := openQualitySite(t, hostInstance("one", "can0", qualityGree))
			input := site.input(t, "can0")
			token := func(frames ...replay.Frame) string {
				t.Helper()
				site.clock.elapsed.Add(int64(time.Millisecond))
				site.feed(t, input, frames...)
				one, ok := site.graph(t)[mode]
				if !ok {
					return ""
				}
				return one.fact.Value.Symbol.Token
			}
			if got := token(greeClass(32, 0x40, 0x60), extReplayFrame(greeDataID(32, 0x1f), 0, tc.earlier), running); got != tc.before {
				t.Fatalf("mode of the earlier unit %q, want %q", got, tc.before)
			}
			if got := token(greeClass(32, 0x41, 0x60)); got != "" {
				t.Fatalf("the replacement keeps the mode %q", got)
			}
			if got := token(running); got != "" {
				t.Fatalf("the replacement has the mode %q without its own power state", got)
			}
			if got := token(extReplayFrame(greeDataID(32, 0x1f), 0, tc.own)); got != tc.after {
				t.Fatalf("mode of the replacement %q, want %q", got, tc.after)
			}
		})
	}
}

// TestGreeRefusedWithdrawalStaysDue: the publisher refuses the withdrawal of an
// operation that a zero capacity ended. The next record that it takes, of
// another unit, withdraws the operation, and only once.
func TestGreeRefusedWithdrawalStaysDue(t *testing.T) {
	inst := greeReady(t, GreeUnits{{Anchor: "module", Unit: 8}, {Anchor: "other", Unit: 9}})
	pub := &recordingPublisher{}
	var sequence uint64
	publish := func(unit uint32, kind uint32, data ...byte) {
		t.Helper()
		sequence++
		ev := greeFrame(t, sequence, time.Duration(sequence)*time.Millisecond, greeDataID(unit, kind), data)
		inst.retainGree(ev)
		inst.publishReceived(context.Background(), feedSession{pub: pub}, ev)
	}
	refuse := func(err error) {
		pub.mu.Lock()
		defer pub.mu.Unlock()
		pub.commitErr = err
	}
	publish(8, 0x10, 4, 0x30, 0x60)
	publish(9, 0x10, 4, 0x30, 0x60)
	publish(8, 0x31, 0x85, 100, 0)
	active := factByID(pub.snapshot()[len(pub.snapshot())-1].FactUpserts, string(gree.ModuleOperation))
	if active == nil {
		t.Fatal("the running module has no operation")
	}

	refuse(errors.New("commit refused"))
	publish(8, 0x31, 0x85, 0, 0)
	publish(9, 0x31, 0x85, 100, 0)
	refuse(nil)
	committed := len(pub.snapshot())
	publish(9, 0x31, 0x85, 100, 0)
	publish(9, 0x31, 0x85, 100, 0)
	batches := pub.snapshot()[committed:]
	if len(batches) != 2 || !slices.Equal(batches[0].FactWithdrawals, []semreg.CandidateID{active.CandidateID}) || len(batches[1].FactWithdrawals) != 0 {
		t.Fatalf("batches after the refusal %+v, want one withdrawal of %s", batches, active.CandidateID)
	}
	if factByID(batches[0].FactUpserts, string(gree.ModuleOperation)) == nil {
		t.Error("the other module lost its operation")
	}

	// A capacity after a refused withdrawal settles it.
	publish(8, 0x31, 0x85, 100, 0)
	refuse(errors.New("commit refused"))
	publish(8, 0x31, 0x85, 0, 0)
	refuse(nil)
	committed = len(pub.snapshot())
	publish(8, 0x31, 0x85, 50, 0)
	publish(9, 0x31, 0x85, 100, 0)
	for _, batch := range pub.snapshot()[committed:] {
		if len(batch.FactWithdrawals) != 0 {
			t.Errorf("a running module is withdrawn by %+v", batch.FactWithdrawals)
		}
	}
}

// TestRefusedWithdrawalOutlivesARefusedValue: the publisher refuses the
// withdrawal of a replaced unit's temperature and then the first temperature of
// the replacement. The host still holds the earlier temperature, so the next
// record that it takes, of a peer, withdraws it.
func TestRefusedWithdrawalOutlivesARefusedValue(t *testing.T) {
	priority := int32(1)
	inst := greeReady(t, GreeUnits{
		{Anchor: "terminal", Unit: 32, Zones: []GreeZoneRelation{{Zone: "room", Basis: "supply", Priority: &priority}}},
		{Anchor: "module", Unit: 8},
	})
	pub := &recordingPublisher{}
	var sequence uint64
	publish := func(unit uint32, kind uint32, data ...byte) {
		t.Helper()
		sequence++
		ev := greeFrame(t, sequence, time.Duration(sequence)*time.Millisecond, greeDataID(unit, kind), data)
		inst.retainGree(ev)
		inst.publishReceived(context.Background(), feedSession{pub: pub}, ev)
	}
	const air = "thermal.measurement.air_temperature"
	publish(32, 0x10, 4, 0x40, 0x60)
	publish(8, 0x10, 4, 0x30, 0x60)
	publish(32, 0x20, 0, 123)
	earlier := factByID(pub.snapshot()[len(pub.snapshot())-1].FactUpserts, air)
	if earlier == nil {
		t.Fatal("the indoor unit has no temperature")
	}

	pub.commitErr = errors.New("commit refused")
	publish(32, 0x10, 4, 0x41, 0x60)
	publish(32, 0x20, 0, 130)
	pub.commitErr = nil
	committed := len(pub.snapshot())
	publish(8, 0x31, 0x85, 100, 0)
	publish(8, 0x31, 0x85, 100, 0)
	batches := pub.snapshot()[committed:]
	if len(batches) != 2 || !slices.Equal(batches[0].FactWithdrawals, []semreg.CandidateID{earlier.CandidateID}) || len(batches[1].FactWithdrawals) != 0 {
		t.Fatalf("batches after the refusals %+v, want one withdrawal of %s", batches, earlier.CandidateID)
	}

	// The replacement's next temperature is published as a new candidate.
	publish(32, 0x20, 0, 130)
	last := pub.snapshot()[len(pub.snapshot())-1]
	if again := factByID(last.FactUpserts, air); again == nil || again.Revision != "1" || len(last.FactWithdrawals) != 0 {
		t.Errorf("temperature of the replacement %+v with the withdrawals %v", again, last.FactWithdrawals)
	}
}

// TestRefusedGrowattWithdrawalGoesWithTheNextRecord: the publisher refuses the
// soft start that ends an operating status. The next record that it takes is of
// another frame, and withdraws the status once. A status that it takes instead
// settles the withdrawal.
func TestRefusedGrowattWithdrawalGoesWithTheNextRecord(t *testing.T) {
	inst := plannedNamespace(t, "refused", "can0", v104PayloadProfile)
	r := newFakeReceiver(t, "can0", 1)
	pub := &recordingPublisher{}
	var sequence uint64
	publish := func(id uint32, data ...byte) {
		sequence++
		inst.publishReceived(context.Background(), feedSession{pub: pub}, evidenceOf(t, r, sequence, id, false, data))
	}
	status := func(state byte) { publish(0x311, 0x02, 0x30, 0x01, 0xF5, 0x03, 0xE9, 0x00, state) }
	measurement := func() { publish(0x313, 0x14, 0xBE, 0x00, 0x64, 0x00, 0xF0, 85, 99) }
	refused := func(send func()) {
		pub.commitErr = errors.New("commit refused")
		send()
		pub.commitErr = nil
	}
	status(2)
	active := factByID(pub.snapshot()[0].FactUpserts, "storage.status.operating")
	if active == nil {
		t.Fatal("the active pack has no operating status")
	}
	refused(func() { status(0) })
	refused(measurement)
	committed := len(pub.snapshot())
	measurement()
	measurement()
	batches := pub.snapshot()[committed:]
	if len(batches) != 2 || !slices.Equal(batches[0].FactWithdrawals, []semreg.CandidateID{active.CandidateID}) || len(batches[1].FactWithdrawals) != 0 {
		t.Fatalf("batches after the refusals %+v, want one withdrawal of %s", batches, active.CandidateID)
	}
	if factByID(batches[0].FactUpserts, "storage.pack.voltage") == nil {
		t.Error("the withdrawal took the place of the values of its record")
	}

	status(2)
	refused(func() { status(0) })
	committed = len(pub.snapshot())
	status(3)
	measurement()
	for _, batch := range pub.snapshot()[committed:] {
		if len(batch.FactWithdrawals) != 0 {
			t.Errorf("a discharging pack is withdrawn by %v", batch.FactWithdrawals)
		}
	}
}
