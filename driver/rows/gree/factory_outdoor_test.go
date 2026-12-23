package gree_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus/receiver"
	candriver "github.com/Project-Helianthus/helianthus-canbusreg/driver"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/replay"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/gree"
	semhost "github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

// observed keeps what one hosted session declared: its native read members and
// its source declarations.
type observed struct {
	mu      sync.Mutex
	members map[string]semdriver.NativeReader
	sources []semdriver.Source
}

type observedFactory struct {
	semdriver.Factory
	seen *observed
}

func (f observedFactory) Construct(ctx context.Context, plan semdriver.InstancePlan) (semdriver.Instance, error) {
	inst, err := f.Factory.Construct(ctx, plan)
	if err != nil {
		return nil, err
	}
	return observedInstance{Instance: inst, seen: f.seen}, nil
}

type observedInstance struct {
	semdriver.Instance
	seen *observed
}

func (i observedInstance) Start(ctx context.Context, session semdriver.Session) error {
	return i.Instance.Start(ctx, observedSession{Session: session, seen: i.seen})
}

type observedSession struct {
	semdriver.Session
	seen *observed
}

func (s observedSession) Native() semdriver.NativeRegistry {
	return observedRegistry{NativeRegistry: s.Session.Native(), seen: s.seen}
}

func (s observedSession) Publisher() semdriver.Publisher {
	return observedPublisher{Publisher: s.Session.Publisher(), seen: s.seen}
}

type observedRegistry struct {
	semdriver.NativeRegistry
	seen *observed
}

func (r observedRegistry) ReadMember(node semdriver.NodeRef, spec semdriver.MemberSpec, read semdriver.NativeReader) error {
	r.seen.mu.Lock()
	r.seen.members[string(spec.Local)] = read
	r.seen.mu.Unlock()
	return r.NativeRegistry.ReadMember(node, spec, read)
}

type observedPublisher struct {
	semdriver.Publisher
	seen *observed
}

func (p observedPublisher) Begin(ctx context.Context) (semdriver.PublicationTransaction, error) {
	tx, err := p.Publisher.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return observedTx{PublicationTransaction: tx, seen: p.seen}, nil
}

type observedTx struct {
	semdriver.PublicationTransaction
	seen *observed
}

func (tx observedTx) DeclareSource(source semdriver.Source) error {
	tx.seen.mu.Lock()
	tx.seen.sources = append(tx.seen.sources, source)
	tx.seen.mu.Unlock()
	return tx.PublicationTransaction.DeclareSource(source)
}

type outdoorSession struct {
	site      *semhost.Site
	seen      *observed
	facts     map[semreg.CandidateID]semreg.FactCandidate
	resources map[semreg.ResourceID]semreg.DefinitionID
}

// outdoorFrames are specified frames of the master outdoor module 0x08 and a
// second module 0x09. Module 0x09 also reports the system registers, which
// only the master may supply. The module fault is last and marks the end.
func outdoorFrames() []replay.Frame {
	return []replay.Frame{
		frame(1, 8, 0x10, 4, 0x30, 0x60),
		frame(2, 9, 0x10, 4, 0x30, 0x60),
		frame(3, 9, 0x21, 0x51, 2),
		frame(4, 9, 0x1f, 0x50, 0x00),
		frame(5, 9, 0x1e, 0x50, 0x00),
		frame(6, 9, 0x20, 0x50, 120),
		frame(7, 8, 0x21, 0x51, 5),
		frame(8, 8, 0x1f, 0x50, 0x02),
		frame(9, 8, 0x1e, 0x50, 0x02),
		frame(10, 8, 0x20, 0x50, 95),
		frame(11, 9, 0x31, 0x91, 0xa3, 0x09),
		frame(12, 9, 0x31, 0x93, 0x59, 0x01),
		frame(13, 8, 0x20, 0x51, 148),
		frame(14, 8, 0x20, 0x52, 89),
		frame(15, 9, 0x20, 0x51, 150),
		frame(16, 9, 0x20, 0x52, 90),
		frame(17, 8, 0x20, 0x69, 140),
		frame(18, 8, 0x20, 0x6a, 101),
		frame(19, 9, 0x20, 0x69, 139),
		frame(20, 9, 0x20, 0x6a, 100),
		frame(21, 9, 0x31, 0x85, 1, 0),
		frame(22, 9, 0x1e, 0x88, 0x04),
	}
}

