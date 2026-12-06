package driver

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus"

	canbusreg "github.com/Project-Helianthus/helianthus-canbusreg"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/gree"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

const testBridge semdriver.BridgeID = "bridge.synthetic"

func slotOf(v uint8) *uint8 { return &v }

func ref(t *testing.T, k IdentityKey) semdriver.NodeRef {
	t.Helper()
	r, err := k.Ref()
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func proof(raw string) []semreg.EvidenceRef {
	return []semreg.EvidenceRef{{Owner: "driver.canbusreg", Kind: "evidence.synthetic.frame",
		Digest:   semreg.Digest(fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(raw)))),
		Contract: "native.can/v1", Access: semreg.EvidenceAccessPublic, Redaction: semreg.RedactionNone}}
}

// Each field of the key moves the node: bridge, instance, kind and every
// anchor part. A production Ref that dropped any one of them would make a pair
// below equal.
func TestIdentityKeyEveryFieldMovesTheNode(t *testing.T) {
	base := ModuleKey(testBridge, "inst-a", 0x01, slotOf(3))
	want := "can/inst-a/module/01/slot3"
	if got := ref(t, base); got.ID != semreg.ResourceID(want) || got.Bridge != testBridge {
		t.Fatalf("base %+v", got)
	}
	variants := map[string]IdentityKey{
		"bridge":      ModuleKey("bridge.other", "inst-a", 0x01, slotOf(3)),
		"instance":    ModuleKey(testBridge, "inst-b", 0x01, slotOf(3)),
		"source":      ModuleKey(testBridge, "inst-a", 0x02, slotOf(3)),
		"slot value":  ModuleKey(testBridge, "inst-a", 0x01, slotOf(4)),
		"slot absent": ModuleKey(testBridge, "inst-a", 0x01, nil),
		"slot zero":   ModuleKey(testBridge, "inst-a", 0x01, slotOf(0)),
		"kind":        {testBridge, "inst-a", IdentityPack, []string{"01", "slot3"}},
	}
	seen := map[semdriver.NodeRef]string{ref(t, base): "base"}
	for name, k := range variants {
		r := ref(t, k)
		if other, dup := seen[r]; dup {
			t.Fatalf("%s equals %s: %+v", name, other, r)
		}
		seen[r] = name
	}
}

func TestIdentityKeyKindsCoverBatteryPackModuleCellInterfaceGreeAndZone(t *testing.T) {
	module := ModuleKey(testBridge, "inst-a", 0x0A, nil)
	keys := []IdentityKey{
		InterfaceKey(testBridge, "inst-a", "can-synthetic"), BatteryKey(testBridge, "inst-a"),
		PackKey(testBridge, "inst-a", "bank-ordinary"), module,
		CellKey(module, "cell-synthetic"), GreeEquipmentKey(testBridge, "inst-a", "unit-synthetic"),
		ZoneKey(testBridge, "inst-a", "zone-synthetic"),
	}
	want := []string{
		"can/inst-a/interface/can-synthetic", "can/inst-a/battery", "can/inst-a/pack/bank-ordinary",
		"can/inst-a/module/0A", "can/inst-a/cell/0A/cell-synthetic",
		"can/inst-a/gree-equipment/unit-synthetic", "can/inst-a/thermal-system/zone-synthetic",
	}
	for i, k := range keys {
		if r := ref(t, k); string(r.ID) != want[i] {
			t.Fatalf("%d: %s, want %s", i, r.ID, want[i])
		}
	}
}

func TestIdentityKeyRejectsSeparatorAndEmptyParts(t *testing.T) {
	for _, k := range []IdentityKey{
		PackKey(testBridge, "inst-a", ""), PackKey(testBridge, "inst-a", "a/b"),
		BatteryKey(testBridge, "inst/a"), BatteryKey("", "inst-a"),
	} {
		if _, err := k.Ref(); err == nil {
			t.Fatalf("accepted %+v", k)
		}
	}
}

func lifecycle(t *testing.T, units GreeUnits, reverse bool) []string {
	t.Helper()
	order := []int{0, 1, 2}
	if reverse {
		order = []int{2, 1, 0}
	}
	var ids []string
	instances := []semdriver.InstanceKey{"inst-bms-a", "inst-bms-b", "inst-gree"}
	for _, i := range order {
		switch i {
		case 0, 1:
			ids = append(ids, string(ref(t, BatteryKey(testBridge, instances[i])).ID),
				string(ref(t, ModuleKey(testBridge, instances[i], 0x01, nil)).ID))
		case 2:
			links, err := units.Relations(testBridge, instances[i])
			if err != nil {
				t.Fatal(err)
			}
			for _, l := range links {
				ids = append(ids, string(l.Key.From.ID)+">"+string(l.Key.To.ID)+"@"+string(l.Key.Type.ID))
			}
		}
	}
	sort.Strings(ids)
	return ids
}

