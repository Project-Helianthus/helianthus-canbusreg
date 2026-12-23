package driver

import (
	"context"
	"errors"
	"maps"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus/receiver"
	semhost "github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"

	"github.com/Project-Helianthus/helianthus-canbusreg/driver/replay"
)

const (
	cellMax = "storage.cell.voltage_maximum"
	cellMin = "storage.cell.voltage_minimum"
)

// cellView is what the host holds after a replay: the resources, the cell
// facts and the element values of every ranked source on a cell.
type cellView struct {
	// resources is "kind|parent|slot|basis" by identifier.
	resources map[string]string
	revisions map[string]semreg.Uint64
	// cells is the value of each cell fact, keyed "subject element".
	cells map[string]string
}

func replayedCellView(t *testing.T, key, options string, frames ...replay.Frame) cellView {
	t.Helper()
	for i := range frames {
		frames[i].Monotonic = time.Duration(i+1) * time.Millisecond
	}
	scripts := map[string]replay.Script{"can0": scriptOf("can0", 1, frames...)}
	site, tracked, sources := openHost(t, time.Unix(0, 0), scripts, []semhost.InstanceConfig{hostInstance(key, "can0", options)})
	waitReplay(t, sources["can0"], tracked.take(key))
	return captureCells(t, site)
}

