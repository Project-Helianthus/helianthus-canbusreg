package driver

import (
	"context"
	"errors"
	"maps"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	semhost "github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"

	"github.com/Project-Helianthus/helianthus-canbusreg/driver/replay"
)

// replayedStorage replays the frames through the public factory and returns
// what the host then holds, keyed by resource and element. An element with
// ranked sources has the value of its authoritative one. A quantity is its
// decimal to two places with its unit; a symbol is its token.
func replayedStorage(t *testing.T, key, options string, frames ...replay.Frame) map[string]string {
	t.Helper()
	for i := range frames {
		frames[i].Monotonic = time.Duration(i+1) * time.Millisecond
	}
	scripts := map[string]replay.Script{"can0": scriptOf("can0", 1, frames...)}
	site, tracked, sources := openHost(t, time.Unix(0, 0), scripts, []semhost.InstanceConfig{hostInstance(key, "can0", options)})
	waitReplay(t, sources["can0"], tracked.take(key))
	cut, err := site.Tree().SemanticInput(semdriver.Filter{}).Capture(context.Background(), semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, snap := range cut.Snapshots {
		for _, envelope := range snap.Facts {
			for _, c := range envelope.Candidates {
				out[subjectOf(c)+" "+string(c.Key.FactID)] = storageText(t, c.Value)
			}
		}
	}
	service := hostRuntimeService(site)
	view, err := service.CaptureView(context.Background(), semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range view.Sources {
		out[string(source.For.Subject.ID)+" "+string(source.For.Key.FactID)] = storageText(t, service.Element(source.For, view).Value)
	}
	return out
}

func storageText(t *testing.T, value *semreg.Value) string {
	t.Helper()
	switch {
	case value == nil:
		t.Fatal("a published element has no value")
	case value.Quantity != nil:
		q := value.Quantity
		r, ok := new(big.Rat).SetString(q.Number.Coefficient + "e" + strconv.Itoa(int(q.Number.Exponent10)))
		if !ok {
			t.Fatalf("quantity %+v", q)
		}
		return r.FloatString(2) + " " + string(q.Unit)
	case value.Symbol != nil:
		return value.Symbol.Token
	}
	var tokens []string
	for _, s := range value.Symbols {
		tokens = append(tokens, s.Token)
	}
	return "[" + strings.Join(tokens, " ") + "]"
}

func requireStorage(t *testing.T, got map[string]string, resource string, want map[string]string) {
	t.Helper()
	full := map[string]string{}
	for element, value := range want {
		full[resource+" "+element] = value
	}
	if maps.Equal(got, full) {
		return
	}
	for name, value := range full {
		if got[name] != value {
			t.Errorf("%s = %q, want %q", name, got[name], value)
		}
	}
	for name, value := range got {
		if _, ok := full[name]; !ok {
			t.Errorf("unexpected %s = %q", name, value)
		}
	}
}

func stdReplayFrame(id uint32, data ...byte) replay.Frame { return replay.Frame{ID: id, Data: data} }

func extReplayFrame(id uint32, data ...byte) replay.Frame {
	return replay.Frame{ID: id, Extended: true, Data: data}
}

// TestReplayedV104BatteryStatesLimitsCapacitiesAndDirection: 0x311 current
// limits 0x01F5 and 0x03E9 are 501 and 1001 x 0.1 A, operating state 2 is
// charging; 0x314 0x1F41 and 0x2712 are 8001 and 10002 x 10 mAh, 0x007B cycles.
func TestReplayedV104BatteryStatesLimitsCapacitiesAndDirection(t *testing.T) {
	got := replayedStorage(t, "v104", profileMeasurement,
		stdReplayFrame(0x311, 0x02, 0x30, 0x01, 0xF5, 0x03, 0xE9, 0x00, 0x02),
		stdReplayFrame(0x314, 0x1F, 0x41, 0x27, 0x12, 0x00, 0x05, 0x00, 0x7B))
	requireStorage(t, got, "can/v104/battery", map[string]string{
		"storage.limit.charge_current":    "50.10 unit.ampere",
		"storage.limit.discharge_current": "100.10 unit.ampere",
		"storage.capacity.remaining":      "80.01 unit.ampere_hour",
		"storage.capacity.full_charge":    "100.02 unit.ampere_hour",
		"storage.state.cycle_count":       "123.00 unit.one",
		"storage.status.charge_direction": "charging",
		"storage.status.operating":        "storage.status.operating.active",
	})
}

// TestReplayedV108BatteryStatesLimitsCapacitiesStatusAndPower: the 0x311 and
// 0x314 layout of V1.04 with state 3, discharging; 0x312 sets a protection bit
// and no warning bit; 0x323 sets a warning bit and no protection bit; 0x313 is
// 5121 x 0.01 V, -100 x 0.1 A, 24.0 degC, SOC 50 and SOH 90.
func TestReplayedV108BatteryStatesLimitsCapacitiesStatusAndPower(t *testing.T) {
	got := replayedStorage(t, "v108", profileEvents,
		stdReplayFrame(0x311, 0x02, 0x30, 0x01, 0xF6, 0x03, 0xEA, 0x00, 0x03),
		stdReplayFrame(0x314, 0x0F, 0xA1, 0x13, 0x8A, 0x00, 0x05, 0x00, 0xC8),
		stdReplayFrame(0x312, 0x00, 0x04, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00),
		stdReplayFrame(0x323, 0x10, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x01),
		stdReplayFrame(0x313, 0x14, 0x01, 0xFF, 0x9C, 0x00, 0xF0, 0x32, 0x5A))
	requireStorage(t, got, "can/v108/battery", map[string]string{
		"storage.limit.charge_current":    "50.20 unit.ampere",
		"storage.limit.discharge_current": "100.20 unit.ampere",
		"storage.capacity.remaining":      "40.01 unit.ampere_hour",
		"storage.capacity.full_charge":    "50.02 unit.ampere_hour",
		"storage.state.cycle_count":       "200.00 unit.one",
		"storage.status.charge_direction": "discharging",
		"storage.status.operating":        "storage.status.operating.active",
		"storage.status.protection":       "storage.status.protection.active",
		"storage.status.warning":          "storage.status.warning.present",
		"storage.pack.voltage":            "51.21 unit.volt",
		"storage.pack.current":            "-10.00 unit.ampere",
		"storage.pack.power":              "-512.10 unit.watt",
		"storage.temperature.pack":        "297.15 unit.kelvin",
		"storage.state.soc":               "0.50 unit.ratio",
		"storage.state.soh":               "0.90 unit.ratio",
	})
}

// TestReplayedCommonBatteryStatesItsCurrentLimits: the common projection of a
// selected local source; its status word stays native.
func TestReplayedCommonBatteryStatesItsCurrentLimits(t *testing.T) {
	got := replayedStorage(t, "common", profileLocal,
		stdReplayFrame(0x311, 0x02, 0x30, 0x01, 0xF7, 0x03, 0xEB, 0x00, 0x02),
		stdReplayFrame(0x312, 0x00, 0x04, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00))
	requireStorage(t, got, "can/common/battery", map[string]string{
		"storage.limit.charge_current":    "50.30 unit.ampere",
		"storage.limit.discharge_current": "100.30 unit.ampere",
	})
}

// TestReplayedMonitorBatteryStatesLimitsCapacitiesAndDirection: little-endian
// words, 0x012C cycles; 503 and 1003 x 0.1 A permitted; 1005 and 801 x 0.1 Ah
// estimates; work mode 2 is charging. The cumulative counters stay native.
func TestReplayedMonitorBatteryStatesLimitsCapacitiesAndDirection(t *testing.T) {
	got := replayedStorage(t, "monitor", profileWatch,
		extReplayFrame(0x04040005, 0, 0, 0, 0, 0, 0, 0x2C, 0x01),
		extReplayFrame(0x04050005, 0xF7, 0x01, 0xEB, 0x03, 0xED, 0x03, 0x21, 0x03),
		extReplayFrame(0x04060005, 1, 2, 3, 4, 5, 6, 7, 8),
		extReplayFrame(0x04110005, 0, 0, 0, 2, 0, 0, 0, 0))
	requireStorage(t, got, "can/monitor/battery", map[string]string{
		"storage.limit.charge_current":    "50.30 unit.ampere",
		"storage.limit.discharge_current": "100.30 unit.ampere",
		"storage.capacity.full_charge":    "100.50 unit.ampere_hour",
		"storage.capacity.remaining":      "80.10 unit.ampere_hour",
		"storage.state.cycle_count":       "300.00 unit.one",
		"storage.status.charge_direction": "charging",
	})
}

// TestReplayedLinkBatteryStatesCapacitiesAndCycles: 1803 B4-B5 0x03E9 is
// 1001 x 0.1 Ah, which supplies the full capacity over 180B B0-B1 0x03D4; 180B
// B2-B3 25 x 0.1 cycles and B6-B7 601 x 0.1 Ah remaining. Nothing is written on
// storage.capacity.charge.
func TestReplayedLinkBatteryStatesCapacitiesAndCycles(t *testing.T) {
	raw, err := marshalProject(Options{Profile: ProfileLINK, CacheAge: time.Second, Sources: []LINKSourceSelection{moduleEntry(2, "02", "QAAA", "0006", "")}})
	if err != nil {
		t.Fatal(err)
	}
	capacity := extReplayFrame(0x1803F402, 1, 1, 2, 3, 0xE9, 0x03, 6, 7)
	layout := extReplayFrame(0x180BF402, 0xD4, 0x03, 0x19, 0x00, 0x07, 0x09, 0x59, 0x02)
	for name, order := range map[string][]replay.Frame{"1803 first": {capacity, layout}, "180B first": {layout, capacity}} {
		t.Run(name, func(t *testing.T) {
			got := replayedStorage(t, "link", string(raw), slices.Clone(order)...)
			requireStorage(t, got, "can/link/pack.02", map[string]string{
				"storage.capacity.full_charge": "100.10 unit.ampere_hour",
				"storage.capacity.remaining":   "60.10 unit.ampere_hour",
				"storage.state.cycle_count":    "2.50 unit.one",
			})
		})
	}
	laterCapacity := extReplayFrame(0x1803F402, 1, 1, 2, 3, 0xEA, 0x03, 6, 7)
	laterLayout := extReplayFrame(0x180BF402, 0xD4, 0x03, 0x1A, 0x00, 0x07, 0x09, 0x5A, 0x02)
	requireStorage(t, replayedStorage(t, "link", string(raw), capacity, layout, laterCapacity, laterLayout), "can/link/pack.02", map[string]string{
		"storage.capacity.full_charge": "100.20 unit.ampere_hour",
		"storage.capacity.remaining":   "60.20 unit.ampere_hour",
		"storage.state.cycle_count":    "2.60 unit.one",
	})
	got := replayedStorage(t, "link", string(raw), layout)
	requireStorage(t, got, "can/link/pack.02", map[string]string{
		"storage.capacity.full_charge": "98.00 unit.ampere_hour",
		"storage.capacity.remaining":   "60.10 unit.ampere_hour",
		"storage.state.cycle_count":    "2.50 unit.one",
	})
}

// TestReplayedValuesFollowLaterFrames: each value changes after frames of
// other identifiers have been published in between, and a derived power keeps
// naming its operands.
func TestReplayedValuesFollowLaterFrames(t *testing.T) {
	state := func(code byte) replay.Frame { return stdReplayFrame(0x311, 0x02, 0x30, 0, code, 0, 0, 0, code) }
	measured := func(volts, soc byte) replay.Frame {
		return stdReplayFrame(0x313, 0x14, volts, 0xFF, 0x9C, 0, 0xF0, soc, 0x5A)
	}
	for key, options := range map[string]string{"v104": profileMeasurement, "v108": profileEvents} {
		t.Run(key, func(t *testing.T) {
			got := replayedStorage(t, key, options,
				state(2), measured(0x01, 50), state(3), measured(0x02, 60), state(1), measured(0x03, 70), state(2))
			want := map[string]string{
				"storage.status.charge_direction": "charging",
				"storage.status.operating":        "storage.status.operating.active",
				"storage.limit.charge_current":    "0.20 unit.ampere",
				"storage.pack.voltage":            "51.23 unit.volt",
				"storage.pack.power":              "-512.30 unit.watt",
				"storage.state.soc":               "0.70 unit.ratio",
			}
			for element, value := range want {
				if held := got["can/"+key+"/battery "+element]; held != value {
					t.Errorf("%s = %q, want %q", element, held, value)
				}
			}
		})
	}
}

// TestReplayedChargeDirectionEndsInStandby: each operating state gives its
// direction, and standby or a static work mode withdraws the earlier one.
func TestReplayedChargeDirectionEndsInStandby(t *testing.T) {
	state := func(code byte) replay.Frame { return stdReplayFrame(0x311, 0x02, 0x30, 0, 0, 0, 0, 0, code) }
	mode := func(code byte) replay.Frame { return extReplayFrame(0x04110005, 0, 0, 0, code, 0, 0, 0, 0) }
	const softStart, standby, charging, discharging = 0, 1, 2, 3
	for _, c := range []struct {
		name, options, direction string
		frames                   []replay.Frame
	}{
		{"v104 soft start", profileMeasurement, "starting", []replay.Frame{state(softStart)}},
		{"v104 charging", profileMeasurement, "charging", []replay.Frame{state(charging)}},
		{"v104 discharging", profileMeasurement, "discharging", []replay.Frame{state(discharging)}},
		{"v104 standby alone", profileMeasurement, "", []replay.Frame{state(standby)}},
		{"v104 standby after charging", profileMeasurement, "", []replay.Frame{state(charging), state(standby)}},
		{"v104 charging again", profileMeasurement, "charging", []replay.Frame{state(charging), state(standby), state(standby), state(charging)}},
		{"v108 soft start", profileEvents, "starting", []replay.Frame{state(softStart)}},
		{"v108 charging", profileEvents, "charging", []replay.Frame{state(charging)}},
		{"v108 discharging", profileEvents, "discharging", []replay.Frame{state(discharging)}},
		{"v108 standby after discharging", profileEvents, "", []replay.Frame{state(discharging), state(standby)}},
		{"monitor discharging", profileWatch, "discharging", []replay.Frame{mode(1)}},
		{"monitor static alone", profileWatch, "", []replay.Frame{mode(0)}},
		{"monitor static after charging", profileWatch, "", []replay.Frame{mode(2), mode(0)}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := replayedStorage(t, "direction", c.options, c.frames...)
			value, held := got["can/direction/battery storage.status.charge_direction"]
			if held != (c.direction != "") || value != c.direction {
				t.Fatalf("direction %q, want %q in %v", value, c.direction, got)
			}
		})
	}
}

// TestReplayedV108ConditionsNeedBothFramesToClear: a set bit reports from one
// frame; clear takes a clear frame of each identifier; a clear frame that
// leaves the other unseen withdraws its own earlier report.
func TestReplayedV108ConditionsNeedBothFramesToClear(t *testing.T) {
	set312 := stdReplayFrame(0x312, 0x00, 0x04, 0x00, 0x02, 0x01, 0x00, 0x00, 0x00)
	clear312 := stdReplayFrame(0x312, 0, 0, 0, 0, 0x01, 0, 0, 0)
	set323 := stdReplayFrame(0x323, 0x10, 0, 0, 0, 0x01, 0x00, 0x00, 0x01)
	clear323 := stdReplayFrame(0x323, 0x10, 0, 0, 0, 0, 0, 0, 0)
	const active, clear, present, quiet = "storage.status.protection.active", "storage.status.protection.clear", "storage.status.warning.present", "storage.status.warning.clear"
	for _, c := range []struct {
		name, protection, warning string
		frames                    []replay.Frame
	}{
		{"0x312 set", active, present, []replay.Frame{set312}},
		{"0x323 set", active, present, []replay.Frame{set323}},
		{"0x312 clear alone", "", "", []replay.Frame{clear312}},
		{"0x323 clear alone", "", "", []replay.Frame{clear323}},
		{"both clear", clear, quiet, []replay.Frame{clear312, clear323}},
		{"set then clear without 0x323", "", "", []replay.Frame{set312, clear312}},
		{"0x323 stays set", active, present, []replay.Frame{set312, set323, clear312}},
		{"both cleared after both set", clear, quiet, []replay.Frame{set312, set323, clear312, clear323}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := replayedStorage(t, "conditions", profileEvents, slices.Clone(c.frames)...)
			protection := got["can/conditions/battery storage.status.protection"]
			warning := got["can/conditions/battery storage.status.warning"]
			if protection != c.protection || warning != c.warning {
				t.Fatalf("protection %q warning %q, want %q and %q", protection, warning, c.protection, c.warning)
			}
		})
	}
}

