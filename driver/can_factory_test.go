package driver

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus"
	"github.com/Project-Helianthus/helianthus-canbus/periodic"
	"github.com/Project-Helianthus/helianthus-canbus/receiver"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"

	canbusreg "github.com/Project-Helianthus/helianthus-canbusreg"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/replay"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/link"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/pcs"
)

type fakeReceiver struct {
	identity canbus.InterfaceIdentity
	records  chan receiver.Record
	failures chan error
	mu       sync.Mutex
	closed   int
}

func newFakeReceiver(t *testing.T, name string, index int) *fakeReceiver {
	t.Helper()
	identity, err := canbus.NewInterfaceIdentity(name, index)
	if err != nil {
		t.Fatal(err)
	}
	return &fakeReceiver{identity: identity, records: make(chan receiver.Record, 64), failures: make(chan error, 1)}
}

func (r *fakeReceiver) Identity() canbus.InterfaceIdentity { return r.identity }

func (r *fakeReceiver) Receive(ctx context.Context) (receiver.Record, error) {
	select {
	case rec := <-r.records:
		return rec, nil
	case err := <-r.failures:
		return receiver.Record{}, err
	case <-ctx.Done():
		return receiver.Record{}, ctx.Err()
	}
}

func (r *fakeReceiver) Close() error {
	r.mu.Lock()
	r.closed++
	r.mu.Unlock()
	return nil
}

// gatedWriter blocks inside Submit until release is closed, and reports whether
// Close ran while that submission was still inside the writer.
type gatedWriter struct {
	mu         sync.Mutex
	entered    chan struct{}
	release    chan struct{}
	closeErr   error
	busy       bool
	closed     bool
	closedBusy bool
}

func (w *gatedWriter) Submit(canbus.Frame) (periodic.Submission, error) {
	w.mu.Lock()
	w.busy = true
	w.mu.Unlock()
	close(w.entered)
	<-w.release
	w.mu.Lock()
	w.busy = false
	w.mu.Unlock()
	return periodic.Submission{Accepted: true, Monotonic: time.Millisecond}, nil
}

func (w *gatedWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	w.closedBusy = w.busy
	return w.closeErr
}

func (r *fakeReceiver) closes() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closed
}

func (r *fakeReceiver) push(sequence uint64, id uint32, extended bool, data ...byte) {
	raw := make([]byte, canbus.SocketCANRecordSize)
	if extended {
		id |= 0x80000000
	}
	binary.NativeEndian.PutUint32(raw[:4], id)
	raw[4] = byte(len(data))
	copy(raw[8:], data)
	r.records <- receiver.Record{Interface: r.identity, Raw: raw, Sequence: sequence, Monotonic: time.Duration(sequence) * time.Millisecond}
}

func config(instance string, transport, options string) semdriver.Config {
	return semdriver.Config{Instance: instance, Enabled: true, Transport: json.RawMessage(transport), Options: json.RawMessage(options)}
}

func factoryWith(r *fakeReceiver, openErr error) *Factory {
	f := NewFactory()
	f.open = func(name string) (receiver.Receiver, error) {
		if openErr != nil {
			return nil, openErr
		}
		return r, nil
	}
	return f
}

