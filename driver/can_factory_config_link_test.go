package driver

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus"
	"github.com/Project-Helianthus/helianthus-canbus/receiver"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"

	canbusreg "github.com/Project-Helianthus/helianthus-canbusreg"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/pcs"
)

func linkIdentity(t *testing.T) canbus.InterfaceIdentity {
	t.Helper()
	id, err := canbus.NewInterfaceIdentity("can0", 3)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func moduleEntry(source uint8, endpoint, project, release, choice string) LINKSourceSelection {
	return LINKSourceSelection{
		PCSFlavor: "pcs-standard", ProjectCode: project, Release: release, Choice: choice,
		Direction: "module-to-coordinator", Scope: "local", Bank: "ordinary", Endpoint: endpoint,
		RouteSet: true, Destination: 0xF4, Source: source, Epoch: 7,
	}
}

func twoSources() []LINKSourceSelection {
	return []LINKSourceSelection{
		moduleEntry(1, "01", "QAAA", "0005", "legacy19"),
		moduleEntry(2, "02", "QAAa", "9011", "release11"),
	}
}

func coordinatorEntry() LINKSourceSelection {
	return LINKSourceSelection{
		PCSFlavor: "pcs-standard", ProjectCode: "QAAA", Release: "0005", Choice: "legacy19",
		Direction: "coordinator-to-module", Scope: "aggregate", Bank: "ordinary", Endpoint: "F4",
		RouteSet: true, Destination: 0xF5, Source: 0xF4, Epoch: 7,
	}
}

func TestLINKSelectionsOrderedPerSource(t *testing.T) {
	id := linkIdentity(t)
	for _, order := range [][]int{{0, 1}, {1, 0}} {
		in := twoSources()
		in = []LINKSourceSelection{in[order[0]], in[order[1]]}
		got, err := NewLINKSelections(id, in)
		if err != nil {
			t.Fatal(err)
		}
		for i, e := range got.Entries {
			if e.Source != in[i].Source {
				t.Fatalf("entry %d source %d, want %d", i, e.Source, in[i].Source)
			}
		}
		want := map[uint8]string{1: "L1", 2: "L8"}
		for src, group := range want {
			e, ok := got.Lookup(src)
			if !ok || e.Selection.SelectionGroup() != group || e.Selection.SelectionSpecValue().Endpoint != map[uint8]string{1: "01", 2: "02"}[src] {
				t.Fatalf("source %d: %+v ok=%v", src, e, ok)
			}
		}
		if _, ok := got.Lookup(3); ok {
			t.Fatal("unselected source bound")
		}
	}
}

func TestLINKSelectionsKeepNewSelectionResult(t *testing.T) {
	id := linkIdentity(t)
	in := []LINKSourceSelection{moduleEntry(1, "01", "ZZZZ", "1234", "")}
	got, err := NewLINKSelections(id, in)
	if err != nil {
		t.Fatal(err)
	}
	want, err := canbusreg.NewSelection(in[0].spec(id))
	if err != nil || got.Entries[0].Selection != want || want.SelectionGroup() != "" {
		t.Fatalf("unknown identity must stay unresolved without error: %+v %v", got, err)
	}
	in[0].RouteSet = false
	_, err = NewLINKSelections(id, in)
	_, wantErr := canbusreg.NewSelection(in[0].spec(id))
	if err == nil || !errors.Is(err, errors.Unwrap(err)) || !strings.Contains(err.Error(), wantErr.Error()) {
		t.Fatalf("missing route: %v", err)
	}
}

func TestLINKSelectionsRejections(t *testing.T) {
	id := linkIdentity(t)
	for _, name := range []string{
		"endpoint differs from source",
		"lowercase endpoint",
		"FF endpoint",
		"synthetic endpoint",
		"group 8",
		"slot 256",
		"duplicate source other release",
		"choice conflicts",
		"pcs flavor differs",
		"direction differs",
		"scope differs",
		"bank differs",
		"destination differs",
		"epoch differs",
	} {
		entries := twoSources()
		want, ok := rejectedLINK(name, entries)
		if !ok {
			t.Fatalf("unknown rejection %s", name)
		}
		got, err := NewLINKSelections(id, entries)
		if err == nil || !strings.Contains(err.Error(), want) || len(got.Entries) != 0 {
			t.Errorf("%s: err=%v entries=%d, want error containing %q", name, err, len(got.Entries), want)
		}
	}
}

func rejectedLINK(name string, e []LINKSourceSelection) (string, bool) {
	switch name {
	case "endpoint differs from source":
		e[1].Endpoint = "01"
		return "must equal its own source", true
	case "lowercase endpoint":
		e[0] = moduleEntry(0x0A, "0a", "QAAA", "0005", "legacy19")
		return "uppercase hexadecimal", true
	case "FF endpoint":
		e[1] = moduleEntry(0xFF, "FF", "QAAa", "9011", "release11")
		return "other than FF", true
	case "synthetic endpoint":
		e[1].Endpoint = "synthetic"
		return "uppercase hexadecimal", true
	case "group 8":
		e[0].Group = "8"
		return "0 to 7", true
	case "slot 256":
		e[0].Slot = "256"
		return "0 to 255", true
	case "duplicate source other release":
		e[1] = moduleEntry(1, "01", "QAAA", "0006", "")
		return "duplicates", true
	case "choice conflicts":
		e[0].Choice = "release11"
		return "choice", true
	case "pcs flavor differs":
		e[1].PCSFlavor = "pcs-extended19"
		return "pcs_flavor", true
	case "direction differs":
		e[1].Direction = "bms-to-pcs"
		return "direction", true
	case "scope differs":
		e[1].Scope = "aggregate"
		return "scope", true
	case "bank differs":
		e[1].PCSFlavor, e[0].PCSFlavor = "pcs-parallel", "pcs-parallel"
		e[1].Bank = "parallel"
		return "bank", true
	case "destination differs":
		e[1].Destination = 0xF5
		return "destination", true
	case "epoch differs":
		e[1].Epoch = 8
		return "epoch", true
	default:
		return "", false
	}
}

func TestLINKSelectionsAcceptGroupSlotPerSource(t *testing.T) {
	id := linkIdentity(t)
	in := twoSources()
	in[0].Group, in[0].Slot = "0", "0"
	in[1].Group, in[1].Slot = "7", "255"
	got, err := NewLINKSelections(id, in)
	if err != nil {
		t.Fatal(err)
	}
	if s := got.Entries[1].Selection.SelectionSpecValue(); s.Group != "7" || s.Slot != "255" {
		t.Fatalf("%+v", s)
	}
	if s := got.Entries[0].Selection.SelectionSpecValue(); s.Group != "0" || s.Slot != "0" {
		t.Fatalf("%+v", s)
	}
}

func TestLINKCoordinatorRouteSeparateEntry(t *testing.T) {
	id := linkIdentity(t)
	got, err := NewLINKSelections(id, append(twoSources(), coordinatorEntry()))
	if err != nil {
		t.Fatal(err)
	}
	e, ok := got.Lookup(0xF4)
	if !ok || !e.Coordinator || e.Selection.SelectionGroup() != "" {
		t.Fatalf("%+v %v", e, ok)
	}
	if m, _ := got.Lookup(1); m.Coordinator || m.Selection.SelectionGroup() != "L1" {
		t.Fatalf("module changed: %+v", m)
	}
	mutations := map[string]func(*LINKSourceSelection){
		"destination": func(e *LINKSourceSelection) { e.Destination = 0xF4 },
		"scope":       func(e *LINKSourceSelection) { e.Scope = "local" },
		"group":       func(e *LINKSourceSelection) { e.Group = "1" },
		"slot":        func(e *LINKSourceSelection) { e.Slot = "1" },
		"epoch":       func(e *LINKSourceSelection) { e.Epoch = 9 },
		"source":      func(e *LINKSourceSelection) { e.Source, e.Endpoint = 0xF3, "F3" },
	}
	for name, mutate := range mutations {
		c := coordinatorEntry()
		mutate(&c)
		if _, err := NewLINKSelections(id, append(twoSources(), c)); err == nil {
			t.Errorf("%s: coordinator route accepted", name)
		}
	}
	if _, err := NewLINKSelections(id, append(twoSources(), coordinatorEntry(), moduleEntry(0xF4, "F4", "QAAA", "0005", "legacy19"))); err == nil || !strings.Contains(err.Error(), "duplicates") {
		t.Errorf("module and coordinator sharing F4: %v", err)
	}
	dup := coordinatorEntry()
	dup.Source = 1
	dup.Endpoint = "01"
	if _, err := NewLINKSelections(id, append(twoSources(), dup)); err == nil {
		t.Error("coordinator sharing a module source accepted")
	}
}

func pcsSelection() PCSSelection {
	return PCSSelection{
		Flavor: "pcs-standard", ProjectCode: "QAAA", Release: "0005", Direction: "bms-to-pcs",
		Scope: "local", Bank: "ordinary", Endpoint: "coordinator", Epoch: 4,
	}
}

func TestConfiguredChoicePreservesSelectionsWithoutARequiredChoice(t *testing.T) {
	id := linkIdentity(t)
	for _, tc := range []struct{ project, release, group string }{
		{"QAAA", "0002", "L0"},
		{"QAAB", "0006", "L7"},
	} {
		for _, choice := range []string{"legacy19", "release11"} {
			t.Run(tc.group+"/"+choice, func(t *testing.T) {
				pcs := pcsSelection()
				pcs.ProjectCode, pcs.Release, pcs.Choice = tc.project, tc.release, choice
				got, err := NewPCSSelection(id, pcs)
				if err != nil || got.SelectionGroup() != tc.group || got.SelectionSpecValue().Choice != choice {
					t.Errorf("PCS selection = %+v, err = %v, want group %s and choice %q", got, err, tc.group, choice)
				}

				link := moduleEntry(1, "01", tc.project, tc.release, choice)
				gotLINK, err := NewLINKSelections(id, []LINKSourceSelection{link})
				entry, ok := gotLINK.Lookup(link.Source)
				if err != nil || !ok || entry.Selection.SelectionGroup() != tc.group || entry.Selection.SelectionSpecValue().Choice != choice {
					t.Errorf("LINK selection = %+v, err = %v, want group %s and choice %q", gotLINK, err, tc.group, choice)
				}
			})
		}
	}
}

func TestPCSSelectionDocumentedValues(t *testing.T) {
	id := linkIdentity(t)
	for _, endpoint := range []string{"coordinator", "participant", "gateway"} {
		s := pcsSelection()
		s.Endpoint = endpoint
		got, err := NewPCSSelection(id, s)
		if err != nil || got.SelectionGroup() != "L1" {
			t.Fatalf("%s: %v %q", endpoint, err, got.SelectionGroup())
		}
	}
	for _, g := range []string{"", "0", "7"} {
		for _, sl := range []string{"", "0", "255"} {
			s := pcsSelection()
			s.Group, s.Slot = g, sl
			got, err := NewPCSSelection(id, s)
			if err != nil || got.SelectionSpecValue().Group != g || got.SelectionSpecValue().Slot != sl {
				t.Fatalf("group %q slot %q: %v", g, sl, err)
			}
		}
	}
	for _, flavor := range []string{"pcs-standard", "pcs-extended19", "pcs-parallel"} {
		s := pcsSelection()
		s.Flavor = flavor
		s.Bank = map[string]string{"pcs-parallel": "parallel"}[flavor]
		if s.Bank == "" {
			s.Bank = "ordinary"
		}
		if _, err := NewPCSSelection(id, s); err != nil {
			t.Fatalf("%s: %v", flavor, err)
		}
	}
}

func TestPCSSelectionInvalid(t *testing.T) {
	id := linkIdentity(t)
	cases := map[string]struct {
		mutate func(*PCSSelection)
		want   string
	}{
		"synthetic": {func(s *PCSSelection) { s.Endpoint = "synthetic" }, "coordinator, participant or gateway"},
		"group":     {func(s *PCSSelection) { s.Endpoint = "group" }, "coordinator, participant or gateway"},
		"slot":      {func(s *PCSSelection) { s.Endpoint = "slot" }, "coordinator, participant or gateway"},
		"FF":        {func(s *PCSSelection) { s.Endpoint = "FF" }, "coordinator, participant or gateway"},
		"group 8":   {func(s *PCSSelection) { s.Group = "8" }, "0 to 7"},
		"slot 256":  {func(s *PCSSelection) { s.Slot = "256" }, "0 to 255"},
		"bank pair": {func(s *PCSSelection) { s.Bank = "parallel" }, canbusreg.ErrSelectionBankPairing.Error()},
		"link":      {func(s *PCSSelection) { s.Flavor = "link" }, "LINK selection"},
	}
	for name, c := range cases {
		s := pcsSelection()
		c.mutate(&s)
		if _, err := NewPCSSelection(id, s); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	s := pcsSelection()
	s.Bank = "parallel"
	if _, err := NewPCSSelection(id, s); !errors.Is(err, canbusreg.ErrSelectionBankPairing) {
		t.Errorf("pairing error not preserved: %v", err)
	}
}

func TestPCSSelectionUnresolvedWithoutError(t *testing.T) {
	id := linkIdentity(t)
	for name, mutate := range map[string]func(*PCSSelection){
		"direction":     func(s *PCSSelection) { s.Direction = "module-to-coordinator" },
		"flavor":        func(s *PCSSelection) { s.Flavor = "pcs-other" },
		"unknown ident": func(s *PCSSelection) { s.ProjectCode, s.Release = "ZZZZ", "1234" },
		"incompatible":  func(s *PCSSelection) { s.Flavor, s.Bank = "pcs-parallel", "parallel" },
	} {
		s := pcsSelection()
		mutate(&s)
		got, err := NewPCSSelection(id, s)
		if err != nil || got.SelectionGroup() != "" {
			t.Errorf("%s: %v %q", name, err, got.SelectionGroup())
		}
	}
}

func TestLINKDirectionAndFlavorUnresolved(t *testing.T) {
	id := linkIdentity(t)
	for name, mutate := range map[string]func(*LINKSourceSelection){
		"direction": func(e *LINKSourceSelection) { e.Direction = "bms-to-pcs" },
		"flavor":    func(e *LINKSourceSelection) { e.PCSFlavor = "other" },
	} {
		e := moduleEntry(1, "01", "QAAA", "0005", "legacy19")
		mutate(&e)
		got, err := NewLINKSelections(id, []LINKSourceSelection{e})
		if err != nil || got.Entries[0].Selection.SelectionGroup() != "" {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestExplicitEnablementRequiresResolvedSelections(t *testing.T) {
	supportedPCS := pcsSelection()
	unsupportedPCS := supportedPCS
	unsupportedPCS.Release = "1234"
	supportedLINK := twoSources()
	mixedLINK := twoSources()
	mixedLINK[1].ProjectCode = "ZZZZ"

	for _, tc := range []struct {
		name    string
		options Options
		want    string
	}{
		{"resolved PCS", Options{Profile: ProfilePCS, PCS: &supportedPCS}, ""},
		{"unresolved PCS", Options{Profile: ProfilePCS, PCS: &unsupportedPCS}, "unsupported explicit native selection"},
		{"resolved LINK", Options{Profile: ProfileLINK, Sources: supportedLINK}, ""},
		{"unresolved LINK", Options{Profile: ProfileLINK, Sources: mixedLINK[1:]}, "context[0]: unsupported explicit native selection"},
		{"mixed LINK", Options{Profile: ProfileLINK, Sources: mixedLINK}, "context[1]: unsupported explicit native selection"},
		{"common profile", Options{Profile: ProfileCommon}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.options.Profile != ProfileCommon {
				tc.options.CacheAge = time.Second
			}
			body, err := marshalProject(tc.options)
			if err != nil {
				t.Fatal(err)
			}
			input := config("explicit-enablement", `{"interface":"can0"}`, string(body))
			parsed, err := ParseConfig(input.Transport, input.Options)
			if err != nil {
				t.Fatalf("ParseConfig: %v", err)
			}
			if err := parsed.RequireResolvedSelections(); (err == nil && tc.want != "") ||
				(err != nil && err.Error() != tc.want) {
				t.Fatalf("RequireResolvedSelections: got %v, want %q", err, tc.want)
			}

			recv := newFakeReceiver(t, "can0", 1)
			opens := 0
			factory, err := NewFactoryWithSource(func(string) (receiver.Receiver, error) {
				opens++
				return recv, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			plans, err := factory.Plan(input)
			if err != nil || len(plans) != 1 {
				t.Fatalf("Plan: %v, %v", plans, err)
			}
			built, err := factory.Construct(context.Background(), plans[0])
			if err != nil {
				t.Fatalf("Construct: %v", err)
			}
			if opens != 0 {
				t.Fatalf("opened %d receivers before Start", opens)
			}
			if err := built.Start(context.Background(), nil); err != nil {
				t.Fatalf("Start: %v", err)
			}
			if report := built.Stop(context.Background()); !report.Confirmed || report.Err != nil || opens != 1 {
				t.Fatalf("Stop: %+v, receiver opens = %d", report, opens)
			}
		})
	}
}

func TestStopBeforeStartDoesNotCacheTheClose(t *testing.T) {
	r := newFakeReceiver(t, "can0", 3)
	f := factoryWith(r, nil)
	plans, err := f.Plan(config("stop-before-start", `{"interface":"can0"}`, `{"profile":"growatt-bms-can-common"}`))
	if err != nil || len(plans) != 1 {
		t.Fatalf("plan: %v %v", plans, err)
	}
	built, err := f.Construct(context.Background(), plans[0])
	if err != nil {
		t.Fatal(err)
	}
	inst := built.(*instance)
	if rep := inst.Stop(context.Background()); !rep.Confirmed || rep.Err != nil || r.closes() != 0 {
		t.Fatalf("stop before start %+v closes %d", rep, r.closes())
	}
	if err := inst.Start(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if rep := inst.Stop(context.Background()); !rep.Confirmed || rep.Err != nil || r.closes() != 1 {
		t.Fatalf("stop after start %+v closes %d", rep, r.closes())
	}
}

func TestStopReturnsUnconfirmedWhileSubmitStaysBlocked(t *testing.T) {
	gate := &gatedWriter{entered: make(chan struct{}), release: make(chan struct{})}
	recv := newOwnedFrameReceiver(t)
	factory, err := NewFactoryWithSource(func(name string) (receiver.Receiver, error) {
		if name != "can0" {
			return nil, errors.New("no recorded frames")
		}
		return &blockingReceiver{Receiver: recv, gatedWriter: gate}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sel := standardPCS()
	body, err := marshalProject(Options{Profile: ProfilePCS, CacheAge: time.Second, PCS: &sel})
	if err != nil {
		t.Fatal(err)
	}
	plans, err := factory.Plan(config("pcs-stop-deadline", `{"interface":"can0"}`, string(body)))
	if err != nil || len(plans) != 1 {
		t.Fatalf("plan: %v %v", plans, err)
	}
	built, err := factory.Construct(context.Background(), plans[0])
	if err != nil {
		t.Fatal(err)
	}
	inst := built.(*instance)
	reg := &memRegistry{}
	pub := &recordingPublisher{}
	if err := inst.Start(context.Background(), nativeSession{feedSession: feedSession{pub: pub}, reg: reg}); err != nil {
		t.Fatal(err)
	}
	loopDone := inst.done
	defer func() {
		close(recv.records)
		select {
		case <-gate.release:
		default:
			close(gate.release)
		}
		inst.Stop(context.Background())
	}()
	go func() {
		_, _ = reg.call(pcs.Commands()[0].ID, []byte(`{"year":26,"month":11,"day":26,"hour":13,"minute":45,"second":30}`))
	}()
	select {
	case <-gate.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("submit did not start")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	first := make(chan semdriver.CloseReport, 1)
	go func() { first <- inst.Stop(ctx) }()
	var rep semdriver.CloseReport
	select {
	case rep = <-first:
	case <-time.After(2 * time.Second):
		close(gate.release)
		t.Fatal("stop did not return while submit stayed blocked")
	}
	if rep.Confirmed || !errors.Is(rep.Err, context.DeadlineExceeded) {
		t.Fatalf("report %+v", rep)
	}
	if len(pub.snapshot()) != 0 {
		t.Fatal("published before the owned frame")
	}
	// The first receive returns this frame even though Stop already cancelled
	// the receive context, so an unfenced instance would still publish it.
	recv.push(1, 0x313, false, 0x14, 0xBE, 0xFF, 0xF6, 0xFF, 0xF6, 0x55, 0x63)
	select {
	case <-loopDone:
	case <-time.After(2 * time.Second):
		if n := len(pub.snapshot()); n != 0 {
			t.Fatalf("owned soc frame published %d batches after stop", n)
		}
		t.Fatal("receive context stayed live after the unconfirmed stop")
	}
	if n := len(pub.snapshot()); n != 0 {
		t.Fatalf("owned soc frame published %d batches after stop", n)
	}
	// The continuation closes the receiver while Submit is still blocked.
	deadline := time.Now().Add(2 * time.Second)
	var closed, closedBusy bool
	for !closed {
		if time.Now().After(deadline) {
			t.Fatal("receiver stayed open after the Stop deadline")
		}
		time.Sleep(time.Millisecond)
		gate.mu.Lock()
		closed, closedBusy = gate.closed, gate.closedBusy
		gate.mu.Unlock()
	}
	if !closedBusy {
		t.Fatal("receiver did not close during Submit after the deadline")
	}
	close(gate.release)
	rep = inst.Stop(context.Background())
	if !rep.Confirmed || rep.Err != nil {
		t.Fatalf("stop after submit %+v", rep)
	}
}

// ownedFrameReceiver delivers one frame even after cancellation and Close.
// The following Receive reports the context.
type ownedFrameReceiver struct {
	*fakeReceiver
	took bool
}

func newOwnedFrameReceiver(t *testing.T) *ownedFrameReceiver {
	t.Helper()
	return &ownedFrameReceiver{fakeReceiver: newFakeReceiver(t, "can0", 1)}
}

func (r *ownedFrameReceiver) Receive(ctx context.Context) (receiver.Record, error) {
	if !r.took {
		r.took = true
		rec, ok := <-r.records
		if !ok {
			return receiver.Record{}, errors.New("closed")
		}
		return rec, nil
	}
	<-ctx.Done()
	return receiver.Record{}, ctx.Err()
}

// heldReceiver keeps Receive blocked after Close until release is closed, so
// Stop can time out between the receiver close and the receive loop exit.
type heldReceiver struct {
	*fakeReceiver
	entered chan struct{}
	release chan struct{}
}

func (r *heldReceiver) Receive(context.Context) (receiver.Record, error) {
	close(r.entered)
	<-r.release
	return receiver.Record{}, errors.New("released")
}

func TestLaterStopConfirmsAfterReceiveLoopOutlastsDeadline(t *testing.T) {
	release := make(chan struct{})
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	r := &heldReceiver{fakeReceiver: newFakeReceiver(t, "can0", 3), entered: make(chan struct{}), release: release}
	f := NewFactory()
	f.open = func(string) (receiver.Receiver, error) { return r, nil }
	plans, err := f.Plan(config("stop-loop-deadline", `{"interface":"can0"}`, `{"profile":"growatt-bms-can-common"}`))
	if err != nil || len(plans) != 1 {
		t.Fatalf("plan: %v %v", plans, err)
	}
	built, err := f.Construct(context.Background(), plans[0])
	if err != nil {
		t.Fatal(err)
	}
	inst := built.(*instance)
	defer func() {
		letGo()
		inst.Stop(context.Background())
	}()
	if err := inst.Start(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-r.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("receive loop did not start")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	rep := inst.Stop(ctx)
	if rep.Confirmed || !errors.Is(rep.Err, context.DeadlineExceeded) || r.closes() != 1 {
		t.Fatalf("first stop %+v closes %d", rep, r.closes())
	}
	letGo()
	rep = inst.Stop(context.Background())
	if !rep.Confirmed || rep.Err != nil || r.closes() != 1 {
		t.Fatalf("later stop %+v closes %d", rep, r.closes())
	}
}

func TestConfiguredPCSChoiceConflictsRefuseTheRegisteredClock(t *testing.T) {
	for _, tc := range []struct {
		project, release, choice string
		extended, conflict       bool
	}{
		{"QAAA", "0006", "release11", true, true},
		{"QAAA", "0006", "legacy19", true, false},
		{"QAAa", "0006", "release11", true, false},
		{"QAAA", "0006", "release11", false, true},
		{"QAAA", "0011", "legacy19", false, true},
		{"QAAA", "0011", "release11", false, false},
	} {
		sel := standardPCS()
		sel.ProjectCode, sel.Release, sel.Choice = tc.project, tc.release, tc.choice
		method := pcs.Commands()[0].ID
		arg := `{"year":26,"month":11,"day":26,"hour":13,"minute":45,"second":30}`
		if tc.extended {
			sel.Flavor, sel.RouteSet, sel.Destination, sel.Source = "pcs-extended19", true, 0xF2, 2
			method = pcs.ExtendedCommands()[0].ID
			arg = `{"contract":"legacy-extended-19","year":26,"month":11,"day":26,"hour":13,"minute":45,"second":30}`
		}
		t.Run(tc.project+"/"+tc.release+"/"+tc.choice+"/"+sel.Flavor, func(t *testing.T) {
			rec := &recordingSource{Receiver: newFakeReceiver(t, "can0", 1)}
			factory := NewFactory()
			factory.open = func(string) (receiver.Receiver, error) { return rec, nil }
			body, err := marshalProject(Options{Profile: ProfilePCS, CacheAge: time.Second, PCS: &sel})
			if err != nil {
				t.Fatal(err)
			}
			plans, err := factory.Plan(config("pcs-clock-choice", `{"interface":"can0"}`, string(body)))
			if err == nil && len(plans) == 1 {
				var built semdriver.Instance
				built, err = factory.Construct(context.Background(), plans[0])
				if err == nil {
					reg := &memRegistry{}
					if err := built.Start(context.Background(), nativeSession{reg: reg}); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { built.Stop(context.Background()) })
					_, _ = reg.call(method, []byte(arg))
				}
			}
			if tc.conflict {
				if err == nil || !strings.Contains(err.Error(), "choice") || len(rec.sent()) != 0 {
					t.Fatalf("conflicting choice: err=%v, sent=%v", err, rec.sent())
				}
			} else {
				want := 1
				if tc.project == "QAAa" {
					want = 0
				}
				if err != nil || len(plans) != 1 || len(rec.sent()) != want {
					t.Fatalf("compatible or unresolved choice: plans=%v, err=%v, sent=%v", plans, err, rec.sent())
				}
			}
		})
	}
}
