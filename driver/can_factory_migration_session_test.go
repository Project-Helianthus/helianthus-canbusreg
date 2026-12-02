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
	row, name string
}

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
			current := replaySession(t, c, configs[c.name], false)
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

func replaySession(t *testing.T, c sessionCase, config semhost.InstanceConfig, factoryDetails bool) []sessionObservation {
	t.Helper()
	if c.name == "gree-candidate" && !factoryDetails {
		out := newSessionObservation()
		out.Public["snapshot"] = migrationRowJSON(t, migrationCandidate(t, sessionGreeFrame(t)))
		return []sessionObservation{out}
	}
	runs := make([]sessionObservation, 2)
	for i := range runs {
		runs[i] = replayProjectSession(t, c.name, config, time.Unix(int64(100+i), 0), factoryDetails)
	}
	return runs
}

func sessionGreeFrame(t *testing.T) migrationFrame {
	t.Helper()
	var stimuli migrationStimuli
	sessionDecode(t, sessionRead(t, "testdata/gateway-can/row/stimuli.json"), &stimuli)
	return stimuli.Gree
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

type replayBarrier struct {
	*replay.Source
	records []receiver.Record
	count   int
	done    chan struct{}
}

func (s *replayBarrier) Receive(ctx context.Context) (receiver.Record, error) {
	// The driver completes the preceding frame's publication before entering
	// Receive again, including when a frame binds nothing.
	if len(s.records) == s.count {
		close(s.done)
		s.count = -1
	}
	record, err := s.Source.Receive(ctx)
	if err == nil {
		s.records = append(s.records, record)
	}
	return record, err
}

func waitReplay(t *testing.T, source *replayBarrier, inst *instance) {
	t.Helper()
	ctx := context.Background()
	if deadline, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}
	select {
	case <-source.done:
	case <-inst.TerminalFailure():
		t.Fatal("driver stopped before completing the replay")
	case <-ctx.Done():
		t.Fatal("driver did not complete the replay before the test deadline")
	}
}

type sessionSource struct {
	*replayBarrier
	*replay.Bus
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
	recv := &sessionSource{replayBarrier: &replayBarrier{Source: source, count: len(script.Frames), done: make(chan struct{})}, Bus: bus}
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
	waitReplay(t, recv.replayBarrier, tracked.take(string(config.Instance)))
	return site, tracked, recv
}

