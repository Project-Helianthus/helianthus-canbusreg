package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type classifierCapture struct {
	Case   string `json:"case"`
	Status int    `json:"status"`
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr"`
}

type classifierReceipt struct {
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

func TestStandaloneClassifierOldPath(t *testing.T) {
	donor := os.Getenv("CAN_DONOR")
	if donor == "" {
		t.Skip("CAN_DONOR is required for the standalone classifier comparison")
	}
	results := os.Getenv("CAN_RESULTS")
	if results == "" {
		t.Fatal("CAN_RESULTS is required for the standalone classifier comparison")
	}
	destination := "../.."
	oldRev, newRev := classifierRevision(t, donor), classifierRevision(t, destination)
	compareStandaloneMigration(t, donor, destination, results, oldRev, newRev)
}

func compareStandaloneMigration(t *testing.T, donor, destination, results, oldRev, newRev string) {
	t.Helper()
	dir := t.TempDir()
	oldBinary := buildMigrationClassifier(t, donor, dir, "old")
	newBinary := buildMigrationClassifier(t, destination, dir, "new")
	old, current := compareMigrationClassifiers(t, dir, oldBinary, newBinary)

	receipt := classifierReceipt{
		Repository: "canbusreg", Kind: "standalone-classifier", Case: "classifier-invocations",
		Commit: newRev, Donor: oldRev, Destination: newRev,
		OldStatus: old[0].Status, NewStatus: current[0].Status,
		OldOutput: classifierJSON(t, old), NewOutput: classifierJSON(t, current),
		Differences: []string{},
		Compared:    []string{"local-file", "stdin", "json", "text", "monitor-association", "error-stdout", "error-stderr", "status"},
	}
	if err := os.MkdirAll(results, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(results, "CC05.standalone-classifier.json"), []byte(classifierJSON(t, receipt)+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
}

func classifierRevision(t *testing.T, tree string) string {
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
		t.Fatalf("classifier comparison requires a clean checkout: %s", tree)
	}
	return git("rev-parse", "--verify", "HEAD")
}

func buildMigrationClassifier(t *testing.T, tree, dir, name string) string {
	t.Helper()
	output := filepath.Join(dir, name+"-growatt-can-classify")
	cmd := exec.Command("go", "build", "-o", output, "./cmd/growatt-can-classify")
	cmd.Dir = tree
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off", "GOSUMDB=off", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s classifier: %v\n%s", name, err, out)
	}
	return output
}

func compareMigrationClassifiers(t *testing.T, dir, oldBinary, newBinary string) ([]classifierCapture, []classifierCapture) {
	t.Helper()
	stimulus := "sim0 1802F407#4142434401020304\nsim0 04000000#0000000000000000\n"
	if err := os.WriteFile(filepath.Join(dir, "input.txt"), []byte(stimulus), 0600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		args   []string
		input  string
		status int
	}{
		{"local-file", []string{"-input", "input.txt", "-format", "json"}, "", 0},
		{"stdin", []string{"-input", "-", "-format", "json"}, stimulus, 0},
		{"text", []string{"-format", "text"}, stimulus, 0},
		{"monitor-association", []string{"-format", "text", "-mon-association", "sim0"}, stimulus, 0},
		{"invalid-format", []string{"-format", "xml"}, "", 2},
		{"invalid-flag", []string{"-unknown-option"}, "", 2},
		{"invalid-input-file", []string{"-input", "."}, "", 1},
		{"oversize-input", []string{"-max-bytes", "2"}, stimulus, 1},
		{"oversize-line", []string{"-max-line", "2"}, stimulus, 1},
	}
	var old, current []classifierCapture
	for _, tc := range cases {
		before := captureMigrationClassifier(t, dir, oldBinary, tc.name, tc.args, tc.input)
		after := captureMigrationClassifier(t, dir, newBinary, tc.name, tc.args, tc.input)
		old, current = append(old, before), append(current, after)
		if before != after || before.Status != tc.status {
			t.Errorf("%s: old=%+v new=%+v, want status %d", tc.name, before, after, tc.status)
		}
		if tc.status != 0 && (before.Stdout != "" || before.Stderr == "") {
			t.Errorf("%s: expected a diagnostic on stderr and empty stdout", tc.name)
		}
	}
	if !json.Valid([]byte(old[0].Stdout)) || old[0].Stdout != old[1].Stdout {
		t.Error("file and stdin must produce identical JSON")
	}
	if old[2].Stdout == "" || old[2].Stdout == old[3].Stdout || !strings.Contains(old[3].Stdout, "MON") {
		t.Error("explicit monitor association must change the text result")
	}
	if t.Failed() {
		t.FailNow()
	}
	return old, current
}

func captureMigrationClassifier(t *testing.T, dir, binary, name string, args []string, input string) classifierCapture {
	t.Helper()
	cmd := exec.Command(binary, args...)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(input)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	status := 0
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() < 0 {
			t.Fatalf("invoke %s: %v", name, err)
		}
		status = exit.ExitCode()
	}
	return classifierCapture{Case: name, Status: status, Stdout: stdout.String(), Stderr: stderr.String()}
}

func classifierJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
