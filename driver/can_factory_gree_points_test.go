package driver

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus/periodic"
	"github.com/Project-Helianthus/helianthus-canbus/receiver"
	semhost "github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/tree"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"

	canbusreg "github.com/Project-Helianthus/helianthus-canbusreg"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/replay"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/gree"
)

// greePointsWindow is the cache_age of the instances in this file.
const greePointsWindow = 2 * time.Second

const greePointsOptions = `{"profile":"gree-vrf-can","cache_age":2000000000,"units":[` +
	`{"anchor":"module-a","unit":8},{"anchor":"module-b","unit":9},` +
	`{"anchor":"room-a","unit":32,"zones":[{"zone":"living","basis":"supply","priority":1}]},` +
	`{"anchor":"room-b","unit":33,"zones":[{"zone":"office","basis":"supply","priority":1}]},` +
	`{"anchor":"heater","unit":34},{"anchor":"tank","unit":35}]}`

// Identifiers at 10:04 of the documented class table, low byte first.
var (
	greeOutdoorWord  = []byte{4, 0x30, 0x60}
	greeIndoorWord   = []byte{4, 0x40, 0x60}
	greeHotWaterWord = []byte{4, 0x36, 0x60}
	greeTankWord     = []byte{4, 0x35, 0x60}
	greeNoClassWord  = []byte{4, 0x93, 0x60}
)

func greeData(unit, typ uint32, payload ...byte) replay.Frame {
	return extReplayFrame(greeDataID(unit, typ), payload...)
}

// scrapedPoint is a retained point as a host declares it from the node and the
// member alone.
type scrapedPoint struct {
	// where is the instance, device class, index and point name.
	where    string
	quantity string
	subject  semreg.ResourceID
	value    tree.Value
}

// scrapeUnits are the units of the host's native families that this driver uses.
var scrapeUnits = map[semreg.DefinitionID]string{
	"unit.kelvin": "temperature", "unit.ratio": "ratio", "unit.volt": "voltage", "unit.ampere": "current", "unit.count": "count",
}

// declaredPoint applies the declaration rules of the host's native scrape. The
// host builds its labels from these fields and refuses anything else.
func declaredPoint(t *testing.T, node, member tree.Descriptor) (scrapedPoint, bool) {
	t.Helper()
	if node.Contract != "canreg.retained_point" || member.Mode != "retained" {
		return scrapedPoint{}, false
	}
	device, qualified := strings.CutPrefix(string(node.NodeKind), "native.device.")
	quantity, known := scrapeUnits[member.Unit]
	temperature := member.Schema == "canreg.retained_point.temperature"
	if !qualified || device == "" || !known || member.Local == "" ||
		!temperature && member.Schema != "canreg.retained_point.number" || temperature != (quantity == "temperature") {
		t.Fatalf("a host refuses the point %+v on %+v", member, node)
	}
	if member.Channel != "" {
		if n, err := strconv.ParseUint(member.Channel, 10, 64); err != nil || strconv.FormatUint(n, 10) != member.Channel {
			t.Fatalf("index %q of %s", member.Channel, member.Local)
		}
	}
	out := scrapedPoint{where: strings.Join([]string{string(member.Instance.Instance), device, member.Channel, member.Local}, "/"), quantity: quantity}
	if node.Subject != nil {
		out.subject = node.Subject.ID
	}
	return out, true
}