// wholeSystemFrames adds one indoor unit. It comes last because the host
// commits every frame once an indoor unit is known. The indoor air temperature
// marks the end.
func wholeSystemFrames() []replay.Frame {
	return append(outdoorFrames(),
		frame(23, 32, 0x10, 4, 0x40, 0x60),
		frame(24, 32, 0x1f, 0, 0x11),
		frame(25, 32, 0x21, 0, 1),
		frame(26, 32, 0x1e, 0, 1),
		frame(27, 32, 0x73, 0, 230, 0),
		frame(28, 32, 0x20, 9, 156),
		frame(29, 32, 0x20, 0x18, 142),
		frame(30, 32, 0x20, 0, 123),
	)
}

func outdoorOptions(system, circuit bool) string {
	members := func(name string) string {
		out := ""
		if system {
			out += `,"system":{"system":"vrf-a","basis":"commissioning","priority":1}`
		}
		if circuit {
			out += `,"refrigerant_circuit":{"circuit":"circuit-a","basis":"piping-` + name + `","priority":1}`
		}
		return out
	}
	return fmt.Sprintf(`{"profile":%q,"cache_age":30000000000,"units":[
		{"anchor":"indoor-a","unit":32,"zones":[{"zone":"room","basis":"supply","priority":1}],
		 "humidity_sensor_zone":{"zone":"room","basis":"sensor","priority":3},
		 "wired_remote_humidity_zone":{"zone":"hall","basis":"remote","priority":4}},
		{"anchor":"module-master","unit":8%s},
		{"anchor":"module-b","unit":9%s}]}`, candriver.ProfileGree, members("master"), members("b"))
}

// runOutdoorSession feeds the frames through the public factory and the host
// until a candidate of the marker field is committed.
func runOutdoorSession(t *testing.T, options string, frames []replay.Frame, marker semreg.DefinitionID) outdoorSession {
	t.Helper()
	f, err := candriver.NewFactoryWithSource(func(name string) (receiver.Receiver, error) {
		return replay.Open(replay.Script{Name: name, Interface: name, Index: 1, Frames: frames})
	})
	if err != nil {
		t.Fatal(err)
	}
	batches := make(chan semreg.PublicationBatch, len(frames))
	seen := &observed{members: map[string]semdriver.NativeReader{}}
	calendar := "UTC"
	site, err := semhost.Open(context.Background(), semhost.Config{
		InstallationKey: "installation.synthetic", BridgeID: "bridge.synthetic",
		StateDir: t.TempDir(), Calendar: &calendar,
		Instances: []semhost.InstanceConfig{{
			Kind: candriver.Kind, Instance: "gree-test", Enabled: true,
			Transport: json.RawMessage(`{"interface":"synthetic"}`), Options: json.RawMessage(options),
		}},
	}, observedFactory{Factory: recordingFactory{Factory: f, batches: batches}, seen: seen})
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
	out := outdoorSession{site: site, seen: seen, facts: map[semreg.CandidateID]semreg.FactCandidate{}, resources: map[semreg.ResourceID]semreg.DefinitionID{}}
	// Every commit of this long session is persisted, so the wait is longer
	// than that of the short sessions.
	deadline := time.After(5 * time.Minute)
	for marked := false; !marked; {
		select {
		case batch := <-batches:
			for _, fact := range batch.FactUpserts {
				out.facts[fact.CandidateID] = fact
				marked = marked || fact.Key.FactID == marker
			}
			for _, resource := range batch.ResourceUpserts {
				out.resources[resource.ResourceID] = resource.Kind
			}
		case <-deadline:
			t.Fatalf("factory did not finish the session; published %d candidates", len(out.facts))
		}
	}
	return out
}

type published struct {
	anchor, name string
	// token is the symbol suffix of an enumeration; coefficient and exponent
	// are a quantity in the unit of the read row.
	token       string
	coefficient string
	exponent    int32
}

func symbol(anchor, name, token string) published {
	return published{anchor: anchor, name: name, token: token}
}

func quantity(anchor, name, coefficient string, exponent int32) published {
	return published{anchor: anchor, name: name, coefficient: coefficient, exponent: exponent}
}

