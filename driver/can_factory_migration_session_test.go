package driver

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus"
	"github.com/Project-Helianthus/helianthus-canbus/receiver"
	"github.com/Project-Helianthus/helianthus-canbusreg"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/replay"
	semhost "github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/tree"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

const sessionFixtures = "testdata/gateway-can/session"
const sessionClockMethod = "growatt.bms.pcs.command.190B"

type sessionInstance struct {
	Name     string                 `json:"name"`
	Instance semhost.InstanceConfig `json:"instance"`
}

type sessionFrame struct {
	Interface string `json:"interface"`
	Index     int    `json:"index"`
	Sequence  uint64 `json:"sequence"`
	Offset    int64  `json:"monotonic_ns"`
	ID        uint32 `json:"identifier"`
	Extended  bool   `json:"extended"`
	DLC       uint8  `json:"dlc"`
	RawDLC    uint8  `json:"raw_dlc"`
	Data      string `json:"data"`
}

type sessionObservation struct {
	Acquisitions []sessionFrame             `json:"acquisitions"`
	Sends        []sessionFrame             `json:"sends"`
	Publications map[string]json.RawMessage `json:"publications"`
	Withdrawals  map[string]json.RawMessage `json:"withdrawals"`
	Outcomes     map[string]json.RawMessage `json:"outcomes"`
	Public       map[string]json.RawMessage `json:"public_outputs"`
}

type sessionCase struct {
	row, name      string
	approvedDeltas []string
}

// Entries may carry exact, independently approved deltas for both lifecycles.
var sessionCases = []sessionCase{
	{row: "CC03", name: "link-two-sources"},
	{row: "CC05", name: "pcs-extended"},
	{row: "CC05", name: "gree-candidate"},
}

func TestGatewayCANWholeSessionReplay(t *testing.T) {
	donor := os.Getenv("CAN_DONOR")
	if donor == "" {
		t.Skip("CAN_DONOR is required for the gateway CAN whole-session comparison")
	}
	instances := sessionOperand(t, "CAN_HOST_INSTANCES")
	results := sessionOperand(t, "CAN_RESULTS")
	donorSHA := migrationRowRevision(t, donor)
	destSHA := sessionHead(t, false)
	fixtures, err := filepath.Abs(sessionFixtures)
	if err != nil {
		t.Fatal(err)
	}
	oldTree := exportMigrationDonor(t, donor, donorSHA)
	installSessionProbes(t, oldTree, fixtures)
	configs := sessionInstances(t, instances)
	destinationSessions(t, oldTree, instances, fixtures, results, configs, donorSHA, destSHA)
}

func destinationSessions(t *testing.T, oldTree, instances, fixtures, results string, configs map[string]semhost.InstanceConfig, donorSHA, destSHA string) {
	t.Helper()
	receipts := make(map[string]migrationRowReceipt)
	for _, c := range sessionCases {
		t.Run(c.name, func(t *testing.T) {
			oldStatus, old := runSessionDonor(t, oldTree, instances, fixtures, c)
			if oldStatus != 0 {
				t.Fatalf("donor status %d: %s", oldStatus, old)
			}
			current := replaySessionTwice(t, c, configs[c.name])
			receipt := compareSession(t, c, old, current, donorSHA, destSHA)
			receipts[c.row+".whole-session."+c.name+".json"] = receipt
		})
	}
	if t.Failed() {
		return
	}
	if destSHA != sessionHead(t, true) {
		t.Fatal("destination HEAD changed during replay")
	}
	if err := os.MkdirAll(results, 0755); err != nil {
		t.Fatal(err)
	}
	for name, receipt := range receipts {
		if err := os.WriteFile(filepath.Join(results, name), append(migrationRowJSON(t, receipt), '\n'), 0644); err != nil {
			t.Fatal(err)
		}
	}
}

