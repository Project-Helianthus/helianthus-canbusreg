package driver

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/Project-Helianthus/helianthus-canbus"
	"github.com/Project-Helianthus/helianthus-canbus/periodic"
	"github.com/Project-Helianthus/helianthus-canbus/receiver"
	semhost "github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/roweval"

	canbusreg "github.com/Project-Helianthus/helianthus-canbusreg"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/replay"
)

func TestGreeProfilePlansTwoUnits(t *testing.T) {
	mainPriority, sidePriority := int32(1), int32(2)
	raw, err := json.Marshal(Options{
		Profile: ProfileGree,
		Units: GreeUnits{
			{Anchor: "equip-one", Unit: 32, Zones: []GreeZoneRelation{{
				Zone: "zone-main", Basis: "supply-main", Priority: &mainPriority, SettingOwner: true,
			}}},
			{Anchor: "equip-two", Unit: 33, Zones: []GreeZoneRelation{{
				Zone: "zone-side", Basis: "supply-side", Priority: &sidePriority, SettingOwner: false,
			}}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	plans, err := NewFactory().Plan(config("gree-plan", `{"interface":"can0"}`, string(raw)))
	if err != nil || len(plans) != 1 || string(plans[0].Instance) != "gree-plan" {
		t.Fatalf("plan: %v %v", plans, err)
	}
	got := startedConfig(t, string(raw)).Options.Units
	if len(got) != 2 {
		t.Fatalf("units: %+v", got)
	}
	if got[0].Anchor != "equip-one" || got[0].Unit != 32 || len(got[0].Zones) != 1 || got[0].Zones[0].Zone != "zone-main" || got[0].Zones[0].Basis != "supply-main" || got[0].Zones[0].Priority == nil || *got[0].Zones[0].Priority != 1 || !got[0].Zones[0].SettingOwner {
		t.Fatalf("first unit: %+v", got[0])
	}
	if got[1].Anchor != "equip-two" || got[1].Unit != 33 || len(got[1].Zones) != 1 || got[1].Zones[0].Zone != "zone-side" || got[1].Zones[0].Basis != "supply-side" || got[1].Zones[0].Priority == nil || *got[1].Zones[0].Priority != 2 || got[1].Zones[0].SettingOwner {
		t.Fatalf("second unit: %+v", got[1])
	}
	if !Owns(nil, []byte(`{"profile":"gree-vrf-can"}`)) || Owns(nil, []byte(`{"profile":"other-family"}`)) {
		t.Fatal("profile ownership")
	}
}

func startedConfig(t *testing.T, options string) InstanceConfig {
	t.Helper()
	cfg, err := ParseConfig([]byte(`{"interface":"can0"}`), []byte(options))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestGreeDuplicateAnchorCoordinateAndRelation(t *testing.T) {
	cases := []struct{ name, options, text string }{
		{"anchor", `{"profile":"gree-vrf-can","units":[{"anchor":"equip-one","unit":32},{"anchor":"equip-one","unit":33}]}`, "configured twice"},
		{"coordinate", `{"profile":"gree-vrf-can","units":[{"anchor":"equip-one","unit":32},{"anchor":"equip-two","unit":32}]}`, "claim the same coordinate"},
		{"relation", `{"profile":"gree-vrf-can","units":[{"anchor":"equip-one","unit":32,"zones":[{"zone":"","basis":""}]}]}`, "relation without a valid zone and basis"},
		{"profile", `{"profile":"growatt-bms-can-v104","units":[{"anchor":"equip-one","unit":32}]}`, `units applies only to profile "gree-vrf-can"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewFactory().Plan(config("gree-plan", `{"interface":"can0"}`, tc.options))
			if err == nil || !strings.Contains(err.Error(), tc.text) {
				t.Fatal(err)
			}
		})
	}
}

func TestGreeSettingReachesConfiguredUnitOnce(t *testing.T) {
	recv := newFakeReceiver(t, "can0", 1)
	factory := factoryWith(recv, nil)
	bus, err := replay.NewBus(func() time.Duration { return time.Millisecond })
	if err != nil {
		t.Fatal(err)
	}
	factory.write = func(string) (periodic.Sender, error) { return bus, nil }
	mainPriority, sidePriority := int32(1), int32(2)
	raw, err := json.Marshal(Options{Profile: ProfileGree, Units: GreeUnits{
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

func TestGreeSettingOmitsValueSendsNothing(t *testing.T) {
	recv := newFakeReceiver(t, "can0", 1)
	factory := factoryWith(recv, nil)
	bus, err := replay.NewBus(func() time.Duration { return time.Millisecond })
	if err != nil {
		t.Fatal(err)
	}
	factory.write = func(string) (periodic.Sender, error) { return bus, nil }
	raw, err := json.Marshal(Options{Profile: ProfileGree, Units: GreeUnits{{Anchor: "equip-one", Unit: 32}}})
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
	raw, err := json.Marshal(Options{Profile: ProfileGree, Units: GreeUnits{{Anchor: "equip-one", Unit: 32}}})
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

func TestGreeEquipmentAnchorDoesNotShareZoneBinding(t *testing.T) {
	priority := int32(1)
	anchor, zone := "zone.room", "room"
	if greeBindingID("gree-host", anchor, "", false) == greeBindingID("gree-host", anchor, zone, true) {
		t.Fatal("equipment anchor zone.room and zone room share a binding id")
	}
	inst := greeReady(t, GreeUnits{{
		Anchor: anchor, Unit: 32,
		Zones: []GreeZoneRelation{{Zone: zone, Basis: "supply-main", Priority: &priority}},
	}})
	pub := &recordingPublisher{}
	session := feedSession{pub: pub}
	for _, ev := range []canbusreg.Evidence{
		greeFrame(t, 1, time.Millisecond, greeDataID(32, 0x10), []byte{0, 1, 0, 1, 0, 0x40, 0x60}),
		greeFrame(t, 2, 2*time.Millisecond, greeDataID(32, 0x1e), []byte{0, 1}),
		greeFrame(t, 3, 3*time.Millisecond, greeDataID(32, 0x20), []byte{0, 123}),
	} {
		inst.retainGree(ev)
		inst.publishReceived(context.Background(), session, ev)
	}
	var equipID, zoneID semreg.NativeBindingID
	var equipRes, zoneRes string
	for _, batch := range pub.snapshot() {
		for _, link := range batch.IdentityLinkUpserts {
			if link.Resource == nil {
				continue
			}
			res := string(*link.Resource)
			switch {
			case strings.Contains(res, "gree-equipment"):
				equipID, equipRes = link.BindingID, res
			case strings.Contains(res, "thermal-system"):
				zoneID, zoneRes = link.BindingID, res
			}
		}
	}
	if equipRes == "" || zoneRes == "" || equipID == "" || zoneID == "" || equipID == zoneID || equipRes == zoneRes {
		t.Fatalf("equipment %s %s zone %s %s", equipID, equipRes, zoneID, zoneRes)
	}
}

func greeReady(t *testing.T, units GreeUnits) *instance {
	t.Helper()
	raw, err := json.Marshal(Options{Profile: ProfileGree, Units: units})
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
	raw, err := json.Marshal(Options{Profile: ProfileGree, Units: GreeUnits{{Anchor: "equip-one", Unit: 32}}})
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
	retained := len(inst.send.reports.pending)
	inst.send.reports.mu.Unlock()
	if retained != 0 {
		t.Fatalf("idle setting reports retained %d", retained)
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
	inst.retainGree(greeFrame(t, 3, 3*time.Millisecond, greeDataID(32, 0x1f), []byte{0, 1}))
	powered, err := inst.greeEvaluations()
	if err != nil {
		t.Fatal(err)
	}
	cool := greeFact(powered, "thermal.mode.terminal_unit")
	modeDigest := frameEvidence(mode.RawRecord[:]).Digest
	if cool == nil || greeSymbol(cool) != "thermal.mode.terminal_unit.cool" || string(cool.Times.ReceiptMonotonic.Nanoseconds) != strconv.FormatInt(modeAt.Nanoseconds(), 10) || len(cool.Evidence) != 1 || cool.Evidence[0].Digest != modeDigest {
		t.Fatalf("powered mode %+v symbol %s", cool, greeSymbol(cool))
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
		Profile: ProfileGree, Units: GreeUnits{{Anchor: "equip-one", Unit: 32}},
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
	for _, waiter := range []chan canbusreg.GreeVRFSettingReport{first, second} {
		select {
		case got := <-waiter:
			if got.Point.Key.Unit != 32 || !got.Point.Present {
				t.Fatalf("report %+v", got.Point.Key)
			}
		case <-time.After(time.Second):
			t.Fatal("waiter did not receive the setting report")
		}
	}
	q.unsubscribe(first)
	q.unsubscribe(second)
	deadline := time.Now().Add(time.Second)
	for {
		q.mu.Lock()
		left := len(q.pending)
		q.mu.Unlock()
		if left == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("delivered report still queued: %d", left)
		}
		time.Sleep(time.Millisecond)
	}
	for n := 0; n < 20; n++ {
		q.offer(settingReport(t, id, greeDataID(32, 0x73), []byte{0, 0xe6, 0}, sendGeneration, time.Millisecond))
	}
	q.mu.Lock()
	retained := len(q.pending)
	q.mu.Unlock()
	if retained != 0 {
		t.Fatalf("reports retained with no waiter: %d", retained)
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
		Profile: ProfileGree,
		Units:   GreeUnits{{Anchor: "equip-one", Unit: 32}, {Anchor: "equip-two", Unit: 33}},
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

func TestGreeUnitsMemberIsRejectedWhenPresentOnAnotherProfile(t *testing.T) {
	for _, options := range []string{
		`{"profile":"growatt-bms-can-v104","units":[]}`,
		`{"profile":"growatt-bms-can-v104","units":null}`,
	} {
		_, err := NewFactory().Plan(config("gree-plan", `{"interface":"can0"}`, options))
		if err == nil || !strings.Contains(err.Error(), `units applies only to profile "gree-vrf-can"`) {
			t.Fatalf("%s: %v", options, err)
		}
	}
	if plans, err := NewFactory().Plan(config("v104", `{"interface":"can0"}`, `{"profile":"growatt-bms-can-v104"}`)); err != nil || len(plans) != 1 {
		t.Fatalf("omitted units: %v %v", plans, err)
	}
	for _, options := range []string{
		`{"profile":"gree-vrf-can","units":[]}`,
		`{"profile":"gree-vrf-can","units":null}`,
	} {
		if plans, err := NewFactory().Plan(config("gree-empty", `{"interface":"can0"}`, options)); err != nil || len(plans) != 1 {
			t.Fatalf("%s: %v %v", options, plans, err)
		}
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
		Profile: ProfileGree, Units: GreeUnits{{Anchor: "equip-one", Unit: 32}},
	}}, id, sender, liveClock())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(path.Stop)
	sender.after = func(sub periodic.Submission) {
		for n := 0; n < reportBuffer; n++ {
			path.OfferGreeReport(settingReport(t, path.identity, greeDataID(33, 0x73), []byte{0, 0xe6, 0}, sendGeneration, sub.Monotonic+1))
		}
		path.OfferGreeReport(settingReport(t, path.identity, greeDataID(32, 0x73), []byte{0, 0xe6, 0}, sendGeneration, sub.Monotonic+1))
	}
	out, err := path.ExecuteGreeSetting(context.Background(), time.Now().Add(2*time.Second), canbusreg.GreeVRFIndoorUnit, 32, 0x73, 0, 230)
	if err != nil || out.Status != canbusreg.GreeVRFReported || out.Report == nil || out.Report.Point.Key.Unit != 32 || len(sim.Frames()) != 1 {
		t.Fatalf("status %s err %v report %v frames %d", out.Status, err, out.Report != nil, len(sim.Frames()))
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
	select {
	case got := <-second:
		if got.Point.Key.Unit != 32 {
			t.Fatalf("report %+v", got.Point.Key)
		}
	default:
		t.Fatal("a subscriber that has not read blocked delivery to the next subscriber")
	}
	select {
	case <-first:
	default:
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
		Profile: ProfileGree, Units: GreeUnits{{Anchor: "equip-one", Unit: 32}},
	}}, id, sender, liveClock())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(path.Stop)
	sender.after = func(sub periodic.Submission) {
		path.OfferGreeReport(settingReport(t, path.identity, greeDataID(32, 0x73), []byte{0, 0xe6, 0}, sendGeneration, sub.Monotonic+1))
		time.Sleep(250 * time.Millisecond)
	}
	deadline := time.Now().Add(80 * time.Millisecond)
	out, err := path.ExecuteGreeSetting(context.Background(), deadline, canbusreg.GreeVRFIndoorUnit, 32, 0x73, 0, 230)
	if err != nil || out.Status != canbusreg.GreeVRFReported || out.Report == nil || !time.Now().After(deadline) {
		t.Fatalf("status %s err %v after deadline %v report %v", out.Status, err, time.Now().After(deadline), out.Report != nil)
	}
}

func TestGreeCandidateIDsKeepDottedAnchorsApart(t *testing.T) {
	point := canbusreg.GreeVRFTypedPoint{Row: canbusreg.GreeVRFDictionaryRow{Type: 0x20, Coordinate: 0, Kind: canbusreg.GreeVRFDictionaryByte}}
	if greeCandidateID("gree-host", "room.zone.west", "zone", "main", point) == greeCandidateID("gree-host", "room", "zone", "west.zone.main", point) {
		t.Fatal("room.zone.west/main and room/west.zone.main share a candidate id")
	}
	if greeCandidateID("gree-host", "a.zone.b", "zone", "c", point) == greeCandidateID("gree-host", "a", "zone", "b.zone.c", point) {
		t.Fatal("a.zone.b/c and a/b.zone.c share a candidate id")
	}
	high, low := int32(2), int32(1)
	options := greeUnitsJSON(t, GreeUnits{
		{Anchor: "room.zone.west", Unit: 32, Zones: []GreeZoneRelation{{Zone: "main", Basis: "supply", Priority: &high}}},
		{Anchor: "room", Unit: 33, Zones: []GreeZoneRelation{{Zone: "west.zone.main", Basis: "supply", Priority: &low}}},
	})
	recv := newPushReceiver(t, "can0", 1)
	site, tracked := openPushHost(t, "gree-dots", options, recv)
	recv.push(1, recv.identity, greeDataID(32, 0x10), []byte{0, 1, 0, 1, 0, 0x40, 0x60})
	recv.push(2, recv.identity, greeDataID(32, 0x20), []byte{0, 20})
	recv.push(3, recv.identity, greeDataID(33, 0x10), []byte{0, 1, 0, 1, 0, 0x40, 0x60})
	recv.push(4, recv.identity, greeDataID(33, 0x20), []byte{0, 40})
	waitReceived(t, tracked.take("gree-dots"), 4)
	cut := waitGreeCut(t, site, func(cut semdriver.SemanticCut) bool {
		temps := greeTemperatures(cut)
		return len(temps) == 2
	})
	temps := greeTemperatures(cut)
	if len(temps) != 2 || temps[0].coefficient == temps[1].coefficient || temps[0].id == temps[1].id {
		t.Fatalf("temperatures %+v", temps)
	}
	var west, room bool
	for _, temp := range temps {
		if strings.Contains(temp.id, "/room.zone.west/") {
			west = true
		}
		if strings.Contains(temp.id, "/room/zone/west.zone.main/") {
			room = true
		}
	}
	if !west || !room {
		t.Fatalf("both zones are not in the cut: %+v", temps)
	}
}

func TestGreeHostKeepsCandidateRevisionsContiguous(t *testing.T) {
	t.Run("fault after interleaved frame", func(t *testing.T) {
		priority := int32(1)
		options := greeUnitsJSON(t, GreeUnits{{
			Anchor: "equip-one", Unit: 32,
			Zones: []GreeZoneRelation{{Zone: "zone-main", Basis: "supply", Priority: &priority}},
		}})
		recv := newPushReceiver(t, "can0", 1)
		site, tracked := openPushHost(t, "gree-fault", options, recv)
		inst := tracked.take("gree-fault")
		recv.push(1, recv.identity, greeDataID(32, 0x10), []byte{0, 1, 0, 1, 0, 0x40, 0x60})
		recv.push(2, recv.identity, greeDataID(32, 0x1e), []byte{0, 1})
		first := waitGreeCut(t, site, func(cut semdriver.SemanticCut) bool {
			token, _, _, ok := greeCutSymbol(cut, "thermal.status.terminal_unit_fault")
			return ok && token == "thermal.status.terminal_unit_fault.present"
		})
		_, revision, semantic, _ := greeCutSymbol(first, "thermal.status.terminal_unit_fault")
		recv.push(3, recv.identity, 0x100, []byte{1, 2, 3})
		waitReceived(t, inst, 3)
		mid := waitGreeCut(t, site, func(semdriver.SemanticCut) bool { return true })
		_, _, midSemantic, _ := greeCutSymbol(mid, "thermal.status.terminal_unit_fault")
		recv.push(4, recv.identity, greeDataID(32, 0x1e), []byte{0, 0})
		next := waitGreeCut(t, site, func(cut semdriver.SemanticCut) bool {
			token, _, _, ok := greeCutSymbol(cut, "thermal.status.terminal_unit_fault")
			return ok && token == "thermal.status.terminal_unit_fault.clear"
		})
		_, nextRevision, nextSemantic, _ := greeCutSymbol(next, "thermal.status.terminal_unit_fault")
		if nextRevision != nextGreeRevision(revision) || !revisionLess(midSemantic, nextSemantic) || !revisionLess(semantic, nextSemantic) {
			t.Fatalf("present %s/%s clear %s/%s", revision, semantic, nextRevision, nextSemantic)
		}
	})
	t.Run("power off reuses mode evidence", func(t *testing.T) {
		priority := int32(1)
		options := greeUnitsJSON(t, GreeUnits{{
			Anchor: "equip-one", Unit: 32,
			Zones: []GreeZoneRelation{{Zone: "zone-main", Basis: "supply", Priority: &priority}},
		}})
		recv := newPushReceiver(t, "can0", 1)
		site, _ := openPushHost(t, "gree-power", options, recv)
		recv.push(1, recv.identity, greeDataID(32, 0x10), []byte{0, 1, 0, 1, 0, 0x40, 0x60})
		recv.push(2, recv.identity, greeDataID(32, 0x21), []byte{0, 1})
		recv.push(3, recv.identity, greeDataID(32, 0x1f), []byte{0, 1})
		cool := waitGreeCut(t, site, func(cut semdriver.SemanticCut) bool {
			token, _, _, ok := greeCutSymbol(cut, "thermal.mode.terminal_unit")
			return ok && token == "thermal.mode.terminal_unit.cool"
		})
		_, revision, semantic, _ := greeCutSymbol(cool, "thermal.mode.terminal_unit")
		recv.push(4, recv.identity, greeDataID(32, 0x1f), []byte{0, 0})
		off := waitGreeCut(t, site, func(cut semdriver.SemanticCut) bool {
			token, _, _, ok := greeCutSymbol(cut, "thermal.mode.terminal_unit")
			return ok && token == "thermal.mode.terminal_unit.off"
		})
		_, nextRevision, nextSemantic, _ := greeCutSymbol(off, "thermal.mode.terminal_unit")
		if nextRevision != nextGreeRevision(revision) || !revisionLess(semantic, nextSemantic) {
			t.Fatalf("cool %s/%s off %s/%s", revision, semantic, nextRevision, nextSemantic)
		}
	})
}

func TestGreeHostSelectsHigherPriorityZoneTemperature(t *testing.T) {
	high, low := int32(5), int32(1)
	options := greeUnitsJSON(t, GreeUnits{
		{Anchor: "priority-high", Unit: 32, Zones: []GreeZoneRelation{{Zone: "zone-main", Basis: "supply", Priority: &high}}},
		{Anchor: "priority-low", Unit: 33, Zones: []GreeZoneRelation{{Zone: "zone-main", Basis: "supply", Priority: &low}}},
	})
	recv := newPushReceiver(t, "can0", 1)
	site, tracked := openPushHost(t, "gree-sources", options, recv)
	recv.push(1, recv.identity, greeDataID(32, 0x10), []byte{0, 1, 0, 1, 0, 0x40, 0x60})
	recv.push(2, recv.identity, greeDataID(32, 0x20), []byte{0, 20})
	recv.push(3, recv.identity, greeDataID(33, 0x10), []byte{0, 1, 0, 1, 0, 0x40, 0x60})
	recv.push(4, recv.identity, greeDataID(33, 0x20), []byte{0, 40})
	waitReceived(t, tracked.take("gree-sources"), 4)
	cut := waitGreeCut(t, site, func(cut semdriver.SemanticCut) bool {
		return len(greeTemperatures(cut)) == 2
	})
	temps := greeTemperatures(cut)
	var highCoefficient, lowCoefficient string
	for _, temp := range temps {
		switch {
		case strings.Contains(temp.id, "/priority-high/"):
			highCoefficient = temp.coefficient
		case strings.Contains(temp.id, "/priority-low/"):
			lowCoefficient = temp.coefficient
		}
	}
	if highCoefficient == "" || lowCoefficient == "" || highCoefficient == lowCoefficient {
		t.Fatalf("temperatures %+v", temps)
	}
	view, err := hostRuntimeService(site).CaptureView(context.Background(), semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	var element semdriver.Element
	var priorities []int32
	found := false
	for _, src := range view.Sources {
		if string(src.For.Key.FactID) != "thermal.measurement.air_temperature" {
			continue
		}
		priorities = append(priorities, src.Priority)
		if src.Priority == high {
			element, found = src.For, true
		}
	}
	if !found || !samePriorities(priorities, high, low) {
		t.Fatalf("sources %+v", view.Sources)
	}
	state := hostRuntimeService(site).Element(element, view)
	if state.Value == nil || state.Value.Quantity == nil || state.Value.Quantity.Number.Coefficient != highCoefficient {
		got := ""
		if state.Value != nil && state.Value.Quantity != nil {
			got = state.Value.Quantity.Number.Coefficient
		}
		t.Fatalf("selected %q, high %s low %s state %+v", got, highCoefficient, lowCoefficient, state.Resolution.Sources)
	}
}

func TestGreeForeignInterfaceDoesNotChangeTheCut(t *testing.T) {
	priority := int32(1)
	options := greeUnitsJSON(t, GreeUnits{{
		Anchor: "equip-one", Unit: 32,
		Zones: []GreeZoneRelation{{Zone: "zone-main", Basis: "supply", Priority: &priority}},
	}})
	recv := newPushReceiver(t, "can0", 1)
	foreign, err := canbus.NewInterfaceIdentity("can1", 1)
	if err != nil {
		t.Fatal(err)
	}
	site, tracked := openPushHost(t, "gree-foreign", options, recv)
	inst := tracked.take("gree-foreign")
	recv.push(1, recv.identity, greeDataID(32, 0x10), []byte{0, 1, 0, 1, 0, 0x40, 0x60})
	recv.push(2, recv.identity, greeDataID(32, 0x1e), []byte{0, 1})
	first := waitGreeCut(t, site, func(cut semdriver.SemanticCut) bool {
		token, _, _, ok := greeCutSymbol(cut, "thermal.status.terminal_unit_fault")
		return ok && token == "thermal.status.terminal_unit_fault.present"
	})
	_, _, semantic, _ := greeCutSymbol(first, "thermal.status.terminal_unit_fault")
	recv.push(3, foreign, greeDataID(32, 0x1e), []byte{0, 0})
	waitReceived(t, inst, 3)
	deadline := time.Now().Add(400 * time.Millisecond)
	for {
		cut, err := site.Tree().SemanticInput(semdriver.Filter{}).Capture(context.Background(), semdriver.Filter{})
		if err != nil {
			t.Fatal(err)
		}
		token, _, got, ok := greeCutSymbol(cut, "thermal.status.terminal_unit_fault")
		if !ok || token != "thermal.status.terminal_unit_fault.present" || got != semantic {
			t.Fatalf("foreign fault changed the cut: token %q revision %s", token, got)
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	recv.push(4, recv.identity, greeDataID(32, 0x1e), []byte{0, 0})
	next := waitGreeCut(t, site, func(cut semdriver.SemanticCut) bool {
		token, _, got, ok := greeCutSymbol(cut, "thermal.status.terminal_unit_fault")
		return ok && token == "thermal.status.terminal_unit_fault.clear" && revisionLess(semantic, got)
	})
	token, _, _, _ := greeCutSymbol(next, "thermal.status.terminal_unit_fault")
	if token != "thermal.status.terminal_unit_fault.clear" {
		t.Fatalf("local clear stayed %s", token)
	}
}

func greeUnitsJSON(t *testing.T, units GreeUnits) string {
	t.Helper()
	raw, err := json.Marshal(Options{Profile: ProfileGree, Units: units})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

type pushReceiver struct {
	identity canbus.InterfaceIdentity
	records  chan receiver.Record
}

func newPushReceiver(t *testing.T, name string, index int) *pushReceiver {
	t.Helper()
	identity, err := canbus.NewInterfaceIdentity(name, index)
	if err != nil {
		t.Fatal(err)
	}
	return &pushReceiver{identity: identity, records: make(chan receiver.Record, 32)}
}

func (r *pushReceiver) Identity() canbus.InterfaceIdentity { return r.identity }

func (r *pushReceiver) Receive(ctx context.Context) (receiver.Record, error) {
	select {
	case rec := <-r.records:
		return rec, nil
	case <-ctx.Done():
		return receiver.Record{}, ctx.Err()
	}
}

func (r *pushReceiver) Close() error { return nil }

func (r *pushReceiver) push(seq uint64, iface canbus.InterfaceIdentity, id uint32, data []byte) {
	raw := make([]byte, canbus.SocketCANRecordSize)
	binary.NativeEndian.PutUint32(raw[:4], id|0x80000000)
	raw[4] = byte(len(data))
	copy(raw[8:], data)
	r.records <- receiver.Record{Interface: iface, Raw: raw, Sequence: seq, Monotonic: time.Duration(seq) * time.Millisecond}
}

func openPushHost(t *testing.T, key, options string, recv *pushReceiver) (*semhost.Site, *hostFactory) {
	t.Helper()
	factory := NewFactory()
	factory.write = nil
	factory.open = func(name string) (receiver.Receiver, error) {
		if name != recv.identity.Name() {
			return nil, fmt.Errorf("no receiver for %s", name)
		}
		return recv, nil
	}
	tracked := &hostFactory{Factory: factory, built: map[string]*instance{}}
	calendar := "UTC"
	site, err := semhost.Open(context.Background(), semhost.Config{
		InstallationKey: "installation.synthetic", BridgeID: "bridge.synthetic",
		StateDir: t.TempDir(), Clock: steadyClock{at: time.Unix(0, 0).UTC()}, Calendar: &calendar,
		Instances: []semhost.InstanceConfig{hostInstance(key, recv.identity.Name(), options)},
	}, tracked)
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
	return site, tracked
}

func waitGreeCut(t *testing.T, site *semhost.Site, ready func(semdriver.SemanticCut) bool) semdriver.SemanticCut {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var last error
	for {
		cut, err := site.Tree().SemanticInput(semdriver.Filter{}).Capture(context.Background(), semdriver.Filter{})
		if err == nil && ready(cut) {
			return cut
		}
		last = err
		if time.Now().After(deadline) {
			t.Fatalf("cut not ready: %v", last)
		}
		time.Sleep(time.Millisecond)
	}
}

func greeCutSymbol(cut semdriver.SemanticCut, field string) (token string, revision, semantic semreg.Uint64, ok bool) {
	for _, snap := range cut.Snapshots {
		semantic = snap.Revisions.Semantic
		for _, env := range snap.Facts {
			for _, cand := range env.Candidates {
				if string(cand.Key.FactID) != field || cand.Value == nil || cand.Value.Symbol == nil {
					continue
				}
				return cand.Value.Symbol.Token, cand.Revision, semantic, true
			}
		}
	}
	return "", "", semantic, false
}

type greeTemperature struct {
	id, coefficient string
}

func greeTemperatures(cut semdriver.SemanticCut) []greeTemperature {
	var out []greeTemperature
	for _, snap := range cut.Snapshots {
		for _, env := range snap.Facts {
			for _, cand := range env.Candidates {
				if string(cand.Key.FactID) != "thermal.measurement.air_temperature" || cand.Value == nil || cand.Value.Quantity == nil {
					continue
				}
				out = append(out, greeTemperature{id: string(cand.CandidateID), coefficient: cand.Value.Quantity.Number.Coefficient})
			}
		}
	}
	return out
}

func revisionLess(a, b semreg.Uint64) bool {
	left, lok := new(big.Int).SetString(string(a), 10)
	right, rok := new(big.Int).SetString(string(b), 10)
	return lok && rok && left.Cmp(right) < 0
}

func samePriorities(got []int32, want ...int32) bool {
	if len(got) != len(want) {
		return false
	}
	seen := map[int32]int{}
	for _, p := range got {
		seen[p]++
	}
	for _, p := range want {
		if seen[p] == 0 {
			return false
		}
		seen[p]--
	}
	return true
}

func hostRuntimeService(site *semhost.Site) *runtime.Service {
	siteV := reflect.ValueOf(site).Elem()
	rtField := siteV.FieldByName("rt")
	rt := reflect.NewAt(rtField.Type(), unsafe.Pointer(rtField.UnsafeAddr())).Elem().Elem()
	svcField := rt.FieldByName("svc")
	return reflect.NewAt(svcField.Type(), unsafe.Pointer(svcField.UnsafeAddr())).Elem().Interface().(*runtime.Service)
}
