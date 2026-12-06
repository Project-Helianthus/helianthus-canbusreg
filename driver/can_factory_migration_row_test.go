package driver

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-canbusreg"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/replay"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/bms"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/link"
	"github.com/Project-Helianthus/helianthus-canbusreg/internal/growattcanclassify"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/roweval"
)

type migrationFrame struct {
	Identifier string
	Payload    string
}

type migrationLinkVector struct {
	migrationFrame
	Name, Project, Release, Choice string
	Source, Destination            uint8
}

type migrationStimuli struct {
	LINK              []migrationLinkVector
	PCS, Classifier   string
	Gree, LinkRuntime migrationFrame
	LowVoltage        []migrationFrame
}

type migrationRowReceipt struct {
	Repository  string   `json:"repository"`
	Kind        string   `json:"kind"`
	Case        string   `json:"case"`
	Commit      string   `json:"commit"`
	Donor       string   `json:"tested_donor_sha"`
	Destination string   `json:"tested_destination_commit"`
	OldStatus   int      `json:"old_status"`
	NewStatus   int      `json:"new_status"`
	OldOutput   string   `json:"old_output"`
	NewOutput   string   `json:"new_output"`
	Differences []string `json:"differences"`
	Compared    []string `json:"compared"`
}

type migrationRowCase struct {
	row, name, pkg, test string
	compare              []string
	destination          func(*testing.T) any
}

func TestGatewayCANRowOldPath(t *testing.T) {
	input := os.Getenv("CAN_DONOR")
	if input == "" {
		t.Skip("CAN_DONOR is required for the gateway CAN row comparison")
	}
	results := os.Getenv("CAN_RESULTS")
	if results == "" {
		t.Fatal("CAN_RESULTS is required for the gateway CAN row comparison")
	}
	donor, err := filepath.Abs(input)
	if err != nil {
		t.Fatal(err)
	}
	source, err := filepath.Abs("testdata/gateway-can/row")
	if err != nil {
		t.Fatal(err)
	}
	revisions := migrationRowReceipt{
		Repository: "canbusreg", Kind: "row", Donor: migrationRowRevision(t, donor),
		Destination: migrationRowRevision(t, ".."), Differences: []string{},
	}
	revisions.Commit = revisions.Destination
	migrationRows(t, exportMigrationDonor(t, donor, revisions.Donor), source, results, revisions)
}