func expectedReadings() map[string][]published {
	return map[string][]published{
		"21.0000.byte": {symbol("indoor-a", "", "cool")},
		"1e.0000.bit":  {symbol("indoor-a", "", "present")},
		"1f.0004.bit":  {symbol("indoor-a", "", "active")},
		"20.0000.byte": {quantity("indoor-a", "room", "29615", -2)},
		"73.0000.byte": {quantity("indoor-a", "room", "29615", -2)},
		"20.0009.byte": {quantity("indoor-a", "room", "56", -2)},
		"20.0018.byte": {quantity("indoor-a", "hall", "42", -2)},
		"21.0051.byte": {symbol("module-master", "vrf-a", "heat")},
		"1f.0051.bit":  {symbol("module-master", "vrf-a", "active")},
		"1e.0051.bit":  {symbol("module-master", "vrf-a", "present")},
		"20.0050.byte": {quantity("module-master", "vrf-a", "26815", -2)},
		"1e.008a.bit":  {symbol("module-b", "", "present")},
		"31.0085.byte": {symbol("module-b", "", "active")},
		"31.0091.byte": {quantity("module-b", "circuit-a", "2467", 3)},
		"31.0093.byte": {quantity("module-b", "circuit-a", "345", 3)},
		"20.0051.byte": {quantity("module-master", "circuit-a", "32115", -2)},
		"20.0052.byte": {quantity("module-master", "circuit-a", "26215", -2)},
		"20.0069.byte": {quantity("module-master", "circuit-a", "31315", -2), quantity("module-b", "circuit-a", "31215", -2)},
		"20.006a.byte": {quantity("module-master", "circuit-a", "27415", -2), quantity("module-b", "circuit-a", "27315", -2)},
	}
}

func pointLabel(c gree.Coordinate) string {
	kind := "byte"
	if strings.HasPrefix(c.String(), "1e:") || strings.HasPrefix(c.String(), "1f:") {
		kind = "bit"
	}
	return fmt.Sprintf("%02x.%04x.%s", c.Type, c.Start, kind)
}

func candidateID(subject string, p published, label string) semreg.CandidateID {
	name := p.name
	if subject == "terminal_unit" || subject == "heat_generator" {
		name = ""
	}
	return semreg.CandidateID("candidate/gree-test/" + p.anchor + "/" + subject + "/" + name + "/" + label)
}

func subjectResource(subject string, p published) semreg.ResourceID {
	switch subject {
	case "zone":
		return semreg.ResourceID("can/gree-test/thermal-system/" + p.name)
	case "system":
		return semreg.ResourceID("can/gree-test/vrf-system/" + p.name)
	case "refrigerant_circuit":
		return semreg.ResourceID("can/gree-test/refrigerant-circuit/" + p.name)
	}
	return semreg.ResourceID("can/gree-test/gree-equipment/" + p.anchor)
}

var subjectKinds = map[string]semreg.DefinitionID{
	"terminal_unit": "resource.terminal_unit", "zone": "resource.zone", "system": "resource.thermal_system",
	"heat_generator": "resource.heat_generator", "refrigerant_circuit": "resource.refrigerant_circuit",
}