// refusingWithdrawals is a publisher that refuses every batch with a withdrawal.
type refusingWithdrawals struct{ *recordingPublisher }

func (p refusingWithdrawals) Begin(ctx context.Context) (semdriver.PublicationTransaction, error) {
	tx, err := p.recordingPublisher.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &refusingTx{recordingTx: tx.(*recordingTx)}, nil
}

type refusingTx struct{ *recordingTx }

func (t *refusingTx) Commit(ctx context.Context) error {
	if len(t.batch.FactWithdrawals) != 0 {
		return errors.New("withdrawal refused")
	}
	return t.recordingTx.Commit(ctx)
}

type publisherSession struct {
	feedSession
	publisher semdriver.Publisher
}

func (s publisherSession) Publisher() semdriver.Publisher { return s.publisher }

// TestRefusedWithdrawalKeepsTheFactsOfItsFrame: the other values of a standby
// frame are still published, and the withdrawal is tried with the next one.
func TestRefusedWithdrawalKeepsTheFactsOfItsFrame(t *testing.T) {
	inst := plannedNamespace(t, "refused", "can0", v104PayloadProfile)
	r := newFakeReceiver(t, "can0", 1)
	recorded := &recordingPublisher{}
	session := publisherSession{feedSession: feedSession{pub: recorded}, publisher: refusingWithdrawals{recorded}}
	publish := func(sequence uint64, code byte) {
		inst.publishReceived(context.Background(), session, evidenceOf(t, r, sequence, 0x311, false, []byte{0x02, 0x30, 0, 1, 0, 2, 0, code}))
	}
	publish(1, 2)
	publish(2, 1)
	publish(3, 1)
	batches := recorded.snapshot()
	if len(batches) != 3 {
		t.Fatalf("batches %d, want 3", len(batches))
	}
	for _, batch := range batches[1:] {
		if len(batch.FactWithdrawals) != 0 || factByID(batch.FactUpserts, "storage.limit.charge_current") == nil {
			t.Fatalf("standby batch %+v", batch)
		}
	}
	id := semreg.CandidateID("candidate.refused.charge_direction")
	if _, due := inst.published[id]; !due {
		t.Fatalf("the withdrawal of %s is no longer due", id)
	}
}
