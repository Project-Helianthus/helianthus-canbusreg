package driver

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus"
	"github.com/Project-Helianthus/helianthus-canbus/periodic"
	"github.com/Project-Helianthus/helianthus-canbus/receiver"
	semhost "github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/tree"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"

	"github.com/Project-Helianthus/helianthus-canbusreg/driver/replay"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/growattlowvoltage"
)

type lowVoltagePeer struct {
	*pushReceiver
	*replay.Bus
}

func openLowVoltageHost(t *testing.T, options ...string) (*semhost.Site, *hostFactory, *gateClock, []*pushReceiver, []*replay.Bus) {
	t.Helper()
	clock := newGateClock()
	factory := NewFactory()
	factory.clock = clock.asClock()
	instances := make([]semhost.InstanceConfig, len(options))
	sources := make([]*pushReceiver, len(options))
	buses := make([]*replay.Bus, len(options))
	index := make(map[string]int)
	for n, option := range options {
		name := fmt.Sprintf("can%d", n)
		index[name] = n
		sources[n] = newPushReceiver(t, name, n+1)
		bus, err := replay.NewBus(clock.now)
		if err != nil {
			t.Fatal(err)
		}
		buses[n] = bus
		instances[n] = hostInstance(name, name, option)
	}
	factory.open = func(name string) (receiver.Receiver, error) {
		n := index[name]
		if options[n] == profileEvents {
			return lowVoltagePeer{sources[n], buses[n]}, nil
		}
		return sources[n], nil
	}
	factory.write = func(name string) (periodic.Sender, error) { return buses[index[name]], nil }
	site, tracked := openConfiguredHost(t, time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC), factory, instances)
	return site, tracked, clock, sources, buses
}

func TestHostRunsConfiguredInverterHeartbeat(t *testing.T) {
	site, tracked, clock, sources, buses := openLowVoltageHost(t, profileInverter, profileMeasurement, profileCommon)
	clock.expectSecond(t, 1)
	replayLowVoltage(t, sources[1], sources[1].Identity(), 1, 0x301, "0b16212c37424d58")
	waitReceived(t, tracked.take("can1"), 1)
	clock.advance(time.Second)
	clock.expectSecond(t, 2)
	clock.advance(time.Second)
	clock.expectSecond(t, 3)
	frames := buses[0].Frames()
	if len(frames) != 3 {
		t.Fatalf("heartbeat submissions = %d, want 3", len(frames))
	}
	for n, sent := range frames {
		assertFrame(t, sent.Frame, false, 0x301, "0b16212c37424d58")
		if sent.Monotonic != time.Duration(n)*time.Second {
			t.Fatalf("heartbeat %d sent at %s", n, sent.Monotonic)
		}
	}
	if err := site.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	clock.advance(time.Second)
	if len(buses[0].Frames()) != 3 || len(buses[1].Frames()) != 0 || len(buses[2].Frames()) != 0 {
		t.Fatal("a stopped inverter, observer, or common projection sent a frame")
	}
}

func TestHostDispatchesLowVoltageNativeCommands(t *testing.T) {
	site, tracked, clock, sources, buses := openLowVoltageHost(t, profileEvents, profileMeasurement, profileWatch)
	bus := buses[0]
	ctx := context.Background()
	eventName := growattlowvoltage.ClockEventRowID
	event := `{"frequency_enable":true,"year":26,"month":11,"day":27,"hour":14,"minute":30,"second":45,"clear_fault_enable":true}`
	query := `{"battery_id":1}`
	serialName, historyName := growattlowvoltage.SerialQueryRowID, growattlowvoltage.HistoryQueryRowID
	prepare := func(instance, method, arg string) (tree.Prepared, error) {
		segment, err := tree.NativeSegment("canbusreg", semdriver.MemberID(method))
		if err != nil {
			return tree.Prepared{}, err
		}
		cut, err := site.Cut(ctx)
		if err != nil {
			return tree.Prepared{}, err
		}
		t.Cleanup(func() { _ = cut.Close() })
		key := tree.Key{Node: tree.NodePath{Installation: "installation.synthetic", Driver: Kind, Instance: semdriver.InstanceKey(instance), Transport: semdriver.NodeID(instance)}, Facet: tree.KeywordMethods, Domain: tree.KeywordNative, Segment: segment}
		return cut.Prepare(ctx, semhost.MethodSelection{Method: tree.Ref(key.String()), Input: tree.Input{Encoded: []byte(arg)}})
	}
	call := func(method, arg string) tree.Prepared {
		t.Helper()
		prepared, err := prepare("can0", method, arg)
		if err != nil {
			t.Fatal(err)
		}
		return prepared
	}
	startEvent := call(eventName, event)
	if len(bus.Frames()) != 0 {
		t.Fatal("startup or prepare sent a frame")
	}
	requireCommandOutcome(t, site, ctx, call(serialName, `{}`), "battery id is required")
	requireCommandOutcome(t, site, ctx, call(serialName, query), "")
	requireCommandOutcome(t, site, ctx, call(historyName, query), "")
	frames := bus.Frames()
	if len(frames) != 2 {
		t.Fatalf("query submissions = %d, want 2", len(frames))
	}
	assertFrame(t, frames[0].Frame, false, 0x212, "0101000000000000")
	assertFrame(t, frames[1].Frame, false, 0x212, "0201000000000000")
	checkLowVoltageResponses(t, tracked.take("can0"), sources[0])

	done := make(chan string, 1)
	go func() { done <- nativeOutcome(site, ctx, startEvent) }()
	for n := 1; n < 5; n++ {
		clock.expectSecond(t, n)
		clock.advance(time.Second)
	}
	awaitNativeOutcome(t, done, "")
	frames = bus.Frames()
	if len(frames) != 7 {
		t.Fatalf("total submissions = %d, want 7", len(frames))
	}
	for n, sent := range frames[2:] {
		assertFrame(t, sent.Frame, false, 0x211, "011a0b1b0e1e2d01")
		if sent.Monotonic != time.Duration(n)*time.Second {
			t.Fatalf("event %d sent at %s", n, sent.Monotonic)
		}
	}
	for _, instance := range []string{"can1", "can2"} {
		for _, method := range []string{eventName, serialName, historyName} {
			if _, err := prepare(instance, method, query); err == nil {
				t.Fatalf("ineligible instance %s resolved %s", instance, method)
			}
		}
	}

	timeoutEvent := call(eventName, event)
	deadline, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	go func() { done <- nativeOutcome(site, deadline, timeoutEvent) }()
	clock.expectSecond(t, 5)
	awaitNativeOutcome(t, done, "context deadline exceeded")
	cancel()

	stoppedEvent := call(eventName, event)
	go func() { done <- nativeOutcome(site, ctx, stoppedEvent) }()
	clock.expectSecond(t, 6)
	if err := site.Close(ctx); err != nil {
		t.Fatal(err)
	}
	awaitNativeOutcome(t, done, "context canceled")
	clock.advance(5 * time.Second)
	if len(bus.Frames()) != 9 || len(buses[1].Frames()) != 0 || len(buses[2].Frames()) != 0 {
		t.Fatal("a canceled, stopped, or ineligible instance sent a frame")
	}
}