func sessionOperand(t *testing.T, name string) string {
	t.Helper()
	if os.Getenv(name) == "" {
		t.Fatalf("%s is required for the gateway CAN whole-session comparison", name)
	}
	path, err := filepath.Abs(os.Getenv(name))
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func sessionHead(t *testing.T, requireClean bool) string {
	t.Helper()
	git := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = ".."
		cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	if requireClean && git("status", "--porcelain", "--untracked-files=normal", "--", ".",
		":(exclude).tmp", ":(exclude).REPORT-251.md", ":(exclude).pr-body-251.md") != "" {
		t.Fatal("whole-session receipts require a clean destination source tree")
	}
	return git("rev-parse", "--verify", "HEAD")
}

func sessionRead(t *testing.T, path string) []byte {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return content
}

func sessionDecode(t *testing.T, raw []byte, value any) {
	t.Helper()
	if err := json.Unmarshal(raw, value); err != nil {
		t.Fatal(err)
	}
}

func sessionInstances(t *testing.T, path string) map[string]semhost.InstanceConfig {
	t.Helper()
	var configs []sessionInstance
	sessionDecode(t, sessionRead(t, path), &configs)
	out := make(map[string]semhost.InstanceConfig)
	for _, c := range configs {
		if _, exists := out[c.Name]; exists {
			t.Fatalf("duplicate instance operand %q", c.Name)
		}
		out[c.Name] = c.Instance
	}
	for _, name := range []string{"link-two-sources", "pcs-extended"} {
		if c := out[name]; c.Kind != Kind || !c.Enabled || c.Instance == "" {
			t.Fatalf("missing enabled CAN instance operand %q", name)
		}
	}
	return out
}

func replaySessionTwice(t *testing.T, c sessionCase, config semhost.InstanceConfig) [2]sessionObservation {
	t.Helper()
	var runs [2]sessionObservation
	for i := range runs {
		runs[i] = replayProjectSession(t, c.name, config, time.Unix(int64(100+i), 0))
	}
	if !reflect.DeepEqual(runs[0], runs[1]) {
		t.Fatalf("destination lifecycles differ in %v", sessionDifferences(t, runs[0], runs[1]))
	}
	return runs
}

func newSessionObservation() sessionObservation {
	return sessionObservation{
		Acquisitions: []sessionFrame{}, Sends: []sessionFrame{},
		Publications: map[string]json.RawMessage{}, Withdrawals: map[string]json.RawMessage{},
		Outcomes: map[string]json.RawMessage{}, Public: map[string]json.RawMessage{},
	}
}

func projectSessionScript(t *testing.T, name string) replay.Script {
	t.Helper()
	catalog, err := replay.Parse(sessionRead(t, filepath.Join(sessionFixtures, "frames.json")))
	if err != nil {
		t.Fatal(err)
	}
	for _, script := range catalog.Scripts {
		if script.Name == name {
			return script
		}
	}
	t.Fatalf("missing script %q", name)
	return replay.Script{}
}

type sessionSource struct {
	*replay.Source
	*replay.Bus
	records []receiver.Record
	count   int
	done    chan struct{}
}

func (s *sessionSource) Receive(ctx context.Context) (receiver.Record, error) {
	// The instance has processed and published the preceding frame before it
	// calls Receive again. This barrier also covers frames that bind nothing.
	if len(s.records) == s.count {
		close(s.done)
		s.count = -1
	}
	r, err := s.Source.Receive(ctx)
	if err == nil {
		s.records = append(s.records, r)
	}
	return r, err
}

func openProjectSession(t *testing.T, config semhost.InstanceConfig, script replay.Script, at time.Time) (*semhost.Site, *hostFactory, *sessionSource) {
	t.Helper()
	source, err := replay.Open(script)
	if err != nil {
		t.Fatal(err)
	}
	bus, err := replay.NewBus(func() time.Duration { return 10 * time.Millisecond })
	if err != nil {
		t.Fatal(err)
	}
	recv := &sessionSource{Source: source, Bus: bus, count: len(script.Frames), done: make(chan struct{})}
	factory, err := NewFactoryWithSource(func(name string) (receiver.Receiver, error) {
		if name != script.Interface {
			return nil, fmt.Errorf("unexpected interface %q", name)
		}
		return recv, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	tracked := &hostFactory{Factory: factory, built: map[string]*instance{}}
	calendar := "UTC"
	ctx := context.Background()
	site, err := semhost.Open(ctx, semhost.Config{
		InstallationKey: "installation.synthetic", BridgeID: "bridge.synthetic",
		StateDir: t.TempDir(), Clock: steadyClock{at: at}, Calendar: &calendar,
		Instances: []semhost.InstanceConfig{config},
	}, tracked)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := site.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	if err := site.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := site.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-recv.done:
	case <-time.After(time.Second):
		t.Fatal("session did not consume every frame")
	}
	return site, tracked, recv
}

func replayProjectSession(t *testing.T, name string, config semhost.InstanceConfig, at time.Time) sessionObservation {
	t.Helper()
	out := newSessionObservation()
	var script replay.Script
	if name == "gree-candidate" {
		var stimuli migrationStimuli
		sessionDecode(t, sessionRead(t, "testdata/gateway-can/row/stimuli.json"), &stimuli)
		e := migrationEvidence(t, stimuli.Gree)
		options := greeUnitsJSON(t, GreeUnits{{Anchor: "sim-equipment", Unit: 8}})
		config = hostInstance("migration-gree", e.Interface.Name(), options)
		script = replay.Script{Name: name, Interface: e.Interface.Name(), Index: e.Interface.Index(),
			Frames: []replay.Frame{{ID: e.Frame.ID().Value(), Extended: e.Frame.ID().Extended(),
				Data: e.Frame.Data(), Monotonic: e.Monotonic}},
		}
	} else {
		script = projectSessionScript(t, name)
	}
	site, tracked, recv := openProjectSession(t, config, script, at)
	inst := tracked.take(string(config.Instance))
	var candidate canbusreg.GreeVRFCandidateProjection
	for _, record := range recv.records {
		frame, err := canbus.DecodeSocketCANRecord(record.Raw)
		if err != nil {
			t.Fatal(err)
		}
		out.Acquisitions = append(out.Acquisitions, captureSessionFrame(record.Interface, frame, record.Sequence, record.Monotonic))
		if name == "gree-candidate" {
			e := canbusreg.Evidence{Interface: record.Interface, Sequence: record.Sequence, Monotonic: record.Monotonic, Frame: frame}
			p, ok := canbusreg.GreeVRFCandidate().Classify(e).Projection.(canbusreg.GreeVRFCandidateProjection)
			if !ok {
				t.Fatal("candidate frame was refused")
			}
			// The candidate classifier and the register-image receiver are distinct.
			// Feed the classified cells into the live instance's registered namespace.
			if err := inst.noteOpaqueCells(opaqueNote{Unit: p.Unit7, Received: e.Monotonic, Cells: p.Updates}); err != nil {
				t.Fatal(err)
			}
			candidate = p
		}
	}
	native := captureSessionNative(t, site, bookFor(inst))
	if len(recv.Frames()) != 0 {
		t.Fatal("receive sent an unsolicited frame")
	}
	switch name {
	case "gree-candidate":
		captureSessionGree(t, native, candidate, &out)
	case "link-two-sources":
		out.Outcomes["admission"] = migrationRowJSON(t, "accepted")
		checkSessionLINK(t, native, &out)
	default:
		checkSessionReading(t, native, &out, packVoltageRow, "466")
		checkSessionReading(t, native, &out, "growatt.bms.pcs.extended19.1907.current_fault_bit_0", "1")
		submitSessionClock(t, site, native, recv)
		out.Outcomes["clock"] = migrationRowJSON(t, "accepted")
		for i, sent := range recv.Frames() {
			out.Sends = append(out.Sends, captureSessionFrame(recv.Identity(), sent.Frame, uint64(i+1), sent.Monotonic))
		}
	}
	if name != "gree-candidate" {
		out.Outcomes["receive"] = migrationRowJSON(t, "accepted")
		out.Public["raw.documents"] = native.read(t, "raw.documents").Encoded
	}
	out.Publications = sessionGraph(t, site, false)
	if err := site.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	raw := native.read(t, "raw.documents")
	if raw.Status != tree.StatusUnavailable {
		t.Fatalf("namespace after close: %s", raw.Status)
	}
	out.Withdrawals["native"] = migrationRowJSON(t, raw.Status)
	out.Withdrawals["semantic"] = migrationRowJSON(t, sessionGraph(t, site, true))
	for name := range out.Public {
		if name != "raw.documents" && name != "snapshot" {
			value := native.read(t, name)
			out.Withdrawals[name] = migrationRowJSON(t, value.Status == tree.StatusUnavailable && value.Encoded == nil)
		}
	}
	return out
}

func captureSessionFrame(iface canbus.InterfaceIdentity, frame canbus.Frame, sequence uint64, mono time.Duration) sessionFrame {
	return sessionFrame{
		Interface: iface.Name(), Index: iface.Index(), Sequence: sequence, Offset: mono.Nanoseconds(),
		ID: frame.ID().Value(), Extended: frame.ID().Extended(), DLC: frame.DLC(), RawDLC: frame.RawDLC(),
		Data: hex.EncodeToString(frame.Data()),
	}
}

func checkSessionLINK(t *testing.T, native sessionNative, out *sessionObservation) {
	t.Helper()
	const base = "growatt.bms.link."
	want := map[string]string{
		"checkpoint_0.01": "4660", "checkpoint_1.01": "22136", "checkpoint_2.01": "39612",
		"remaining_capacity.01": "258", "full_capacity.02": "4660", "fine_cycles.02": "22136",
		"algorithm_state.02": "188", "residual_budget.02": "154", "remaining_capacity.02": "258",
	}
	for name, value := range want {
		checkSessionReading(t, native, out, base+name, value)
	}
	for _, name := range []string{"full_capacity.01", "checkpoint_0.02", "remaining_capacity.03"} {
		if _, found := native.members[base+name]; found {
			t.Fatalf("unexpected LINK binding %s", name)
		}
	}
	if _, found := native.members[sessionClockMethod]; found {
		t.Fatal("LINK exposes the extended PCS clock method")
	}
}

func checkSessionReading(t *testing.T, native sessionNative, out *sessionObservation, name, want string) {
	t.Helper()
	raw := native.read(t, name).Encoded
	var reading readingBody
	sessionDecode(t, raw, &reading)
	if reading.Value == nil || migrationRat(t, *reading.Value) != want {
		t.Fatalf("%s = %s, want %s", name, raw, want)
	}
	out.Public[name] = raw
}

type sessionNative struct {
	cut     *tree.TreeCut
	members map[string]tree.Ref
}

func captureSessionNative(t *testing.T, site *semhost.Site, book *nsBook) sessionNative {
	t.Helper()
	ctx := context.Background()
	cut, err := site.Tree().Capture(ctx, tree.CutOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cut.Close(); err != nil {
			t.Error(err)
		}
	})
	out := sessionNative{cut: cut, members: make(map[string]tree.Ref)}
	for _, node := range []tree.NodeRef{book.transport, book.device} {
		page := tree.Page{Size: 64}
		for {
			entries, err := cut.List(ctx, node, page)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries.Entries {
				out.members[entry.Local] = entry.Ref
			}
			if entries.Next == "" {
				break
			}
			page.Token = entries.Next
		}
	}
	return out
}

func (n sessionNative) read(t *testing.T, name string) tree.Value {
	t.Helper()
	ref, exists := n.members[name]
	if !exists {
		t.Fatalf("missing native member %s", name)
	}
	value, err := n.cut.Read(context.Background(), ref, tree.ReadOptions{})
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return value
}

func sessionGraph(t *testing.T, site *semhost.Site, withdrawn bool) map[string]json.RawMessage {
	t.Helper()
	ctx := context.Background()
	cut, err := site.Tree().SemanticInput(semdriver.Filter{}).Capture(ctx, semdriver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	records := make(map[string]json.RawMessage)
	facts := 0
	for _, snap := range cut.Snapshots {
		facts += len(snap.Facts)
		records[string(snap.AssetID)] = migrationRowJSON(t, sessionGraphOf(t, snap))
	}
	if withdrawn && facts != 0 {
		t.Fatalf("%d live fact envelopes remain after withdrawal", facts)
	}
	return records
}

func sessionGraphOf(t *testing.T, snap semreg.Snapshot) map[string][]string {
	t.Helper()
	records := map[string][]string{"resources": {}, "relations": {}, "links": {}, "facts": {}, "fences": {}}
	for _, resource := range snap.Resources {
		records["resources"] = append(records["resources"], string(migrationRowJSON(t, resource)))
	}
	for _, relation := range snap.Relations {
		records["relations"] = append(records["relations"], string(migrationRowJSON(t, relation)))
	}
	for _, link := range snap.IdentityLinks {
		link.Revision = ""
		link.BindingID = semreg.NativeBindingID(sessionBinding(snap, link.BindingID))
		records["links"] = append(records["links"], string(migrationRowJSON(t, link)))
	}
	for _, env := range snap.Facts {
		for _, c := range env.Candidates {
			binding := ""
			if c.BindingID != nil {
				binding = sessionBinding(snap, *c.BindingID)
			}
			record := []any{c.Key, c.Value, c.Quality, binding, c.Evidence}
			records["facts"] = append(records["facts"], string(migrationRowJSON(t, record)))
		}
	}
	for _, fence := range snap.Fences {
		records["fences"] = append(records["fences"], string(migrationRowJSON(t, fence)))
	}
	for _, values := range records {
		slices.Sort(values)
	}
	return records
}

func TestCANSessionFactoryReplaysBothLifecycles(t *testing.T) {
	configs := sessionInstances(t, filepath.Join(sessionFixtures, "instances.json"))
	for _, c := range sessionCases {
		t.Run(c.name, func(t *testing.T) {
			for _, run := range replaySessionTwice(t, c, configs[c.name]) {
				if c.name != "gree-candidate" {
					count := len(projectSessionScript(t, c.name).Frames)
					if len(run.Acquisitions) != count {
						t.Fatalf("acquisitions %v, sends %v", run.Acquisitions, run.Sends)
					}
				}
				switch c.name {
				case "link-two-sources":
					if len(run.Sends) != 0 {
						t.Errorf("LINK sent unsolicited frames: %v", run.Sends)
					}
				case "pcs-extended":
					want := sessionFrame{Interface: "synthetic-ext", Index: 8, Sequence: 1, Offset: 10000000,
						ID: 0x190bdff2, Extended: true, DLC: 8, RawDLC: 8, Data: "1a0b1a0d2d1e0000"}
					if !slices.Equal(run.Sends, []sessionFrame{want}) {
						t.Errorf("clock sends = %+v, want %+v", run.Sends, want)
					}
				case "gree-candidate":
					for member, want := range map[string]string{"cell.unknown.08.13": "164", "cell.unknown.08.14": "165"} {
						var body cellBody
						if raw := run.Public[member]; raw != nil {
							sessionDecode(t, raw, &body)
						}
						if body.Value != want || body.Validity != "good" || body.ReceivedAt != "1000000000" || string(run.Withdrawals[member]) != "true" {
							t.Errorf("%s public reading = %+v, withdrawn = %s", member, body, run.Withdrawals[member])
						}
					}
					if len(run.Acquisitions) != 1 || len(run.Sends) != 0 || run.Public["snapshot"] == nil {
						t.Errorf("unexpected Gree session: %+v", run)
					}
				}
			}
		})
	}
}

func TestCANSessionFactoryRepairs(t *testing.T) {
	configs := sessionInstances(t, filepath.Join(sessionFixtures, "instances.json"))
	at := time.Unix(100, 0)
	link := configs["link-two-sources"]
	site, tracked, _ := openProjectSession(t, link, projectSessionScript(t, "link-two-sources"), at)
	out := newSessionObservation()
	checkSessionLINK(t, captureSessionNative(t, site, bookFor(tracked.take(string(link.Instance)))), &out)

	pcs := configs["pcs-extended"]
	site, tracked, recv := openProjectSession(t, pcs, projectSessionScript(t, "pcs-extended"), at)
	native := captureSessionNative(t, site, bookFor(tracked.take(string(pcs.Instance))))
	submitSessionClock(t, site, native, recv)
}

func submitSessionClock(t *testing.T, site *semhost.Site, native sessionNative, recv *sessionSource) {
	t.Helper()
	ctx := context.Background()
	call, err := site.Tree().Prepare(ctx, native.cut.ID(), native.members[sessionClockMethod], tree.Input{
		Encoded: sessionRead(t, filepath.Join(sessionFixtures, "command.json")),
	})
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := site.Tree().Call(ctx, call, tree.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := site.WaitOutcome(ctx, receipt.ID)
	if err != nil || outcome.Error != "" {
		t.Fatalf("clock: %v, %s", err, outcome.Error)
	}
	sent := recv.Frames()
	if len(sent) != 1 {
		t.Fatalf("clock sent %d frames, want 1", len(sent))
	}
	assertFrame(t, sent[0].Frame, true, 0x190bdff2, "1a0b1a0d2d1e0000")
}

func TestCANSessionRefusesInconsistentLINKSelection(t *testing.T) {
	config := sessionInstances(t, filepath.Join(sessionFixtures, "instances.json"))["link-two-sources"]
	for _, c := range []struct {
		name, member string
		change       func(*LINKSourceSelection)
	}{
		{"wrong-endpoint", "endpoint", func(s *LINKSourceSelection) { s.Endpoint = "01" }},
		{"unspecified-route", "explicit LINK route", func(s *LINKSourceSelection) { s.RouteSet = false }},
		{"different-epoch", "epoch", func(s *LINKSourceSelection) { s.Epoch++ }},
	} {
		var options map[string]json.RawMessage
		sessionDecode(t, config.Options, &options)
		var selections []LINKSourceSelection
		sessionDecode(t, options["sources"], &selections)
		c.change(&selections[1])
		options["sources"] = migrationRowJSON(t, selections)
		factory, err := NewFactoryWithSource(func(string) (receiver.Receiver, error) {
			t.Fatal("opened a source before admission")
			return nil, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		plans, err := factory.Plan(semdriver.Config{Instance: string(config.Instance), Enabled: true, Transport: config.Transport, Options: migrationRowJSON(t, options)})
		if err == nil || !strings.Contains(err.Error(), c.member) || len(plans) != 0 {
			t.Errorf("%s: plans %v, error %v; want rejection naming %q", c.name, plans, err, c.member)
		}
	}
}

func captureSessionGree(t *testing.T, native sessionNative, p canbusreg.GreeVRFCandidateProjection, out *sessionObservation) {
	t.Helper()
	cells := make(map[string]string, len(p.Updates))
	for _, update := range p.Updates {
		cell := fmt.Sprintf("%02x", update.Cell)
		member := fmt.Sprintf("cell.unknown.%02x.%s", p.Unit7, cell)
		raw := native.read(t, member).Encoded
		var body cellBody
		sessionDecode(t, raw, &body)
		if body.Cell != cell || body.Validity != "good" {
			t.Fatalf("invalid opaque cell %+v", body)
		}
		cells[body.Cell] = body.Value
		out.Public[member] = raw
	}
	out.Public["snapshot"] = migrationRowJSON(t, map[string]any{"cells": cells, "identifier": p.Evidence.Frame.ID().Value(),
		"data": hex.EncodeToString(p.Evidence.Frame.Data()), "class": p.Class8, "opaque": p.Opaque7, "unit": p.Unit7, "opcode": p.Opcode7})
	out.Outcomes["candidate"] = migrationRowJSON(t, "admitted")
}

func installSessionProbes(t *testing.T, donor, fixtures string) {
	t.Helper()
	paths := map[string]string{
		"cmd/gateway/migration_whole_session_test.go": filepath.Join(fixtures, "gateway_test.go.txt"),
		"mcp/migration_candidate_session_test.go":     "testdata/gateway-can/row/candidate_test.go.txt",
	}
	for target, input := range paths {
		if err := os.WriteFile(filepath.Join(donor, target), sessionRead(t, input), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGatewayCANRepairBefore(t *testing.T) {
	donor := os.Getenv("CAN_DONOR")
	if donor == "" {
		t.Skip("CAN_DONOR is required for the gateway CAN repair prerequisites")
	}
	instances := sessionOperand(t, "CAN_HOST_INSTANCES")
	fixtures, err := filepath.Abs(sessionFixtures)
	if err != nil {
		t.Fatal(err)
	}
	oldTree := exportMigrationDonor(t, donor, migrationRowRevision(t, donor))
	installSessionProbes(t, oldTree, fixtures)
	cmd := sessionDonorCommand(t, oldTree, instances, fixtures, "", "./cmd/gateway", "^TestCANWholeSessionDonor(Repairs|LINKOperands)$")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("donor repairs: %v\n%s", err, output)
	} else {
		t.Logf("%s", output)
	}
}

func sessionDonorCommand(t *testing.T, donor, instances, fixtures, name, pkg, selector string) *exec.Cmd {
	t.Helper()
	rowStimuli, err := filepath.Abs("testdata/gateway-can/row/stimuli.json")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "test", "-timeout=2m", "-count=1", "-v", "-run", selector, pkg)
	cmd.Dir = donor
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off", "GOSUMDB=off", "CGO_ENABLED=0",
		"CAN_ROW_STIMULUS="+rowStimuli, "CAN_HOST_INSTANCES="+instances, "CAN_SESSION_FIXTURES="+fixtures, "CAN_SESSION_CASE="+name)
	return cmd
}

func runSessionDonor(t *testing.T, donor, instances, fixtures string, c sessionCase) (int, json.RawMessage) {
	t.Helper()
	pkg, selector := "./cmd/gateway", "^TestCANWholeSessionOldPath$"
	if c.name == "gree-candidate" {
		pkg, selector = "./mcp", "^TestMigrationGreeCandidate$"
	}
	cmd := sessionDonorCommand(t, donor, instances, fixtures, c.name, pkg, selector)
	status, result := runSessionProbe(t, cmd)
	if status != 0 || c.name != "gree-candidate" {
		return status, result
	}
	var runs [2]sessionObservation
	runs[0] = donorCandidateSession(t, result)
	second := exec.Command(cmd.Path, cmd.Args[1:]...)
	second.Dir, second.Env = cmd.Dir, cmd.Env
	status, result = runSessionProbe(t, second)
	if status != 0 {
		return status, result
	}
	runs[1] = donorCandidateSession(t, result)
	return 0, migrationRowJSON(t, runs)
}

func runSessionProbe(t *testing.T, cmd *exec.Cmd) (int, json.RawMessage) {
	t.Helper()
	output, err := cmd.CombinedOutput()
	if err != nil {
		var status *exec.ExitError
		if !errors.As(err, &status) || status.ExitCode() < 0 {
			t.Fatal(err)
		}
		return status.ExitCode(), migrationRowJSON(t, string(output))
	}
	return 0, sessionLine(t, output)
}

func donorCandidateSession(t *testing.T, line json.RawMessage) sessionObservation {
	t.Helper()
	var snapshot struct {
		Identifier uint32
		Data       string
	}
	sessionDecode(t, line, &snapshot)
	e := migrationEvidence(t, migrationFrame{fmt.Sprint(snapshot.Identifier), snapshot.Data})
	result := newSessionObservation()
	result.Acquisitions = append(result.Acquisitions, captureSessionFrame(e.Interface, e.Frame, e.Sequence, e.Monotonic))
	result.Public["snapshot"] = line
	result.Outcomes["candidate"] = migrationRowJSON(t, "admitted")
	return result
}

func sessionLine(t *testing.T, output []byte) json.RawMessage {
	t.Helper()
	var result json.RawMessage
	for _, line := range bytes.Split(output, []byte{'\n'}) {
		if raw, found := bytes.CutPrefix(line, []byte("migration-result=")); found {
			if result != nil || !json.Valid(raw) {
				t.Fatal("invalid or repeated session result")
			}
			result = raw
		}
	}
	if result == nil {
		t.Fatalf("donor returned no session result:\n%s", output)
	}
	return result
}

func compareSession(t *testing.T, c sessionCase, old json.RawMessage, current [2]sessionObservation, donorSHA, destSHA string) migrationRowReceipt {
	t.Helper()
	var oldRuns [2]sessionObservation
	sessionDecode(t, old, &oldRuns)
	if differences := sessionDifferences(t, oldRuns[0], oldRuns[1]); len(differences) != 0 {
		t.Errorf("%s donor lifecycles differ:\n%s", c.name, strings.Join(differences, "\n"))
	}
	recorded := []string{}
	for i, replay := range current {
		differences := sessionDifferences(t, oldRuns[i], replay)
		if c.name != "gree-candidate" {
			for _, difference := range selectedSessionDifferences(t, c, oldRuns[i], replay) {
				differences = append(differences, "selected/"+difference)
			}
		}
		slices.Sort(differences)
		if !sessionDeltasMatch(c.approvedDeltas, differences) {
			t.Errorf("%s lifecycle %d differences:\n%s\napproved differences:\n%s",
				c.name, i+1, strings.Join(differences, "\n"), strings.Join(c.approvedDeltas, "\n"))
		}
		if i == 0 {
			recorded = append(recorded, differences...)
		}
	}
	return migrationRowReceipt{
		Repository: "canbusreg", Kind: "whole-session", Case: c.name,
		Commit: destSHA, Donor: donorSHA, Destination: destSHA,
		OldOutput: sessionReceiptOutput(t, oldRuns), NewOutput: sessionReceiptOutput(t, current),
		Differences: recorded, Compared: slices.Clone(sessionClasses),
	}
}

func sessionDeltasMatch(approved, observed []string) bool {
	ordered := slices.Clone(approved)
	slices.Sort(ordered)
	return slices.Equal(ordered, observed)
}

var sessionClasses = []string{"acquisitions", "sends", "publications", "withdrawals", "outcomes", "public_outputs"}

func selectedSessionDifferences(t *testing.T, c sessionCase, old, current sessionObservation) []string {
	t.Helper()
	// The old provider and the namespace encode selected native readings
	// differently. Compare their interpreted readings and withdrawal as well.
	oldPublic, currentPublic := old.Public, current.Public
	oldWithdrawals, currentWithdrawals := old.Withdrawals, current.Withdrawals
	old.Public, current.Public = make(map[string]json.RawMessage), make(map[string]json.RawMessage)
	old.Withdrawals, current.Withdrawals = make(map[string]json.RawMessage), make(map[string]json.RawMessage)
	withdrawnBySource := make(map[string]bool)
	for source, raw := range oldWithdrawals {
		var status struct {
			State   string
			Current map[string]json.RawMessage
		}
		sessionDecode(t, raw, &status)
		old.Withdrawals[source] = migrationRowJSON(t, status.State == "stopped" && status.Current != nil && len(status.Current) == 0)
	}
	for member, raw := range currentPublic {
		if member == "raw.documents" {
			continue
		}
		source, key := sessionDonorField(c, member)
		if fields, ok := oldPublic[source]; ok {
			if reading, found := sessionDonorReading(t, fields, key); found {
				old.Public[member] = migrationRowJSON(t, reading)
			}
		}
		var reading readingBody
		sessionDecode(t, raw, &reading)
		if reading.Value != nil {
			value := migrationRat(t, *reading.Value)
			reading.Value = &value
		}
		current.Public[member] = migrationRowJSON(t, reading)
		var withdrawn bool
		if raw, ok := currentWithdrawals[member]; ok {
			sessionDecode(t, raw, &withdrawn)
		}
		previous, seen := withdrawnBySource[source]
		withdrawnBySource[source] = withdrawn && (!seen || previous)
	}
	for source, withdrawn := range withdrawnBySource {
		current.Withdrawals[source] = migrationRowJSON(t, withdrawn)
	}
	var differences []string
	diffSessionValue("public_outputs", sessionJSONValue(t, old.Public), sessionJSONValue(t, current.Public), &differences)
	diffSessionValue("withdrawals", sessionJSONValue(t, old.Withdrawals), sessionJSONValue(t, current.Withdrawals), &differences)
	return differences
}

func sessionDonorField(c sessionCase, member string) (source, key string) {
	if c.name == "link-two-sources" {
		field, source, _ := strings.Cut(strings.TrimPrefix(member, "growatt.bms.link."), ".")
		return source, "link/180b/" + field
	}
	return "pcs", "extended/" + strings.ReplaceAll(strings.TrimPrefix(member, "growatt.bms.pcs.extended19."), ".", "/")
}

func sessionDonorReading(t *testing.T, raw json.RawMessage, key string) (readingBody, bool) {
	t.Helper()
	var fields map[string]struct {
		Numerator, Denominator int64
		Unit, Status           string
		Evidence               struct{ Monotonic int64 }
	}
	sessionDecode(t, raw, &fields)
	field, found := fields[key]
	if !found {
		return readingBody{}, false
	}
	reading := readingBody{Unit: field.Unit, Validity: field.Status}
	// The namespace uses good for both decoded quantities and readable raw words.
	if field.Status == "accepted" || field.Status == "raw" {
		reading.Validity = "good"
	}
	if field.Denominator != 0 {
		value := big.NewRat(field.Numerator, field.Denominator).RatString()
		reading.Value = &value
	}
	if field.Evidence.Monotonic != 0 {
		reading.ReceivedAt = strconv.FormatInt(field.Evidence.Monotonic, 10)
	}
	return reading, true
}

func TestCANSessionComparesEquivalentProjectReadingsAndWithdrawals(t *testing.T) {
	for _, tc := range []struct {
		name, public string
		member       string
	}{
		{
			"pcs-extended", `{"pcs":{
				"extended/1902/pack_voltage":{"Numerator":4660,"Denominator":10,"Unit":"V","Status":"accepted","Evidence":{"Monotonic":1000000}},
				"extended/1907/current_fault_bit_0":{"Numerator":1,"Denominator":1,"Status":"accepted","Evidence":{"Monotonic":2000000}}}}`,
			packVoltageRow,
		},
		{
			"link-two-sources", `{"01":{
				"link/180b/checkpoint_0":{"Numerator":4660,"Denominator":1,"Status":"raw","Evidence":{"Monotonic":1000000}},
				"link/180b/checkpoint_1":{"Numerator":22136,"Denominator":1,"Status":"raw","Evidence":{"Monotonic":1000000}},
				"link/180b/checkpoint_2":{"Numerator":39612,"Denominator":1,"Status":"raw","Evidence":{"Monotonic":1000000}},
				"link/180b/remaining_capacity":{"Numerator":258,"Denominator":1,"Status":"raw","Evidence":{"Monotonic":1000000}}}, "02":{
				"link/180b/full_capacity":{"Numerator":4660,"Denominator":1,"Status":"raw","Evidence":{"Monotonic":2000000}},
				"link/180b/fine_cycles":{"Numerator":22136,"Denominator":1,"Status":"raw","Evidence":{"Monotonic":2000000}},
				"link/180b/algorithm_state":{"Numerator":188,"Denominator":1,"Status":"raw","Evidence":{"Monotonic":2000000}},
				"link/180b/residual_budget":{"Numerator":154,"Denominator":1,"Status":"raw","Evidence":{"Monotonic":2000000}},
				"link/180b/remaining_capacity":{"Numerator":258,"Denominator":1,"Status":"raw","Evidence":{"Monotonic":2000000}}}}`,
			"growatt.bms.link.remaining_capacity.02",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configs := sessionInstances(t, filepath.Join(sessionFixtures, "instances.json"))
			current := replayProjectSession(t, tc.name, configs[tc.name], time.Unix(100, 0))
			old := current
			old.Public, old.Withdrawals = map[string]json.RawMessage{}, map[string]json.RawMessage{}
			sessionDecode(t, []byte(tc.public), &old.Public)
			for source := range old.Public {
				old.Withdrawals[source] = json.RawMessage(`{"state":"stopped","current":{},"last_good":{"retained":{}}}`)
			}
			c := sessionCase{name: tc.name}
			check := func(want ...string) {
				t.Helper()
				var classes []string
				got := selectedSessionDifferences(t, c, old, current)
				for _, difference := range got {
					class, _, _ := strings.Cut(difference, "/")
					classes = append(classes, class)
				}
				if !slices.Equal(classes, want) {
					t.Fatalf("differences %v, want classes %v", got, want)
				}
			}
			check()
			original := current.Public[tc.member]
			var reading readingBody
			sessionDecode(t, original, &reading)
			reading.Value = new(string)
			*reading.Value = "0"
			current.Public[tc.member] = migrationRowJSON(t, reading)
			check("public_outputs")
			current.Public[tc.member] = original
			originalWithdrawal := current.Withdrawals[tc.member]
			current.Withdrawals[tc.member] = json.RawMessage(`false`)
			check("withdrawals")
			current.Withdrawals[tc.member] = originalWithdrawal
			for source := range old.Withdrawals {
				old.Withdrawals[source] = json.RawMessage(`{"state":"stopped","current":{"still_live":{}},"last_good":{}}`)
				break
			}
			check("withdrawals")
		})
	}
}

func sessionDifferences(t *testing.T, old, current sessionObservation) []string {
	t.Helper()
	before, after := old.fields(), current.fields()
	var differences []string
	for i, class := range sessionClasses {
		diffSessionValue(class, sessionJSONValue(t, before[i]), sessionJSONValue(t, after[i]), &differences)
	}
	return differences
}

func sessionJSONValue(t *testing.T, value any) any {
	t.Helper()
	var decoded any
	decoder := json.NewDecoder(bytes.NewReader(migrationRowJSON(t, value)))
	decoder.UseNumber()
	if err := decoder.Decode(&decoded); err != nil {
		t.Fatal(err)
	}
	return decoded
}

type missingSessionValue struct{}

var sessionPathEscapes = strings.NewReplacer("~", "~0", "/", "~1")

func diffSessionValue(path string, donor, destination any, differences *[]string) {
	if reflect.DeepEqual(donor, destination) {
		return
	}
	switch before := donor.(type) {
	case map[string]any:
		if after, ok := destination.(map[string]any); ok {
			keys := make([]string, 0, len(before)+len(after))
			for key := range before {
				keys = append(keys, key)
			}
			for key := range after {
				if _, ok := before[key]; !ok {
					keys = append(keys, key)
				}
			}
			slices.Sort(keys)
			for _, key := range keys {
				left, ok := before[key]
				if !ok {
					left = missingSessionValue{}
				}
				right, ok := after[key]
				if !ok {
					right = missingSessionValue{}
				}
				diffSessionValue(path+"/"+sessionPathEscapes.Replace(key), left, right, differences)
			}
			return
		}
	case []any:
		if after, ok := destination.([]any); ok {
			for i := range max(len(before), len(after)) {
				var left, right any = missingSessionValue{}, missingSessionValue{}
				if i < len(before) {
					left = before[i]
				}
				if i < len(after) {
					right = after[i]
				}
				diffSessionValue(path+"/"+strconv.Itoa(i), left, right, differences)
			}
			return
		}
	}
	*differences = append(*differences, fmt.Sprintf("%s: donor=%s destination=%s",
		path, sessionValueText(donor), sessionValueText(destination)))
}

func sessionValueText(value any) string {
	if _, missing := value.(missingSessionValue); missing {
		return "<missing>"
	}
	// These values already came from the JSON decoder.
	raw, _ := json.Marshal(value)
	return string(raw)
}

func (s sessionObservation) fields() []any {
	return []any{s.Acquisitions, s.Sends, s.Publications, s.Withdrawals, s.Outcomes, s.Public}
}

func sessionReceiptOutput(t *testing.T, runs [2]sessionObservation) string {
	t.Helper()
	first, second := runs[0].fields(), runs[1].fields()
	lines := make([]string, len(sessionClasses))
	for i, class := range sessionClasses {
		lines[i] = class + "=" + string(migrationRowJSON(t, []any{first[i], second[i]}))
	}
	return strings.Join(lines, "\n")
}

// The host scopes binding IDs to each epoch. Compare the configured binding ID
// and the native resource evidence of the exact binding it resolves to.
func sessionBinding(snap semreg.Snapshot, id semreg.NativeBindingID) string {
	for _, binding := range snap.Bindings {
		if binding.BindingID == id {
			local, _, _ := strings.Cut(string(id), "@")
			return local + "/" + string(binding.NativeResource.Digest)
		}
	}
	return string(id)
}

func TestCANSessionComparesFieldsInEveryClass(t *testing.T) {
	before, after := newSessionObservation(), newSessionObservation()
	frame := sessionFrame{ID: 1}
	before.Acquisitions = append(before.Acquisitions, frame)
	frame.ID = 2
	after.Acquisitions = append(after.Acquisitions, frame)
	after.Sends = append(after.Sends, frame)
	for _, pair := range [][2]map[string]json.RawMessage{
		{before.Publications, after.Publications},
		{before.Withdrawals, after.Withdrawals},
		{before.Outcomes, after.Outcomes},
		{before.Public, after.Public},
	} {
		pair[0]["extra"] = json.RawMessage(`{"value":1}`)
		pair[1]["extra"] = json.RawMessage(`{"value":2}`)
	}
	got := sessionDifferences(t, before, after)
	for _, want := range []string{
		"acquisitions/0/identifier: donor=1 destination=2",
		"sends/0: donor=<missing> destination=",
		"publications/extra/value: donor=1 destination=2",
		"withdrawals/extra/value: donor=1 destination=2",
		"outcomes/extra/value: donor=1 destination=2",
		"public_outputs/extra/value: donor=1 destination=2",
	} {
		if !strings.Contains(strings.Join(got, "\n"), want) {
			t.Errorf("missing difference %q in %v", want, got)
		}
	}
}

func TestCANSessionReceiptRecordsExactApprovedSendDelta(t *testing.T) {
	before, after := newSessionObservation(), newSessionObservation()
	after.Sends = append(after.Sends, sessionFrame{ID: 1})
	const approved = `sends/0: donor=<missing> destination={"data":"","dlc":0,"extended":false,"identifier":1,"index":0,"interface":"","monotonic_ns":0,"raw_dlc":0,"sequence":0}`
	c := sessionCase{name: "gree-candidate", approvedDeltas: []string{approved}}
	old := migrationRowJSON(t, [2]sessionObservation{before, before})
	receipt := compareSession(t, c, old, [2]sessionObservation{after, after}, "donor", "destination")
	if !slices.Equal(receipt.Differences, c.approvedDeltas) {
		t.Fatalf("receipt differences = %q, want %q", receipt.Differences, c.approvedDeltas)
	}

	const first = "sends/0/data: donor=<missing> destination=1"
	const second = "sends/1/data: donor=1 destination=2"
	approvals := []string{second, first}
	for _, observed := range [][]string{
		nil,
		{first},
		{first, "sends/1/data: donor=1 destination=3"},
		{first, second, "sends/2/data: donor=1 destination=3"},
	} {
		if sessionDeltasMatch(approvals, observed) {
			t.Errorf("accepted differences %q under approvals %q", observed, approvals)
		}
	}
	if !sessionDeltasMatch(approvals, []string{first, second}) {
		t.Fatal("rejected the exact approval set")
	}
}