func TestFactoryPublishesEveryReadRowOfADeclaredSubject(t *testing.T) {
	session := runOutdoorSession(t, outdoorOptions(true, true), wholeSystemFrames(), "thermal.measurement.air_temperature")
	want := expectedReadings()
	count := 0
	for _, row := range gree.ReadRows() {
		label := pointLabel(row.Point)
		readings, ok := want[label]
		if !ok {
			t.Fatalf("read row %s has no expected reading", label)
		}
		delete(want, label)
		for _, reading := range readings {
			count++
			id := candidateID(row.Subject, reading, label)
			fact, ok := session.facts[id]
			if !ok {
				t.Errorf("%s was not published", id)
				continue
			}
			resource := subjectResource(row.Subject, reading)
			if fact.Key.FactID != row.Field || subject(fact, row.Subject) != string(resource) {
				t.Errorf("%s: fact %s on %q, want %s on %q", id, fact.Key.FactID, subject(fact, row.Subject), row.Field, resource)
			}
			if kind := session.resources[resource]; kind != subjectKinds[row.Subject] {
				t.Errorf("%s: resource %s has kind %q", id, resource, kind)
			}
			if reading.token != "" {
				token := string(row.Field) + "." + reading.token
				if fact.Value == nil || fact.Value.Symbol == nil || fact.Value.Symbol.Token != token {
					t.Errorf("%s: value %+v, want %s", id, fact.Value, token)
				}
				continue
			}
			q := semreg.Quantity{Number: semreg.Decimal{Coefficient: reading.coefficient, Exponent10: reading.exponent}, Unit: row.Unit}
			if fact.Value == nil || fact.Value.Quantity == nil || *fact.Value.Quantity != q {
				t.Errorf("%s: value %+v, want %+v", id, fact.Value, q)
			}
		}
	}
	if len(want) != 0 {
		t.Errorf("expected readings without a read row: %v", want)
	}
	if len(session.facts) != count {
		ids := make([]string, 0, len(session.facts))
		for id := range session.facts {
			ids = append(ids, string(id))
		}
		slices.Sort(ids)
		t.Errorf("published %d candidates, want %d: %v", len(session.facts), count, ids)
	}
	cut := captureCut(t, session.site)
	if got := len(cutFacts(cut, "thermal.measurement.refrigerant_condensing_temperature")); got != 3 {
		t.Errorf("condensing temperature has %d candidates in the cut, want 3", got)
	}
	if got := len(cutFacts(cut, "thermal.mode.system")); got != 1 {
		t.Errorf("system mode has %d candidates in the cut, want 1", got)
	}

	session.seen.mu.Lock()
	defer session.seen.mu.Unlock()
	for field, want := range map[semreg.DefinitionID][]string{
		"thermal.measurement.refrigerant_condensing_temperature":  {"module-b|20:69|1", "module-master|20:51|1", "module-master|20:69|1"},
		"thermal.measurement.refrigerant_evaporating_temperature": {"module-b|20:6a|1", "module-master|20:52|1", "module-master|20:6a|1"},
		"thermal.mode.system": {"module-master|21:51|1"},
	} {
		var got []string
		for _, source := range session.seen.sources {
			if source.For.Key.FactID == field {
				anchor := strings.TrimPrefix(string(source.Producer.ID), "can/gree-test/gree-equipment/")
				got = append(got, anchor+"|"+source.PathKey+"|"+strconv.Itoa(int(source.Priority)))
			}
		}
		slices.Sort(got)
		if got = slices.Compact(got); !slices.Equal(got, want) {
			t.Errorf("%s sources %v, want %v", field, got, want)
		}
	}
}

func TestFactoryNeedsADeclarationForSystemAndCircuitAndKeepsTheirPoints(t *testing.T) {
	for _, tc := range []struct {
		name            string
		system, circuit bool
	}{
		{"neither", false, false},
		{"system alone", true, false},
		{"circuit alone", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := runOutdoorSession(t, outdoorOptions(tc.system, tc.circuit), outdoorFrames(), "thermal.status.heat_generator_fault")
			facts := map[string]int{}
			for _, fact := range session.facts {
				for _, role := range []string{"system", "refrigerant_circuit", "heat_generator"} {
					if subject(fact, role) != "" {
						facts[role]++
					}
				}
			}
			resources := map[semreg.DefinitionID]int{}
			for _, kind := range session.resources {
				resources[kind]++
			}
			wantSystem, wantCircuit := 0, 0
			if tc.system {
				wantSystem = 4
			}
			if tc.circuit {
				wantCircuit = 8
			}
			if facts["system"] != wantSystem || facts["refrigerant_circuit"] != wantCircuit || facts["heat_generator"] != 2 {
				t.Errorf("facts per subject %v, want system %d, circuit %d and the module fault and operation", facts, wantSystem, wantCircuit)
			}
			if (resources["resource.thermal_system"] == 1) != tc.system || (resources["resource.refrigerant_circuit"] == 1) != tc.circuit {
				t.Errorf("resources %v", resources)
			}
			if _, ok := session.facts["candidate/gree-test/module-b/heat_generator//1e.008a.bit"]; !ok {
				t.Error("module fault needs no declaration")
			}
			for local, value := range map[string]string{
				"point.data.08.21.0051.byte": "5", "point.data.08.20.0050.byte": "-5",
				"point.data.08.20.0051.byte": "48", "point.data.09.31.0091.byte": "2467",
				"point.data.09.20.0069.byte": "39",
			} {
				session.seen.mu.Lock()
				read := session.seen.members[local]
				session.seen.mu.Unlock()
				if read == nil {
					t.Errorf("%s: native point is not registered", local)
					continue
				}
				raw, err := read(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				var body struct {
					Value *string `json:"value"`
				}
				if err := json.Unmarshal(raw, &body); err != nil || body.Value == nil || *body.Value != value {
					t.Errorf("%s: %s, want value %s", local, raw, value)
				}
			}
		})
	}
}