func migrationRows(t *testing.T, donor, source, results string, revisions migrationRowReceipt) {
	t.Helper()
	stimulus := filepath.Join(source, "stimuli.json")
	input, err := os.ReadFile(stimulus)
	if err != nil {
		t.Fatal(err)
	}
	var stimuli migrationStimuli
	if err := json.Unmarshal(input, &stimuli); err != nil {
		t.Fatal(err)
	}
	installMigrationAdapters(t, donor, source)
	receipts := make(map[string]migrationRowReceipt)
	for _, c := range migrationRowCases(stimuli) {
		t.Run(c.name, func(t *testing.T) {
			receipt := revisions
			receipt.Case, receipt.Compared = c.name, c.compare
			receipt.OldStatus, receipt.OldOutput = migrationDonorRow(t, donor, stimulus, c)
			if !t.Run("destination", func(t *testing.T) {
				receipt.NewOutput = migrationResultLine(t, c.destination(t))
			}) {
				receipt.NewStatus = 1
			}
			if receipt.OldStatus != 0 || receipt.NewStatus != 0 || receipt.OldOutput != receipt.NewOutput {
				t.Errorf("%s: donor (%d) %s\ndestination (%d) %s", c.name,
					receipt.OldStatus, receipt.OldOutput, receipt.NewStatus, receipt.NewOutput)
				return
			}
			receipts[c.row+".row."+c.name+".json"] = receipt
		})
	}
	if t.Failed() {
		return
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

func migrationRowCases(stimuli migrationStimuli) []migrationRowCase {
	var cases []migrationRowCase
	for _, vector := range stimuli.LINK {
		vector := vector
		cases = append(cases, migrationRowCase{
			"CC03", vector.Name, "./cmd/gateway", "TestMigrationLinkRows/" + vector.Name,
			[]string{"link-row-status", "native-fields", "raw-frame"},
			func(t *testing.T) any { return migrationLINKRows(t, vector) },
		})
	}
	for _, release := range []string{"0006", "0011"} {
		release := release
		cases = append(cases, migrationRowCase{
			"CC05", "pcs-" + release, "./cmd/gateway", "TestMigrationProjectRuntime/pcs-" + release,
			[]string{"pcs-runtime", "voltage-conformance", "raw-frame"},
			func(t *testing.T) any { return migrationPCSRuntime(t, release, stimuli.PCS) },
		})
	}
	return append(cases,
		migrationRowCase{"CC05", "link-member-runtime", "./cmd/gateway", "TestMigrationLinkRuntime",
			[]string{"member-cells", "raw-frame"}, func(t *testing.T) any { return migrationLINKRuntime(t, stimuli.LinkRuntime) }},
		migrationRowCase{"CC05", "low-voltage-runtime", "./cmd/gateway", "TestMigrationLowVoltageRuntime",
			[]string{"low-voltage-receive", "voltage", "raw-frame-count"}, func(t *testing.T) any { return migrationLowVoltage(t, stimuli.LowVoltage) }},
		migrationRowCase{"CC05", "gree-candidate", "./mcp", "TestMigrationGreeCandidate",
			[]string{"opaque-cells", "candidate-frame", "candidate-coordinates"}, func(t *testing.T) any { return migrationCandidate(t, stimuli.Gree) }},
		migrationRowCase{"CC05", "classifier", "./cmd/gateway", "TestMigrationClassifier",
			[]string{"classification", "no-runtime-admission"}, func(t *testing.T) any {
				result, err := growattcanclassify.Classify(strings.NewReader(stimuli.Classifier), growattcanclassify.Options{})
				if err != nil || result.RuntimeAdmission || result.PhysicalQualified {
					t.Fatalf("classifier: %+v %v", result, err)
				}
				return result
			}},
	)
}

func migrationRowRevision(t *testing.T, tree string) string {
	t.Helper()
	git := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = tree
		cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	if git("status", "--porcelain") != "" {
		t.Fatalf("row comparison requires a clean checkout: %s", tree)
	}
	return git("rev-parse", "--verify", "HEAD")
}

// An exported tree gives the donor adapters real files for Go's test vet pass.
func exportMigrationDonor(t *testing.T, donor, revision string) string {
	t.Helper()
	temp := t.TempDir()
	archive := filepath.Join(temp, "donor.tar")
	cmd := exec.Command("git", "archive", "--format=tar", "--output", archive, revision)
	cmd.Dir = donor
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("export donor: %v\n%s", err, output)
	}
	tree := filepath.Join(temp, "gateway")
	if err := os.Mkdir(tree, 0700); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command("tar", "-xf", archive, "-C", tree).CombinedOutput(); err != nil {
		t.Fatalf("unpack donor: %v\n%s", err, output)
	}
	return tree
}

func installMigrationAdapters(t *testing.T, donor, source string) {
	t.Helper()
	for pkg, filename := range map[string]string{"cmd/gateway": "gateway_test.go.txt", "mcp": "candidate_test.go.txt"} {
		input, err := os.ReadFile(filepath.Join(source, filename))
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(donor, pkg, "migration_row_probe_test.go")
		if err := os.WriteFile(path, input, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func migrationDonorRow(t *testing.T, donor, fixture string, c migrationRowCase) (int, string) {
	t.Helper()
	selector := strings.ReplaceAll(c.test, "/", "$/^")
	cmd := exec.Command("go", "test", "-count=1", "-v", "-run", "^"+selector+"$", c.pkg)
	cmd.Dir = donor
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off", "GOSUMDB=off", "CGO_ENABLED=0", "CAN_ROW_STIMULUS="+fixture)
	output, err := cmd.CombinedOutput()
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() < 0 {
			t.Fatalf("run donor %s: %v", c.name, err)
		}
		return exit.ExitCode(), string(output)
	}
	var result string
	for _, line := range bytes.Split(output, []byte{'\n'}) {
		if bytes.HasPrefix(line, []byte("migration-result=")) {
			if result != "" {
				t.Fatalf("donor %s emitted multiple results", c.name)
			}
			result = string(line)
		}
	}
	if result == "" {
		t.Fatalf("donor %s emitted no result:\n%s", c.name, output)
	}
	return 0, result
}

func migrationLINKRows(t *testing.T, v migrationLinkVector) any {
	t.Helper()
	e := migrationEvidence(t, v.migrationFrame)
	entry := moduleEntry(v.Source, fmt.Sprintf("%02X", v.Source), v.Project, v.Release, v.Choice)
	entry.Destination, entry.Epoch = v.Destination, 1
	if v.Source == 0xf4 {
		entry.Direction, entry.Scope = coordinatorDirection, coordinatorScope
	}
	selected, err := NewLINKSelections(e.Interface, []LINKSourceSelection{entry})
	if err != nil {
		t.Fatal(err)
	}
	in := canbusreg.LINKInput{Evidence: e, Epoch: entry.Epoch, Direction: entry.Direction, Scope: entry.Scope,
		Bank: entry.Bank, Endpoint: entry.Endpoint}
	evaluate := link.Evaluate
	if selected.Entries[0].Coordinator {
		evaluate = link.EvaluateAggregate
	}
	actual, _, err := evaluate(selected.Entries[0].Selection, in)
	if err != nil {
		t.Fatal(err)
	}
	fields := map[string][3]string{}
	for id, ev := range actual.Rows {
		n := ev.Native
		if ev.Reason == roweval.ReasonNoMatch || n == nil {
			continue
		}
		if n.Value == nil || n.Value.Quantity == nil {
			t.Fatalf("%s has no quantity: %+v", id, n)
		}
		number := n.Value.Quantity.Number
		name := id[strings.LastIndex(id, ".")+1:]
		fields[name] = [3]string{migrationRat(t, fmt.Sprintf("%se%d", number.Coefficient, number.Exponent10)), n.Unit, n.Disposition}
	}
	return map[string]any{"status": actual.Status, "identifier": actual.Evidence.Frame.ID().Value(),
		"data": hex.EncodeToString(actual.Evidence.Frame.Data()), "fields": fields}
}

func migrationPCSRuntime(t *testing.T, release, payload string) any {
	t.Helper()
	e := migrationEvidence(t, migrationFrame{"0x313", payload})
	selection := &PCSSelection{Flavor: "pcs-standard", ProjectCode: "QAAA", Release: release,
		Direction: "bms-to-pcs", Scope: "local", Bank: "ordinary", Endpoint: "coordinator", Epoch: 1}
	options, err := marshalProject(Options{Profile: ProfilePCS, PCS: selection, CacheAge: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	script := replay.Script{Name: "sim0", Interface: "sim0", Index: 1, Frames: []replay.Frame{
		{ID: e.Frame.ID().Value(), Data: e.Frame.Data(), Monotonic: e.Monotonic},
	}}
	_, reg := runRecorded(t, "migration-pcs", "sim0", string(options), script, &recordingPublisher{})
	const base = "growatt.bms.pcs.standard.313."
	name, meaning := base+"legacy.voltage", "pack voltage"
	if release == "0011" {
		name, meaning = base+"release11.voltage", "output-port voltage"
	}
	reading := migrationReading(t, reg, name, "V")
	raw := migrationRawFrame(t, reg, e)
	return map[string]string{"voltage": reading, "unit": "V", "meaning": meaning, "data": raw}
}

func migrationLINKRuntime(t *testing.T, input migrationFrame) any {
	t.Helper()
	e := migrationEvidence(t, input)
	entry := moduleEntry(1, "01", "QAAA", "0011", "")
	cells := vectorText(8, true, acceptedGates())
	sensors := vectorText(0, false, closedGates("0s"))
	association := contextText(1, 0, 0, 0, false, false, false, true, true, true, false, "0s", cells, sensors)
	options := linkOptions(mustJSON(t, []LINKSourceSelection{entry}), "["+association+"]")
	script := replay.Script{Name: "sim0", Interface: "sim0", Index: 1, Frames: []replay.Frame{
		{ID: e.Frame.ID().Value(), Extended: true, Data: e.Frame.Data(), Monotonic: e.Monotonic},
	}}
	_, reg := runRecorded(t, "migration-link", "sim0", options, script, &recordingPublisher{})
	var values []string
	for n := 1; n <= 4; n++ {
		values = append(values, migrationReading(t, reg, fmt.Sprintf("growatt.bms.link.cell_voltage_%d.01", n), "mV"))
	}
	return map[string]any{"cells": values, "unit": "mV", "data": migrationRawFrame(t, reg, e)}
}

func migrationLowVoltage(t *testing.T, inputs []migrationFrame) any {
	t.Helper()
	script := replay.Script{Name: "sim0", Interface: "sim0", Index: 1}
	for n, input := range inputs {
		e := migrationEvidence(t, input)
		script.Frames = append(script.Frames, replay.Frame{ID: e.Frame.ID().Value(), Data: e.Frame.Data(),
			Monotonic: time.Duration(n+1) * time.Millisecond})
	}
	options := mustJSON(t, Options{Profile: ProfileV104, CacheAge: time.Second})
	_, reg := runRecorded(t, "migration-low-voltage", "sim0", options, script, &recordingPublisher{})
	voltage := migrationReading(t, reg, bms.Profile+".pack_voltage", "native.centivolt")
	var raw []json.RawMessage
	readJSON(t, reg, "raw.documents", &raw)
	return map[string]any{"voltage_centivolts": voltage, "raw_frame_count": len(raw)}
}

func migrationReading(t *testing.T, reg *memRegistry, name, unit string) string {
	t.Helper()
	var reading readingBody
	deadline := time.Now().Add(time.Second)
	for reading.Value == nil && time.Now().Before(deadline) {
		reading = readReading(t, reg, name)
		if reading.Value == nil {
			time.Sleep(time.Millisecond)
		}
	}
	if reading.Value == nil || reading.Validity != "good" || reading.Unit != unit {
		t.Fatalf("%s: reading %+v", name, reading)
	}
	return migrationRat(t, *reading.Value)
}

func migrationCandidate(t *testing.T, input migrationFrame) any {
	t.Helper()
	e := migrationEvidence(t, input)
	p, ok := canbusreg.GreeVRFCandidate().Classify(e).Projection.(canbusreg.GreeVRFCandidateProjection)
	if !ok {
		t.Fatal("candidate frame was refused")
	}
	options := mustJSON(t, Options{Profile: ProfileGree, CacheAge: 30 * time.Second, Units: GreeUnits{{Anchor: "sim-equipment", Unit: p.Unit7}}})
	inst, reg := registerPlanned(t, "migration-gree", "sim0", options)
	// Both snapshot surfaces receive an already decoded candidate. The configured
	// Gree register-image receive path is distinct from this candidate boundary.
	var class canbusreg.GreeVRFDeviceClass
	if err := inst.noteOpaqueCells(opaqueNote{Class: class, Unit: p.Unit7, Received: e.Monotonic, Cells: p.Updates}); err != nil {
		t.Fatal(err)
	}
	cells := map[string]string{}
	for _, update := range p.Updates {
		cell := fmt.Sprintf("%02x", update.Cell)
		var body cellBody
		readJSON(t, reg, fmt.Sprintf("cell.%s.%02x.%s", classLabel(class), p.Unit7, cell), &body)
		if body.Cell != cell || body.Validity != "good" {
			t.Fatalf("invalid opaque cell %+v", body)
		}
		cells[body.Cell] = body.Value
	}
	return map[string]any{"cells": cells, "identifier": p.Evidence.Frame.ID().Value(),
		"data": hex.EncodeToString(p.Evidence.Frame.Data()), "class": p.Class8, "opaque": p.Opaque7, "unit": p.Unit7, "opcode": p.Opcode7}
}

func migrationEvidence(t *testing.T, input migrationFrame) canbusreg.Evidence {
	t.Helper()
	id, err := strconv.ParseUint(input.Identifier, 0, 32)
	if err != nil {
		t.Fatal(err)
	}
	data, err := hex.DecodeString(input.Payload)
	if err != nil {
		t.Fatal(err)
	}
	return nsEvidence(t, "sim0", 1, 1, time.Second, uint32(id), id > 0x7ff, data)
}

func migrationRawFrame(t *testing.T, reg *memRegistry, e canbusreg.Evidence) string {
	t.Helper()
	var raw []struct {
		Identifier uint32 `json:"identifier"`
		Data       []byte `json:"data"`
	}
	readJSON(t, reg, "raw.documents", &raw)
	if len(raw) != 1 || raw[0].Identifier != e.Frame.ID().Value() {
		t.Fatalf("expected the original frame, got %+v", raw)
	}
	return hex.EncodeToString(raw[0].Data)
}

func migrationRat(t *testing.T, text string) string {
	t.Helper()
	number, ok := new(big.Rat).SetString(text)
	if !ok {
		t.Fatalf("invalid decimal %q", text)
	}
	return number.RatString()
}

func migrationResultLine(t *testing.T, value any) string {
	t.Helper()
	return "migration-result=" + string(migrationRowJSON(t, value))
}

func migrationRowJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