func twoUnits() GreeUnits {
	tied := int32(1)
	return GreeUnits{
		{Anchor: "equip-one", Unit: 0x20, Zones: []GreeZoneRelation{{Zone: "zone-main", Basis: "configured", Priority: &tied}}},
		{Anchor: "equip-two", Unit: 0x21, Zones: []GreeZoneRelation{{Zone: "zone-main", Basis: "configured", Priority: &tied, SettingOwner: true}}},
	}
}

func TestIdentityTwoLifecyclesWithReversedFactoryOrderMatchAnIndependentGraph(t *testing.T) {
	want := []string{
		"can/inst-bms-a/battery", "can/inst-bms-a/module/01",
		"can/inst-bms-b/battery", "can/inst-bms-b/module/01",
		"can/inst-gree/gree-equipment/equip-one>can/inst-gree/thermal-system/zone-main@thermal.relation.air_supply",
		"can/inst-gree/gree-equipment/equip-two>can/inst-gree/thermal-system/zone-main@thermal.relation.air_supply",
	}
	sort.Strings(want)
	forward, reversed := lifecycle(t, twoUnits(), false), lifecycle(t, twoUnits(), true)
	if !reflect.DeepEqual(forward, want) || !reflect.DeepEqual(reversed, want) {
		t.Fatalf("forward %v\nreversed %v\nwant %v", forward, reversed, want)
	}
}

func TestSerialClaimChangedSerialIsANewUnboundClaimOnTheSameNode(t *testing.T) {
	node := ref(t, ModuleKey(testBridge, "inst-a", 0x01, nil))
	first, err := SerialClaim(node, "serial-synthetic-1", proof("a"))
	if err != nil {
		t.Fatal(err)
	}
	same, _ := SerialClaim(node, "serial-synthetic-1", proof("a"))
	changed, err := SerialClaim(node, "serial-synthetic-2", proof("a"))
	if err != nil {
		t.Fatal(err)
	}
	wantKey := semreg.Digest(fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("serial-synthetic-1"))))
	if first.Key != wantKey || !reflect.DeepEqual(first, same) || first.Key == changed.Key {
		t.Fatalf("claims: %+v %+v", first, changed)
	}
	if again := ref(t, ModuleKey(testBridge, "inst-a", 0x01, nil)); again != node || changed.Member != node {
		t.Fatal("a changed serial moved the node")
	}
	if _, err := SerialClaim(node, "", proof("a")); err == nil {
		t.Fatal("empty serial accepted")
	}
}