func nativeOutcome(site *semhost.Site, ctx context.Context, prepared tree.Prepared) string {
	receipt, err := site.Invoke(ctx, prepared)
	if err != nil {
		return err.Error()
	}
	outcome, err := site.WaitOutcome(context.Background(), receipt.ID)
	if err != nil {
		return err.Error()
	}
	if outcome.Error != "" {
		return outcome.Error
	}
	var result commandResult
	if err := json.Unmarshal(outcome.Native, &result); err != nil || !result.Accepted {
		return fmt.Sprintf("expected local acceptance, got %s (%v)", outcome.Native, err)
	}
	return ""
}

func requireCommandOutcome(t *testing.T, site *semhost.Site, ctx context.Context, prepared tree.Prepared, want string) {
	t.Helper()
	if got := nativeOutcome(site, ctx, prepared); !strings.Contains(got, want) || (want == "" && got != "") {
		t.Fatalf("native outcome = %q, want %q", got, want)
	}
}

func awaitNativeOutcome(t *testing.T, done <-chan string, want string) {
	t.Helper()
	select {
	case got := <-done:
		if !strings.Contains(got, want) || (want == "" && got != "") {
			t.Fatalf("native outcome = %q, want %q", got, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("native method did not return")
	}
}

func replayLowVoltage(t *testing.T, source *pushReceiver, identity canbus.InterfaceIdentity, seq uint64, id uint32, payload string) {
	t.Helper()
	data := mustHex(t, payload)
	raw := make([]byte, canbus.SocketCANRecordSize)
	binary.NativeEndian.PutUint32(raw[:4], id)
	raw[4] = byte(len(data))
	copy(raw[8:], data)
	source.records <- receiver.Record{Interface: identity, Raw: raw, Sequence: seq, Monotonic: time.Duration(seq) * time.Millisecond}
}

func checkLowVoltageResponses(t *testing.T, inst *instance, source *pushReceiver) {
	t.Helper()
	inst.mu.Lock()
	path := inst.send
	inst.mu.Unlock()
	foreign, err := canbus.NewInterfaceIdentity(source.Identity().Name(), source.Identity().Index()+1)
	if err != nil {
		t.Fatal(err)
	}
	renamed, err := canbus.NewInterfaceIdentity("other", source.Identity().Index())
	if err != nil {
		t.Fatal(err)
	}
	replayLowVoltage(t, source, foreign, 1, 0x324, "0001585858585858")
	replayLowVoltage(t, source, renamed, 2, 0x324, "0001595959595959")
	replayLowVoltage(t, source, source.Identity(), 3, 0x324, "00025a5a5a5a5a5a")
	replayLowVoltage(t, source, source.Identity(), 4, 0x324, "0147484950515253")
	replayLowVoltage(t, source, source.Identity(), 5, 0x324, "0001414243444546")
	replayLowVoltage(t, source, source.Identity(), 6, 0x324, "0147484950515253")
	replayLowVoltage(t, source, source.Identity(), 7, 0x325, "0101a1a2a3a4a5a6")
	replayLowVoltage(t, source, source.Identity(), 8, 0x325, "0002a1a2a3a4a5a6")
	replayLowVoltage(t, source, source.Identity(), 9, 0x325, "0001b1b2b3b4b5b6")
	waitReceived(t, inst, 9)
	waitFor(t, "query responses from replay receiver", func() bool {
		path.exchangeMu.Lock()
		defer path.exchangeMu.Unlock()
		serial, history := path.outstanding[0].serial, path.outstanding[1].history
		return serial.Completed() && hex.EncodeToString(serial.SerialBytes()) == "41424344454647484950515253" &&
			history.Completed() && history.BodyState() == "pending/raw" && hex.EncodeToString(history.Body()) == "b1b2b3b4b5b6"
	})
}
