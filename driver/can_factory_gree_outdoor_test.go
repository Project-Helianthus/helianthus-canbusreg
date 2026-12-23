package driver

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

func greeOutdoorUnits(priority *int32) GreeUnits {
	return GreeUnits{{
		Anchor: "module", Unit: 8,
		System:             &GreeSystemRelation{System: "vrf-a", Basis: "commissioning", Priority: priority},
		RefrigerantCircuit: &GreeCircuitRelation{Circuit: "circuit-a", Basis: "piping", Priority: priority},
	}}
}

func TestGreeOverallFaultFollowsItsNonHaltFlag(t *testing.T) {
	for _, tc := range []struct {
		name  string
		field semreg.DefinitionID
		// start is the first coordinate of the byte with the overall flag and
		// overall the value of that flag in it.
		start, overall, nonHalt byte
	}{
		{"system", "thermal.status.fault", 0x50, 0x02, 0x52},
		{"module", "thermal.status.heat_generator_fault", 0x88, 0x04, 0x8b},
	} {
		t.Run(tc.name, func(t *testing.T) {
			priority := int32(1)
			inst := greeReady(t, greeOutdoorUnits(&priority))
			inst.retainGree(greeFrame(t, 1, time.Millisecond, greeDataID(8, 0x10), []byte{4, 0x30, 0x60}))
			evaluate := func(seq uint64, data ...byte) *semreg.FactCandidate {
				t.Helper()
				inst.retainGree(greeFrame(t, seq, time.Duration(seq)*time.Millisecond, greeDataID(8, 0x1e), data))
				got, err := inst.greeEvaluations()
				if err != nil {
					t.Fatal(err)
				}
				return greeFact(got, string(tc.field))
			}
			wantToken := func(fact *semreg.FactCandidate, token string, frames int) {
				t.Helper()
				if fact == nil || fact.Value == nil || fact.Value.Symbol == nil || fact.Value.Symbol.Token != string(tc.field)+"."+token || len(fact.Evidence) != frames {
					t.Fatalf("fault %+v, want %s from %d frames", fact, token, frames)
				}
			}
			wantToken(evaluate(2, tc.start, 0), "clear", 1)
			// This fragment starts at the non-halt flag and does not cover
			// the overall flag.
			later := evaluate(3, tc.nonHalt, 1)
			wantToken(later, "present", 2)
			if later.Times.ReceiptMonotonic.Nanoseconds != "2000000" {
				t.Fatalf("receipt %s, want that of the overall flag", later.Times.ReceiptMonotonic.Nanoseconds)
			}
			wantToken(evaluate(4, tc.start, tc.overall), "present", 1)
			wantToken(evaluate(5, tc.nonHalt, 0), "present", 1)
		})
	}
}

func TestGreeClearFaultWithoutItsNonHaltFlagStaysNative(t *testing.T) {
	priority := int32(1)
	inst := greeReady(t, greeOutdoorUnits(&priority))
	inst.retainGree(greeFrame(t, 1, time.Millisecond, greeDataID(8, 0x10), []byte{4, 0x30, 0x60}))
	// The byte starting at 0x83 ends at 0x8a, the module's overall flag.
	inst.retainGree(greeFrame(t, 2, 2*time.Millisecond, greeDataID(8, 0x1e), []byte{0x83, 0}))
	got, err := inst.greeEvaluations()
	if err != nil {
		t.Fatal(err)
	}
	if fact := greeFact(got, "thermal.status.heat_generator_fault"); fact != nil {
		t.Fatalf("clear fault published without its non-halt flag: %+v", fact)
	}
}

func TestGreeSystemAndCircuitSourcesNeedADeclaredPriority(t *testing.T) {
	declared := int32(2)
	for name, priority := range map[string]*int32{"declared": &declared, "omitted": nil} {
		t.Run(name, func(t *testing.T) {
			inst := greeReady(t, greeOutdoorUnits(priority))
			inst.retainGree(greeFrame(t, 1, time.Millisecond, greeDataID(8, 0x10), []byte{4, 0x30, 0x60}))
			for n, point := range []struct {
				field semreg.DefinitionID
				data  []byte
			}{
				{"thermal.measurement.outdoor_air_temperature", []byte{0x50, 95}},
				{"thermal.measurement.refrigerant_condensing_temperature", []byte{0x51, 148}},
			} {
				inst.retainGree(greeFrame(t, uint64(n+2), time.Duration(n+2)*time.Millisecond, greeDataID(8, 0x20), point.data))
				got, err := inst.greeEvaluations()
				if err != nil {
					t.Fatal(err)
				}
				if present := greeFact(got, string(point.field)) != nil; present != (priority != nil) {
					t.Fatalf("%s present %v", point.field, present)
				}
			}
			resources, _ := inst.greeRecords()
			want := 1
			if priority != nil {
				want = 3
			}
			if len(resources) != want {
				t.Fatalf("resources %+v, want %d", resources, want)
			}
		})
	}
}

func TestGreeSystemAndCircuitRelationsRejectIncompleteDeclarations(t *testing.T) {
	for name, tc := range map[string]struct{ member, want string }{
		"system name omitted":   {`"system":{"basis":"b"}`, "system relation"},
		"system name invalid":   {`"system":{"system":"a/b","basis":"b"}`, "system relation"},
		"system basis omitted":  {`"system":{"system":"a"}`, "system relation"},
		"system unknown member": {`"system":{"system":"a","basis":"b","setting_owner":true}`, "unknown field"},
		"circuit name omitted":  {`"refrigerant_circuit":{"basis":"b"}`, "circuit relation"},
		"circuit name invalid":  {`"refrigerant_circuit":{"circuit":"a/b","basis":"b"}`, "circuit relation"},
		"circuit basis omitted": {`"refrigerant_circuit":{"circuit":"a"}`, "circuit relation"},
		"circuit unknown member": {`"refrigerant_circuit":{"circuit":"a","basis":"b","setting_owner":true}`,
			"unknown field"},
	} {
		options := `{"profile":"gree-vrf-can","cache_age":1000000000,"units":[{"anchor":"module","unit":8,` + tc.member + `}]}`
		_, err := ParseConfig(json.RawMessage(`{"interface":"can0"}`), json.RawMessage(options))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %v, want %q", name, err, tc.want)
		}
	}
}

func TestGreeSystemCircuitAndZoneKeysOfOneNameStayDistinct(t *testing.T) {
	base := []IdentityKey{
		SystemKey(testBridge, "one", "main"),
		CircuitKey(testBridge, "one", "main"),
		ZoneKey(testBridge, "one", "main"),
		SystemKey(testBridge, "two", "main"),
		SystemKey(testBridge, "one", "other"),
		CircuitKey(testBridge, "two", "main"),
		CircuitKey(testBridge, "one", "other"),
		SystemKey("bridge.other", "one", "main"),
		CircuitKey("bridge.other", "one", "main"),
	}
	seen := map[string]int{}
	for n, key := range base {
		ref, err := key.Ref()
		if err != nil {
			t.Fatal(err)
		}
		node := string(ref.Bridge) + " " + string(ref.ID)
		if other, ok := seen[node]; ok {
			t.Errorf("keys %d and %d share %s", other, n, node)
		}
		seen[node] = n
	}
}
