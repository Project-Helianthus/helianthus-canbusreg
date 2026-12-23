package driver

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus/periodic"
	"github.com/Project-Helianthus/helianthus-canbus/receiver"
	semhost "github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/tree"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"

	"github.com/Project-Helianthus/helianthus-canbusreg/driver/replay"
)

type replayedPoints struct {
	// origin is the wall time of the receiver's monotonic zero.
	origin time.Time
	inst   *instance
	now    *atomic.Int64
	sent   *replay.Bus
	read   func() map[string]tree.Value
}

// replayPoints replays the frames, one millisecond apart, through a host and
// reads the retained points of the instance from its tree. A point is keyed by
// its name, followed by its index in brackets.
func replayPoints(t *testing.T, iface, options string, frames ...replay.Frame) replayedPoints {
	t.Helper()
	for n := range frames {
		frames[n].Monotonic = time.Duration(n+1) * time.Millisecond
	}
	source, err := replay.Open(scriptOf(iface, 1, frames...))
	if err != nil {
		t.Fatal(err)
	}
	barrier := &replayBarrier{Source: source, count: len(frames), done: make(chan struct{})}
	now := &atomic.Int64{}
	now.Store(int64(500 * time.Millisecond))
	clock := func() time.Duration { return time.Duration(now.Load()) }
	bus, err := replay.NewBus(clock)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Unix(100, 0)
	factory := NewFactory()
	factory.receiveOrigin = at.Add(-time.Duration(len(frames)) * time.Millisecond)
	factory.clock = Clock{Now: clock}
	factory.write = func(string) (periodic.Sender, error) { return bus, nil }
	factory.open = func(string) (receiver.Receiver, error) { return barrier, nil }
	site, tracked := openConfiguredHostWithClock(t, steadyClock{at: at}, factory, []semhost.InstanceConfig{hostInstance("battery", iface, options)})
	inst := tracked.take("battery")
	waitReplay(t, barrier, inst)
	out := replayedPoints{origin: factory.receiveOrigin, inst: inst, now: now, sent: bus}
	out.read = func() map[string]tree.Value {
		t.Helper()
		ctx := context.Background()
		cut, err := site.Tree().Capture(ctx, tree.CutOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = cut.Close() }()
		book := bookFor(inst)
		book.mu.Lock()
		root := book.retained.registry.Root()
		book.mu.Unlock()
		list := func(node tree.NodeRef) []tree.Descriptor {
			page, err := cut.List(ctx, node, tree.Page{Size: 1024})
			if err != nil || page.Next != "" {
				t.Fatalf("list: %v %q", err, page.Next)
			}
			return page.Entries
		}
		points := map[string]tree.Value{}
		for _, node := range list(root) {
			if node.Contract != "canreg.retained_point" {
				continue
			}
			if node.NodeKind != "native.device.battery_pack" || node.Subject != nil || strings.Contains(node.Local, iface) {
				t.Fatalf("point node %+v", node)
			}
			members := list(semdriver.NodeRef{Bridge: root.Bridge, ID: semreg.ResourceID(strings.TrimPrefix(string(node.Ref), "/"))})
			if len(members) != 1 {
				t.Fatalf("point node has %d members", len(members))
			}
			member := members[0]
			checkPointLabels(t, iface, member)
			value, err := cut.Read(ctx, member.Ref, tree.ReadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			key := member.Local
			if member.Channel != "" {
				key += "[" + member.Channel + "]"
			}
			if _, twice := points[key]; twice {
				t.Fatalf("two points %s", key)
			}
			points[key] = value
		}
		return points
	}
	return out
}

// pointWindow is a V1.04 battery with a window of one second.
const pointWindow = `{"profile":"growatt-bms-can-v104","cache_age":1000000000}`

// checkPointLabels holds the label rules: a point name is lower snake case
// without the interface name, and an index is an unpadded decimal.
func checkPointLabels(t *testing.T, iface string, member tree.Descriptor) {
	t.Helper()
	if member.Mode != "retained" || strings.Trim(member.Local, "abcdefghijklmnopqrstuvwxyz_01") != "" || strings.Contains(member.Local, iface) {
		t.Fatalf("point member %+v", member)
	}
	if member.Channel != "" {
		if n, err := strconv.ParseUint(member.Channel, 10, 64); err != nil || strconv.FormatUint(n, 10) != member.Channel {
			t.Fatalf("index %q of %s", member.Channel, member.Local)
		}
	}
	temperature := member.Schema == "canreg.retained_point.temperature"
	if !temperature && member.Schema != "canreg.retained_point.number" || temperature != (member.Unit == "unit.kelvin") {
		t.Fatalf("schema %s with unit %s of %s", member.Schema, member.Unit, member.Local)
	}
}

// sample is a held value as "value unit".
func sample(v tree.Value) string { return string(v.Encoded) + " " + string(v.Unit) }

// requirePoints reads the points twice, inside the window and after it, and
// checks value, unit, age and freshness. Reading sends no frame. A profile
// without a window keeps the value with unknown freshness at any age.
func requirePoints(t *testing.T, got replayedPoints, window bool, want map[string]string) map[string]tree.Value {
	t.Helper()
	before := len(got.sent.Frames())
	points := got.read()
	inside := semreg.FreshnessFresh
	if !window {
		inside = semreg.FreshnessUnknown
	}
	for name, value := range want {
		point, ok := points[name]
		if !ok {
			t.Errorf("no point %s", name)
			continue
		}
		if sample(point) != value || point.Freshness != inside || point.ReceivedAt == nil {
			t.Errorf("%s = %q %s received %v, want %q %s", name, sample(point), point.Freshness, point.ReceivedAt, value, inside)
			continue
		}
		origin := got.origin.UnixNano()
		received, err := strconv.ParseInt(string(point.ReceivedAt.UnixNanoseconds), 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		age := int64(500*time.Millisecond) - (received - origin)
		if point.Age == nil || string(*point.Age) != strconv.FormatInt(age, 10) || received <= origin {
			t.Errorf("%s age %v received %d", name, point.Age, received-origin)
		}
	}
	got.now.Store(int64(2 * time.Second))
	later := got.read()
	for name := range want {
		point := later[name]
		if window && (point.Status != tree.StatusStale || point.Freshness != semreg.FreshnessStale || point.Encoded != nil || point.Age == nil) {
			t.Errorf("%s after the window: %s %s %q", name, point.Status, point.Freshness, point.Encoded)
		}
		if !window && (point.Freshness != semreg.FreshnessUnknown || point.Encoded == nil) {
			t.Errorf("%s without a window: %s %q", name, point.Freshness, point.Encoded)
		}
	}
	got.now.Store(int64(500 * time.Millisecond))
	if after := len(got.sent.Frames()); after != before {
		t.Errorf("reading sent %d frames", after-before)
	}
	return points
}

func requireNoPoint(t *testing.T, points map[string]tree.Value, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, ok := points[name]; ok {
			t.Errorf("unexpected point %s", name)
		}
	}
}

func TestRetainedPointsOfReplayedV104Battery(t *testing.T) {
	got := replayPoints(t, "vcan7", pointWindow,
		// 53.2 V, 50.0 A, 100.0 A.
		stdReplayFrame(0x311, 0x02, 0x14, 0x01, 0xF4, 0x03, 0xE8, 0x00, 0x02),
		// 50.00 V, -12.5 A, 25.1 degrees, 80 percent, valid SOH 95 percent.
		stdReplayFrame(0x313, 0x13, 0x88, 0xFF, 0x83, 0x00, 0xFB, 80, 0x80|95),
		// Capacities are ampere-hours; 12 mV spread, 123 cycles.
		stdReplayFrame(0x314, 0x1F, 0x41, 0x27, 0x12, 0x00, 0x0C, 0x00, 0x7B),
		stdReplayFrame(0x315, 0x0C, 0xE4, 0x0C, 0xE5, 0x0C, 0xE6, 0x0C, 0xE7),
	)
	points := requirePoints(t, got, true, map[string]string{
		"charge_voltage_limit":     "53.2 unit.volt",
		"charge_current_limit":     "50 unit.ampere",
		"discharge_current_limit":  "100 unit.ampere",
		"pack_voltage":             "50 unit.volt",
		"pack_current":             "-12.5 unit.ampere",
		"maximum_cell_temperature": "298.25 unit.kelvin",
		"soc":                      "0.8 unit.ratio",
		"soh":                      "0.95 unit.ratio",
		"cell_voltage_spread":      "0.012 unit.volt",
		"cycle_count":              "123 unit.count",
		"cell_voltage[1]":          "3.3 unit.volt",
		"cell_voltage[4]":          "3.303 unit.volt",
	})
	// A point of a frame that has not arrived holds no observation.
	for _, name := range []string{"cell_voltage[5]", "maximum_cell_voltage", "pack_count"} {
		if point, ok := points[name]; !ok || point.Status != tree.StatusAbsent || point.Encoded != nil || point.Age != nil || point.ReceivedAt != nil {
			t.Errorf("%s before its frame: %+v", name, point)
		}
	}
	requireNoPoint(t, points, "remaining_capacity", "full_charge_capacity", "soh_valid", "pack_progress", "operating_state")
}

// TestRetainedPointKeepsTheLastValidValue: the SOH bit of the second 0x313 is
// clear, so its byte is refused; the earlier value is no longer fresh and an SOH
// that was never valid holds nothing.
func TestRetainedPointKeepsTheLastValidValue(t *testing.T) {
	invalid := stdReplayFrame(0x313, 0x13, 0x88, 0, 0, 0, 0xFB, 80, 40)
	held := replayPoints(t, "vcan7", pointWindow, stdReplayFrame(0x313, 0x13, 0x88, 0, 0, 0, 0xFB, 80, 0x80|95), invalid).read()
	if soh := held["soh"]; soh.Status != tree.StatusStale || soh.Freshness != semreg.FreshnessStale || soh.Age == nil {
		t.Errorf("refused SOH after a valid one: %s %s %q", soh.Status, soh.Freshness, soh.Encoded)
	}
	if soc := held["soc"]; soc.Freshness != semreg.FreshnessFresh {
		t.Errorf("SOC %s", soc.Freshness)
	}
	never := replayPoints(t, "vcan7", pointWindow, invalid).read()
	if soh := never["soh"]; soh.Status != tree.StatusAbsent || soh.Encoded != nil {
		t.Errorf("SOH never valid: %s %q", soh.Status, soh.Encoded)
	}
}

func TestRetainedPointsOfReplayedV108Battery(t *testing.T) {
	got := replayPoints(t, "vcan7", profileEvents,
		stdReplayFrame(0x313, 0x13, 0x88, 0xFF, 0x83, 0x00, 0xFB, 80, 95),
		// 26.0 and 19.0 degrees, their cells, SOC 82 and 78 percent.
		stdReplayFrame(0x322, 0x01, 0x04, 0x00, 0xBE, 3, 7, 82, 78),
	)
	points := requirePoints(t, got, false, map[string]string{
		"pack_voltage":             "50 unit.volt",
		"pack_current":             "-12.5 unit.ampere",
		"average_temperature":      "298.25 unit.kelvin",
		"soh":                      "0.95 unit.ratio",
		"highest_cell_temperature": "299.15 unit.kelvin",
		"lowest_cell_temperature":  "292.15 unit.kelvin",
		"highest_soc":              "0.82 unit.ratio",
		"lowest_soc":               "0.78 unit.ratio",
	})
	requireNoPoint(t, points, "highest_temperature_index", "maximum_cell_temperature")
}

// monitorFrame is an extended monitor frame of four little-endian words.
func monitorFrame(id uint32, words ...uint16) replay.Frame {
	data := make([]byte, 8)
	for n, word := range words {
		data[2*n], data[2*n+1] = byte(word), byte(word>>8)
	}
	return extReplayFrame(id, data...)
}

// TestRetainedPointsOfReplayedMonitorBattery varies the controller address, the
// module address and the voltage. A point that takes a second controller or
// module, or a label that carries an address, fails it.
func TestRetainedPointsOfReplayedMonitorBattery(t *testing.T) {
	got := replayPoints(t, "vcan7", profileWatch,
		// 53.0 V, (30125-30000) x 0.1 A, 52.9 V, 53.1 V.
		monitorFrame(0x04010001, 530, 30125, 529, 531),
		// usoc, soh, asoc without a stated unit; 321 cycles.
		monitorFrame(0x04040001, 800, 950, 790, 321),
		monitorFrame(0x08100001, 3300, 3301, 3302, 3303),
		// (651-400) x 0.1 degrees.
		monitorFrame(0x10100001, 651, 652, 653, 654),
		monitorFrame(0x08200001, 3400, 3401, 3402, 3403),
		monitorFrame(0x04010002, 400, 30000, 400, 400),
	)
	points := requirePoints(t, got, false, map[string]string{
		"internal_pack_voltage":  "53 unit.volt",
		"current":                "12.5 unit.ampere",
		"output_port_voltage":    "52.9 unit.volt",
		"fuse_voltage":           "53.1 unit.volt",
		"cycle_count":            "321 unit.count",
		"cell_voltage[1]":        "3.3 unit.volt",
		"cell_voltage[4]":        "3.303 unit.volt",
		"cell_temperature[1]":    "298.25 unit.kelvin",
		"balance_temperature[1]": "298.55 unit.kelvin",
	})
	requireNoPoint(t, points, "usoc", "soh", "asoc", "cumulative_incoming_charge", "remaining_capacity_estimate", "cell_balance[1]")
}

func TestRetainedPointsOfReplayedPCSBattery(t *testing.T) {
	for _, c := range []struct {
		flavor, bank string
		slot         byte
	}{{"pcs-standard", "ordinary", 1}, {"pcs-parallel", "parallel", 3}} {
		t.Run(c.flavor, func(t *testing.T) {
			// The second report is for a slot the instance does not admit.
			frames := []replay.Frame{
				slot327(c.slot, 3450, 3120, 3, 12),
				slot327(c.slot+1, 3460, 3130, 7, 12),
			}
			index, other := "["+strconv.Itoa(int(c.slot))+"]", "["+strconv.Itoa(int(c.slot)+1)+"]"
			want := map[string]string{
				"maximum_cell_voltage" + index: "3.45 unit.volt",
				"minimum_cell_voltage" + index: "3.12 unit.volt",
			}
			if c.flavor == "pcs-standard" {
				frames = append(frames,
					stdReplayFrame(0x313, 0x13, 0x88, 0xFF, 0x83, 0x00, 0xFB, 80, 95),
					stdReplayFrame(0x319, 0, 0x0D, 0x48, 0x0C, 0xE4, 3, 12, 0))
				want["output_port_voltage"] = "50 unit.volt"
				want["current"] = "-12.5 unit.ampere"
				want["soc"] = "0.8 unit.ratio"
				want["soh"] = "0.95 unit.ratio"
				want["maximum_cell_voltage"] = "3.4 unit.volt"
				want["minimum_cell_voltage"] = "3.3 unit.volt"
			}
			points := requirePoints(t, replayPoints(t, "vcan7", slotOptions(t, c.flavor, c.bank, int(c.slot)), frames...), true, want)
			requireNoPoint(t, points, "maximum_index", "slot", "pack_voltage", "maximum_cell_voltage"+other, "minimum_cell_voltage"+other)
		})
	}
}

// TestRetainedPointsOfReplayedLINKBattery varies the source address and the
// configured slot. Without slots the points stay with the first module; with
// them each module has its index. A label that carries the address fails it.
func TestRetainedPointsOfReplayedLINKBattery(t *testing.T) {
	soc := func(source byte, fine uint16, whole byte) replay.Frame {
		return extReplayFrame(0x1807F400|uint32(source), 0, 0, 0, 0, byte(fine), byte(fine>>8), whole, 0)
	}
	frames := func() []replay.Frame {
		return []replay.Frame{
			lowest1806(1, 3400, 4, 3210), soc(1, 801, 80),
			lowest1806(0x0A, 3410, 4, 3050), soc(0x0A, 702, 70),
		}
	}
	got := replayPoints(t, "vcan7", projectOptions(t, Options{Profile: ProfileLINK, Sources: localModules()}), frames()...)
	points := requirePoints(t, got, true, map[string]string{
		"maximum_cell_voltage": "3.4 unit.volt",
		"minimum_cell_voltage": "3.21 unit.volt",
		"fine_soc":             "0.801 unit.ratio",
		"whole_soc":            "0.8 unit.ratio",
	})
	if point, ok := points["pack_voltage"]; !ok || point.Status != tree.StatusAbsent {
		t.Errorf("pack_voltage before its frame: %+v", point)
	}
	requireNoPoint(t, points, "minimum_index", "mean", "remaining_capacity")

	modules := localModules()
	modules[0].Slot, modules[1].Slot = "2", "7"
	got = replayPoints(t, "vcan7", projectOptions(t, Options{Profile: ProfileLINK, Sources: modules}), frames()...)
	points = requirePoints(t, got, true, map[string]string{
		"maximum_cell_voltage[2]": "3.4 unit.volt",
		"minimum_cell_voltage[7]": "3.05 unit.volt",
		"fine_soc[2]":             "0.801 unit.ratio",
		"fine_soc[7]":             "0.702 unit.ratio",
	})
	requireNoPoint(t, points, "fine_soc", "fine_soc[1]", "fine_soc[10]")
}

type observedPoint struct {
	spec semdriver.MemberSpec
	read semdriver.ObservedReader
}

type pointRegistry struct {
	memRegistry
	points []observedPoint
}

func (r *pointRegistry) ObserveMember(_ semdriver.NodeRef, spec semdriver.MemberSpec, read semdriver.ObservedReader) error {
	if err := spec.Validate(); err != nil {
		return err
	}
	r.points = append(r.points, observedPoint{spec: spec, read: read})
	return nil
}

// TestRetainedPointsBeforeTheFirstFrame: every profile declares its points at
// registration and reports that it holds no observation.
func TestRetainedPointsBeforeTheFirstFrame(t *testing.T) {
	for n, options := range []string{
		profileMeasurement, profileEvents, profileWatch,
		slotOptions(t, "pcs-standard", "ordinary", 1),
		projectOptions(t, Options{Profile: ProfileLINK, Sources: localModules()}),
	} {
		inst := plannedNamespace(t, fmt.Sprintf("quiet-%d", n), "vcan7", options)
		reg := &pointRegistry{}
		if err := inst.registerNamespace(reg); err != nil {
			t.Fatal(err)
		}
		if len(reg.points) == 0 {
			t.Errorf("%s declares no point", options)
		}
		for _, point := range reg.points {
			got, err := point.read(context.Background())
			if err != nil || !got.Absent || got.Encoded != nil || got.Age != nil || got.ReceivedAt != nil || got.Freshness != "" {
				t.Errorf("%s before a frame: %+v %v", point.spec.Local, got, err)
			}
		}
	}
}

// TestRetainedPointOfAWithdrawnInstanceIsStale holds for a profile without a
// window: the value of a withdrawn instance is no longer received.
func TestRetainedPointOfAWithdrawnInstanceIsStale(t *testing.T) {
	inst := plannedNamespace(t, "withdrawn", "vcan7", profileEvents)
	reg := &pointRegistry{}
	if err := inst.registerNamespace(reg); err != nil {
		t.Fatal(err)
	}
	frame := stdReplayFrame(0x313, 0x13, 0x88, 0, 0, 0, 0xFB, 80, 95)
	inst.observeNamespace(nsEvidence(t, "vcan7", 1, 1, time.Millisecond, frame.ID, false, frame.Data))
	read := func() semdriver.NativeObservation {
		t.Helper()
		for _, point := range reg.points {
			if point.spec.Local == "soc" {
				got, err := point.read(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				return got
			}
		}
		t.Fatal("no soc point")
		return semdriver.NativeObservation{}
	}
	if got := read(); got.Freshness != semreg.FreshnessUnknown || string(got.Encoded) != "0.8" {
		t.Fatalf("received: %s %q", got.Freshness, got.Encoded)
	}
	inst.mu.Lock()
	inst.fenced = true
	inst.mu.Unlock()
	if got := read(); got.Freshness != semreg.FreshnessStale {
		t.Fatalf("withdrawn: %s", got.Freshness)
	}
}