func replayProjectSession(t *testing.T, name string, config semhost.InstanceConfig, at time.Time, factoryDetails bool) sessionObservation {
	t.Helper()
	out := newSessionObservation()
	var script replay.Script
	if name == "gree-candidate" {
		e := migrationEvidence(t, sessionGreeFrame(t))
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
	if name == "gree-candidate" {
		captureSessionGree(t, native, candidate, &out)
	} else {
		out.Outcomes["admission"] = migrationRowJSON(t, "accepted")
		out.Outcomes["receive"] = migrationRowJSON(t, "accepted")
		captureSessionReadings(t, native, out.Public)
	}
	if factoryDetails {
		out.Public["raw.documents"] = native.read(t, "raw.documents").Encoded
		out.Publications = sessionGraph(t, site, name != "gree-candidate", false)
	}
	if err := site.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if factoryDetails {
		raw := native.read(t, "raw.documents")
		if raw.Status != tree.StatusUnavailable {
			t.Fatalf("namespace after close: %s", raw.Status)
		}
		out.Withdrawals["native"] = migrationRowJSON(t, raw.Status)
		out.Withdrawals["semantic"] = migrationRowJSON(t, sessionGraph(t, site, false, true))
	}
	if name != "gree-candidate" || factoryDetails {
		for name := range out.Public {
			if name != "raw.documents" && name != "snapshot" {
				value := native.read(t, name)
				withdrawn := value.Status == tree.StatusUnavailable && value.Encoded == nil
				if !factoryDetails {
					withdrawn = value.Status != tree.StatusCurrent && value.Status != tree.StatusLiveOnly && value.Status != tree.StatusChanged
				}
				out.Withdrawals[name] = migrationRowJSON(t, withdrawn)
			}
		}
	}
	for i, sent := range recv.Frames() {
		out.Sends = append(out.Sends, captureSessionFrame(recv.Identity(), sent.Frame, uint64(i+1), sent.Monotonic))
	}
	return out
}

func captureSessionReadings(t *testing.T, native sessionNative, readings map[string]json.RawMessage) {
	t.Helper()
	for name := range native.members {
		if native.kinds[name] != tree.EntryAttribute ||
			(!strings.HasPrefix(name, "growatt.bms.link.") && !strings.HasPrefix(name, "growatt.bms.pcs.extended19.")) {
			continue
		}
		raw := native.read(t, name).Encoded
		var reading readingBody
		sessionDecode(t, raw, &reading)
		if reading.ReceivedAt != "" {
			readings[name] = raw
		}
	}
}

func captureSessionFrame(iface canbus.InterfaceIdentity, frame canbus.Frame, sequence uint64, mono time.Duration) sessionFrame {
	return sessionFrame{
		Interface: iface.Name(), Index: iface.Index(), Sequence: sequence, Offset: mono.Nanoseconds(),
		ID: frame.ID().Value(), Extended: frame.ID().Extended(), DLC: frame.DLC(), RawDLC: frame.RawDLC(),
		Data: hex.EncodeToString(frame.Data()),
	}
}

func checkSessionLINK(t *testing.T, native sessionNative) {
	t.Helper()
	const base = "growatt.bms.link."
	want := map[string]string{
		"checkpoint_0.01": "4660", "checkpoint_1.01": "22136", "checkpoint_2.01": "39612",
		"remaining_capacity.01": "258", "full_capacity.02": "4660", "fine_cycles.02": "22136",
		"algorithm_state.02": "188", "residual_budget.02": "154", "remaining_capacity.02": "258",
	}
	for name, value := range want {
		assertSessionReading(t, native.read(t, base+name).Encoded, base+name, value)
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

func assertSessionReading(t *testing.T, raw json.RawMessage, name, want string) {
	t.Helper()
	var reading readingBody
	sessionDecode(t, raw, &reading)
	if reading.Value == nil || migrationRat(t, *reading.Value) != want {
		t.Fatalf("%s = %s, want %s", name, raw, want)
	}
}

type sessionNative struct {
	cut     *tree.TreeCut
	members map[string]tree.Ref
	kinds   map[string]tree.EntryKind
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
	out := sessionNative{cut: cut, members: make(map[string]tree.Ref), kinds: make(map[string]tree.EntryKind)}
	for _, node := range []tree.NodeRef{book.transport, book.device} {
		page := tree.Page{Size: 64}
		for {
			entries, err := cut.List(ctx, node, page)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries.Entries {
				out.members[entry.Local] = entry.Ref
				out.kinds[entry.Local] = entry.Kind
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

func sessionGraph(t *testing.T, site *semhost.Site, expectFacts, withdrawn bool) map[string]json.RawMessage {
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
	if expectFacts && facts == 0 {
		t.Fatal("no semantic facts published during replay")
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
			runs := replaySession(t, c, configs[c.name], true)
			if differences := sessionDifferences(t, runs[0], runs[1]); len(differences) != 0 {
				t.Fatalf("destination lifecycles differ in %v", differences)
			}
			for _, run := range runs {
				if c.name != "gree-candidate" {
					count := len(projectSessionScript(t, c.name).Frames)
					if len(run.Acquisitions) != count {
						t.Fatalf("acquisitions %v, sends %v", run.Acquisitions, run.Sends)
					}
					var documents []json.RawMessage
					sessionDecode(t, run.Public["raw.documents"], &documents)
					if len(documents) != count {
						t.Errorf("raw documents: got %d, want %d", len(documents), count)
					}
				}
				if len(run.Sends) != 0 {
					t.Errorf("receive-only replay sent frames: %v", run.Sends)
				}
				switch c.name {
				case "pcs-extended":
					assertSessionReading(t, run.Public[packVoltageRow], packVoltageRow, "466")
					const fault = "growatt.bms.pcs.extended19.1907.current_fault_bit_0"
					assertSessionReading(t, run.Public[fault], fault, "1")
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
	checkSessionLINK(t, captureSessionNative(t, site, bookFor(tracked.take(string(link.Instance)))))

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
	want := sessionFrame{Interface: "synthetic-ext", Index: 8, Sequence: 1, Offset: 10000000,
		ID: 0x190bdff2, Extended: true, DLC: 8, RawDLC: 8, Data: "1a0b1a0d2d1e0000"}
	if got := captureSessionFrame(recv.Identity(), sent[0].Frame, 1, sent[0].Monotonic); got != want {
		t.Errorf("clock send = %+v, want %+v", got, want)
	}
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
	return runSessionProbe(t, sessionDonorCommand(t, donor, instances, fixtures, c.name, pkg, selector))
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

func compareSession(t *testing.T, c sessionCase, old json.RawMessage, current []sessionObservation, donorSHA, destSHA string) migrationRowReceipt {
	t.Helper()
	var oldRuns []sessionObservation
	if c.name == "gree-candidate" {
		oldRuns = []sessionObservation{{Public: map[string]json.RawMessage{"snapshot": old}}}
	} else {
		sessionDecode(t, old, &oldRuns)
	}
	if len(oldRuns) != len(current) {
		t.Fatalf("%s: donor produced %d observations, destination produced %d", c.name, len(oldRuns), len(current))
	}
	before, after := make([]map[string]any, len(current)), make([]map[string]any, len(current))
	for i := range current {
		before[i] = sessionCompared(t, c, oldRuns[i], true)
		after[i] = sessionCompared(t, c, current[i], false)
		for _, difference := range comparedSessionDifferences(t, before[i], after[i]) {
			t.Errorf("%s lifecycle %d %s", c.name, i+1, difference)
		}
	}
	if len(before) == 2 {
		for _, difference := range comparedSessionDifferences(t, before[0], before[1]) {
			t.Errorf("%s donor lifecycle 1 vs 2 %s", c.name, difference)
		}
	}
	receipt := migrationRowReceipt{
		Repository: "canbusreg", Kind: "whole-session", Case: c.name,
		Commit: destSHA, Donor: donorSHA, Destination: destSHA,
		OldOutput: sessionReceiptOutput(t, before), NewOutput: sessionReceiptOutput(t, after),
		Differences: []string{}, Compared: sessionSurfaces(before[0]),
	}
	if receipt.OldOutput != receipt.NewOutput && !t.Failed() {
		t.Fatalf("%s receipt outputs differ", c.name)
	}
	return receipt
}

type sessionReading struct {
	Value      *string `json:"value"`
	Unit       string  `json:"unit"`
	Validity   string  `json:"validity"`
	ReceivedAt string  `json:"received_at"`
}

func sessionCompared(t *testing.T, c sessionCase, run sessionObservation, donor bool) map[string]any {
	t.Helper()
	if c.name == "gree-candidate" {
		return map[string]any{"candidate_snapshot": run.Public["snapshot"]}
	}
	readings, currentAfterStop := projectSessionReadings(t, c, run, donor)
	return map[string]any{
		"acquisitions": run.Acquisitions, "sends": run.Sends, "outcomes": run.Outcomes,
		"native_readings": readings, "current_after_stop": currentAfterStop,
	}
}

func projectSessionReadings(t *testing.T, c sessionCase, run sessionObservation, donor bool) (map[string]sessionReading, map[string]bool) {
	t.Helper()
	readings, currentAfterStop := make(map[string]sessionReading), make(map[string]bool)
	if donor {
		for source, raw := range run.Public {
			var fields map[string]struct {
				Numerator, Denominator int64
				Unit, Status           string
				Evidence               struct{ Monotonic int64 }
			}
			sessionDecode(t, raw, &fields)
			for key, field := range fields {
				name := sessionDonorMember(t, c, source, key)
				if _, duplicate := readings[name]; duplicate {
					t.Fatalf("%s has multiple donor readings for %s", c.name, name)
				}
				reading := sessionReading{
					Unit: field.Unit, Validity: field.Status,
					ReceivedAt: strconv.FormatInt(field.Evidence.Monotonic, 10),
				}
				if field.Denominator != 0 {
					value := big.NewRat(field.Numerator, field.Denominator).RatString()
					reading.Value = &value
					// Both donor statuses mean the native reading has a usable value.
					if field.Status == "accepted" || field.Status == "raw" {
						reading.Validity = "good"
					}
				}
				readings[name], currentAfterStop[name] = reading, false
				for bit, bitName := range sessionFaultBits(name) {
					// The extended fault table represents each bit as an unsigned one-bit value with no unit.
					bitReading := sessionReading{Validity: reading.Validity, ReceivedAt: reading.ReceivedAt}
					if field.Denominator == 1 && field.Numerator >= 0 && field.Numerator <= 255 {
						value := strconv.FormatInt((field.Numerator>>bit)&1, 10)
						bitReading.Value = &value
					}
					readings[bitName], currentAfterStop[bitName] = bitReading, false
				}
			}
		}
		for source, raw := range run.Withdrawals {
			var fields map[string]json.RawMessage
			sessionDecode(t, raw, &fields)
			for key := range fields {
				name := sessionDonorMember(t, c, source, key)
				currentAfterStop[name] = true
				for _, bitName := range sessionFaultBits(name) {
					currentAfterStop[bitName] = true
				}
			}
		}
		return readings, currentAfterStop
	}

	for name, raw := range run.Public {
		if name == "raw.documents" {
			continue
		}
		var body readingBody
		sessionDecode(t, raw, &body)
		if body.Value != nil {
			value := migrationRat(t, *body.Value)
			body.Value = &value
		}
		readings[name] = sessionReading(body)
		if raw, ok := run.Withdrawals[name]; ok {
			var withdrawn bool
			sessionDecode(t, raw, &withdrawn)
			currentAfterStop[name] = !withdrawn
		}
	}
	return readings, currentAfterStop
}

func sessionFaultBits(name string) []string {
	// The donor provider exposes the eight 1907 fault bytes. The factory
	// also exposes each bit of those bytes with the same reception time.
	const prefix = "growatt.bms.pcs.extended19.1907.current_fault_"
	index, found := strings.CutPrefix(name, prefix)
	if !found {
		return nil
	}
	byteIndex, err := strconv.Atoi(index)
	if err != nil || byteIndex < 0 || byteIndex > 7 {
		return nil
	}
	bits := make([]string, 8)
	for bit := range bits {
		bits[bit] = prefix + "bit_" + strconv.Itoa(8*byteIndex+bit)
	}
	return bits
}

func sessionDonorMember(t *testing.T, c sessionCase, source, key string) string {
	t.Helper()
	parts := strings.Split(key, "/")
	if len(parts) == 3 {
		switch {
		case c.name == "link-two-sources" && parts[0] == "link":
			// LINK namespace members use the field name and selected source.
			field := parts[2]
			if parts[1] == "1805" && field == "current" {
				field = "1805.current"
			}
			return "growatt.bms.link." + field + "." + source
		case source == "pcs" && parts[0] == "extended":
			return "growatt.bms.pcs.extended19." + parts[1] + "." + parts[2]
		}
	}
	t.Fatalf("%s: unrecognized donor native member %s/%s", c.name, source, key)
	return ""
}

func comparedSessionDifferences(t *testing.T, before, after map[string]any) []string {
	t.Helper()
	var differences []string
	diffSessionValue("surface", sessionJSONValue(t, before), sessionJSONValue(t, after), &differences)
	return differences
}

var sessionClasses = []string{"acquisitions", "sends", "publications", "withdrawals", "outcomes", "public_outputs"}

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

func sessionReceiptOutput(t *testing.T, runs []map[string]any) string {
	t.Helper()
	var lines []string
	for i, run := range runs {
		for _, surface := range sessionSurfaces(run) {
			field := surface
			if len(runs) == 2 {
				field = fmt.Sprintf("lifecycle_%d.%s", i+1, surface)
			}
			lines = append(lines, field+"="+string(migrationRowJSON(t, run[surface])))
		}
	}
	return strings.Join(lines, "\n")
}

func sessionSurfaces(values map[string]any) []string {
	surfaces := make([]string, 0, len(values))
	for surface := range values {
		surfaces = append(surfaces, surface)
	}
	slices.Sort(surfaces)
	return surfaces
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

func TestCANSessionComparesCommonReadingsAndReceipts(t *testing.T) {
	c := sessionCase{row: "CC05", name: "pcs-extended"}
	old, current := newSessionObservation(), newSessionObservation()
	old.Public["pcs"] = json.RawMessage(`{
		"extended/1902/pack_voltage":{"Numerator":4660,"Denominator":10,"Unit":"V","Status":"accepted","Evidence":{"Monotonic":1000000}},
		"extended/1907/current_fault_0":{"Numerator":1,"Denominator":1,"Unit":"","Status":"accepted","Evidence":{"Monotonic":2000000}}
	}`)
	old.Withdrawals["pcs"] = json.RawMessage(`{}`)
	current.Public[packVoltageRow] = json.RawMessage(`{"value":"466e0","unit":"V","validity":"good","received_at":"1000000"}`)
	const faultByte = "growatt.bms.pcs.extended19.1907.current_fault_0"
	const faultBit = "growatt.bms.pcs.extended19.1907.current_fault_bit_0"
	current.Public[faultByte] = json.RawMessage(`{"value":"1","validity":"good","received_at":"2000000"}`)
	current.Withdrawals[faultByte] = json.RawMessage(`true`)
	for i := range 8 {
		name := "growatt.bms.pcs.extended19.1907.current_fault_bit_" + strconv.Itoa(i)
		current.Public[name] = json.RawMessage(`{"value":"0","validity":"good","received_at":"2000000"}`)
		current.Withdrawals[name] = json.RawMessage(`true`)
	}
	current.Public[faultBit] = current.Public[faultByte]
	current.Public["raw.documents"] = json.RawMessage(`[{}]`)
	current.Withdrawals[packVoltageRow] = json.RawMessage(`true`)
	current.Withdrawals["semantic"] = json.RawMessage(`{}`)
	current.Publications["instance"] = json.RawMessage(`{"facts":[1]}`)
	receipt := compareSession(t, c, migrationRowJSON(t, []sessionObservation{old, old}),
		[]sessionObservation{current, current}, "donor", "factory")
	wantSurfaces := []string{"acquisitions", "current_after_stop", "native_readings", "outcomes", "sends"}
	if !slices.Equal(receipt.Compared, wantSurfaces) || receipt.OldOutput != receipt.NewOutput ||
		receipt.OldStatus != 0 || receipt.NewStatus != 0 || receipt.Donor != "donor" ||
		receipt.Destination != "factory" || receipt.Differences == nil || len(receipt.Differences) != 0 {
		t.Fatalf("unexpected common-session receipt: %+v", receipt)
	}
	if want := "lifecycle_2.sends=[]"; !strings.Contains(receipt.NewOutput, want) {
		t.Errorf("missing %q in %s", want, receipt.NewOutput)
	}
	for _, want := range []string{
		`"` + packVoltageRow + `":{"value":"466","unit":"V"`,
		`"` + faultByte + `":{"value":"1","unit":""`,
		`"` + faultBit + `":{"value":"1","unit":""`,
	} {
		if !strings.Contains(receipt.OldOutput, want) || !strings.Contains(receipt.NewOutput, want) {
			t.Errorf("missing %q in receipt outputs", want)
		}
	}

	before := sessionCompared(t, c, old, true)
	for _, tc := range []struct {
		raw, field, values string
	}{
		{`{"value":"0","unit":"V","validity":"good","received_at":"1000000"}`, "value", `donor="466" destination="0"`},
		{`{"value":"466","unit":"V","validity":"invalid","received_at":"1000000"}`, "validity", `donor="good" destination="invalid"`},
		{`{"value":"466","unit":"V","validity":"good","received_at":"2000000"}`, "received_at", `donor="1000000" destination="2000000"`},
		{`{"value":"466","unit":"A","validity":"good","received_at":"1000000"}`, "unit", `donor="V" destination="A"`},
	} {
		current.Public[packVoltageRow] = json.RawMessage(tc.raw)
		got := comparedSessionDifferences(t, before, sessionCompared(t, c, current, false))
		want := "surface/native_readings/" + packVoltageRow + "/" + tc.field + ": " + tc.values
		if !slices.Equal(got, []string{want}) {
			t.Errorf("differences = %v, want %q", got, want)
		}
	}
	current.Public[packVoltageRow] = json.RawMessage(`{"value":"466","unit":"V","validity":"good","received_at":"1000000"}`)
	current.Withdrawals[packVoltageRow] = json.RawMessage(`false`)
	current.Sends = append(current.Sends, sessionFrame{ID: 1})
	old.Acquisitions = append(old.Acquisitions, sessionFrame{ID: 1})
	current.Acquisitions = append(current.Acquisitions, sessionFrame{ID: 2})
	old.Outcomes["receive"] = json.RawMessage(`"accepted"`)
	current.Outcomes["receive"] = json.RawMessage(`"refused"`)
	before = sessionCompared(t, c, old, true)
	got := strings.Join(comparedSessionDifferences(t, before, sessionCompared(t, c, current, false)), "\n")
	for _, want := range []string{
		"surface/acquisitions/0/identifier: donor=1 destination=2",
		"surface/current_after_stop/" + packVoltageRow + ": donor=false destination=true",
		`surface/outcomes/receive: donor="accepted" destination="refused"`,
		"surface/sends/0: donor=<missing> destination=",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}

	gree := sessionCase{row: "CC05", name: "gree-candidate"}
	const snapshot = `{"identifier":42}`
	current.Public["snapshot"] = json.RawMessage(snapshot)
	receipt = compareSession(t, gree, json.RawMessage(snapshot), []sessionObservation{current}, "donor", "factory")
	if !slices.Equal(receipt.Compared, []string{"candidate_snapshot"}) ||
		receipt.NewOutput != "candidate_snapshot="+snapshot || receipt.OldOutput != receipt.NewOutput {
		t.Fatalf("unexpected candidate receipt: %+v", receipt)
	}
}