func startedInstance(t *testing.T, f *Factory, c semdriver.Config) *instance {
	t.Helper()
	plans, err := f.Plan(c)
	if err != nil || len(plans) != 1 {
		t.Fatalf("plan: %v %v", plans, err)
	}
	inst, err := f.Construct(context.Background(), plans[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := inst.Start(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { inst.Stop(context.Background()) })
	return inst.(*instance)
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func (i *instance) counts() (received, skipped uint64, latest any) {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.received, i.skipped, i.latest
}

func TestPlanOnePlanPerConfiguredInterfaceAndProfile(t *testing.T) {
	f := NewFactory()
	wantRetry := semdriver.RetryPolicy{
		Budget:       5,
		InitialDelay: time.Second,
		MaxDelay:     30 * time.Second,
		JitterRatio:  0.2,
		Persistent: semdriver.PersistentRetry{
			Enabled:      true,
			InitialDelay: time.Second,
			MaxDelay:     5 * time.Minute,
		},
	}
	for _, tc := range []struct{ name, key, transport, options string }{
		{"v104", "a", `{"interface":"can0"}`, `{"profile":"growatt-bms-can-v104","cache_age":1}`},
		{"v108", "b", `{"interface":"can1"}`, `{"profile":"growatt-bms-can-v108"}`},
		{"common", "c", `{"interface":"can0"}`, `{"profile":"growatt-bms-can-common"}`},
		{"monitor", "d", `{"interface":"can2"}`, `{"profile":"growatt-bms-can-monitor"}`},
	} {
		plans, err := f.Plan(config(tc.key, tc.transport, tc.options))
		if err != nil || len(plans) != 1 {
			t.Fatalf("%s: %v %v", tc.name, plans, err)
		}
		p := plans[0]
		var tr TransportConfig
		if err := json.Unmarshal([]byte(tc.transport), &tr); err != nil {
			t.Fatal(err)
		}
		if p.Driver != Kind || string(p.Instance) != tc.key || len(p.Transports) != 1 || p.Transports[0].ConfigKey != tr.Interface || p.Transports[0].Provider != transportProvider {
			t.Fatalf("%s: unexpected plan %+v", tc.name, p)
		}
		if p.RetryPolicy != wantRetry {
			t.Fatalf("%s: retry policy %+v, want %+v", tc.name, p.RetryPolicy, wantRetry)
		}
		if err := p.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	disabled := config("e", `{"interface":"can0"}`, `{"profile":"growatt-bms-can-v104","cache_age":1}`)
	disabled.Enabled = false
	if plans, err := f.Plan(disabled); err != nil || len(plans) != 0 {
		t.Fatalf("disabled instance planned: %v %v", plans, err)
	}
	if d := f.Descriptor(); d.Validate() != nil {
		t.Fatal("descriptor invalid")
	}
}

func TestPlanRejectsInvalidConfiguration(t *testing.T) {
	f := NewFactory()
	for name, tc := range map[string]struct{ transport, options, want string }{
		"empty interface":     {`{"interface":""}`, `{"profile":"growatt-bms-can-v104","cache_age":1}`, "invalid CAN interface"},
		"bad interface name":  {`{"interface":"can/0"}`, `{"profile":"growatt-bms-can-v104","cache_age":1}`, "invalid CAN interface"},
		"unknown transport":   {`{"interface":"can0","extra":1}`, `{"profile":"growatt-bms-can-v104","cache_age":1}`, "unknown field"},
		"trailing transport":  {`{"interface":"can0"} {}`, `{"profile":"growatt-bms-can-v104","cache_age":1}`, "trailing"},
		"unknown profile":     {`{"interface":"can0"}`, `{"profile":"growatt-bms-can-v109"}`, "unsupported profile"},
		"missing profile":     {`{"interface":"can0"}`, `{}`, "unsupported profile"},
		"unknown option":      {`{"interface":"can0"}`, `{"profile":"growatt-bms-can-v104","x":1}`, "unknown field"},
		"unrecognized role":   {`{"interface":"can0"}`, `{"profile":"growatt-bms-can-v104","v104_role":"bms"}`, "unrecognized v104_role"},
		"role on v108":        {`{"interface":"can0"}`, `{"profile":"growatt-bms-can-v108","v104_role":"inverter"}`, "applies only"},
		"role on common":      {`{"interface":"can0"}`, `{"profile":"growatt-bms-can-common","v104_role":"inverter"}`, "applies only"},
		"selection on v104":   {`{"interface":"can0"}`, `{"profile":"growatt-bms-can-v104","selection":{"scope":"local"}}`, "applies only"},
		"selection no scope":  {`{"interface":"can0"}`, `{"profile":"growatt-bms-can-common","selection":{"flavor":"pcs-standard","project_code":"QAAA","release":"0006","direction":"bms-to-pcs","bank":"ordinary","endpoint":"coordinator","epoch":1}}`, "explicit scope"},
		"selection bad scope": {`{"interface":"can0"}`, `{"profile":"growatt-bms-can-common","selection":{"scope":"both","flavor":"pcs-standard","project_code":"QAAA","release":"0006","direction":"bms-to-pcs","bank":"ordinary","endpoint":"coordinator","epoch":1}}`, "explicit scope"},
		"empty options":       {`{"interface":"can0"}`, ``, "empty"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := f.Plan(config("x", tc.transport, tc.options))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	if _, err := f.Plan(config("", `{"interface":"can0"}`, `{"profile":"growatt-bms-can-v104","cache_age":1}`)); err == nil {
		t.Fatal("empty instance key planned")
	}
}

func TestConfiguredV104RoleDecodesTypedAndAbsentStaysObserving(t *testing.T) {
	with, err := ParseConfig(json.RawMessage(`{"interface":"can0"}`), json.RawMessage(`{"profile":"growatt-bms-can-v104","cache_age":1,"v104_role":"inverter"}`))
	if err != nil || with.Options.V104Role != RoleInverter {
		t.Fatalf("%+v %v", with, err)
	}
	without, err := ParseConfig(json.RawMessage(`{"interface":"can0"}`), json.RawMessage(`{"profile":"growatt-bms-can-v104","cache_age":1}`))
	if err != nil || without.Options.V104Role != "" {
		t.Fatalf("%+v %v", without, err)
	}
}

func TestConstructRequiresAPlannedInstance(t *testing.T) {
	f := NewFactory()
	plan := semdriver.InstancePlan{Driver: Kind, Instance: "never"}
	if _, err := f.Construct(context.Background(), plan); err == nil {
		t.Fatal("unplanned instance constructed")
	}
	if _, err := f.Construct(context.Background(), semdriver.InstancePlan{Driver: "other", Instance: "never"}); err == nil {
		t.Fatal("foreign driver constructed")
	}
}

func TestConstructOpensNothingStartOpensOnlyThroughReceiver(t *testing.T) {
	opened := 0
	f := NewFactory()
	f.open = func(string) (receiver.Receiver, error) { opened++; return newFakeReceiver(t, "can0", 3), nil }
	plans, err := f.Plan(config("a", `{"interface":"can0"}`, `{"profile":"growatt-bms-can-v104","cache_age":1}`))
	if err != nil {
		t.Fatal(err)
	}
	inst, err := f.Construct(context.Background(), plans[0])
	if err != nil || opened != 0 {
		t.Fatalf("construct opened %d: %v", opened, err)
	}
	if err := inst.Start(context.Background(), nil); err != nil || opened != 1 {
		t.Fatalf("start opened %d: %v", opened, err)
	}
	if err := inst.Start(context.Background(), nil); err == nil {
		t.Fatal("second start accepted")
	}
	if rep := inst.Stop(context.Background()); !rep.Confirmed {
		t.Fatalf("stop: %+v", rep)
	}
}

func TestStartOpenFailureIsReportedAndPlatformIsNamed(t *testing.T) {
	boom := errors.New("boom")
	inst := startFailing(t, factoryWith(nil, boom))
	if !errors.Is(inst, boom) {
		t.Fatalf("err = %v", inst)
	}
	if runtime.GOOS == "linux" {
		return
	}
	real := NewFactory()
	err := startFailing(t, real)
	if !errors.Is(err, canbus.ErrUnsupportedPlatform) || !strings.Contains(err.Error(), runtime.GOOS) {
		t.Fatalf("err = %v", err)
	}
}

func startFailing(t *testing.T, f *Factory) error {
	t.Helper()
	plans, err := f.Plan(config("a", `{"interface":"can0"}`, `{"profile":"growatt-bms-can-v104","cache_age":1}`))
	if err != nil {
		t.Fatal(err)
	}
	inst, err := f.Construct(context.Background(), plans[0])
	if err != nil {
		t.Fatal(err)
	}
	err = inst.Start(context.Background(), nil)
	if err == nil {
		t.Fatal("start succeeded")
	}
	if rep := inst.Stop(context.Background()); !rep.Confirmed {
		t.Fatalf("stop of a never-started instance: %+v", rep)
	}
	return err
}

func TestStartRejectsReceiverBoundToAnotherInterface(t *testing.T) {
	r := newFakeReceiver(t, "can9", 9)
	err := startFailing(t, factoryWith(r, nil))
	if !strings.Contains(err.Error(), "can9") || r.closes() != 1 {
		t.Fatalf("err = %v closes = %d", err, r.closes())
	}
}

func TestEachProfileSelectsItsOwnDecoder(t *testing.T) {
	v104 := func(r *fakeReceiver) {
		r.push(1, 0x311, false, 0, 1, 0, 2, 0, 3, 0, 0)
		r.push(2, 0x312, false, 0, 0, 0, 0, 4, 0, 0, 16)
		r.push(3, 0x313, false, 0, 1, 0, 2, 0, 0, 50, 90)
	}
	t.Run("v104 assembles the tuple", func(t *testing.T) {
		r := newFakeReceiver(t, "can0", 3)
		inst := startedInstance(t, factoryWith(r, nil), config("a", `{"interface":"can0"}`, `{"profile":"growatt-bms-can-v104","cache_age":1}`))
		v104(r)
		waitFor(t, "tuple", func() bool { _, _, l := inst.counts(); return l != nil })
		_, _, latest := inst.counts()
		if _, ok := latest.(canbusreg.GrowattLowVoltageBMSV104Projection); !ok {
			t.Fatalf("latest = %T", latest)
		}
	})
	t.Run("v108 does not route to v104", func(t *testing.T) {
		r := newFakeReceiver(t, "can0", 3)
		inst := startedInstance(t, factoryWith(r, nil), config("a", `{"interface":"can0"}`, `{"profile":"growatt-bms-can-v108"}`))
		v104(r)
		waitFor(t, "frames", func() bool { n, _, _ := inst.counts(); return n == 3 })
		if _, _, latest := inst.counts(); latest != nil {
			if _, bad := latest.(canbusreg.GrowattLowVoltageBMSV104Projection); bad {
				t.Fatalf("v108 produced a v104 projection")
			}
		}
		profile, err := canbusreg.NewGrowattBMSProfile(r.identity, canbusreg.BMSRevisionV108)
		if err != nil {
			t.Fatal(err)
		}
		want := profile.Classify(evidenceOf(t, r, 3, 0x313, false, []byte{0, 1, 0, 2, 0, 0, 50, 90}))
		_, _, latest := inst.counts()
		if want.Projection == nil || latest == nil {
			t.Fatalf("v108 retained %v, independent classification %v", latest, want.Projection)
		}
	})
	t.Run("common retains raw only short frame with unknown scope", func(t *testing.T) {
		r := newFakeReceiver(t, "can0", 3)
		inst := startedInstance(t, factoryWith(r, nil), config("a", `{"interface":"can0"}`, `{"profile":"growatt-bms-can-common"}`))
		r.push(1, 0x311, false, 1, 2, 3)
		waitFor(t, "frame", func() bool { _, _, l := inst.counts(); return l != nil })
		_, _, latest := inst.counts()
		got, ok := latest.(canbusreg.GrowattLowVoltageBMSCommonProjection)
		if !ok || got.Scope != "unknown" || got.Limits != nil || got.RawEvidence.Frame.PayloadLength() != 3 {
			t.Fatalf("latest = %#v", latest)
		}
	})
	for _, tc := range []struct{ scope, want string }{{"local", "member"}, {"aggregate", "aggregate"}} {
		t.Run("common selection "+tc.scope, func(t *testing.T) {
			r := newFakeReceiver(t, "can0", 3)
			options := `{"profile":"growatt-bms-can-common","selection":{"scope":"` + tc.scope + `","flavor":"pcs-standard","project_code":"QAAA","release":"0006","direction":"bms-to-pcs","bank":"ordinary","endpoint":"coordinator","epoch":1}}`
			inst := startedInstance(t, factoryWith(r, nil), config("a", `{"interface":"can0"}`, options))
			r.push(1, 0x312, false, 0, 0, 0, 0, 4, 0, 0, 16)
			waitFor(t, "frame", func() bool { _, _, l := inst.counts(); return l != nil })
			_, _, latest := inst.counts()
			got := latest.(canbusreg.GrowattLowVoltageBMSCommonProjection)
			if got.Scope != tc.want || got.Status == nil || got.Status.PackCount != 4 {
				t.Fatalf("latest = %#v", got)
			}
		})
	}
	t.Run("monitor decodes its addressed frame", func(t *testing.T) {
		r := newFakeReceiver(t, "can0", 3)
		inst := startedInstance(t, factoryWith(r, nil), config("a", `{"interface":"can0"}`, `{"profile":"growatt-bms-can-monitor"}`))
		monitor, _ := canbusreg.NewGrowattMonitorAddressed(r.identity)
		var id uint32
		for _, candidate := range []uint32{0x18010001, 0x18020001, 0x18040001, 0x18050001, 0x08010001} {
			if _, ok := monitor.Apply(evidenceOf(t, r, 1, candidate, true, make([]byte, 8))); ok {
				id = candidate
				break
			}
		}
		if id == 0 {
			t.Skip("no live addressed monitor identifier among the probes")
		}
		r.push(1, id, true, make([]byte, 8)...)
		waitFor(t, "frame", func() bool { _, _, l := inst.counts(); return l != nil })
		if _, _, l := inst.counts(); l == nil {
			t.Fatal("no monitor report")
		} else if _, ok := l.(canbusreg.GrowattMonitorReport); !ok {
			t.Fatalf("latest = %T", l)
		}
	})
}

func evidenceOf(t *testing.T, r *fakeReceiver, sequence uint64, id uint32, extended bool, data []byte) canbusreg.Evidence {
	t.Helper()
	probe := newFakeReceiver(t, r.identity.Name(), r.identity.Index())
	probe.push(sequence, id, extended, data...)
	rec := <-probe.records
	frame, err := canbus.DecodeSocketCANRecord(rec.Raw)
	if err != nil {
		t.Fatal(err)
	}
	e := canbusreg.Evidence{Frame: frame, Interface: rec.Interface, Sequence: rec.Sequence, Monotonic: rec.Monotonic}
	copy(e.RawRecord[:], rec.Raw)
	return e
}

func TestMalformedRecordPublishesNothingAndLoopContinues(t *testing.T) {
	r := newFakeReceiver(t, "can0", 3)
	inst := startedInstance(t, factoryWith(r, nil), config("a", `{"interface":"can0"}`, `{"profile":"growatt-bms-can-common"}`))
	r.records <- receiver.Record{Interface: r.identity, Raw: []byte{1, 2, 3}, Sequence: 1}
	r.push(2, 0x313, false, 0, 1, 0, 2, 0, 0, 50, 90)
	waitFor(t, "valid frame", func() bool { n, _, _ := inst.counts(); return n == 1 })
	n, skipped, latest := inst.counts()
	got := latest.(canbusreg.GrowattLowVoltageBMSCommonProjection)
	if n != 1 || skipped != 1 || got.RawEvidence.Sequence != 2 || got.Measurements == nil {
		t.Fatalf("received %d skipped %d latest %#v", n, skipped, got)
	}
}

func TestEvidenceKeepsNativeRecordFields(t *testing.T) {
	r := newFakeReceiver(t, "can0", 3)
	inst := startedInstance(t, factoryWith(r, nil), config("a", `{"interface":"can0"}`, `{"profile":"growatt-bms-can-common"}`))
	r.push(42, 0x313, false, 0, 1, 0, 2, 0, 0, 50, 90)
	waitFor(t, "frame", func() bool { n, _, _ := inst.counts(); return n == 1 })
	_, _, latest := inst.counts()
	e := latest.(canbusreg.GrowattLowVoltageBMSCommonProjection).RawEvidence
	want := evidenceOf(t, r, 42, 0x313, false, []byte{0, 1, 0, 2, 0, 0, 50, 90})
	if e != want || e.Sequence != 42 || e.Monotonic != 42*time.Millisecond || e.Interface != r.identity {
		t.Fatalf("evidence %+v want %+v", e, want)
	}
}

func TestFenceStopsDecodingAndStopClosesOnce(t *testing.T) {
	r := newFakeReceiver(t, "can0", 3)
	inst := startedInstance(t, factoryWith(r, nil), config("a", `{"interface":"can0"}`, `{"profile":"growatt-bms-can-common"}`))
	r.push(1, 0x313, false, 0, 1, 0, 2, 0, 0, 50, 90)
	waitFor(t, "frame", func() bool { n, _, _ := inst.counts(); return n == 1 })
	inst.FenceWithdrawal()
	r.push(2, 0x313, false, 0, 1, 0, 2, 0, 0, 50, 90)
	time.Sleep(20 * time.Millisecond)
	if n, _, _ := inst.counts(); n != 1 {
		t.Fatalf("fenced instance decoded %d frames", n)
	}
	if rep := inst.Stop(context.Background()); !rep.Confirmed || r.closes() != 1 {
		t.Fatalf("stop %+v closes %d", rep, r.closes())
	}
	if rep := inst.Stop(context.Background()); !rep.Confirmed || r.closes() != 1 {
		t.Fatalf("second stop %+v closes %d", rep, r.closes())
	}
}

func TestTwoInstancesOfOneProfileShareNothing(t *testing.T) {
	f := NewFactory()
	rs := map[string]*fakeReceiver{"can0": newFakeReceiver(t, "can0", 3), "can1": newFakeReceiver(t, "can1", 4)}
	f.open = func(name string) (receiver.Receiver, error) { return rs[name], nil }
	var insts []*instance
	for k, name := range []string{"can0", "can1"} {
		plans, err := f.Plan(config(string(rune('a'+k)), `{"interface":"`+name+`"}`, `{"profile":"growatt-bms-can-common"}`))
		if err != nil {
			t.Fatal(err)
		}
		inst, err := f.Construct(context.Background(), plans[0])
		if err != nil {
			t.Fatal(err)
		}
		if err := inst.Start(context.Background(), nil); err != nil {
			t.Fatal(err)
		}
		defer inst.Stop(context.Background())
		insts = append(insts, inst.(*instance))
	}
	rs["can0"].push(1, 0x313, false, 0, 1, 0, 2, 0, 0, 50, 90)
	waitFor(t, "first", func() bool { n, _, _ := insts[0].counts(); return n == 1 })
	time.Sleep(10 * time.Millisecond)
	if n, _, _ := insts[1].counts(); n != 0 {
		t.Fatalf("second instance saw %d frames of the first interface", n)
	}
}

func TestPlanClaimsNothingForAnotherDriversRecord(t *testing.T) {
	f := NewFactory()
	foreign := config("other", `{"address":"192.0.2.1:502"}`, `{"kind":"ebusreg"}`)
	plans, err := f.Plan(foreign)
	if err != nil || len(plans) != 0 {
		t.Fatalf("foreign record: plans=%d err=%v", len(plans), err)
	}
	own := config("a", `{"interface":"can0"}`, `{"profile":"growatt-bms-can-v104","cache_age":1}`)
	plans, err = f.Plan(own)
	if err != nil || len(plans) != 1 {
		t.Fatalf("own record beside foreign: plans=%d err=%v", len(plans), err)
	}
	if _, err := f.Plan(config("b", `{"interface":"can0"}`, `{"profile":"growatt-bms-can-v109"}`)); err == nil {
		t.Fatal("owned invalid record not reported")
	}
}

// blockingReceiver is the opened receiver and the sender. Stop must wait for
// its Submit before it reports the receiver closed.
type blockingReceiver struct {
	receiver.Receiver
	*gatedWriter
}

func (r *blockingReceiver) Close() error {
	return errors.Join(r.gatedWriter.Close(), r.Receiver.Close())
}

func TestStopWaitsUntilReceiverSubmitReturns(t *testing.T) {
	gate := &gatedWriter{entered: make(chan struct{}), release: make(chan struct{})}
	factory, err := NewFactoryWithSource(func(name string) (receiver.Receiver, error) {
		if name != "can0" {
			return nil, errors.New("no recorded frames")
		}
		src, err := replay.Open(replay.Script{Name: "can0", Interface: "can0", Index: 1})
		if err != nil {
			return nil, err
		}
		return &blockingReceiver{Receiver: src, gatedWriter: gate}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sel := standardPCS()
	body, err := marshalProject(Options{Profile: ProfilePCS, CacheAge: time.Second, PCS: &sel})
	if err != nil {
		t.Fatal(err)
	}
	plans, err := factory.Plan(config("pcs-stop-receiver", `{"interface":"can0"}`, string(body)))
	if err != nil || len(plans) != 1 {
		t.Fatalf("plan: %v %v", plans, err)
	}
	built, err := factory.Construct(context.Background(), plans[0])
	if err != nil {
		t.Fatal(err)
	}
	inst := built.(*instance)
	reg := &memRegistry{}
	if err := inst.Start(context.Background(), nativeSession{feedSession: feedSession{}, reg: reg}); err != nil {
		t.Fatal(err)
	}
	called := make(chan error, 1)
	go func() {
		_, err := reg.call(pcs.Commands()[0].ID, []byte(`{"year":26,"month":11,"day":26,"hour":13,"minute":45,"second":30}`))
		called <- err
	}()
	select {
	case <-gate.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("submit did not start")
	}
	first := make(chan semdriver.CloseReport, 1)
	second := make(chan semdriver.CloseReport, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go func() { first <- inst.Stop(ctx) }()
	select {
	case rep := <-first:
		t.Fatalf("stop returned while submit was in flight: %+v", rep)
	case <-time.After(150 * time.Millisecond):
	}
	// A second Stop must not confirm while the first is still inside Submit
	// or before the receiver closes.
	go func() { second <- inst.Stop(context.Background()) }()
	select {
	case rep := <-second:
		t.Fatalf("second stop returned while submit was in flight: %+v", rep)
	case <-time.After(150 * time.Millisecond):
	}
	gate.mu.Lock()
	closedEarly := gate.closed
	gate.mu.Unlock()
	if closedEarly {
		t.Fatal("receiver closed during submit")
	}
	close(gate.release)
	for _, done := range []chan semdriver.CloseReport{first, second} {
		select {
		case rep := <-done:
			if !rep.Confirmed || rep.Err != nil {
				t.Fatalf("report %+v", rep)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("stop did not return after submit")
		}
	}
	gate.mu.Lock()
	closedBusy := gate.closedBusy
	gate.mu.Unlock()
	if closedBusy {
		t.Fatal("receiver close overlapped submit")
	}
	if err := <-called; err != nil {
		t.Fatal(err)
	}
}

func submitLinkClock(t *testing.T, key, body string) (*recordingSource, error) {
	t.Helper()
	entry := moduleEntry(1, "01", "QAAA", "0005", "legacy19")
	raw, err := marshalProject(Options{Profile: ProfileLINK, CacheAge: time.Second, Sources: []LINKSourceSelection{entry}})
	if err != nil {
		t.Fatal(err)
	}
	rec := &recordingSource{}
	factory, err := NewFactoryWithSource(func(name string) (receiver.Receiver, error) {
		if name != "can0" {
			return nil, errors.New("no recorded frames")
		}
		src, err := replay.Open(replay.Script{Name: "can0", Interface: "can0", Index: 1})
		if err != nil {
			return nil, err
		}
		rec.Receiver = src
		return rec, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	plans, err := factory.Plan(config(key, `{"interface":"can0"}`, string(raw)))
	if err != nil || len(plans) != 1 {
		t.Fatalf("plan: %v %v", plans, err)
	}
	built, err := factory.Construct(context.Background(), plans[0])
	if err != nil {
		t.Fatal(err)
	}
	inst := built.(*instance)
	reg := &memRegistry{}
	if err := inst.Start(context.Background(), nativeSession{feedSession: feedSession{}, reg: reg}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { inst.Stop(context.Background()) })
	_, err = reg.call(link.Commands()[0].ID, []byte(body))
	return rec, err
}

func TestEmptyLinkClockSubmitsNothing(t *testing.T) {
	// Fields are destination, source, year, month, day, hour, minute, second
	// and extra. Omitting one submits nothing; that catches a check that
	// drops that field. Destination 0 is present, so a check that treats a
	// numeric zero as missing fails that case. The complete payload bytes
	// are distinct, so swapping any two of them fails the frame.
	fields := []string{"destination", "source", "year", "month", "day", "hour", "minute", "second", "extra"}
	values := []any{245, 1, 258, 3, 4, 5, 6, 7, 8}
	rec, err := submitLinkClock(t, "link-clock-empty", "{}")
	if err == nil || len(rec.sent()) != 0 {
		t.Fatalf("empty request err=%v sent=%d", err, len(rec.sent()))
	}
	for i, field := range fields {
		body := map[string]any{}
		for j, name := range fields {
			if j == i {
				continue
			}
			body[name] = values[j]
		}
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rec, err := submitLinkClock(t, "link-clock-omit-"+field, string(raw))
		if err == nil || len(rec.sent()) != 0 {
			t.Fatalf("omitted %s err=%v sent=%d", field, err, len(rec.sent()))
		}
	}
	zero := map[string]any{}
	for j, name := range fields {
		zero[name] = values[j]
	}
	zero["destination"] = 0
	raw, err := json.Marshal(zero)
	if err != nil {
		t.Fatal(err)
	}
	rec, err = submitLinkClock(t, "link-clock-zero-destination", string(raw))
	if err != nil || len(rec.sent()) != 1 {
		t.Fatalf("zero destination err=%v sent=%d", err, len(rec.sent()))
	}
	assertFrame(t, rec.sent()[0], true, 0x188A0001, "0201030405060708")
	full := map[string]any{}
	for j, name := range fields {
		full[name] = values[j]
	}
	raw, err = json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	rec, err = submitLinkClock(t, "link-clock-complete", string(raw))
	if err != nil || len(rec.sent()) != 1 {
		t.Fatalf("complete clock err=%v sent=%d", err, len(rec.sent()))
	}
	assertFrame(t, rec.sent()[0], true, 0x188AF501, "0201030405060708")
}

func TestRegisteredExtendedTimeFollowsTheStatedContract(t *testing.T) {
	// Selection fields are flavor pcs-extended19, project QAAA and release
	// 0006: the group is resolved and the route is set. Request fields are
	// contract, year, month, day, hour, minute and second. The first call is
	// the stated contract and date. The second date uses a distinct byte for
	// each of those six fields, so swapping two payload bytes fails. Release
	// 0011 still submits nothing.
	sel := standardPCS()
	sel.Flavor = "pcs-extended19"
	sel.Release = "0006"
	sel.RouteSet = true
	sel.Destination = 0xF2
	sel.Source = 2
	identity, err := canbus.NewInterfaceIdentity("can0", 1)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := NewPCSSelection(identity, sel)
	spec := parsed.SelectionSpecValue()
	if err != nil || parsed.SelectionGroup() == "" || !spec.RouteSet || spec.Destination != sel.Destination || spec.Source != sel.Source {
		t.Fatalf("selection group %q route %v destination %d source %d err %v", parsed.SelectionGroup(), spec.RouteSet, spec.Destination, spec.Source, err)
	}
	_, reg, rec := startRecordingPCS(t, "pcs-registered-extended-time", sel)
	method := pcs.ExtendedCommands()[0].ID
	stated := []byte(`{"contract":"legacy-extended-19","year":26,"month":11,"day":26,"hour":13,"minute":45,"second":30}`)
	if _, err := reg.call(method, stated); err != nil {
		t.Fatal(err)
	}
	sent := rec.sent()
	if len(sent) != 1 {
		t.Fatalf("submitted %d", len(sent))
	}
	assertFrame(t, sent[0], true, 0x190BDFF2, "1a0b1a0d2d1e0000")
	varied := []byte(`{"contract":"legacy-extended-19","year":1,"month":2,"day":3,"hour":4,"minute":5,"second":6}`)
	if _, err := reg.call(method, varied); err != nil {
		t.Fatal(err)
	}
	sent = rec.sent()
	if len(sent) != 2 {
		t.Fatalf("submitted %d", len(sent))
	}
	assertFrame(t, sent[1], true, 0x190BDFF2, "0102030405060000")
	refused := []byte(`{"contract":"release-11","year":26,"month":11,"day":26,"hour":13,"minute":45,"second":30}`)
	if _, err := reg.call(method, refused); err == nil || len(rec.sent()) != 2 {
		t.Fatal("refused contract submitted")
	}
	// Stack state, secondary quantity and update coordination are not the
	// registered time method, so a complete call submits nothing. Parameter 0
	// is present, so this is not a missing-field refusal. A call that carries
	// only the contract also submits nothing.
	only := []byte(`{"contract":"legacy-extended-19"}`)
	var stack, secondary, update string
	for _, row := range pcs.ExtendedCommands() {
		switch row.Identifier {
		case 0x191ADFF2:
			stack = row.ID
		case 0x191CDFF2:
			secondary = row.ID
		case 0x191EDFF2:
			update = row.ID
		}
	}
	if stack == "" || secondary == "" || update == "" {
		t.Fatal("extended rows were not registered")
	}
	for _, name := range []string{stack, secondary, update} {
		if _, err := reg.call(name, only); err == nil || len(rec.sent()) != 2 {
			t.Fatalf("%s with only the contract err=%v sent=%d", name, err, len(rec.sent()))
		}
	}
	complete := []struct {
		name string
		body string
	}{
		{update, `{"contract":"legacy-extended-19","parameter":0}`},
		{stack, `{"contract":"legacy-extended-19","current_code":1,"state_of_charge":2}`},
		{secondary, `{"contract":"legacy-extended-19","percentage":3,"byte_four":4}`},
	}
	for _, call := range complete {
		if _, err := reg.call(call.name, []byte(call.body)); !errors.Is(err, errExtendedSelection) || len(rec.sent()) != 2 {
			t.Fatalf("%s on this selection err=%v sent=%d", call.name, err, len(rec.sent()))
		}
	}
	// An omitted clock field submits nothing. An absent year is not offset zero.
	before := len(rec.sent())
	full := map[string]any{"contract": "legacy-extended-19", "year": 26, "month": 11, "day": 26, "hour": 13, "minute": 45, "second": 30}
	for _, omit := range []string{"year", "month", "day", "hour", "minute", "second"} {
		body := map[string]any{}
		for key, value := range full {
			if key != omit {
				body[key] = value
			}
		}
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := reg.call(method, raw); err == nil || len(rec.sent()) != before {
			t.Fatalf("omitted %s err=%v sent=%d", omit, err, len(rec.sent()))
		}
	}
	// The same local QAAA/0006 selection on the gateway-state route FF/F4 is
	// not the write contract. The state probe accepts that record and leaves
	// it raw, so the clock call is refused and submits nothing.
	gateway := sel
	gateway.Destination = 0xFF
	gateway.Source = 0xF4
	if gateway.ProjectCode != "QAAA" || gateway.Release != "0006" || gateway.Scope != "local" || !gateway.RouteSet || gateway.Destination != 0xFF || gateway.Source != 0xF4 {
		t.Fatalf("gateway route %+v", gateway)
	}
	_, gwReg, gwRec := startRecordingPCS(t, "pcs-gateway-state-clock", gateway)
	if _, err := gwReg.call(method, stated); !errors.Is(err, errExtendedSelection) || len(gwRec.sent()) != 0 {
		t.Fatalf("gateway-state route err=%v sent=%d", err, len(gwRec.sent()))
	}
}
