package driver

import (
	"context"
	"fmt"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus/receiver"
	semhost "github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"

	"github.com/Project-Helianthus/helianthus-canbusreg/driver/replay"
)

type freshnessClock struct {
	steadyClock
	elapsed atomic.Int64
}

func (c *freshnessClock) Now() time.Time          { return c.at.Add(time.Duration(c.elapsed.Load())) }
func (c *freshnessClock) Sample() (uint64, error) { return uint64(c.elapsed.Load()) + 1, nil }

const freshnessReceiptOffset = 7 * time.Millisecond

func openFreshnessHost(t *testing.T, options string, frames ...replay.Frame) (*semhost.Site, *freshnessClock) {
	t.Helper()
	const iface, key = "can0", "freshness"
	source, err := replay.Open(scriptOf(iface, 1, frames...))
	if err != nil {
		t.Fatal(err)
	}
	barrier := &replayBarrier{Source: source, count: len(frames), done: make(chan struct{})}
	factory := NewFactory()
	factory.write = nil
	factory.open = func(string) (receiver.Receiver, error) { return barrier, nil }
	clock := &freshnessClock{steadyClock: steadyClock{at: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)}}
	factory.receiveOrigin = clock.at
	clock.elapsed.Store(int64(freshnessReceiptOffset + time.Second))
	site, tracked := openConfiguredHostWithClock(t, clock, factory, []semhost.InstanceConfig{hostInstance(key, iface, options)})
	waitReplay(t, barrier, tracked.take(key))
	return site, clock
}

