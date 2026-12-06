package driver

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus"
	"github.com/Project-Helianthus/helianthus-canbus/periodic"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/roweval"

	canbusreg "github.com/Project-Helianthus/helianthus-canbusreg"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/replay"
)

func TestGreeSettingReachesConfiguredUnitOnce(t *testing.T) {
	recv := newFakeReceiver(t, "can0", 1)
	factory := factoryWith(recv, nil)
	bus, err := replay.NewBus(func() time.Duration { return time.Millisecond })
	if err != nil {
		t.Fatal(err)
	}
	factory.write = func(string) (periodic.Sender, error) { return bus, nil }
	mainPriority, sidePriority := int32(1), int32(2)
	raw, err := json.Marshal(Options{Profile: ProfileGree, CacheAge: 30 * time.Second, Units: GreeUnits{
		{Anchor: "equip-one", Unit: 32, Zones: []GreeZoneRelation{{Zone: "zone-main", Basis: "supply-main", Priority: &mainPriority, SettingOwner: true}}},
		{Anchor: "equip-two", Unit: 33, Zones: []GreeZoneRelation{{Zone: "zone-side", Basis: "supply-side", Priority: &sidePriority, SettingOwner: true}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	inst := startedInstance(t, factory, config("gree-send", `{"interface":"can0"}`, string(raw)))
	recv.push(1, greeDataID(32, 0x10), true, 0, 1, 0, 1, 0, 0x40, 0x60)
	waitFor(t, "receive", func() bool {
		received, _, _ := inst.counts()
		return received > 0
	})
	if frames := bus.Frames(); len(frames) != 0 {
		t.Fatalf("receive sent %d frames", len(frames))
	}
	invokeGreeUnit := func(name string, unit uint8, value uint16, seed uint32) {
		t.Helper()
		before := len(bus.Frames())
		class := uint8(canbusreg.GreeVRFIndoorUnit)
		deadline := time.Now().Add(300 * time.Millisecond)
		args := commandArguments{Unit: &unit, Class: &class, Value: &value, Deadline: &deadline}
		if seed != 0 {
			args.Seed = &seed
		}
		body, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		_, err, handled := inst.send.invokeNamed(context.Background(), name, body)
		if !handled || err != nil {
			t.Fatalf("%s unit %d: handled %v err %v", name, unit, handled, err)
		}
		frames := bus.Frames()
		if len(frames) != before+1 {
			t.Fatalf("%s unit %d sent %d frames", name, unit, len(frames)-before)
		}
		got := frames[len(frames)-1].Frame.ID().Value()
		if uint8(got>>7&0x7f) != unit {
			t.Fatalf("%s encoded unit %d, want %d", name, got>>7&0x7f, unit)
		}
	}
	invokeGreeUnit("setting.73:00", 32, 0x00e6, 0)
	if typ := bus.Frames()[0].Frame.ID().Value() & 0x7f; typ != 0x73 {
		t.Fatalf("setting type %x", typ)
	}
	invokeGreeUnit("setting.73:00", 33, 0x00e6, 0)
	if typ := bus.Frames()[1].Frame.ID().Value() & 0x7f; typ != 0x73 {
		t.Fatalf("setting type %x", typ)
	}
	before := len(bus.Frames())
	unknown := uint8(34)
	class := uint8(canbusreg.GreeVRFIndoorUnit)
	value := uint16(1)
	deadline := time.Now().Add(300 * time.Millisecond)
	body, err := json.Marshal(commandArguments{Unit: &unknown, Class: &class, Value: &value, Deadline: &deadline})
	if err != nil {
		t.Fatal(err)
	}
	if _, err, handled := inst.send.invokeNamed(context.Background(), "setting.73:00", body); !handled || err == nil || len(bus.Frames()) != before {
		t.Fatalf("unconfigured setting handled %v err %v frames %d", handled, err, len(bus.Frames())-before)
	}
	invokeGreeUnit("property.0b", 32, 1, 0x1C800000)
	invokeGreeUnit("property.0b", 33, 1, 0x1C800000)
	before = len(bus.Frames())
	body, err = json.Marshal(commandArguments{Unit: &unknown, Value: &value, Seed: uint32Ptr(0x1C800000)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err, handled := inst.send.invokeNamed(context.Background(), "property.0b", body); !handled || err == nil || len(bus.Frames()) != before {
		t.Fatalf("unconfigured property handled %v err %v frames %d", handled, err, len(bus.Frames())-before)
	}
	year, month, day, hour, minute, second, weekday := uint16(24), uint8(12), uint8(31), uint8(23), uint8(59), uint8(58), uint8(7)
	body, err = json.Marshal(commandArguments{Year: &year, Month: &month, Day: &day, Hour: &hour, Minute: &minute, Second: &second, Weekday: &weekday})
	if err != nil {
		t.Fatal(err)
	}
	if _, err, handled := inst.send.invokeNamed(context.Background(), "time", body); !handled || err != nil {
		t.Fatal(handled, err)
	}
	frames := bus.Frames()
	if len(frames) != before+1 || frames[len(frames)-1].Frame.ID().Value() != 0x04820000 {
		t.Fatalf("clock frames %d id %x", len(frames)-before, frames[len(frames)-1].Frame.ID().Value())
	}
}

func TestGreePropertyOmitsValueSendsNothing(t *testing.T) {
	recv := newFakeReceiver(t, "can0", 1)
	factory := factoryWith(recv, nil)
	bus, err := replay.NewBus(func() time.Duration { return time.Millisecond })
	if err != nil {
		t.Fatal(err)
	}
	factory.write = func(string) (periodic.Sender, error) { return bus, nil }
	raw, err := json.Marshal(Options{Profile: ProfileGree, CacheAge: 30 * time.Second, Units: GreeUnits{{Anchor: "equip-one", Unit: 32}}})
	if err != nil {
		t.Fatal(err)
	}
	inst := startedInstance(t, factory, config("gree-send", `{"interface":"can0"}`, string(raw)))
	unit := uint8(32)
	body, err := json.Marshal(commandArguments{Unit: &unit, Seed: uint32Ptr(0x1C800000)})
	if err != nil {
		t.Fatal(err)
	}
	_, err, handled := inst.send.invokeNamed(context.Background(), "property.0b", body)
	if !handled || err == nil || len(bus.Frames()) != 0 {
		t.Fatalf("omitted property value handled %v err %v frames %d", handled, err, len(bus.Frames()))
	}
}

func TestGreePropertyOmitsSeedSendsNothing(t *testing.T) {
	recv := newFakeReceiver(t, "can0", 1)
	factory := factoryWith(recv, nil)
	bus, err := replay.NewBus(func() time.Duration { return time.Millisecond })
	if err != nil {
		t.Fatal(err)
	}
	factory.write = func(string) (periodic.Sender, error) { return bus, nil }
	raw, err := json.Marshal(Options{Profile: ProfileGree, CacheAge: 30 * time.Second, Units: GreeUnits{
		{Anchor: "equip-one", Unit: 32},
		{Anchor: "equip-two", Unit: 33},
	}})
	if err != nil {
		t.Fatal(err)
	}
	inst := startedInstance(t, factory, config("gree-send", `{"interface":"can0"}`, string(raw)))
	unit32, unit33 := uint8(32), uint8(33)
	value1, value2 := uint16(1), uint16(2)
	zero, stated := uint32(0), uint32(0x1C800000)
	body, err := json.Marshal(commandArguments{Unit: &unit32, Value: &value1, Seed: &zero})
	if err != nil {
		t.Fatal(err)
	}
	_, err, handled := inst.send.invokeNamed(context.Background(), "property.0b", body)
	frames := bus.Frames()
	if !handled || err != nil || len(frames) != 1 || frames[0].Frame.ID().Value() != 0x1fd071 || len(frames[0].Frame.Data()) != 3 || frames[0].Frame.Data()[0] != 0 || frames[0].Frame.Data()[1] != 1 || frames[0].Frame.Data()[2] != 1 {
		t.Fatalf("explicit zero seed handled %v err %v frames %+v", handled, err, frames)
	}
	body, err = json.Marshal(commandArguments{Unit: &unit33, Value: &value2, Seed: &stated})
	if err != nil {
		t.Fatal(err)
	}
	_, err, handled = inst.send.invokeNamed(context.Background(), "property.0b", body)
	frames = bus.Frames()
	if !handled || err != nil || len(frames) != 2 || frames[1].Frame.ID().Value() != 0x1c9fd0f1 || len(frames[1].Frame.Data()) != 3 || frames[1].Frame.Data()[0] != 0 || frames[1].Frame.Data()[1] != 1 || frames[1].Frame.Data()[2] != 2 {
		t.Fatalf("explicit seed handled %v err %v frames %+v", handled, err, frames)
	}
	before := len(bus.Frames())
	body, err = json.Marshal(commandArguments{Unit: &unit32, Value: &value1})
	if err != nil {
		t.Fatal(err)
	}
	_, err, handled = inst.send.invokeNamed(context.Background(), "property.0b", body)
	if !handled || err == nil || len(bus.Frames()) != before {
		t.Fatalf("omitted seed unit 32 value 1 handled %v err %v frames %d", handled, err, len(bus.Frames())-before)
	}
	body, err = json.Marshal(commandArguments{Unit: &unit33, Value: &value2})
	if err != nil {
		t.Fatal(err)
	}
	_, err, handled = inst.send.invokeNamed(context.Background(), "property.0b", body)
	if !handled || err == nil || len(bus.Frames()) != before {
		t.Fatalf("omitted seed unit 33 value 2 handled %v err %v frames %d", handled, err, len(bus.Frames())-before)
	}
}

func TestGreeSettingOmitsValueSendsNothing(t *testing.T) {
	recv := newFakeReceiver(t, "can0", 1)
	factory := factoryWith(recv, nil)
	bus, err := replay.NewBus(func() time.Duration { return time.Millisecond })
	if err != nil {
		t.Fatal(err)
	}
	factory.write = func(string) (periodic.Sender, error) { return bus, nil }
	raw, err := json.Marshal(Options{Profile: ProfileGree, CacheAge: 30 * time.Second, Units: GreeUnits{{Anchor: "equip-one", Unit: 32}}})
	if err != nil {
		t.Fatal(err)
	}
	inst := startedInstance(t, factory, config("gree-send", `{"interface":"can0"}`, string(raw)))
	unit := uint8(32)
	class := uint8(canbusreg.GreeVRFIndoorUnit)
	deadline := time.Now().Add(300 * time.Millisecond)
	body, err := json.Marshal(commandArguments{Unit: &unit, Class: &class, Deadline: &deadline})
	if err != nil {
		t.Fatal(err)
	}
	_, err, handled := inst.send.invokeNamed(context.Background(), "setting.73:00", body)
	if !handled || err == nil || len(bus.Frames()) != 0 {
		t.Fatalf("omitted value handled %v err %v frames %d", handled, err, len(bus.Frames()))
	}
}

func uint32Ptr(v uint32) *uint32 { return &v }

type submitPusher struct {
	inner periodic.Sender
	once  sync.Once
	push  func()
}

func (s *submitPusher) Submit(frame canbus.Frame) (periodic.Submission, error) {
	sub, err := s.inner.Submit(frame)
	if err == nil && sub.Accepted {
		s.once.Do(s.push)
	}
	return sub, err
}

func TestGreeHostedSettingObservesMatchingReport(t *testing.T) {
	recv := newFakeReceiver(t, "can0", 1)
	factory := factoryWith(recv, nil)
	bus, err := replay.NewBus(func() time.Duration { return time.Millisecond })
	if err != nil {
		t.Fatal(err)
	}
	factory.write = func(string) (periodic.Sender, error) {
		return &submitPusher{inner: bus, push: func() {
			recv.push(10, greeDataID(32, 0x73), true, 0, 0xe6, 0)
		}}, nil
	}
	raw, err := json.Marshal(Options{Profile: ProfileGree, CacheAge: 30 * time.Second, Units: GreeUnits{{Anchor: "equip-one", Unit: 32}}})
	if err != nil {
		t.Fatal(err)
	}
	inst := startedInstance(t, factory, config("gree-report", `{"interface":"can0"}`, string(raw)))
	unit := uint8(32)
	class := uint8(canbusreg.GreeVRFIndoorUnit)
	value := uint16(0x00e6)
	deadline := time.Now().Add(2 * time.Second)
	body, err := json.Marshal(commandArguments{Unit: &unit, Class: &class, Value: &value, Deadline: &deadline})
	if err != nil {
		t.Fatal(err)
	}
	out, err, handled := inst.send.invokeNamed(context.Background(), "setting.73:00", body)
	if !handled || err != nil {
		t.Fatalf("handled %v err %v", handled, err)
	}
	var result commandResult
	if err := json.Unmarshal(out, &result); err != nil {
		t.Fatal(err)
	}
	if result.Status != string(canbusreg.GreeVRFReported) || !result.Accepted || len(bus.Frames()) != 1 {
		t.Fatalf("status %q accepted %v frames %d body %s", result.Status, result.Accepted, len(bus.Frames()), out)
	}
}

func TestGreeLaterFragmentDoesNotRepublishOmittedPoint(t *testing.T) {
	priority := int32(1)
	inst := greeReady(t, GreeUnits{{
		Anchor: "equip-one", Unit: 32,
		Zones: []GreeZoneRelation{{Zone: "zone-main", Basis: "supply-main", Priority: &priority}},
	}})
	inst.retainGree(greeFrame(t, 1, time.Millisecond, greeDataID(32, 0x10), []byte{0, 1, 0, 1, 0, 0x40, 0x60}))
	wideAt := 2 * time.Millisecond
	wide := greeFrame(t, 2, wideAt, greeDataID(32, 0x20), []byte{0, 123, 50})
	inst.retainGree(wide)
	first, err := inst.greeEvaluations()
	if err != nil {
		t.Fatal(err)
	}
	air := greeFact(first, "thermal.measurement.air_temperature")
	if air == nil || string(air.Times.ReceiptMonotonic.Nanoseconds) != strconv.FormatInt(wideAt.Nanoseconds(), 10) {
		t.Fatalf("wide fragment air temperature %+v", air)
	}
	wideDigest := frameEvidence(wide.RawRecord[:]).Digest
	if len(air.Evidence) != 1 || air.Evidence[0].Digest != wideDigest {
		t.Fatalf("wide evidence %+v", air.Evidence)
	}
	inst.retainGree(greeFrame(t, 3, 3*time.Millisecond, greeDataID(32, 0x20), []byte{1, 9}))
	second, err := inst.greeEvaluations()
	if err != nil {
		t.Fatal(err)
	}
	if again := greeFact(second, "thermal.measurement.air_temperature"); again != nil {
		t.Fatalf("omitted point republished at %s digest %s", again.Times.ReceiptMonotonic.Nanoseconds, again.Evidence[0].Digest)
	}
}

func TestGreeFaultBeforeIdentityPublishesWithFaultEvidence(t *testing.T) {
	priority := int32(1)
	inst := greeReady(t, GreeUnits{{
		Anchor: "equip-one", Unit: 32,
		Zones: []GreeZoneRelation{{Zone: "zone-main", Basis: "supply-main", Priority: &priority}},
	}})
	faultAt := 2 * time.Millisecond
	fault := greeFrame(t, 2, faultAt, greeDataID(32, 0x1e), []byte{0, 1})
	inst.retainGree(fault)
	early, err := inst.greeEvaluations()
	if err != nil {
		t.Fatal(err)
	}
	if greeFact(early, "thermal.status.terminal_unit_fault") != nil {
		t.Fatal("fault published before the class")
	}
	ident := greeFrame(t, 5, 5*time.Millisecond, greeDataID(32, 0x10), []byte{0, 1, 0, 1, 0, 0x40, 0x60})
	inst.retainGree(ident)
	late, err := inst.greeEvaluations()
	if err != nil {
		t.Fatal(err)
	}
	got := greeFact(late, "thermal.status.terminal_unit_fault")
	if got == nil {
		t.Fatal("fault stayed unpublished after the class was learned")
	}
	if string(got.Times.ReceiptMonotonic.Nanoseconds) != strconv.FormatInt(faultAt.Nanoseconds(), 10) {
		t.Fatalf("fault receipt %s", got.Times.ReceiptMonotonic.Nanoseconds)
	}
	want := frameEvidence(fault.RawRecord[:]).Digest
	identDigest := frameEvidence(ident.RawRecord[:]).Digest
	if len(got.Evidence) != 1 || got.Evidence[0].Digest != want || got.Evidence[0].Digest == identDigest {
		t.Fatalf("fault evidence %+v", got.Evidence)
	}
}

func TestGreeOmittedPriorityWithholdsTerminalFact(t *testing.T) {
	declared, same := int32(4), int32(4)
	cases := []struct {
		name  string
		zones []GreeZoneRelation
		want  bool
	}{
		{"omitted", []GreeZoneRelation{
			{Zone: "zone-main", Basis: "supply-main", Priority: &declared},
			{Zone: "zone-side", Basis: "supply-side"},
		}, false},
		{"same", []GreeZoneRelation{
			{Zone: "zone-main", Basis: "supply-main", Priority: &declared},
			{Zone: "zone-side", Basis: "supply-side", Priority: &same},
		}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inst := greeReady(t, GreeUnits{{Anchor: "equip-one", Unit: 32, Zones: tc.zones}})
			inst.retainGree(greeFrame(t, 1, time.Millisecond, greeDataID(32, 0x10), []byte{0, 1, 0, 1, 0, 0x40, 0x60}))
			inst.retainGree(greeFrame(t, 2, 2*time.Millisecond, greeDataID(32, 0x1e), []byte{0, 1}))
			got, err := inst.greeEvaluations()
			if err != nil {
				t.Fatal(err)
			}
			if present := greeFact(got, "thermal.status.terminal_unit_fault") != nil; present != tc.want {
				t.Fatalf("terminal fact present %v", present)
			}
		})
	}
}

func greeReady(t *testing.T, units GreeUnits) *instance {
	t.Helper()
	raw, err := json.Marshal(Options{Profile: ProfileGree, CacheAge: 30 * time.Second, Units: units})
	if err != nil {
		t.Fatal(err)
	}
	inst := plannedNamespace(t, "gree-host", "can0", string(raw))
	h := greeHoldOf(inst)
	h.mu.Lock()
	h.bridge = testBridge
	h.mu.Unlock()
	return inst
}

func greeFrame(t *testing.T, seq uint64, mono time.Duration, id uint32, data []byte) canbusreg.Evidence {
	t.Helper()
	ev := nsEvidence(t, "can0", 1, seq, mono, id, true, data)
	raw := make([]byte, canbus.SocketCANRecordSize)
	binary.NativeEndian.PutUint32(raw[:4], id|0x80000000)
	raw[4] = byte(len(data))
	copy(raw[8:], data)
	copy(ev.RawRecord[:], raw)
	return ev
}

func greeFact(evals map[string]roweval.Evaluation, field string) *semreg.FactCandidate {
	for _, ev := range evals {
		if ev.Candidate != nil && string(ev.Candidate.Key.FactID) == field {
			fact := *ev.Candidate
			return &fact
		}
	}
	return nil
}

func greeDataID(unit, typ uint32) uint32 {
	return 0x1effc000 | unit<<7 | typ
}

func greeAddressedID(unit, typ uint32) uint32 {
	return 0x1cffc000 | unit<<7 | typ
}

func greeSymbol(fact *semreg.FactCandidate) string {
	if fact == nil || fact.Value.Symbol == nil {
		return ""
	}
	return fact.Value.Symbol.Token
}

func TestIdleGreeReportsDoNotAccumulate(t *testing.T) {
	recv := newFakeReceiver(t, "can0", 1)
	factory := factoryWith(recv, nil)
	bus, err := replay.NewBus(func() time.Duration { return time.Millisecond })
	if err != nil {
		t.Fatal(err)
	}
	factory.write = func(string) (periodic.Sender, error) { return bus, nil }
	raw, err := json.Marshal(Options{Profile: ProfileGree, CacheAge: 30 * time.Second, Units: GreeUnits{{Anchor: "equip-one", Unit: 32}}})
	if err != nil {
		t.Fatal(err)
	}
	inst := startedInstance(t, factory, config("gree-idle", `{"interface":"can0"}`, string(raw)))
	for n := uint64(1); n <= 20; n++ {
		recv.push(n, greeDataID(32, 0x73), true, 0, 0xe6, 0)
	}
	waitFor(t, "frames", func() bool {
		got, _, _ := inst.counts()
		return got == 20
	})
	if inst.send == nil || inst.send.reports == nil {
		t.Fatal("writer-backed instance has no report queue")
	}
	inst.send.reports.mu.Lock()
	retained := 0
	for _, sub := range inst.send.reports.subs {
		retained += len(sub.queue)
	}
	waiters := len(inst.send.reports.subs)
	inst.send.reports.mu.Unlock()
	if waiters != 0 || retained != 0 {
		t.Fatalf("idle setting reports retained %d on %d waiters", retained, waiters)
	}
}

func TestGreePartialSetpointKeepsEarlierEvidence(t *testing.T) {
	priority := int32(1)
	inst := greeReady(t, GreeUnits{{
		Anchor: "equip-one", Unit: 32,
		Zones: []GreeZoneRelation{{Zone: "zone-main", Basis: "supply-main", Priority: &priority}},
	}})
	inst.retainGree(greeFrame(t, 1, time.Millisecond, greeDataID(32, 0x10), []byte{0, 1, 0, 1, 0, 0x40, 0x60}))
	fullAt := 2 * time.Millisecond
	full := greeFrame(t, 2, fullAt, greeDataID(32, 0x73), []byte{0, 0xe6, 0})
	inst.retainGree(full)
	first, err := inst.greeEvaluations()
	if err != nil {
		t.Fatal(err)
	}
	setpoint := greeFact(first, "thermal.setpoint.temperature_setpoint")
	fullDigest := frameEvidence(full.RawRecord[:]).Digest
	if setpoint == nil || string(setpoint.Times.ReceiptMonotonic.Nanoseconds) != strconv.FormatInt(fullAt.Nanoseconds(), 10) || len(setpoint.Evidence) != 1 || setpoint.Evidence[0].Digest != fullDigest {
		t.Fatalf("complete setpoint %+v", setpoint)
	}
	partialAt := 3 * time.Millisecond
	partial := greeFrame(t, 3, partialAt, greeDataID(32, 0x73), []byte{0, 0x11})
	inst.retainGree(partial)
	second, err := inst.greeEvaluations()
	if err != nil {
		t.Fatal(err)
	}
	if again := greeFact(second, "thermal.setpoint.temperature_setpoint"); again != nil {
		t.Fatalf("partial frame refreshed setpoint at %s digest %s", again.Times.ReceiptMonotonic.Nanoseconds, again.Evidence[0].Digest)
	}
}

func TestGreePowerOffCitesThePowerFrame(t *testing.T) {
	priority := int32(1)
	units := GreeUnits{{
		Anchor: "equip-one", Unit: 32,
		Zones: []GreeZoneRelation{{Zone: "zone-main", Basis: "supply-main", Priority: &priority}},
	}}
	identity := []byte{0, 1, 0, 1, 0, 0x40, 0x60}
	orders := [][]struct {
		id   uint32
		data []byte
	}{
		{
			{greeDataID(32, 0x1f), []byte{0, 0}},
			{greeDataID(32, 0x21), []byte{0, 1}},
			{greeDataID(32, 0x10), identity},
		},
		{
			{greeDataID(32, 0x10), identity},
			{greeDataID(32, 0x1f), []byte{0, 0}},
			{greeDataID(32, 0x21), []byte{0, 1}},
		},
		{
			{greeDataID(32, 0x21), []byte{0, 1}},
			{greeDataID(32, 0x1f), []byte{0, 0}},
			{greeDataID(32, 0x10), identity},
		},
	}
	for _, order := range orders {
		inst := greeReady(t, units)
		var power, mode canbusreg.Evidence
		for n, step := range order {
			ev := greeFrame(t, uint64(n+1), time.Duration(n+1)*time.Millisecond, step.id, step.data)
			switch step.id {
			case greeDataID(32, 0x1f):
				power = ev
			case greeDataID(32, 0x21):
				mode = ev
			}
			inst.retainGree(ev)
		}
		got, err := inst.greeEvaluations()
		if err != nil {
			t.Fatal(err)
		}
		fact := greeFact(got, "thermal.mode.terminal_unit")
		powerDigest := frameEvidence(power.RawRecord[:]).Digest
		modeDigest := frameEvidence(mode.RawRecord[:]).Digest
		citesPower, citesMode := false, false
		if fact != nil {
			for _, ref := range fact.Evidence {
				if ref.Digest == powerDigest {
					citesPower = true
				}
				if ref.Digest == modeDigest {
					citesMode = true
				}
			}
		}
		if fact == nil || greeSymbol(fact) != "thermal.mode.terminal_unit.off" || !citesPower || !citesMode {
			t.Fatalf("off candidate %+v symbol %s power %v mode %v", fact, greeSymbol(fact), citesPower, citesMode)
		}
	}
}

func TestGreePowerReevaluatesRetainedMode(t *testing.T) {
	priority := int32(1)
	inst := greeReady(t, GreeUnits{{
		Anchor: "equip-one", Unit: 32,
		Zones: []GreeZoneRelation{{Zone: "zone-main", Basis: "supply-main", Priority: &priority}},
	}})
	inst.retainGree(greeFrame(t, 1, time.Millisecond, greeDataID(32, 0x10), []byte{0, 1, 0, 1, 0, 0x40, 0x60}))
	modeAt := 2 * time.Millisecond
	mode := greeFrame(t, 2, modeAt, greeDataID(32, 0x21), []byte{0, 1})
	inst.retainGree(mode)
	early, err := inst.greeEvaluations()
	if err != nil {
		t.Fatal(err)
	}
	if got := greeFact(early, "thermal.mode.terminal_unit"); got != nil {
		t.Fatalf("mode published before power: %s", greeSymbol(got))
	}
	on := greeFrame(t, 3, 3*time.Millisecond, greeDataID(32, 0x1f), []byte{0, 1})
	inst.retainGree(on)
	powered, err := inst.greeEvaluations()
	if err != nil {
		t.Fatal(err)
	}
	cool := greeFact(powered, "thermal.mode.terminal_unit")
	modeDigest := frameEvidence(mode.RawRecord[:]).Digest
	onDigest := frameEvidence(on.RawRecord[:]).Digest
	citesMode, citesOn := false, false
	citesModeOrigin, citesOnOrigin := false, false
	ordered, originOrdered := false, false
	if cool != nil {
		for _, ref := range cool.Evidence {
			citesMode = citesMode || ref.Digest == modeDigest
			citesOn = citesOn || ref.Digest == onDigest
		}
		for _, ref := range cool.Origin.Evidence {
			citesModeOrigin = citesModeOrigin || ref.Digest == modeDigest
			citesOnOrigin = citesOnOrigin || ref.Digest == onDigest
		}
		ordered = len(cool.Evidence) == 2 && cool.Evidence[0].Digest < cool.Evidence[1].Digest
		originOrdered = len(cool.Origin.Evidence) == 2 && cool.Origin.Evidence[0].Digest < cool.Origin.Evidence[1].Digest
	}
	if cool == nil || greeSymbol(cool) != "thermal.mode.terminal_unit.cool" || string(cool.Times.ReceiptMonotonic.Nanoseconds) != strconv.FormatInt(modeAt.Nanoseconds(), 10) || !citesMode || !citesOn || !citesModeOrigin || !citesOnOrigin || !ordered || !originOrdered {
		t.Fatalf("powered mode %+v symbol %s", cool, greeSymbol(cool))
	}
	replayed := greeReady(t, GreeUnits{{
		Anchor: "equip-one", Unit: 32,
		Zones: []GreeZoneRelation{{Zone: "zone-main", Basis: "supply-main", Priority: &priority}},
	}})
	replayedMode := greeFrame(t, 2, modeAt, greeDataID(32, 0x21), []byte{0, 1})
	replayedOn := greeFrame(t, 3, 3*time.Millisecond, greeDataID(32, 0x1f), []byte{0, 1})
	replayed.retainGree(replayedMode)
	replayed.retainGree(replayedOn)
	beforeIdentity, err := replayed.greeEvaluations()
	if err != nil {
		t.Fatal(err)
	}
	if got := greeFact(beforeIdentity, "thermal.mode.terminal_unit"); got != nil {
		t.Fatalf("mode published before identity: %s", greeSymbol(got))
	}
	replayed.retainGree(greeFrame(t, 4, 4*time.Millisecond, greeDataID(32, 0x10), []byte{0, 1, 0, 1, 0, 0x40, 0x60}))
	afterIdentity, err := replayed.greeEvaluations()
	if err != nil {
		t.Fatal(err)
	}
	replayedCool := greeFact(afterIdentity, "thermal.mode.terminal_unit")
	replayedModeDigest := frameEvidence(replayedMode.RawRecord[:]).Digest
	replayedOnDigest := frameEvidence(replayedOn.RawRecord[:]).Digest
	citesMode, citesOn = false, false
	citesModeOrigin, citesOnOrigin = false, false
	ordered, originOrdered = false, false
	if replayedCool != nil {
		for _, ref := range replayedCool.Evidence {
			citesMode = citesMode || ref.Digest == replayedModeDigest
			citesOn = citesOn || ref.Digest == replayedOnDigest
		}
		for _, ref := range replayedCool.Origin.Evidence {
			citesModeOrigin = citesModeOrigin || ref.Digest == replayedModeDigest
			citesOnOrigin = citesOnOrigin || ref.Digest == replayedOnDigest
		}
		ordered = len(replayedCool.Evidence) == 2 && replayedCool.Evidence[0].Digest < replayedCool.Evidence[1].Digest
		originOrdered = len(replayedCool.Origin.Evidence) == 2 && replayedCool.Origin.Evidence[0].Digest < replayedCool.Origin.Evidence[1].Digest
	}
	if replayedCool == nil || greeSymbol(replayedCool) != "thermal.mode.terminal_unit.cool" || string(replayedCool.Times.ReceiptMonotonic.Nanoseconds) != strconv.FormatInt(modeAt.Nanoseconds(), 10) || !citesMode || !citesOn || !citesModeOrigin || !citesOnOrigin || !ordered || !originOrdered {
		t.Fatalf("identity replay %+v symbol %s", replayedCool, greeSymbol(replayedCool))
	}
	if replayedCool.Times.ReceivedAt != cool.Times.ReceivedAt || replayedCool.Times.EvaluatedAt != cool.Times.EvaluatedAt {
		t.Fatalf("identity replay changed mode wall points from %+v to %+v", cool.Times, replayedCool.Times)
	}
	off := greeFrame(t, 4, 4*time.Millisecond, greeDataID(32, 0x1f), []byte{0, 0})
	inst.retainGree(off)
	unpowered, err := inst.greeEvaluations()
	if err != nil {
		t.Fatal(err)
	}
	got := greeFact(unpowered, "thermal.mode.terminal_unit")
	offDigest := frameEvidence(off.RawRecord[:]).Digest
	if got == nil || greeSymbol(got) != "thermal.mode.terminal_unit.off" || len(got.Evidence) != 2 || got.Evidence[0].Digest != modeDigest || got.Evidence[1].Digest != offDigest || string(got.Times.ReceiptMonotonic.Nanoseconds) != strconv.FormatInt(modeAt.Nanoseconds(), 10) {
		t.Fatalf("power-off mode %+v symbol %s", got, greeSymbol(got))
	}
	if got.Times.ReceivedAt != cool.Times.ReceivedAt || got.Times.EvaluatedAt != cool.Times.EvaluatedAt {
		t.Fatalf("power-off replay changed mode wall points from %+v to %+v", cool.Times, got.Times)
	}
}

func TestGreeIdentityReplayKeepsNewerFaultClear(t *testing.T) {
	priority := int32(1)
	inst := greeReady(t, GreeUnits{{
		Anchor: "equip-one", Unit: 32,
		Zones: []GreeZoneRelation{{Zone: "zone-main", Basis: "supply-main", Priority: &priority}},
	}})
	faultAt := 2 * time.Millisecond
	fault := greeFrame(t, 2, faultAt, greeAddressedID(32, 0x1e), []byte{0, 1})
	clearAt := 4 * time.Millisecond
	clear := greeFrame(t, 4, clearAt, greeDataID(32, 0x1e), []byte{0, 0})
	inst.retainGree(fault)
	inst.retainGree(clear)
	inst.retainGree(greeFrame(t, 6, 6*time.Millisecond, greeDataID(32, 0x10), []byte{0, 1, 0, 1, 0, 0x40, 0x60}))
	got, err := inst.greeEvaluations()
	if err != nil {
		t.Fatal(err)
	}
	var facts []*semreg.FactCandidate
	for _, ev := range got {
		if ev.Candidate != nil && string(ev.Candidate.Key.FactID) == "thermal.status.terminal_unit_fault" {
			fact := *ev.Candidate
			facts = append(facts, &fact)
		}
	}
	clearDigest := frameEvidence(clear.RawRecord[:]).Digest
	faultDigest := frameEvidence(fault.RawRecord[:]).Digest
	if len(facts) != 1 || facts[0].Revision != "1" || greeSymbol(facts[0]) != "thermal.status.terminal_unit_fault.clear" || string(facts[0].Times.ReceiptMonotonic.Nanoseconds) != strconv.FormatInt(clearAt.Nanoseconds(), 10) || len(facts[0].Evidence) != 1 || facts[0].Evidence[0].Digest != clearDigest || facts[0].Evidence[0].Digest == faultDigest {
		t.Fatalf("replayed fault %+v", facts)
	}
}

func TestGreeSetTemperatureRejectsBoundUnconfiguredUnit(t *testing.T) {
	sim := periodic.NewSimulated(liveClock().Now)
	id, err := canbus.NewInterfaceIdentity("can0", 1)
	if err != nil {
		t.Fatal(err)
	}
	path, err := NewPath(InstanceConfig{Interface: "can0", Options: Options{
		Profile: ProfileGree, CacheAge: 30 * time.Second, Units: GreeUnits{{Anchor: "equip-one", Unit: 32}},
	}}, id, sim, liveClock())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(path.Stop)
	other := GreeUnits{{Anchor: "equip-other", Unit: 33, Zones: []GreeZoneRelation{{Zone: "zone-a", Basis: "configured", SettingOwner: true}}}}
	if err := path.BindGree(testBridge, "inst-gree", other, map[string]canbusreg.GreeVRFDeviceClass{"equip-other": canbusreg.GreeVRFIndoorUnit}); err != nil {
		t.Fatal(err)
	}
	if err := path.SendSetTemperature(zoneRef(t), kelvinOf("29615", -2), nil); err == nil || len(sim.Frames()) != 0 {
		t.Fatalf("bound unit 33 err=%v frames=%d", err, len(sim.Frames()))
	}
	configured := GreeUnits{{Anchor: "equip-one", Unit: 32, Zones: []GreeZoneRelation{{Zone: "zone-a", Basis: "configured", SettingOwner: true}}}}
	if err := path.BindGree(testBridge, "inst-gree", configured, map[string]canbusreg.GreeVRFDeviceClass{"equip-one": canbusreg.GreeVRFIndoorUnit}); err != nil {
		t.Fatal(err)
	}
	if err := path.SendSetTemperature(zoneRef(t), kelvinOf("29615", -2), nil); err != nil || len(sim.Frames()) != 1 {
		t.Fatalf("configured unit err=%v frames=%d", err, len(sim.Frames()))
	}
	assertFrame(t, sim.Frames()[0].Frame, true, 0x1cbfd073, "0003e600")
}

func TestSettingReportReachesEveryWaiter(t *testing.T) {
	q := newReportQueue()
	t.Cleanup(q.stop)
	first := q.subscribe()
	second := q.subscribe()
	id, err := canbus.NewInterfaceIdentity("can0", 1)
	if err != nil {
		t.Fatal(err)
	}
	q.offer(settingReport(t, id, greeDataID(32, 0x73), []byte{0, 0xe6, 0}, sendGeneration, time.Millisecond))
	for _, waiter := range []*reportSub{first, second} {
		got, ok := q.pop(waiter)
		if !ok {
			t.Fatal("waiter did not receive the setting report")
		}
		if got.Point.Key.Unit != 32 || !got.Point.Present {
			t.Fatalf("report %+v", got.Point.Key)
		}
	}
	if left := len(q.unsubscribe(first)) + len(q.unsubscribe(second)); left != 0 {
		t.Fatalf("delivered report still queued: %d", left)
	}
	for n := 0; n < 20; n++ {
		q.offer(settingReport(t, id, greeDataID(32, 0x73), []byte{0, 0xe6, 0}, sendGeneration, time.Millisecond))
	}
	q.mu.Lock()
	retained := len(first.queue) + len(second.queue)
	waiters := len(q.subs)
	q.mu.Unlock()
	if waiters != 0 || retained != 0 {
		t.Fatalf("reports retained with no waiter: %d reports, %d waiters", retained, waiters)
	}
}

func TestConcurrentGreeSettingsKeepSeparateReports(t *testing.T) {
	sim := periodic.NewSimulated(liveClock().Now)
	sender := &scriptedSender{inner: sim}
	id, err := canbus.NewInterfaceIdentity("can0", 1)
	if err != nil {
		t.Fatal(err)
	}
	path, err := NewPath(InstanceConfig{Interface: "can0", Options: Options{
		Profile: ProfileGree, CacheAge: 30 * time.Second,
		Units: GreeUnits{{Anchor: "equip-one", Unit: 32}, {Anchor: "equip-two", Unit: 33}},
	}}, id, sender, liveClock())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(path.Stop)
	submitted := make(chan struct{})
	sender.after = func(sub periodic.Submission) {
		select {
		case <-submitted:
			path.OfferGreeReport(settingReport(t, path.identity, greeDataID(32, 0x73), []byte{0, 0xe6, 0}, sendGeneration, sub.Monotonic+1))
		default:
			close(submitted)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = path.ExecuteGreeSetting(ctx, time.Now().Add(2*time.Second), canbusreg.GreeVRFIndoorUnit, 33, 0x73, 0, 231)
	}()
	select {
	case <-submitted:
	case <-time.After(time.Second):
		cancel()
		<-done
		t.Fatal("unit 33 did not submit")
	}
	time.Sleep(20 * time.Millisecond)
	out, err := path.ExecuteGreeSetting(context.Background(), time.Now().Add(2*time.Second), canbusreg.GreeVRFIndoorUnit, 32, 0x73, 0, 230)
	cancel()
	<-done
	if err != nil || out.Status != canbusreg.GreeVRFReported || out.Report == nil || out.Report.Point.Key.Unit != 32 {
		t.Fatalf("unit 32 %+v err=%v", out, err)
	}
}

func TestGreeMatchingReportSurvivesAFullReadback(t *testing.T) {
	sim := periodic.NewSimulated(liveClock().Now)
	sender := &scriptedSender{inner: sim}
	id, err := canbus.NewInterfaceIdentity("can0", 1)
	if err != nil {
		t.Fatal(err)
	}
	path, err := NewPath(InstanceConfig{Interface: "can0", Options: Options{
		Profile: ProfileGree, CacheAge: 30 * time.Second, Units: GreeUnits{{Anchor: "equip-one", Unit: 32}},
	}}, id, sender, liveClock())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(path.Stop)
	sender.after = func(sub periodic.Submission) {
		for n := 0; n < 129; n++ {
			path.OfferGreeReport(settingReport(t, path.identity, greeDataID(33, 0x73), []byte{0, 0xe6, 0}, sendGeneration, sub.Monotonic+1))
		}
		path.OfferGreeReport(settingReport(t, path.identity, greeDataID(32, 0x73), []byte{0, 0xe6, 0}, sendGeneration, sub.Monotonic+1))
		time.Sleep(250 * time.Millisecond)
	}
	deadline := time.Now().Add(80 * time.Millisecond)
	out, err := path.ExecuteGreeSetting(context.Background(), deadline, canbusreg.GreeVRFIndoorUnit, 32, 0x73, 0, 230)
	if err != nil || out.Status != canbusreg.GreeVRFReported || out.Report == nil || out.Report.Point.Key.Unit != 32 || !time.Now().After(deadline) || len(sim.Frames()) != 1 {
		t.Fatalf("status %s err %v report %v after deadline %v frames %d", out.Status, err, out.Report != nil, time.Now().After(deadline), len(sim.Frames()))
	}
}

func TestGreeRejectedCommitReusesTheNextRevision(t *testing.T) {
	priority := int32(1)
	inst := greeReady(t, GreeUnits{{
		Anchor: "equip-one", Unit: 32,
		Zones: []GreeZoneRelation{{Zone: "zone-main", Basis: "supply-main", Priority: &priority}},
	}})
	pub := &recordingPublisher{}
	session := feedSession{pub: pub}
	publish := func(ev canbusreg.Evidence) {
		t.Helper()
		inst.retainGree(ev)
		inst.publishReceived(context.Background(), session, ev)
	}
	publish(greeFrame(t, 1, time.Millisecond, greeDataID(32, 0x10), []byte{0, 1, 0, 1, 0, 0x40, 0x60}))
	publish(greeFrame(t, 2, 2*time.Millisecond, greeDataID(32, 0x1e), []byte{0, 1}))
	token, revision, ok := greePublishedFault(pub.snapshot())
	if !ok || token != "thermal.status.terminal_unit_fault.present" || revision != "1" {
		t.Fatalf("committed fault %s %s", token, revision)
	}
	committed := len(pub.snapshot())
	pub.mu.Lock()
	pub.commitErr = errors.New("commit refused")
	pub.mu.Unlock()
	publish(greeFrame(t, 3, 3*time.Millisecond, greeDataID(32, 0x1e), []byte{0, 0}))
	if len(pub.snapshot()) != committed {
		t.Fatal("rejected commit was recorded")
	}
	pub.mu.Lock()
	pub.commitErr = nil
	pub.mu.Unlock()
	publish(greeFrame(t, 4, 4*time.Millisecond, greeDataID(32, 0x1e), []byte{0, 0}))
	token, revision, ok = greePublishedFault(pub.snapshot())
	if !ok || token != "thermal.status.terminal_unit_fault.clear" || revision != "2" {
		t.Fatalf("next fault %s revision %s", token, revision)
	}
}

func greePublishedFault(batches []semreg.PublicationBatch) (token string, revision semreg.Uint64, ok bool) {
	for i := len(batches) - 1; i >= 0; i-- {
		for _, fact := range batches[i].FactUpserts {
			if string(fact.Key.FactID) != "thermal.status.terminal_unit_fault" || fact.Value == nil || fact.Value.Symbol == nil {
				continue
			}
			return fact.Value.Symbol.Token, fact.Revision, true
		}
	}
	return "", "", false
}

func TestGreeReportOfferDoesNotBlockOnASlowSubscriber(t *testing.T) {
	q := newReportQueue()
	t.Cleanup(q.stop)
	first := q.subscribe()
	second := q.subscribe()
	id, err := canbus.NewInterfaceIdentity("can0", 1)
	if err != nil {
		t.Fatal(err)
	}
	q.offer(settingReport(t, id, greeDataID(32, 0x73), []byte{0, 0xe6, 0}, sendGeneration, time.Millisecond))
	got, ok := q.pop(second)
	if !ok {
		t.Fatal("a subscriber that has not read blocked delivery to the next subscriber")
	}
	if got.Point.Key.Unit != 32 {
		t.Fatalf("report %+v", got.Point.Key)
	}
	if _, ok := q.pop(first); !ok {
		t.Fatal("the first subscriber did not keep its own copy")
	}
}

func TestGreeSettingReportOfferedDuringSubmitSurvivesTheDeadline(t *testing.T) {
	sim := periodic.NewSimulated(liveClock().Now)
	sender := &scriptedSender{inner: sim}
	id, err := canbus.NewInterfaceIdentity("can0", 1)
	if err != nil {
		t.Fatal(err)
	}
	path, err := NewPath(InstanceConfig{Interface: "can0", Options: Options{
		Profile: ProfileGree, CacheAge: 30 * time.Second, Units: GreeUnits{{Anchor: "equip-one", Unit: 32}},
	}}, id, sender, liveClock())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(path.Stop)
	sender.after = func(sub periodic.Submission) {
		path.OfferGreeReport(settingReport(t, path.identity, greeDataID(32, 0x73), []byte{0, 0xe6, 0}, sendGeneration, sub.Monotonic+1))
		path.Stop()
		time.Sleep(250 * time.Millisecond)
	}
	deadline := time.Now().Add(80 * time.Millisecond)
	out, err := path.ExecuteGreeSetting(context.Background(), deadline, canbusreg.GreeVRFIndoorUnit, 32, 0x73, 0, 230)
	if err != nil || out.Status != canbusreg.GreeVRFReported || out.Report == nil || !time.Now().After(deadline) {
		t.Fatalf("status %s err %v after deadline %v report %v", out.Status, err, time.Now().After(deadline), out.Report != nil)
	}
}

func TestGreeExpiredSettingReturnsWhileReportsKeepArriving(t *testing.T) {
	sim := periodic.NewSimulated(liveClock().Now)
	sender := &scriptedSender{inner: sim}
	id, err := canbus.NewInterfaceIdentity("can0", 1)
	if err != nil {
		t.Fatal(err)
	}
	path, err := NewPath(InstanceConfig{Interface: "can0", Options: Options{
		Profile: ProfileGree, CacheAge: 30 * time.Second, Units: GreeUnits{{Anchor: "equip-one", Unit: 32}},
	}}, id, sender, liveClock())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(path.Stop)
	q := path.reports
	const backlog = 256
	report := settingReport(t, id, greeDataID(33, 0x73), []byte{0, 0xe6, 0}, sendGeneration, time.Millisecond)
	startTraffic, stopTraffic, trafficDone := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(trafficDone)
		select {
		case <-stopTraffic:
			return
		case <-startTraffic:
		}
		for {
			select {
			case <-stopTraffic:
				return
			default:
			}
			q.mu.Lock()
			room := len(q.subs) == 0 || len(q.subs[0].queue) < backlog
			q.mu.Unlock()
			if room {
				path.OfferGreeReport(report)
			}
			runtime.Gosched()
		}
	}()
	delayed := settingReport(t, id, greeDataID(32, 0x73), []byte{0, 0xe6, 0}, sendGeneration, time.Millisecond)
	deadline := time.Now().Add(100 * time.Millisecond)
	sender.after = func(sub periodic.Submission) {
		delayed.Evidence.Monotonic = sub.Monotonic + 1
		delayed.Point.Received = delayed.Evidence.Monotonic
		time.Sleep(time.Until(deadline) + time.Millisecond)
		for n := 0; n < backlog; n++ {
			path.OfferGreeReport(report)
		}
		close(startTraffic)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var offerDelayed sync.Once
	scanCtx := greeDeadlineScanContext{Context: ctx, check: func() {
		select {
		case <-startTraffic:
			// Simulate a report whose decoding finishes after the final scan starts.
			offerDelayed.Do(func() { path.OfferGreeReport(delayed) })
		default:
		}
	}}
	done := make(chan struct{})
	var out canbusreg.GreeVRFWriteOutcome
	var callErr error
	defer func() {
		cancel()
		close(stopTraffic)
		<-trafficDone
		<-done
	}()
	go func() {
		defer close(done)
		out, callErr = path.ExecuteGreeSetting(scanCtx, deadline, canbusreg.GreeVRFIndoorUnit, 32, 0x73, 0, 230)
	}()
	select {
	case <-done:
		if callErr != nil || !out.Submission.Accepted || out.Status != canbusreg.GreeVRFNotReported || out.Report != nil {
			t.Fatalf("setting outcome %+v, %v", out, callErr)
		}
	case <-time.After(time.Second):
		t.Fatal("setting did not finish while unrelated reports kept arriving")
	}
}

type greeDeadlineScanContext struct {
	context.Context
	check func()
}

func (c greeDeadlineScanContext) Err() error {
	c.check()
	return c.Context.Err()
}

func TestGreeWaiterReleasesReports(t *testing.T) {
	q := newReportQueue()
	t.Cleanup(q.stop)
	sub := q.subscribe()
	id, err := canbus.NewInterfaceIdentity("can0", 1)
	if err != nil {
		t.Fatal(err)
	}
	report := settingReport(t, id, greeDataID(32, 0x73), []byte{0, 0xe6, 0}, sendGeneration, time.Millisecond)
	for n := 0; n < 256; n++ {
		q.offer(report)
	}
	for n := 0; n < 256; n++ {
		if _, ok := q.pop(sub); !ok {
			t.Fatalf("missing queued report %d", n)
		}
	}
	q.mu.Lock()
	retained := len(sub.queue)
	q.mu.Unlock()
	if retained != 0 {
		t.Errorf("drained waiter still holds %d reports", retained)
	}
	q.offer(report)
	q.unsubscribe(sub)
	if len(q.subs) != 0 || q.subs[:1][0] != nil || len(sub.queue) != 0 {
		t.Error("unsubscribed waiter or its unread report was retained")
	}
}
