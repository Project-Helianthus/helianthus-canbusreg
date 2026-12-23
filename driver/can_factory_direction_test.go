package driver

import (
	"strings"
	"testing"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

const (
	packCurrentFact = "storage.pack.current"
	packPowerFact   = "storage.pack.power"
)

// requireDirection checks the value of one signed fact and whether it carries
// the direction-unstated mark.
func requireDirection(t *testing.T, facts []semreg.FactCandidate, id, unit, value string, unstated bool) {
	t.Helper()
	assertQuantity(t, facts, id, unit, value)
	fact := factByID(facts, id)
	if fact.Quality.DirectionUnstated() != unstated {
		t.Fatalf("%s reasons %v, want direction unstated %t", id, fact.Quality.Reasons, unstated)
	}
}

// requireUnmarkedOthers refuses the mark on a fact that is not a signed flow.
func requireUnmarkedOthers(t *testing.T, facts []semreg.FactCandidate) {
	t.Helper()
	for _, fact := range facts {
		if fact.Key.FactID != packCurrentFact && fact.Key.FactID != packPowerFact && fact.Quality.DirectionUnstated() {
			t.Fatalf("%s is not a signed flow and carries the mark", fact.Key.FactID)
		}
	}
}

// The documents of these profiles state no direction for the current. A pack
// with a positive and a pack with a negative source word are both published
// with the source sign and the mark; neither is read as charging or
// discharging. The batch validates with the mark in it.
func TestUnstatedDirectionKeepsTheSourceSignAndCarriesTheMark(t *testing.T) {
	const common = `{"profile":"growatt-bms-can-common","selection":{"scope":"local","flavor":"pcs-standard","project_code":"QAAA","release":"0006","direction":"bms-to-pcs","bank":"ordinary","endpoint":"coordinator","epoch":1}}`
	// 51.20 V and the source words +100 and -100 in 0.1 A.
	bmsPositive := []byte{0x14, 0x00, 0x00, 0x64, 0, 0, 50, 90}
	bmsNegative := []byte{0x14, 0x00, 0xFF, 0x9C, 0, 0, 50, 90}
	for _, tc := range []struct {
		name, options      string
		id                 uint32
		extended           bool
		positive, negative []byte
		power              bool
	}{
		{name: "V1.04", options: v104PayloadProfile, id: 0x313, positive: bmsPositive, negative: bmsNegative, power: true},
		{name: "V1.08", options: `{"profile":"growatt-bms-can-v108"}`, id: 0x313, positive: bmsPositive, negative: bmsNegative},
		{name: "common projection", options: common, id: 0x313, positive: bmsPositive, negative: bmsNegative},
		// (30100 - 30000) x 0.1 A and (29900 - 30000) x 0.1 A.
		{name: "addressed monitor", options: `{"profile":"growatt-bms-can-monitor"}`, id: 0x04010001, extended: true,
			positive: []byte{0x00, 0x02, 0x94, 0x75, 0, 0, 0, 0}, negative: []byte{0x00, 0x02, 0xCC, 0x74, 0, 0, 0, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, flow := range []struct {
				payload        []byte
				current, power string
			}{{tc.positive, "10", "512"}, {tc.negative, "-10", "-512"}} {
				pub := &recordingPublisher{}
				_, r := startFeed(t, "a", "can0", 3, tc.options, pub)
				r.push(1, tc.id, tc.extended, flow.payload...)
				batch := waitBatches(t, pub, 1)[0]
				if err := batch.Validate(); err != nil {
					t.Fatal(err)
				}
				requireDirection(t, batch.FactUpserts, packCurrentFact, "unit.ampere", flow.current, true)
				if tc.power {
					requireDirection(t, batch.FactUpserts, packPowerFact, "unit.watt", flow.power, true)
				}
				requireUnmarkedOthers(t, batch.FactUpserts)
			}
		})
	}
}

// The LINK page gives the 0x1805 current as (code - 4000) / 10 A and no
// direction.
func TestLinkCurrentKeepsTheSourceSignAndCarriesTheMark(t *testing.T) {
	raw, err := marshalProject(Options{Profile: ProfileLINK, CacheAge: time.Second, Sources: twoSources()})
	if err != nil {
		t.Fatal(err)
	}
	inst := plannedNamespace(t, "link-direction", "can0", string(raw))
	for _, flow := range []struct {
		code uint64
		want string
	}{{4100, "10"}, {3900, "-10"}} {
		// Pack voltage code 512 in bits 0-13 and the current code in bits 14-26.
		word := uint64(512) | flow.code<<14
		payload := make([]byte, 8)
		for n := range payload {
			payload[n] = byte(word >> (8 * n))
		}
		facts := publishFacts(t, inst, nsEvidence(t, "can0", 1, 1, time.Millisecond, 0x1805F402, true, payload))
		requireDirection(t, facts, packCurrentFact, "unit.ampere", flow.want, true)
		requireUnmarkedOthers(t, facts)
	}
}

// The PCS page states "positive is charging" for the 0x313 current and
// "positive charge" for the 0x1902 current. A charging pack reads positive and
// a discharging pack negative under both, with no mark.
func TestPCSCurrentIsPositiveWhileCharging(t *testing.T) {
	extended, err := marshalProject(Options{Profile: ProfilePCS, CacheAge: time.Second, PCS: ptrSelection(extendedRouteSelection())})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, options         string
		id                    uint32
		extendedID            bool
		charging, discharging []byte
	}{
		// The signed words +100 and -100 in 0.1 A.
		{name: "standard 0x313", options: pcsOptions("2500000000", "["+openText(1)+"]"), id: 0x313,
			charging:    []byte{0x14, 0xBE, 0x00, 0x64, 0xFF, 0xF6, 0x55, 0x63},
			discharging: []byte{0x14, 0xBE, 0xFF, 0x9C, 0xFF, 0xF6, 0x55, 0x63}},
		{name: "release-11 0x313", options: strings.Replace(pcsOptions("2500000000", "["+openText(1)+"]"), `"release":"0006"`, `"release":"0011"`, 1), id: 0x313,
			charging:    []byte{0x14, 0xBE, 0x00, 0x64, 0xFF, 0xF6, 0x55, 0x63},
			discharging: []byte{0x14, 0xBE, 0xFF, 0x9C, 0xFF, 0xF6, 0x55, 0x63}},
		// The codes 10100 and 9900: (code - 10000) / 10 A.
		{name: "extended 0x1902", options: string(extended), id: 0x1902F202, extendedID: true,
			charging:    []byte{0x34, 0x12, 0x74, 0x27, 0x78, 0x56, 0xe8, 0x03},
			discharging: []byte{0x34, 0x12, 0xAC, 0x26, 0x78, 0x56, 0xe8, 0x03}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst := plannedNamespace(t, "pcs-direction", "can0", tc.options)
			for _, flow := range []struct {
				payload []byte
				want    string
			}{{tc.charging, "10"}, {tc.discharging, "-10"}} {
				facts := publishFacts(t, inst, nsEvidence(t, "can0", 1, 1, time.Millisecond, tc.id, tc.extendedID, flow.payload))
				requireDirection(t, facts, packCurrentFact, "unit.ampere", flow.want, false)
				requireUnmarkedOthers(t, facts)
			}
		})
	}
}