func checkLensFreshness(t *testing.T, site *semhost.Site, lens semreg.DefinitionID, subject semreg.ResourceID, field semreg.DefinitionID, want semreg.Freshness, availability semreg.Availability) {
	t.Helper()
	result, err := site.Tree().RetrieveLens(context.Background(), graph.LensRequest{
		Lens: lens, Entry: graph.EntryPoint{Kind: graph.EntryResource, Resource: subject},
		Direction: graph.DirectionOutgoing, Depth: 1, PageSize: 32,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, fact := range result.Facts {
		if fact.Key.FactID != field || fact.Subject != subject {
			continue
		}
		if len(fact.Evaluation) != 1 {
			t.Fatalf("%s on %s has %d evaluations, want 1", field, subject, len(fact.Evaluation))
		}
		got := fact.Evaluation[0]
		if got.Freshness != want || got.EffectiveAvailability != availability {
			t.Fatalf("%s on %s reads %s/%s, want %s/%s", field, subject, got.Freshness, got.EffectiveAvailability, want, availability)
		}
		return
	}
	t.Fatalf("%s on %s is missing from %s", field, subject, lens)
}

func TestGreeValueFreshnessFollowsCacheAge(t *testing.T) {
	const options = `{"profile":"gree-vrf-can","cache_age":30000000000,"units":[{"anchor":"terminal","unit":32,"zones":[{"zone":"room","basis":"supply","priority":1}]}]}`
	site, clock := openFreshnessHost(t, options,
		replay.Frame{ID: greeDataID(32, 0x10), Extended: true, Data: []byte{0, 1, 0, 1, 0, 0x40, 0x60}, Monotonic: time.Millisecond},
		replay.Frame{ID: greeDataID(32, 0x20), Extended: true, Data: []byte{0, 123}, Monotonic: freshnessReceiptOffset},
	)
	for _, tc := range []struct {
		age          time.Duration
		freshness    semreg.Freshness
		availability semreg.Availability
	}{
		{time.Second, semreg.FreshnessFresh, semreg.AvailabilityAvailable},
		{30 * time.Second, semreg.FreshnessStale, semreg.AvailabilityDegraded},
		{30*time.Second + time.Nanosecond, semreg.FreshnessExpired, semreg.AvailabilityUnavailable},
	} {
		t.Run(tc.age.String(), func(t *testing.T) {
			clock.elapsed.Store(int64(freshnessReceiptOffset + tc.age))
			checkLensFreshness(t, site, "lens.thermal", "can/freshness/thermal-system/room", "thermal.measurement.air_temperature", tc.freshness, tc.availability)
		})
	}

	for _, member := range []string{"", `,"cache_age":0`, `,"cache_age":-1`} {
		requireOptionError(t, fmt.Sprintf(`{"profile":"gree-vrf-can"%s}`, member), "cache_age is required")
	}
	t.Run("module operation", func(t *testing.T) {
		const moduleOptions = `{"profile":"gree-vrf-can","cache_age":30000000000,"units":[{"anchor":"module","unit":8}]}`
		site, _ := openFreshnessHost(t, moduleOptions,
			replay.Frame{ID: greeDataID(8, 0x10), Extended: true, Data: []byte{4, 0x30, 0x60}, Monotonic: time.Millisecond},
			replay.Frame{ID: greeDataID(8, 0x31), Extended: true, Data: []byte{0x85, 1, 0}, Monotonic: freshnessReceiptOffset},
		)
		checkLensFreshness(t, site, "lens.thermal", "can/freshness/gree-equipment/module", "thermal.status.heat_generator_operation", semreg.FreshnessFresh, semreg.AvailabilityAvailable)
	})
}

func TestProfilesWithoutCacheAgeReadUnknownFreshness(t *testing.T) {
	measurement := measurementFrame()
	measurement.Monotonic = freshnessReceiptOffset
	for _, tc := range []struct {
		name, options string
		frame         replay.Frame
		field         semreg.DefinitionID
	}{
		{"V108", profileEvents, measurement, "storage.state.soc"},
		{"Common", profileLocal, measurement, "storage.state.soc"},
		{"Monitor", profileWatch, replay.Frame{
			ID: 0x04010001, Extended: true, Data: []byte{0x64, 0x00, 0x3a, 0x75, 0, 0, 0, 0}, Monotonic: freshnessReceiptOffset,
		}, "storage.pack.voltage"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			site, _ := openFreshnessHost(t, tc.options, tc.frame)
			checkLensFreshness(t, site, "lens.electrical", "can/freshness/battery", tc.field, semreg.FreshnessUnknown, semreg.AvailabilityDegraded)
		})
	}
}

func TestReceiptIsUtcForEveryProfile(t *testing.T) {
	const v104Options = `{"profile":"growatt-bms-can-v104","cache_age":2000000000}`
	measurement := measurementFrame()
	measurement.Monotonic = freshnessReceiptOffset
	linkConfig := linkOptions(fineSourceList(), "["+acceptedContext()+","+withheldContext()+"]")
	for n, tc := range []struct {
		name, options string
		frame         replay.Frame
		field         string
		policy        semreg.PolicyID
		fresh, retain semreg.Uint64
	}{
		{"V104", v104Options, measurement, "storage.state.soc", "policy.can.growatt.bms", "2000000000", "2000000001"},
		{"PCS", pcsOptions("2500000000", "["+openText(1)+"]"), measurement, "storage.state.soc", "policy.can.growatt.pcs", "2500000000", "2500000001"},
		{"LINK", linkConfig, replay.Frame{ID: 0x1807F402, Extended: true, Data: []byte{0, 0, 0, 0, 0x88, 0x13, 50, 0}}, "storage.state.soc", "policy.can.growatt.link", "1000000000", "1000000001"},
		{"Gree", `{"profile":"gree-vrf-can","cache_age":30000000000,"units":[{"anchor":"module","unit":8}]}`,
			replay.Frame{ID: greeDataID(8, 0x31), Extended: true, Data: []byte{0x85, 1, 0}},
			"thermal.status.heat_generator_operation", "policy.can.growatt.bms", "30000000000", "30000000001"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := "receipt-" + tc.name
			inst := plannedNamespace(t, key, "can0", tc.options)
			origin := time.Date(2026, 1, 2, 0, 0, 0, 41, time.UTC)
			inst.receiveOrigin = origin
			offset := freshnessReceiptOffset + time.Duration(n)*time.Millisecond
			frame := nsEvidence(t, "can0", 1, 2, offset, tc.frame.ID, tc.frame.Extended, tc.frame.Data)
			if inst.config.Options.Profile == ProfileGree {
				greeHoldOf(inst).bridge = testBridge
				inst.retainGree(greeFrame(t, 1, time.Millisecond, greeDataID(8, 0x10), []byte{4, 0x30, 0x60}))
				frame = greeFrame(t, 2, offset, tc.frame.ID, tc.frame.Data)
				inst.retainGree(frame)
			}
			evals, err := inst.boundEvaluations(frame)
			if err != nil {
				t.Fatal(err)
			}
			fact := factByID(orderedFacts(evals), tc.field)
			if fact == nil {
				t.Fatalf("%s was not published", tc.field)
			}
			wall := semreg.TimePoint{ClockID: "clock.utc", UnixNanoseconds: semreg.Int64(strconv.FormatInt(origin.UnixNano()+offset.Nanoseconds(), 10)), UncertaintyNS: "0"}
			mono := semreg.MonotonicPoint{ClockEpochID: semreg.ClockEpochID("clock-epoch.transport." + key), Nanoseconds: semreg.Uint64(strconv.FormatInt(offset.Nanoseconds(), 10))}
			wantTimes := semreg.Times{ReceivedAt: wall, EvaluatedAt: wall, ReceiptMonotonic: mono, EvaluateMonotonic: mono}
			if fact.Times != wantTimes {
				t.Fatalf("receipt = %+v, want %+v", fact.Times, wantTimes)
			}
			wantPolicy := semreg.FreshnessPolicy{PolicyID: tc.policy, Version: "1.0.0", FreshForNS: tc.fresh, RetainForNS: tc.retain, MaxWallUncertaintyNS: "0"}
			if fact.FreshnessPolicy != wantPolicy {
				t.Fatalf("policy = %+v, want %+v", fact.FreshnessPolicy, wantPolicy)
			}
		})
	}
	t.Run("host state of charge", func(t *testing.T) {
		site, _ := openFreshnessHost(t, v104Options, measurement)
		checkLensFreshness(t, site, "lens.electrical", "can/freshness/battery", "storage.state.soc", semreg.FreshnessFresh, semreg.AvailabilityAvailable)
	})
}
