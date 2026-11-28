package driver

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"strconv"
	"strings"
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