func TestGreeUnitsRejectRepeatedAnchorCoordinateAndIncompleteRelation(t *testing.T) {
	for name, units := range map[string]GreeUnits{
		"anchor":     {{Anchor: "a", Unit: 1}, {Anchor: "a", Unit: 2}},
		"coordinate": {{Anchor: "a", Unit: 1}, {Anchor: "b", Unit: 1}},
		"empty":      {{Anchor: "", Unit: 1}},
		"basis":      {{Anchor: "a", Unit: 1, Zones: []GreeZoneRelation{{Zone: "z"}}}},
		"zone":       {{Anchor: "a", Unit: 1, Zones: []GreeZoneRelation{{Zone: "z", Basis: "b"}, {Zone: "z", Basis: "b"}}}},
	} {
		if units.Validate() == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	if err := twoUnits().Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestGreeEquipmentKeepsAnchorAndCoordinateSeparateFromClass(t *testing.T) {
	iface, err := canbus.NewInterfaceIdentity("can-synthetic", 1)
	if err != nil {
		t.Fatal(err)
	}
	units := twoUnits()
	one, err := units.Equipment(testBridge, "inst-gree", iface, "equip-one", canbusreg.GreeVRFIndoorUnit)
	if err != nil {
		t.Fatal(err)
	}
	two, _ := units.Equipment(testBridge, "inst-gree", iface, "equip-two", canbusreg.GreeVRFIndoorUnit)
	if one.Key.Unit != 0x20 || two.Key.Unit != 0x21 || one.Key.Family != canbusreg.GreeVRFData ||
		one.Anchor.Slot != "equip-one" || one.Producer == two.Producer || one.Class != two.Class {
		t.Fatalf("%+v %+v", one, two)
	}
	if _, err := units.Equipment(testBridge, "inst-gree", iface, "absent", canbusreg.GreeVRFIndoorUnit); err == nil {
		t.Fatal("unconfigured anchor resolved")
	}
}

func TestGreeSettingRouteGoesOnlyToTheDeclaredOwnerAndVanishesWithoutIt(t *testing.T) {
	iface, _ := canbus.NewInterfaceIdentity("can-synthetic", 1)
	classes := map[string]canbusreg.GreeVRFDeviceClass{"equip-one": canbusreg.GreeVRFIndoorUnit, "equip-two": canbusreg.GreeVRFIndoorUnit}
	zone := ref(t, ZoneKey(testBridge, "inst-gree", "zone-main"))
	argument := semreg.Quantity{Number: semreg.Decimal{Coefficient: "29615", Exponent10: -2}, Unit: "unit.kelvin"}
	send := func(units GreeUnits) (canbusreg.GreeVRFCommand, error) {
		owner, ok := units.SettingOwner("zone-main")
		if !ok {
			return canbusreg.GreeVRFCommand{}, fmt.Errorf("no owner")
		}
		targets, err := units.SettingTargets(testBridge, "inst-gree", iface, classes)
		if err != nil {
			t.Fatal(err)
		}
		return gree.EncodeTemperature(zone, owner, targets, argument, nil)
	}
	frame, err := send(twoUnits())
	if err != nil || frame.Identifier != 0x1cbfd0f3 {
		t.Fatalf("owner frame %08x %v", frame.Identifier, err)
	}
	units := twoUnits()
	units[1].Zones[0].SettingOwner = false
	if f, err := send(units); err == nil {
		t.Fatalf("route without owner: %+v", f)
	}
	both := twoUnits()
	both[0].Zones[0].SettingOwner = true
	if _, ok := both.SettingOwner("zone-main"); ok {
		t.Fatal("two owners resolved")
	}
}

func TestGreePriorityStaysKeyedToItsSource(t *testing.T) {
	a, b := int32(5), int32(7)
	units := GreeUnits{
		{Anchor: "equip-one", Unit: 1, Zones: []GreeZoneRelation{{Zone: "zone-x", Basis: "c", Priority: &a}}},
		{Anchor: "equip-two", Unit: 2, Zones: []GreeZoneRelation{{Zone: "zone-x", Basis: "c", Priority: &b}, {Zone: "zone-y", Basis: "c"}}},
	}
	if p, ok := units.Priority("equip-one", "zone-x"); !ok || *p != 5 {
		t.Fatal("first priority")
	}
	if p, ok := units.Priority("equip-two", "zone-x"); !ok || *p != 7 {
		t.Fatal("second priority")
	}
	if _, ok := units.Priority("equip-two", "zone-y"); ok {
		t.Fatal("undeclared priority invented")
	}
	if _, ok := units.Priority("equip-one", "zone-y"); ok {
		t.Fatal("priority crossed zones")
	}
}

func TestGreeProfilePlansTwoUnits(t *testing.T) {
	mainPriority, sidePriority := int32(1), int32(2)
	raw, err := json.Marshal(Options{
		Profile: ProfileGree, CacheAge: 30 * time.Second,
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
		{"anchor", `{"profile":"gree-vrf-can","cache_age":30000000000,"units":[{"anchor":"equip-one","unit":32},{"anchor":"equip-one","unit":33}]}`, "configured twice"},
		{"coordinate", `{"profile":"gree-vrf-can","cache_age":30000000000,"units":[{"anchor":"equip-one","unit":32},{"anchor":"equip-two","unit":32}]}`, "claim the same coordinate"},
		{"relation", `{"profile":"gree-vrf-can","cache_age":30000000000,"units":[{"anchor":"equip-one","unit":32,"zones":[{"zone":"","basis":""}]}]}`, "relation without a valid zone and basis"},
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

func TestGreePlanningRejectsUnitOutsideTheField(t *testing.T) {
	for _, tc := range []struct {
		anchor string
		unit   uint8
		ok     bool
	}{
		{anchor: "equip-span", unit: 128, ok: false},
		{anchor: "equip-high", unit: 255, ok: false},
		{anchor: "equip-last", unit: 127, ok: true},
	} {
		raw, err := json.Marshal(Options{Profile: ProfileGree, CacheAge: 30 * time.Second, Units: GreeUnits{{Anchor: tc.anchor, Unit: tc.unit}}})
		if err != nil {
			t.Fatal(err)
		}
		plans, err := NewFactory().Plan(config("gree-plan", `{"interface":"can0"}`, string(raw)))
		if tc.ok {
			got := startedConfig(t, string(raw)).Options.Units
			if err != nil || len(plans) != 1 || len(got) != 1 || got[0].Anchor != tc.anchor || got[0].Unit != tc.unit {
				t.Fatalf("anchor %s unit %d: %v %+v", tc.anchor, tc.unit, err, got)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), strconv.Itoa(int(tc.unit))) {
			t.Fatalf("anchor %s unit %d: %v", tc.anchor, tc.unit, err)
		}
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
	if plans, err := NewFactory().Plan(config("v104", `{"interface":"can0"}`, `{"profile":"growatt-bms-can-v104","cache_age":1}`)); err != nil || len(plans) != 1 {
		t.Fatalf("omitted units: %v %v", plans, err)
	}
	for _, options := range []string{
		`{"profile":"gree-vrf-can","cache_age":30000000000,"units":[]}`,
		`{"profile":"gree-vrf-can","cache_age":30000000000,"units":null}`,
	} {
		if plans, err := NewFactory().Plan(config("gree-empty", `{"interface":"can0"}`, options)); err != nil || len(plans) != 1 {
			t.Fatalf("%s: %v %v", options, plans, err)
		}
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