func captureCells(t *testing.T, site *semhost.Site) cellView {
	t.Helper()
	cut, err := site.Tree().SemanticInput(semdriver.Filter{}).Capture(context.Background(), semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	view := cellView{resources: map[string]string{}, revisions: map[string]semreg.Uint64{}, cells: map[string]string{}}
	for _, snap := range cut.Snapshots {
		for _, r := range snap.Resources {
			parent, slot := "", ""
			if r.Anchor.Parent != nil {
				parent = string(*r.Anchor.Parent)
			}
			if r.Anchor.Slot != nil {
				slot = *r.Anchor.Slot
			}
			view.resources[string(r.ResourceID)] = string(r.Kind) + "|" + parent + "|" + slot + "|" + string(r.Anchor.Basis)
			view.revisions[string(r.ResourceID)] = r.Revision
		}
		for _, envelope := range snap.Facts {
			for _, c := range envelope.Candidates {
				if c.Key.FactID == cellMax || c.Key.FactID == cellMin || c.Key.FactID == "storage.temperature.cell" {
					view.cells[subjectOf(c)+" "+string(c.Key.FactID)] = storageText(t, c.Value)
				}
			}
		}
	}
	service := hostRuntimeService(site)
	captured, err := service.CaptureView(context.Background(), semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range captured.Sources {
		if id := source.For.Key.FactID; id == cellMax || id == cellMin {
			t.Errorf("cell element %s on %s has a ranked source", id, source.For.Subject.ID)
		}
	}
	return view
}

// componentRecords is the resources below a pack.
func componentRecords(view cellView) map[string]string {
	out := map[string]string{}
	for id, record := range view.resources {
		if _, _, cell := splitResource(id, cellSlotPrefix); cell {
			out[id] = record
		} else if _, _, module := splitResource(id, moduleSlotPrefix); module {
			out[id] = record
		}
	}
	return out
}

func cellRecord(parent string, index int) string {
	return "resource.battery_cell|" + parent + "|cell-" + strconv.Itoa(index) + "|native_slot"
}

func requireCells(t *testing.T, view cellView, resources, facts map[string]string) {
	t.Helper()
	if got := componentRecords(view); !maps.Equal(got, resources) {
		t.Errorf("components\n got %v\nwant %v", got, resources)
	}
	if !maps.Equal(view.cells, facts) {
		t.Errorf("cell facts\n got %v\nwant %v", view.cells, facts)
	}
}

// extrema319 is a V1.04, V1.08 or PCS 0x319 frame: the voltages in mV in B1-B4
// and the cell of each in B5 and B6.
func extrema319(maximum, minimum uint16, maximumCell, minimumCell byte) replay.Frame {
	return stdReplayFrame(0x319, 0, byte(maximum>>8), byte(maximum), byte(minimum>>8), byte(minimum), maximumCell, minimumCell, 0)
}

// TestReplayedExtremaAreOnTheCellTheFrameNames varies the instance, the
// profile, the extremum, the index and the voltage. A cell taken from a fixed
// parent, a swapped index byte or voltage word, or an index made from the order
// of arrival fails it.
func TestReplayedExtremaAreOnTheCellTheFrameNames(t *testing.T) {
	for _, c := range []struct {
		name, key, options string
		maximum, minimum   uint16
		maxCell, minCell   byte
		maxText, minText   string
	}{
		{"v104", "v104", profileMeasurement, 3450, 3120, 3, 12, "3.45 unit.volt", "3.12 unit.volt"},
		{"v104 bounds of the index", "other", profileMeasurement, 3660, 2910, 16, 1, "3.66 unit.volt", "2.91 unit.volt"},
		{"v108", "v108", profileEvents, 3550, 3010, 9, 2, "3.55 unit.volt", "3.01 unit.volt"},
		// V1.08 states no range: the index is as carried.
		{"v108 index above the V1.04 range", "v108", profileEvents, 3550, 3010, 200, 17, "3.55 unit.volt", "3.01 unit.volt"},
	} {
		t.Run(c.name, func(t *testing.T) {
			pack := "can/" + c.key + "/battery"
			view := replayedCellView(t, c.key, c.options, extrema319(c.maximum, c.minimum, c.maxCell, c.minCell))
			high, low := cellIdentifier(pack, int(c.maxCell)), cellIdentifier(pack, int(c.minCell))
			requireCells(t, view,
				map[string]string{high: cellRecord(pack, int(c.maxCell)), low: cellRecord(pack, int(c.minCell))},
				map[string]string{high + " " + cellMax: c.maxText, low + " " + cellMin: c.minText})
		})
	}
}

func TestReplayedOneCellCanBeBothExtrema(t *testing.T) {
	const pack = "can/one/battery"
	view := replayedCellView(t, "one", profileMeasurement, extrema319(3300, 3300, 5, 5))
	cell := pack + "/cell-5"
	requireCells(t, view, map[string]string{cell: cellRecord(pack, 5)},
		map[string]string{cell + " " + cellMax: "3.30 unit.volt", cell + " " + cellMin: "3.30 unit.volt"})
}

// TestReplayedExtremumMovesToAnotherCell: the old cell has no current value,
// the resources stay and the pack keeps its identity and revision.
func TestReplayedExtremumMovesToAnotherCell(t *testing.T) {
	for name, options := range map[string]string{"v104": profileMeasurement, "v108": profileEvents} {
		t.Run(name, func(t *testing.T) {
			pack := "can/" + name + "/battery"
			first := extrema319(3450, 3120, 3, 12)
			once := replayedCellView(t, name, options, first)
			view := replayedCellView(t, name, options, extrema319(3450, 3120, 3, 12), extrema319(3460, 3130, 7, 12))
			requireCells(t, view,
				map[string]string{pack + "/cell-3": cellRecord(pack, 3), pack + "/cell-7": cellRecord(pack, 7), pack + "/cell-12": cellRecord(pack, 12)},
				map[string]string{pack + "/cell-7 " + cellMax: "3.46 unit.volt", pack + "/cell-12 " + cellMin: "3.13 unit.volt"})
			if view.resources[pack] == "" || view.resources[pack] != once.resources[pack] || view.revisions[pack] != once.revisions[pack] {
				t.Errorf("pack %q revision %s, want %q revision %s", view.resources[pack], view.revisions[pack], once.resources[pack], once.revisions[pack])
			}
			// Both extrema move, and one moves back to a declared cell.
			back := replayedCellView(t, name, options, extrema319(3450, 3120, 3, 12), extrema319(3460, 3130, 7, 4), extrema319(3470, 3140, 3, 4))
			requireCells(t, back,
				map[string]string{pack + "/cell-3": cellRecord(pack, 3), pack + "/cell-4": cellRecord(pack, 4), pack + "/cell-7": cellRecord(pack, 7), pack + "/cell-12": cellRecord(pack, 12)},
				map[string]string{pack + "/cell-3 " + cellMax: "3.47 unit.volt", pack + "/cell-4 " + cellMin: "3.14 unit.volt"})
		})
	}
}

// TestReplayedV104IndexOutsideTheCellsNamesNone: 0 and 17 are not cells of a
// V1.04 frame. No resource is made for them and the previous cell loses the
// value, whichever extremum it is.
func TestReplayedV104IndexOutsideTheCellsNamesNone(t *testing.T) {
	const pack = "can/v104/battery"
	declared := map[string]string{pack + "/cell-3": cellRecord(pack, 3), pack + "/cell-12": cellRecord(pack, 12)}
	for _, index := range []byte{0, 17, 255} {
		requireCells(t, replayedCellView(t, "v104", profileMeasurement, extrema319(3450, 3120, index, index)), map[string]string{}, map[string]string{})
		requireCells(t, replayedCellView(t, "v104", profileMeasurement, extrema319(3450, 3120, 3, 12), extrema319(3460, 3130, index, 12)),
			declared, map[string]string{pack + "/cell-12 " + cellMin: "3.13 unit.volt"})
		requireCells(t, replayedCellView(t, "v104", profileMeasurement, extrema319(3450, 3120, 3, 12), extrema319(3460, 3130, 3, index)),
			declared, map[string]string{pack + "/cell-3 " + cellMax: "3.46 unit.volt"})
		requireCells(t, replayedCellView(t, "v104", profileMeasurement, extrema319(3450, 3120, 3, 12), extrema319(3460, 3130, index, index)),
			declared, map[string]string{})
	}
}

// TestReplayedCellTemperaturesNameNoCell: the V1.04 0x313 highest temperature
// has no cell number and the V1.08 0x322 index names a sensor.
func TestReplayedCellTemperaturesNameNoCell(t *testing.T) {
	requireCells(t, replayedCellView(t, "v104", profileMeasurement, stdReplayFrame(0x313, 0x14, 0x50, 0, 0x64, 0x00, 0xFA, 50, 90)), map[string]string{}, map[string]string{})
	requireCells(t, replayedCellView(t, "v108", profileEvents, stdReplayFrame(0x322, 0, 0xFA, 0, 0xC8, 3, 7, 0, 0)), map[string]string{}, map[string]string{})
}

func projectOptions(t *testing.T, o Options) string {
	t.Helper()
	o.CacheAge = time.Second
	raw, err := marshalProject(o)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// lowest1806 is a LINK 0x1806 frame from the source: the highest voltage, the
// cell of the lowest voltage and that voltage, words little-endian in mV.
func lowest1806(source byte, maximum uint16, cell byte, minimum uint16) replay.Frame {
	return extReplayFrame(0x1806F400|uint32(source), 0x10, byte(maximum), byte(maximum>>8), cell, byte(minimum), byte(minimum>>8), 0xE4, 0x0C)
}

func localModules() []LINKSourceSelection {
	return []LINKSourceSelection{
		moduleEntry(1, "01", "QAAa", "9011", "release11"),
		moduleEntry(0x0A, "0A", "QAAa", "9011", "release11"),
	}
}

func moduleRecords(key, source string, cells ...int) map[string]string {
	pack := "can/" + key + "/pack." + source
	module := pack + "/module-" + source
	out := map[string]string{module: "resource.battery_module|" + pack + "|module-" + source + "|operator_slot"}
	for _, cell := range cells {
		out[cellIdentifier(module, cell)] = cellRecord(module, cell)
	}
	return out
}

// TestReplayedLINKModulesHaveTheirOwnCells varies the instance, the source
// address, the index and the voltage. A module or cell shared between sources,
// a highest voltage given a cell, or the wrong index or voltage byte fails it.
func TestReplayedLINKModulesHaveTheirOwnCells(t *testing.T) {
	for _, key := range []string{"bank", "other"} {
		options := projectOptions(t, Options{Profile: ProfileLINK, Sources: localModules()})
		one, ten := "can/"+key+"/pack.01/module-01", "can/"+key+"/pack.0A/module-0A"
		view := replayedCellView(t, key, options, lowest1806(1, 3400, 4, 3210), lowest1806(0x0A, 3410, 4, 3050))
		want := moduleRecords(key, "01", 4)
		maps.Copy(want, moduleRecords(key, "0A", 4))
		requireCells(t, view, want, map[string]string{
			one + "/cell-4 " + cellMin: "3.21 unit.volt",
			ten + "/cell-4 " + cellMin: "3.05 unit.volt",
		})

		// The lowest cell of one module moves; the other module keeps its own.
		moved := replayedCellView(t, key, options, lowest1806(1, 3400, 4, 3210), lowest1806(0x0A, 3410, 4, 3050), lowest1806(1, 3400, 9, 3190))
		want = moduleRecords(key, "01", 4, 9)
		maps.Copy(want, moduleRecords(key, "0A", 4))
		requireCells(t, moved, want, map[string]string{
			one + "/cell-9 " + cellMin: "3.19 unit.volt",
			ten + "/cell-4 " + cellMin: "3.05 unit.volt",
		})
	}
}

// TestReplayedLINKWithoutQualifiedUnitsOrAggregateNamesNoCell: a source whose
// group states no unit and the coordinator's aggregate view give no cell.
func TestReplayedLINKWithoutQualifiedUnitsOrAggregateNamesNoCell(t *testing.T) {
	for name, c := range map[string]struct {
		entry LINKSourceSelection
		frame replay.Frame
	}{
		"group without units": {moduleEntry(1, "01", "QAAA", "0005", "legacy19"), lowest1806(1, 3400, 4, 3210)},
		"coordinator":         {coordinatorEntry(), extReplayFrame(0x1806F5F4, 0x10, 0x48, 0x0D, 4, 0x8A, 0x0C, 0xE4, 0x0C)},
	} {
		t.Run(name, func(t *testing.T) {
			options := projectOptions(t, Options{Profile: ProfileLINK, Sources: []LINKSourceSelection{c.entry}})
			requireCells(t, replayedCellView(t, "bank", options, c.frame), map[string]string{}, map[string]string{})
		})
	}
}

func TestReplayedPCSStandardCells(t *testing.T) {
	sel := standardPCS()
	options := projectOptions(t, Options{Profile: ProfilePCS, PCS: &sel})
	const pack = "can/pcs/pack"
	view := replayedCellView(t, "pcs", options, extrema319(3450, 3120, 3, 12), extrema319(3460, 3130, 7, 12))
	requireCells(t, view,
		map[string]string{pack + "/cell-3": cellRecord(pack, 3), pack + "/cell-7": cellRecord(pack, 7), pack + "/cell-12": cellRecord(pack, 12)},
		map[string]string{pack + "/cell-7 " + cellMax: "3.46 unit.volt", pack + "/cell-12 " + cellMin: "3.13 unit.volt"})

	// An aggregate view admits the voltages and names no cell: the index is
	// local to one of its stacks.
	aggregate := standardPCS()
	aggregate.Release, aggregate.Scope = "0011", "aggregate"
	options = projectOptions(t, Options{Profile: ProfilePCS, PCS: &aggregate})
	requireCells(t, replayedCellView(t, "pcs", options, extrema319(3450, 3120, 3, 12)), map[string]string{}, map[string]string{})
}

// slotOptions selects a release-11 PCS source that reports the slot.
func slotOptions(t *testing.T, flavor, bank string, slot int) string {
	t.Helper()
	sel := standardPCS()
	sel.Flavor, sel.Bank, sel.Release = flavor, bank, "0011"
	raw, err := marshalProject(Options{Profile: ProfilePCS, CacheAge: time.Second, PCS: &sel})
	if err != nil {
		t.Fatal(err)
	}
	closed := vectorText(0, false, closedGates("0s"))
	contexts := `,"context":[` + contextText(1, 0, slot, 0, false, true, false, true, true, false, false, "0s", closed, closed) + `]}`
	head, _, found := strings.Cut(string(raw), `,"context":`)
	if !found {
		t.Fatal("options have no context")
	}
	return head + contexts
}

// slot327 is a 0x327 report: the slot, the voltages big-endian in mV and the
// cell of each.
func slot327(slot byte, maximum, minimum uint16, maximumCell, minimumCell byte) replay.Frame {
	return stdReplayFrame(0x327, slot, byte(maximum>>8), byte(maximum), byte(minimum>>8), byte(minimum), maximumCell, minimumCell, 0)
}

// TestReplayedPCSSlotCellsAreBelowTheirModule varies the flavor, the slot, the
// index and the voltage. A module taken from the configuration order, a cell
// below the pack or a report of another slot fails it.
func TestReplayedPCSSlotCellsAreBelowTheirModule(t *testing.T) {
	for _, c := range []struct {
		flavor, bank string
		slot         int
	}{{"pcs-standard", "ordinary", 1}, {"pcs-standard", "ordinary", 2}, {"pcs-parallel", "parallel", 3}} {
		t.Run(c.flavor+strconv.Itoa(c.slot), func(t *testing.T) {
			const pack = "can/slot/pack"
			module := pack + "/module-" + strconv.Itoa(c.slot)
			options := slotOptions(t, c.flavor, c.bank, c.slot)
			view := replayedCellView(t, "slot", options,
				slot327(byte(c.slot), 3450, 3120, 3, 12),
				slot327(byte(c.slot), 3460, 3130, 7, 12),
				slot327(byte(c.slot+1), 3600, 2900, 1, 2))
			want := map[string]string{module: "resource.battery_module|" + pack + "|module-" + strconv.Itoa(c.slot) + "|operator_slot"}
			for _, cell := range []int{3, 7, 12} {
				want[cellIdentifier(module, cell)] = cellRecord(module, cell)
			}
			requireCells(t, view, want, map[string]string{
				module + "/cell-7 " + cellMax:  "3.46 unit.volt",
				module + "/cell-12 " + cellMin: "3.13 unit.volt",
			})
		})
	}
}

// fault1905 is a local extended 0x1905 frame: index and voltage of each
// extremum as little-endian words.
func fault1905(id uint32, maximumCell, maximum, minimumCell, minimum uint16) replay.Frame {
	le := func(v uint16) (byte, byte) { return byte(v), byte(v >> 8) }
	a, b := le(maximumCell)
	c, d := le(maximum)
	e, f := le(minimumCell)
	g, h := le(minimum)
	return extReplayFrame(id, a, b, c, d, e, f, g, h)
}

func TestReplayedPCSExtendedCells(t *testing.T) {
	sel := extendedRouteSelection()
	options := projectOptions(t, Options{Profile: ProfilePCS, PCS: &sel})
	const pack = "can/ext/pack"
	// 0x1905, destination 0xF2, source 2.
	view := replayedCellView(t, "ext", options,
		fault1905(0x1905F202, 300, 3450, 12, 3120), fault1905(0x1905F202, 7, 3460, 12, 3130))
	requireCells(t, view,
		map[string]string{pack + "/cell-300": cellRecord(pack, 300), pack + "/cell-7": cellRecord(pack, 7), pack + "/cell-12": cellRecord(pack, 12)},
		map[string]string{pack + "/cell-7 " + cellMax: "3.46 unit.volt", pack + "/cell-12 " + cellMin: "3.13 unit.volt"})
}

// TestWithdrawnInstanceTakesItsCellValues: disabling the instance leaves no
// value on a cell, and the cells end as the pack does.
func TestWithdrawnInstanceTakesItsCellValues(t *testing.T) {
	frame := extrema319(3450, 3120, 3, 12)
	frame.Monotonic = time.Millisecond
	scripts := map[string]replay.Script{"can0": scriptOf("can0", 1, frame)}
	site, tracked, sources := openHost(t, time.Unix(0, 0), scripts, []semhost.InstanceConfig{hostInstance("gone", "can0", profileMeasurement)})
	built := tracked.take("gone")
	waitReplay(t, sources["can0"], built)
	before := captureCells(t, site)
	if len(before.cells) != 2 || len(componentRecords(before)) != 2 {
		t.Fatalf("before withdrawal: %v %v", before.resources, before.cells)
	}
	disableInstance(t, site, "gone")
	after := captureCells(t, site)
	if len(after.cells) != 0 {
		t.Errorf("cell facts after withdrawal: %v", after.cells)
	}
	// The records are identities: the driver is fenced before it stops, so the
	// cells stay below the pack that stays, with no value.
	if _, packStays := after.resources["can/gone/battery"]; !packStays {
		t.Errorf("the pack record is gone: %v", after.resources)
	}
	if got, want := componentRecords(after), componentRecords(before); !maps.Equal(got, want) {
		t.Errorf("cell records %v, want %v", got, want)
	}
}

func disableInstance(t *testing.T, site *semhost.Site, key string) {
	t.Helper()
	ref := life.Ref{Driver: Kind, Instance: semdriver.InstanceKey(key)}
	status := snapshotReceiverStatus(t, site, ref)
	if _, err := site.SetDesired(context.Background(), ref, life.MethodStop, status.DesiredRevision); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the instance to stop", func() bool {
		return snapshotReceiverStatus(t, site, ref).ObservedState == life.ObservedStopped
	})
}

// TestRestartedInstanceDeclaresItsHeldCellsAgain: the host keeps the cell of an
// ended session. The next session publishes on it and on a new one, and moves
// the held record to its own source path at the next revision. Sending the held
// record at its old revision would refuse the batch with its facts.
func TestRestartedInstanceDeclaresItsHeldCellsAgain(t *testing.T) {
	first := extrema319(3450, 3120, 3, 12)
	second := extrema319(3470, 3140, 3, 5)
	first.Monotonic, second.Monotonic = time.Millisecond, 2*time.Millisecond
	var barriers []*replayBarrier
	for _, frame := range []replay.Frame{first, second} {
		source, err := replay.Open(scriptOf("can0", 1, frame))
		if err != nil {
			t.Fatal(err)
		}
		barriers = append(barriers, &replayBarrier{Source: source, count: 1, done: make(chan struct{})})
	}
	factory := NewFactory()
	factory.receiveOrigin = time.Unix(0, 0)
	factory.write = nil
	opens := 0
	factory.open = func(string) (receiver.Receiver, error) {
		opens++
		if opens > len(barriers) {
			return nil, errors.New("no further recorded frames")
		}
		return barriers[opens-1], nil
	}
	site, tracked := openConfiguredHostWithClock(t, steadyClock{at: time.Unix(1, 0)}, factory, []semhost.InstanceConfig{hostInstance("again", "can0", profileMeasurement)})
	waitReplay(t, barriers[0], tracked.take("again"))
	const pack = "can/again/battery"
	disableInstance(t, site, "again")
	ref := life.Ref{Driver: Kind, Instance: "again"}
	// A start is refused while the stop's terminal work is being pruned.
	waitFor(t, "the instance to accept a start", func() bool {
		status := snapshotReceiverStatus(t, site, ref)
		_, err := site.SetDesired(context.Background(), ref, life.MethodStart, status.DesiredRevision)
		return err == nil
	})
	waitFor(t, "the instance to run again", func() bool {
		return snapshotReceiverStatus(t, site, ref).ObservedState == life.ObservedRunning
	})
	waitReplay(t, barriers[1], tracked.take("again"))
	view := captureCells(t, site)
	requireCells(t, view,
		map[string]string{pack + "/cell-3": cellRecord(pack, 3), pack + "/cell-5": cellRecord(pack, 5), pack + "/cell-12": cellRecord(pack, 12)},
		map[string]string{pack + "/cell-3 " + cellMax: "3.47 unit.volt", pack + "/cell-5 " + cellMin: "3.14 unit.volt"})
	for id, want := range map[string]semreg.Uint64{pack + "/cell-3": "2", pack + "/cell-5": "1", pack + "/cell-12": "1", pack: "1"} {
		if view.revisions[id] != want {
			t.Errorf("%s revision %s, want %s", id, view.revisions[id], want)
		}
	}
}