// scrape reads every retained point of the host from one cut, the way its native
// scrape does. Two points with the same labels fail it.
func scrape(t *testing.T, site *semhost.Site) map[string]scrapedPoint {
	t.Helper()
	ctx := context.Background()
	changes, ok := site.Tree().Registry.Since(0)
	if !ok {
		t.Fatal("no registration history")
	}
	cut, err := site.Tree().Capture(ctx, tree.CutOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cut.Close() }()
	seen, out := map[tree.Ref]bool{}, map[string]scrapedPoint{}
	for _, change := range changes {
		if change.Kind != tree.ChangeMember || seen[change.Ref] {
			continue
		}
		seen[change.Ref] = true
		member, err := cut.Describe(ctx, change.Ref)
		if err != nil || member.Withdrawn {
			continue
		}
		key, err := tree.ParseKey(string(change.Ref))
		if err != nil {
			t.Fatal(err)
		}
		node, err := cut.Describe(ctx, tree.Ref(key.Node.String()))
		if err != nil || node.Withdrawn {
			continue
		}
		point, ok := declaredPoint(t, node, member)
		if !ok {
			continue
		}
		if point.value, err = cut.Read(ctx, change.Ref, tree.ReadOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, twice := out[point.where]; twice {
			t.Fatalf("two points have the labels %s", point.where)
		}
		out[point.where] = point
	}
	return out
}

// countedInput counts what the driver asks of an interface.
type countedInput struct {
	receiver.Receiver
	receives atomic.Int64
}

func (c *countedInput) Receive(ctx context.Context) (receiver.Record, error) {
	c.receives.Add(1)
	return c.Receiver.Receive(ctx)
}

// greePointsSite is a host over the registered driver. Every interface has a
// writer, so a frame that the driver sends is seen on sent.
type greePointsSite struct {
	qualitySite
	sent         *replay.Bus
	opens, binds *atomic.Int64
	inputs       chan *countedInput
	tracked      *hostFactory
}

func openGreePoints(t *testing.T, instances ...semhost.InstanceConfig) greePointsSite {
	t.Helper()
	site, factory := newQualityInputs(t, len(instances))
	now := func() time.Duration { return time.Duration(site.clock.elapsed.Load()) }
	bus, err := replay.NewBus(now)
	if err != nil {
		t.Fatal(err)
	}
	out := greePointsSite{sent: bus, opens: &atomic.Int64{}, binds: &atomic.Int64{}, inputs: make(chan *countedInput, 8)}
	open := factory.open
	factory.open = func(name string) (receiver.Receiver, error) {
		out.opens.Add(1)
		input, err := open(name)
		if err != nil {
			return nil, err
		}
		counted := &countedInput{Receiver: input}
		out.inputs <- counted
		return counted, nil
	}
	factory.write = func(string) (periodic.Sender, error) {
		out.binds.Add(1)
		return bus, nil
	}
	factory.clock = Clock{Now: now}
	site.Site, out.tracked = openConfiguredHostWithClock(t, site.clock, factory, instances)
	out.qualitySite = site
	return out
}

func (s greePointsSite) at(offset time.Duration) { s.clock.elapsed.Store(int64(offset)) }

// expected is "value unit freshness receipt", where the receipt is the offset in
// milliseconds. A point without a value has its status in place of the value.
func (s greePointsSite) describe(t *testing.T, point scrapedPoint) string {
	t.Helper()
	value := point.value
	if value.Status == tree.StatusAbsent {
		if value.Encoded != nil || value.Age != nil || value.ReceivedAt != nil || value.Freshness != "" {
			t.Errorf("%s holds no observation and reports %+v", point.where, value)
		}
		return "absent"
	}
	if value.ReceivedAt == nil || value.Age == nil || value.ReceivedAt.ClockID != "clock.utc" {
		t.Fatalf("%s has no observation time: %+v", point.where, value)
	}
	received, err := strconv.ParseInt(string(value.ReceivedAt.UnixNanoseconds), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	offset := time.Duration(received - s.clock.at.UnixNano())
	if age := time.Duration(s.clock.elapsed.Load()) - offset; string(*value.Age) != strconv.FormatInt(age.Nanoseconds(), 10) {
		t.Errorf("%s has the age %s, want %d", point.where, *value.Age, age.Nanoseconds())
	}
	text := string(value.Encoded) + " " + string(value.Unit)
	if value.Status == tree.StatusStale {
		if value.Encoded != nil {
			t.Errorf("%s is stale and carries %q", point.where, value.Encoded)
		}
		text = "stale"
	}
	return fmt.Sprintf("%s %s %d", text, value.Freshness, offset.Milliseconds())
}

// require compares the whole set of points, so an unexpected point fails too.
func (s greePointsSite) require(t *testing.T, want map[string]string) map[string]scrapedPoint {
	t.Helper()
	points, got := scrape(t, s.Site), map[string]string{}
	for where, point := range points {
		got[where] = s.describe(t, point)
	}
	if !maps.Equal(got, want) {
		t.Fatalf("points\n%s\nwant\n%s", lines(got), lines(want))
	}
	if frames := s.sent.Frames(); len(frames) != 0 {
		t.Fatalf("the driver sent %d frames", len(frames))
	}
	return points
}

func lines(m map[string]string) string {
	var out []string
	for key, value := range m {
		out = append(out, key+" = "+value)
	}
	slices.Sort(out)
	return strings.Join(out, "\n")
}

// absentIndoor and absentOutdoor are the points of a unit that has sent only its
// identity.
func absentIndoor(instance, index string) map[string]string {
	at := instance + "/indoor_unit/" + index + "/"
	return map[string]string{at + "indoor_air_temperature": "absent", at + "temperature_setpoint": "absent"}
}

func with(base map[string]string, more map[string]string) map[string]string {
	out := maps.Clone(base)
	maps.Copy(out, more)
	return out
}

// TestEachGreeUnitClassHasItsRetainedPoints replays one unit of each documented
// class on its own. The payloads also carry the numeric registers that no
// protocol page names, and those give no point.
func TestEachGreeUnitClassHasItsRetainedPoints(t *testing.T) {
	for _, c := range []struct {
		name   string
		frames []replay.Frame
		want   map[string]string
	}{
		{"outdoor", []replay.Frame{
			greeData(8, 0x10, greeOutdoorWord...),
			// 750 of 1000, target 800, assigned capacity, EXV, 2467 and 812 kPa.
			greeData(8, 0x31, 0x85, 0xEE, 0x02, 0x20, 0x03),
			greeData(8, 0x31, 0x91, 0xA3, 0x09, 0x2C, 0x03),
			// 20:50 to 20:52, 20:69, 20:6a and the indoor coordinates 20:00 and 73:00.
			greeData(8, 0x20, 0x50, 130, 145, 105),
			greeData(8, 0x20, 0x69, 144, 104),
			greeData(8, 0x20, 0, 123),
			greeData(8, 0x73, 0, 230, 0),
		}, map[string]string{"vrf/outdoor_unit/1/module_running_capacity": "0.75 unit.ratio fresh 1000"}},
		{"indoor", []replay.Frame{
			greeData(32, 0x10, greeIndoorWord...),
			// 20:00 is 123, 23 degrees; 20:09 is 0x91, 45 percent; 20:18 is 42 percent.
			greeData(32, 0x20, 0, 123, 90, 91, 92),
			greeData(32, 0x20, 9, 0x91),
			greeData(32, 0x20, 0x18, 142),
			greeData(32, 0x73, 0, 0xE1, 0x00),
			greeData(32, 0x31, 0x85, 0xEE, 0x02),
		}, map[string]string{
			"vrf/indoor_unit/1/indoor_air_temperature": "296.15 unit.kelvin fresh 1000",
			"vrf/indoor_unit/1/temperature_setpoint":   "295.65 unit.kelvin fresh 1000",
			"vrf/indoor_unit/1/relative_humidity":      "0.45 unit.ratio fresh 1000",
			"vrf/indoor_unit/1/wired_remote_humidity":  "0.42 unit.ratio fresh 1000",
		}},
		{"hot water", []replay.Frame{
			greeData(34, 0x10, greeHotWaterWord...),
			greeData(34, 0x20, 0, 123),
			greeData(34, 0x20, 9, 151),
		}, map[string]string{"vrf/hot_water_unit/3/relative_humidity": "0.51 unit.ratio fresh 1000"}},
		{"water tank", []replay.Frame{
			greeData(35, 0x10, greeTankWord...),
			greeData(35, 0x73, 0, 230, 0),
			greeData(35, 0x20, 0x18, 152),
		}, map[string]string{"vrf/water_tank/4/wired_remote_humidity": "0.52 unit.ratio fresh 1000"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			site := openGreePoints(t, hostInstance("vrf", "can0", greePointsOptions))
			input := site.input(t, "can0")
			site.require(t, map[string]string{})
			site.feed(t, input, c.frames...)
			site.require(t, c.want)
		})
	}
}

// TestGreePointsKeepTheirUnitApart gives every unit its own values and receipt.
// A point that takes the value, the index, the class or the equipment of
// another unit fails it.
func TestGreePointsKeepTheirUnitApart(t *testing.T) {
	site := openGreePoints(t, hostInstance("vrf", "can0", greePointsOptions))
	input := site.input(t, "can0")
	for n, frames := range [][]replay.Frame{
		{greeData(8, 0x10, greeOutdoorWord...), greeData(8, 0x31, 0x85, 0x64, 0)},
		{greeData(9, 0x10, greeOutdoorWord...), greeData(9, 0x31, 0x85, 0xC8, 0)},
		{greeData(32, 0x10, greeIndoorWord...), greeData(32, 0x20, 0, 121), greeData(32, 0x73, 0, 210, 0)},
		{greeData(33, 0x10, greeIndoorWord...), greeData(33, 0x20, 0, 125), greeData(33, 0x73, 0, 250, 0)},
		// A unit that is not configured, and one that is not identified.
		{greeData(36, 0x10, greeIndoorWord...), greeData(36, 0x20, 0, 122), greeData(34, 0x20, 9, 150)},
	} {
		site.at(time.Duration(1000+n) * time.Millisecond)
		site.feed(t, input, frames...)
	}
	points := site.require(t, map[string]string{
		"vrf/outdoor_unit/1/module_running_capacity": "0.1 unit.ratio fresh 1000",
		"vrf/outdoor_unit/2/module_running_capacity": "0.2 unit.ratio fresh 1001",
		"vrf/indoor_unit/1/indoor_air_temperature":   "294.15 unit.kelvin fresh 1002",
		"vrf/indoor_unit/1/temperature_setpoint":     "294.15 unit.kelvin fresh 1002",
		"vrf/indoor_unit/2/indoor_air_temperature":   "298.15 unit.kelvin fresh 1003",
		"vrf/indoor_unit/2/temperature_setpoint":     "298.15 unit.kelvin fresh 1003",
	})
	// The subject of a point is the equipment that the zone relations start from.
	inst := site.tracked.take("vrf")
	for prefix, anchor := range map[string]string{
		"vrf/outdoor_unit/1/": "module-a", "vrf/outdoor_unit/2/": "module-b",
		"vrf/indoor_unit/1/": "room-a", "vrf/indoor_unit/2/": "room-b",
	} {
		ref, err := GreeEquipmentKey(greeHoldOf(inst).bridge, "vrf", anchor).Ref()
		if err != nil {
			t.Fatal(err)
		}
		for where, point := range points {
			if strings.HasPrefix(where, prefix) && point.subject != ref.ID {
				t.Errorf("%s is about %q, want %q", where, point.subject, ref.ID)
			}
		}
	}
}

// TestGreePointsOfAnInstanceKeyOutsideTheIdentityToken: a host accepts every
// non-empty instance key, but an equipment identity takes only tokens. Such an
// instance has all its points, each without a subject.
func TestGreePointsOfAnInstanceKeyOutsideTheIdentityToken(t *testing.T) {
	for _, key := range []string{"_vrf", "vrf roof"} {
		t.Run(key, func(t *testing.T) {
			if _, err := GreeEquipmentKey(testBridge, semdriver.InstanceKey(key), "module-a").Ref(); err == nil {
				t.Fatalf("the key %q gives an equipment identity", key)
			}
			site := openGreePoints(t, hostInstance(key, "can0", greePointsOptions))
			site.feed(t, site.input(t, "can0"),
				greeData(8, 0x10, greeOutdoorWord...), greeData(8, 0x31, 0x85, 0x64, 0),
				greeData(9, 0x10, greeOutdoorWord...), greeData(9, 0x31, 0x85, 0xC8, 0),
				greeData(32, 0x10, greeIndoorWord...), greeData(32, 0x20, 0, 123))
			points := site.require(t, with(absentIndoor(key, "1"), map[string]string{
				key + "/outdoor_unit/1/module_running_capacity": "0.1 unit.ratio fresh 1000",
				key + "/outdoor_unit/2/module_running_capacity": "0.2 unit.ratio fresh 1000",
				key + "/indoor_unit/1/indoor_air_temperature":   "296.15 unit.kelvin fresh 1000",
			}))
			for where, point := range points {
				if point.subject != "" {
					t.Errorf("%s is about %q, want no subject", where, point.subject)
				}
			}
		})
	}
}

// TestGreePointStatesAreDistinct: a zero is a value; a register that has not
// arrived is absent; a value that has reached cache_age is stale.
func TestGreePointStatesAreDistinct(t *testing.T) {
	site := openGreePoints(t, hostInstance("vrf", "can0", greePointsOptions))
	input := site.input(t, "can0")
	site.feed(t, input, greeData(8, 0x10, greeOutdoorWord...))
	site.require(t, map[string]string{"vrf/outdoor_unit/1/module_running_capacity": "absent"})
	site.feed(t, input,
		greeData(8, 0x31, 0x85, 0, 0),
		greeData(32, 0x10, greeIndoorWord...),
		// Zero degrees, and only the low byte of the setpoint word.
		greeData(32, 0x20, 0, 100), greeData(32, 0x73, 0, 230), greeData(32, 0x20, 9, 100))
	zeros := map[string]string{
		"vrf/outdoor_unit/1/module_running_capacity": "0 unit.ratio fresh 1000",
		"vrf/indoor_unit/1/indoor_air_temperature":   "273.15 unit.kelvin fresh 1000",
		"vrf/indoor_unit/1/relative_humidity":        "0 unit.ratio fresh 1000",
		"vrf/indoor_unit/1/temperature_setpoint":     "absent",
	}
	site.require(t, zeros)

	site.at(time.Second + greePointsWindow - 1)
	site.require(t, zeros)
	site.at(time.Second + greePointsWindow)
	site.feed(t, input, greeData(32, 0x73, 0, 230, 0))
	site.require(t, map[string]string{
		"vrf/outdoor_unit/1/module_running_capacity": "stale stale 1000",
		"vrf/indoor_unit/1/indoor_air_temperature":   "stale stale 1000",
		"vrf/indoor_unit/1/relative_humidity":        "stale stale 1000",
		"vrf/indoor_unit/1/temperature_setpoint":     "296.15 unit.kelvin fresh 3000",
	})
	// A frame that covers half of the word leaves the complete value and its
	// receipt.
	site.at(time.Second + greePointsWindow + time.Millisecond)
	site.feed(t, input, greeData(32, 0x73, 0, 99))
	if got := site.describe(t, scrape(t, site.Site)["vrf/indoor_unit/1/temperature_setpoint"]); got != "296.15 unit.kelvin fresh 3000" {
		t.Errorf("setpoint after half a word: %s", got)
	}
}

// TestGreePointWithoutAValidNumberIsAbsent: a held observation whose dictionary
// entry is in conflict, has only a label or gives no number is not a value.
func TestGreePointWithoutAValidNumberIsAbsent(t *testing.T) {
	inst := greeReady(t, GreeUnits{{Anchor: "room", Unit: 32}})
	inst.clock.Now = func() time.Duration { return 2 * time.Millisecond }
	reg := &pointRegistry{}
	if err := inst.registerNamespace(reg); err != nil {
		t.Fatal(err)
	}
	inst.retainGree(greeFrame(t, 1, time.Millisecond, greeDataID(32, 0x10), greeIndoorWord))
	inst.retainGree(greeFrame(t, 2, 2*time.Millisecond, greeDataID(32, 0x20), []byte{0, 123}))
	at := slices.IndexFunc(reg.points, func(one observedPoint) bool { return one.spec.Local == "indoor_air_temperature" })
	if at < 0 {
		t.Fatal("no indoor_air_temperature point")
	}
	read := func() semdriver.NativeObservation {
		t.Helper()
		got, err := reg.points[at].read(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := read(); string(got.Encoded) != "296.15" || got.Freshness != semreg.FreshnessFresh {
		t.Fatalf("valid value: %q %s", got.Encoded, got.Freshness)
	}
	h := greeHoldOf(inst)
	var key string
	for one, item := range h.seen {
		if item.point.Row.Type == 0x20 {
			key = one
		}
	}
	good := h.seen[key]
	for name, spoil := range map[string]func(*canbusreg.GreeVRFTypedPoint){
		"conflict":   func(p *canbusreg.GreeVRFTypedPoint) { p.Row.Conflict = "two definitions" },
		"label only": func(p *canbusreg.GreeVRFTypedPoint) { p.Row.LabelOnly = true },
		"undecoded":  func(p *canbusreg.GreeVRFTypedPoint) { p.Value.Status = canbusreg.GreeVRFValueNoDecodeRule },
		"no divisor": func(p *canbusreg.GreeVRFTypedPoint) { p.Value.Denominator = 0 },
	} {
		item := good
		spoil(&item.point)
		h.seen[key] = item
		if got := read(); !got.Absent || got.Encoded != nil || got.ReceivedAt != nil || got.Age != nil || got.Freshness != "" {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// TestGreePointsFollowTheDeviceAtTheAddress: the values of a device end when the
// data family reports another identifier at its address, and no value moves to
// the points of the next device.
func TestGreePointsFollowTheDeviceAtTheAddress(t *testing.T) {
	site := openGreePoints(t, hostInstance("vrf", "can0", greePointsOptions))
	input := site.input(t, "can0")
	// The values arrive before the identity and keep their receipt.
	site.feed(t, input, greeData(32, 0x20, 0, 123), greeData(32, 0x20, 9, 145), greeData(32, 0x73, 0, 230, 0))
	site.require(t, map[string]string{})
	site.at(1001 * time.Millisecond)
	site.feed(t, input, greeData(32, 0x10, 4, 0x40), greeData(32, 0x10, 5, 0x60))
	site.require(t, map[string]string{})
	site.feed(t, input, greeData(32, 0x10, greeIndoorWord...))
	first := map[string]string{
		"vrf/indoor_unit/1/indoor_air_temperature": "296.15 unit.kelvin fresh 1000",
		"vrf/indoor_unit/1/temperature_setpoint":   "296.15 unit.kelvin fresh 1000",
		"vrf/indoor_unit/1/relative_humidity":      "0.45 unit.ratio fresh 1000",
	}
	site.require(t, first)
	ended := map[string]string{
		"vrf/indoor_unit/1/indoor_air_temperature": "stale stale 1000",
		"vrf/indoor_unit/1/temperature_setpoint":   "stale stale 1000",
		"vrf/indoor_unit/1/relative_humidity":      "stale stale 1000",
	}
	// An identifier without a class, then a hot-water unit.
	site.feed(t, input, greeData(32, 0x10, greeNoClassWord...))
	site.require(t, ended)
	site.feed(t, input, greeData(32, 0x10, greeHotWaterWord...))
	site.require(t, ended)
	site.at(1002 * time.Millisecond)
	site.feed(t, input, greeData(32, 0x20, 9, 160), greeData(32, 0x20, 0, 130))
	// The registers now hold observations of the hot-water unit.
	site.require(t, map[string]string{
		"vrf/indoor_unit/1/indoor_air_temperature": "absent",
		"vrf/indoor_unit/1/temperature_setpoint":   "stale stale 1000",
		"vrf/indoor_unit/1/relative_humidity":      "absent",
		"vrf/hot_water_unit/1/relative_humidity":   "0.6 unit.ratio fresh 1002",
	})
	// Another indoor unit supplies the indoor points itself.
	site.feed(t, input, greeData(32, 0x10, 4, 0x41, 0x60), greeData(32, 0x20, 0, 124))
	site.require(t, map[string]string{
		"vrf/indoor_unit/1/indoor_air_temperature": "297.15 unit.kelvin fresh 1002",
		"vrf/indoor_unit/1/temperature_setpoint":   "stale stale 1000",
		"vrf/indoor_unit/1/relative_humidity":      "absent",
		"vrf/hot_water_unit/1/relative_humidity":   "stale stale 1002",
	})
}

// TestGreeAddressedDataFeedsNoRetainedPoint: the unit of an addressed frame is
// its destination. It gives neither a point nor the value of one.
func TestGreeAddressedDataFeedsNoRetainedPoint(t *testing.T) {
	site := openGreePoints(t, hostInstance("vrf", "can0", greePointsOptions))
	input := site.input(t, "can0")
	addressed := []replay.Frame{
		extReplayFrame(greeAddressedID(32, 0x10), greeIndoorWord...),
		extReplayFrame(greeAddressedID(32, 0x20), 0, 130),
		extReplayFrame(greeAddressedID(32, 0x20), 9, 160),
	}
	site.feed(t, input, addressed...)
	site.require(t, map[string]string{})
	site.feed(t, input, greeData(32, 0x10, greeIndoorWord...))
	site.require(t, absentIndoor("vrf", "1"))
	site.feed(t, input, greeData(32, 0x20, 0, 123))
	site.at(1001 * time.Millisecond)
	site.feed(t, input, addressed...)
	site.require(t, with(absentIndoor("vrf", "1"), map[string]string{
		"vrf/indoor_unit/1/indoor_air_temperature": "296.15 unit.kelvin fresh 1000",
	}))
}

// TestReadingGreePointsAsksNothingOfTheInterface: repeated scrapes give the same
// observations without a receive, an open, a writer or a frame.
func TestReadingGreePointsAsksNothingOfTheInterface(t *testing.T) {
	site := openGreePoints(t, hostInstance("vrf", "can0", greePointsOptions))
	input := site.input(t, "can0")
	site.feed(t, input, greeData(32, 0x10, greeIndoorWord...), greeData(32, 0x20, 0, 123))
	counted := <-site.inputs
	inst := site.tracked.take("vrf")
	position := func() uint64 { return site.Tree().Registry.Position() }
	type activity struct{ receives, opens, binds, registrations, received uint64 }
	measure := func() activity {
		received, _, _ := inst.counts()
		return activity{uint64(counted.receives.Load()), uint64(site.opens.Load()), uint64(site.binds.Load()), position(), received}
	}
	before, first := measure(), scrape(t, site.Site)
	if len(first) == 0 {
		t.Fatal("no point to read")
	}
	for range 50 {
		again := scrape(t, site.Site)
		for where, point := range again {
			// The cut and its pins differ between two scrapes.
			point.value.Cut = first[where].value.Cut
			if !reflect.DeepEqual(point, first[where]) {
				t.Fatalf("%s changed from %+v to %+v", where, first[where], point)
			}
		}
		if len(again) != len(first) {
			t.Fatalf("%d points, then %d", len(first), len(again))
		}
	}
	if after := measure(); after != before {
		t.Errorf("reading changed %+v to %+v", before, after)
	}
	if frames := site.sent.Frames(); len(frames) != 0 {
		t.Errorf("reading sent %d frames", len(frames))
	}
}

// TestGreePointsOfOneInstanceEndWithIt: two instances have the same units. The
// one that stops takes its points along, and its next session starts without
// the values of the last.
func TestGreePointsOfOneInstanceEndWithIt(t *testing.T) {
	site := openGreePoints(t, hostInstance("east", "can0", greePointsOptions), hostInstance("west", "can1", greePointsOptions))
	east, west := site.input(t, "can0"), site.input(t, "can1")
	site.feed(t, east, greeData(32, 0x10, greeIndoorWord...), greeData(32, 0x20, 0, 123))
	// Only east has identified its unit.
	site.feed(t, west, greeData(32, 0x20, 0, 126))
	eastPoints := with(absentIndoor("east", "1"), map[string]string{"east/indoor_unit/1/indoor_air_temperature": "296.15 unit.kelvin fresh 1000"})
	site.require(t, eastPoints)
	site.feed(t, west, greeData(32, 0x10, greeIndoorWord...))
	westPoints := with(absentIndoor("west", "1"), map[string]string{"west/indoor_unit/1/indoor_air_temperature": "299.15 unit.kelvin fresh 1000"})
	site.require(t, with(eastPoints, westPoints))

	disableInstance(t, site.Site, "east")
	site.require(t, westPoints)
	ref := life.Ref{Driver: Kind, Instance: "east"}
	waitFor(t, "the instance to accept a start", func() bool {
		_, err := site.SetDesired(site.ctx, ref, life.MethodStart, snapshotReceiverStatus(t, site.Site, ref).DesiredRevision)
		return err == nil
	})
	east = site.input(t, "can0")
	site.require(t, westPoints)
	site.feed(t, east, greeData(32, 0x10, greeIndoorWord...))
	site.require(t, with(westPoints, absentIndoor("east", "1")))
}

// TestWithdrawnGreePointIsStale: a fenced instance no longer receives, so its
// value is stale inside the window, and a stopped one answers nothing.
func TestWithdrawnGreePointIsStale(t *testing.T) {
	site := openGreePoints(t, hostInstance("vrf", "can0", greePointsOptions))
	site.feed(t, site.input(t, "can0"), greeData(8, 0x10, greeOutdoorWord...), greeData(8, 0x31, 0x85, 0, 0))
	inst := site.tracked.take("vrf")
	inst.FenceWithdrawal()
	site.require(t, map[string]string{"vrf/outdoor_unit/1/module_running_capacity": "stale stale 1000"})
	inst.mu.Lock()
	inst.stopping = true
	inst.mu.Unlock()
	_, err := bookFor(inst).observePoint(retainedKey{device: "outdoor_unit", name: "module_running_capacity", channel: "1"})
	inst.mu.Lock()
	inst.stopping = false
	inst.mu.Unlock()
	if err != errNamespaceStopped {
		t.Errorf("a stopped instance answers %v", err)
	}
}

// TestGreePointIsCoherentWhileFramesArrive reads a point while its unit sends.
// Every value belongs to the receipt it is reported with.
func TestGreePointIsCoherentWhileFramesArrive(t *testing.T) {
	inst := greeReady(t, GreeUnits{{Anchor: "module", Unit: 8}})
	inst.clock.Now = func() time.Duration { return time.Second }
	reg := &pointRegistry{}
	if err := inst.registerNamespace(reg); err != nil {
		t.Fatal(err)
	}
	inst.retainGree(greeFrame(t, 1, time.Millisecond, greeDataID(8, 0x10), greeOutdoorWord))
	if len(reg.points) != 1 {
		t.Fatalf("%d points, want 1", len(reg.points))
	}
	var frames []canbusreg.Evidence
	for n := 2; n <= 200; n++ {
		frames = append(frames, greeFrame(t, uint64(n), time.Duration(n)*time.Millisecond, greeDataID(8, 0x31), []byte{0x85, byte(n), 0}))
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, frame := range frames {
			inst.retainGree(frame)
		}
	}()
	check := func() (string, bool) {
		got, err := reg.points[0].read(context.Background())
		if err != nil || got.Absent {
			return "", err == nil
		}
		age, err := strconv.ParseInt(string(*got.Age), 10, 64)
		if err != nil {
			return "", false
		}
		received := (time.Second - time.Duration(age)).Milliseconds()
		return string(got.Encoded), string(got.Encoded) == strconv.FormatFloat(float64(received)/1000, 'g', -1, 64)
	}
	for running := true; running; {
		select {
		case <-done:
			running = false
		default:
		}
		if value, ok := check(); !ok {
			t.Fatalf("the value %q has another receipt", value)
		}
	}
	if value, _ := check(); value != "0.2" {
		t.Errorf("last value %q, want 0.2", value)
	}
}

// TestGreePointsAreDeclaredForUnitsKnownBeforeRegistration: a namespace that is
// registered late has the points of the units identified before.
func TestGreePointsAreDeclaredForUnitsKnownBeforeRegistration(t *testing.T) {
	inst := greeReady(t, GreeUnits{{Anchor: "room", Unit: 32}, {Anchor: "module", Unit: 8}})
	inst.retainGree(greeFrame(t, 1, time.Millisecond, greeDataID(32, 0x10), greeIndoorWord))
	inst.retainGree(greeFrame(t, 2, 2*time.Millisecond, greeDataID(8, 0x10), greeOutdoorWord))
	reg := &pointRegistry{}
	if err := inst.registerNamespace(reg); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, point := range reg.points {
		names = append(names, string(point.spec.Local)+"["+point.spec.Channel+"]")
	}
	slices.Sort(names)
	if want := []string{"indoor_air_temperature[1]", "module_running_capacity[1]", "temperature_setpoint[1]"}; !slices.Equal(names, want) {
		t.Errorf("points %v, want %v", names, want)
	}
}

// TestGreeNamedPointsMatchTheirRegisters holds the table to the dictionary and to
// the classes of the read rows.
func TestGreeNamedPointsMatchTheirRegisters(t *testing.T) {
	want := map[string]string{
		"indoor_air_temperature":  "20:00 IndoorEnvTemp ℃ class 2",
		"temperature_setpoint":    "73:00 SettingTemp ℃ class 2",
		"relative_humidity":       "20:09 RelativeHumidity % class 0",
		"wired_remote_humidity":   "20:18 OCHumidity % class 0",
		"module_running_capacity": "31:85 RunningCap ‰ class 1",
	}
	got := map[string]string{}
	for _, one := range greeNamedPoints {
		row, ok := canbusreg.LookupGreeVRFDictionary(one.at.Type, one.at.Start, one.at.Kind)
		at := slices.IndexFunc(gree.ReadRows(), func(read gree.ReadBinding) bool { return read.Point == one.at })
		if !ok || row.Conflict != "" || row.LabelOnly || at < 0 || gree.ReadRows()[at].Class != one.class {
			t.Errorf("%s has the row %+v and the read row %d", one.name, row, at)
		}
		got[one.name] = fmt.Sprintf("%02x:%02x %s %s class %d", one.at.Type, one.at.Start, row.Label, row.Unit, one.class)
	}
	if !maps.Equal(got, want) {
		t.Errorf("points\n%s\nwant\n%s", lines(got), lines(want))
	}
}
