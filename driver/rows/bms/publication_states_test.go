package bms

import (
	"encoding/hex"
	"slices"
	"testing"

	"github.com/Project-Helianthus/helianthus-canbus"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/roweval"
)

func publicationFrame(t *testing.T, id uint32, extended bool, data string) (canbus.Frame, roweval.Acquired[Selector]) {
	t.Helper()
	raw := vector{Identifier: id, Extended: extended, DLC: 8, Data: data}.record(t)
	frame, err := canbus.DecodeSocketCANRecord(raw)
	if err != nil {
		t.Fatal(err)
	}
	a := acquired(raw, storageRoles(t))
	a.Observation = a.Template.Evidence[0]
	return frame, a
}

func symbolOf(rows map[string]roweval.Evaluation, id string) string {
	c := rows[id].Candidate
	if c == nil || c.Value == nil || c.Value.Symbol == nil {
		return ""
	}
	return c.Value.Symbol.Token
}

// TestChargeDirectionFollowsTheOperatingState pins the direction of the four
// operating-state codes of both revisions, that standby alone is listed as
// stating no direction and that soft start alone is listed as stating no
// operating status.
func TestChargeDirectionFollowsTheOperatingState(t *testing.T) {
	for _, profile := range []string{Profile, V108Profile} {
		for _, c := range []struct{ data, direction, operating string }{
			{"023001f403e80000", "starting", ""},
			{"023001f403e80001", "", "storage.status.operating.standby"},
			{"023001f403e80002", "charging", "storage.status.operating.active"},
			{"023001f403e80003", "discharging", "storage.status.operating.active"},
		} {
			frame, a := publicationFrame(t, 0x311, false, c.data)
			var rows map[string]roweval.Evaluation
			var err error
			if profile == Profile {
				rows, err = EvaluateV104Publication(frame, a)
			} else {
				rows, err = EvaluateV108Publication(frame, a, &V108Conditions{})
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := symbolOf(rows, profile+".charge_direction"); got != c.direction {
				t.Errorf("%s %s: direction %q, want %q", profile, c.data, got, c.direction)
			}
			if got := symbolOf(rows, profile+".operating_state"); got != c.operating {
				t.Errorf("%s %s: operating %q, want %q", profile, c.data, got, c.operating)
			}
			if rows[profile+".charge_direction"].Native != nil {
				t.Errorf("%s: the direction repeats a native value", profile)
			}
			unstated := Unstated(a.Template.CandidateID, rows)
			want := []semreg.CandidateID{}
			if c.direction == "" {
				want = append(want, rowCandidateID(a.Template.CandidateID, profile+".charge_direction"))
			}
			if c.operating == "" {
				want = append(want, rowCandidateID(a.Template.CandidateID, profile+".operating_state"))
			}
			if !slices.Equal(unstated, want) {
				t.Errorf("%s %s: unstated %v, want %v", profile, c.data, unstated, want)
			}
		}
	}
}

// TestV108ConditionsTakeBothStatusFrames pins protection and warning over the
// documented bits of 0x312 and 0x323: each set bit reports, clear takes both
// frames, and one frame alone never states clear.
func TestV108ConditionsTakeBothStatusFrames(t *testing.T) {
	const (
		protection = V108Profile + ".protection_flags"
		warning    = V108Profile + ".warning_flags"
		active     = "storage.status.protection.active"
		clear      = "storage.status.protection.clear"
		present    = "storage.status.warning.present"
		quiet      = "storage.status.warning.clear"
	)
	evaluate := func(t *testing.T, held *V108Conditions, id uint32, data string) (map[string]roweval.Evaluation, []semreg.CandidateID, semreg.EvidenceRef) {
		t.Helper()
		frame, a := publicationFrame(t, id, false, data)
		rows, err := EvaluateV108Publication(frame, a, held)
		if err != nil {
			t.Fatal(err)
		}
		return rows, Unstated(a.Template.CandidateID, rows), a.Template.Evidence[0]
	}
	// Clear frames of each identifier; bytes and bits the page leaves reserved
	// are set in them: warning bits 0x21 and 0x08 of 0x312 and the high nibbles
	// of bytes 6 and 7 of 0x323.
	const clear312, clear323 = "0000210801000000", "100000000000f0f0"

	t.Run("one frame alone gives no clear", func(t *testing.T) {
		for _, first := range []struct {
			id   uint32
			data string
		}{{0x312, clear312}, {0x323, clear323}} {
			rows, unstated, _ := evaluate(t, &V108Conditions{}, first.id, first.data)
			if rows[protection].Candidate != nil || rows[warning].Candidate != nil || len(unstated) != 2 {
				t.Fatalf("%#x alone: protection %+v warning %+v unstated %v", first.id, rows[protection].Candidate, rows[warning].Candidate, unstated)
			}
		}
	})
	t.Run("both clear", func(t *testing.T) {
		held := &V108Conditions{}
		_, _, first := evaluate(t, held, 0x312, clear312)
		rows, unstated, second := evaluate(t, held, 0x323, clear323)
		if symbolOf(rows, protection) != clear || symbolOf(rows, warning) != quiet || len(unstated) != 0 {
			t.Fatalf("protection %q warning %q unstated %v", symbolOf(rows, protection), symbolOf(rows, warning), unstated)
		}
		evidence := rows[protection].Candidate.Evidence
		if len(evidence) != 2 || !slices.Contains(evidence, first) || !slices.Contains(evidence, second) {
			t.Fatalf("clear evidence %+v, want both frames", evidence)
		}
		// The 0x312 row keeps its native word beside the condition.
		rows, _, _ = evaluate(t, held, 0x312, clear312)
		if rows[protection].Native == nil || symbolOf(rows, protection) != clear {
			t.Fatalf("0x312 protection %+v", rows[protection])
		}
	})
	t.Run("every documented bit reports", func(t *testing.T) {
		documented := []struct {
			id             uint32
			base           [8]byte
			index, mask    int
			element, other string
		}{
			{0x312, [8]byte{0, 0, 0, 0, 1}, 0, 0xff, protection, active},
			{0x312, [8]byte{0, 0, 0, 0, 1}, 1, 0xff, protection, active},
			{0x312, [8]byte{0, 0, 0, 0, 1}, 2, 0xde, warning, present},
			{0x312, [8]byte{0, 0, 0, 0, 1}, 3, 0xf7, warning, present},
			{0x323, [8]byte{16}, 4, 0xff, protection, active},
			{0x323, [8]byte{16}, 5, 0xff, protection, active},
			{0x323, [8]byte{16}, 6, 0x0f, protection, active},
			{0x323, [8]byte{16}, 7, 0x0f, warning, present},
		}
		for _, d := range documented {
			for bit := 0; bit < 8; bit++ {
				data := d.base
				data[d.index] |= 1 << bit
				held := &V108Conditions{}
				if d.id == 0x312 {
					evaluate(t, held, 0x323, clear323)
				} else {
					evaluate(t, held, 0x312, clear312)
				}
				rows, _, _ := evaluate(t, held, d.id, hex.EncodeToString(data[:]))
				got := symbolOf(rows, d.element)
				want := d.other
				if d.mask&(1<<bit) == 0 {
					want = map[string]string{protection: clear, warning: quiet}[d.element]
				}
				if got != want {
					t.Errorf("%#x byte %d bit %d: %q, want %q", d.id, d.index, bit, got, want)
				}
			}
		}
	})
	t.Run("a set bit in the other frame stands", func(t *testing.T) {
		held := &V108Conditions{}
		evaluate(t, held, 0x323, "1000000001000000")
		rows, unstated, _ := evaluate(t, held, 0x312, clear312)
		if rows[protection].Candidate != nil || rows[protection].Reason != heldElsewhere || len(unstated) != 0 {
			t.Fatalf("protection %+v unstated %v, want the earlier value to stand", rows[protection], unstated)
		}
		if symbolOf(rows, warning) != quiet {
			t.Fatalf("warning %q with both frames clear of warnings", symbolOf(rows, warning))
		}
		rows, _, _ = evaluate(t, held, 0x323, clear323)
		if symbolOf(rows, protection) != clear {
			t.Fatalf("protection %q after both frames cleared", symbolOf(rows, protection))
		}
	})
	t.Run("a rejected frame changes nothing", func(t *testing.T) {
		held := &V108Conditions{}
		evaluate(t, held, 0x312, clear312)
		if rows, _, _ := evaluate(t, held, 0x323, "0000000000000000"); len(rows) != 0 {
			t.Fatalf("cell count 0 admitted: %d rows", len(rows))
		}
		rows, _, _ := evaluate(t, held, 0x312, clear312)
		if rows[protection].Candidate != nil {
			t.Fatalf("protection %+v after a rejected 0x323", rows[protection].Candidate)
		}
	})
}

// TestMonitorStaticWorkModeStatesNoDirection pins that work mode 0, and a code
// the profile does not list, give no direction and are listed as stating none.
func TestMonitorStaticWorkModeStatesNoDirection(t *testing.T) {
	for _, c := range []struct{ data, direction string }{
		{"0000000000000000", ""}, {"0000000100000000", "discharging"}, {"0000000200000000", "charging"}, {"0000000700000000", ""},
	} {
		frame, a := publicationFrame(t, 0x04110005, true, c.data)
		rows, reason, err := EvaluateMonitorFrame(frame, a)
		if err != nil || reason != "" {
			t.Fatal(reason, err)
		}
		id := MonitorProfile + ".work_mode"
		if got := symbolOf(rows, id); got != c.direction {
			t.Errorf("%s: direction %q, want %q", c.data, got, c.direction)
		}
		if unstated := Unstated(a.Template.CandidateID, rows); (len(unstated) == 1) != (c.direction == "") {
			t.Errorf("%s: unstated %v", c.data, unstated)
		}
	}
}
