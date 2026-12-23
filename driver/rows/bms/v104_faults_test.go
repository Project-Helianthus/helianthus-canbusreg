package bms

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/storage"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/roweval"
)

const (
	faultsFact       = semreg.DefinitionID("storage.status.faults")
	chargeFaultsFact = semreg.DefinitionID("storage.status.charge_faults")
)

// protectionFrame is the data of one admitted 0x312 frame: the two protection
// bytes, the two warning bytes, one pack and sixteen cells.
func protectionFrame(protection0, protection1, warning0, warning1 byte) string {
	return fmt.Sprintf("%02X%02X%02X%02X01000010", protection0, protection1, warning0, warning1)
}

func protectionEvaluations(t *testing.T, data string) map[string]roweval.Evaluation {
	t.Helper()
	frame, raw := commonFrame(t, 0x312, data)
	evals, err := EvaluateV104Publication(frame, acquired(raw, storageRoles(t)))
	if err != nil {
		t.Fatal(err)
	}
	return evals
}

// requireFaultList checks one list: its key, its members in order and that the
// pinned storage validator admits it.
func requireFaultList(t *testing.T, evals map[string]roweval.Evaluation, name string, fact semreg.DefinitionID, want []string) {
	t.Helper()
	ev := evals[Profile+"."+name]
	c := ev.Candidate
	if c == nil || c.Value == nil {
		t.Fatalf("%s has no candidate: reason %q %s", name, ev.Reason, ev.Detail)
	}
	if c.Key.FactID != fact {
		t.Fatalf("%s is fact %s, want %s", name, c.Key.FactID, fact)
	}
	if c.Value.Kind != semreg.ValueSymbols || c.Value.Symbols == nil {
		t.Fatalf("%s is not a symbol set: %+v", name, c.Value)
	}
	got := []string{}
	for _, s := range c.Value.Symbols {
		if s.Namespace != fact || !s.Known {
			t.Fatalf("%s member %+v", name, s)
		}
		got = append(got, s.Token)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%s = %v, want %v", name, got, want)
	}
	if err := c.Value.Validate(); err != nil {
		t.Fatalf("%s value: %v", name, err)
	}
	if err := storage.New().ValidateFact(c.Key, c.Value); err != nil {
		t.Fatalf("%s is refused by the storage pack: %v", name, err)
	}
	if ev.Native != nil {
		t.Fatalf("%s adds a native member %s", name, ev.Native.RowID)
	}
}

func requireStatus(t *testing.T, evals map[string]roweval.Evaluation, row, fact, state string) {
	t.Helper()
	c := evals[Profile+"."+row].Candidate
	if c == nil || c.Value == nil || c.Value.Symbol == nil {
		t.Fatalf("%s has no symbol candidate", row)
	}
	want := semreg.Symbol{Namespace: semreg.DefinitionID(fact), Token: fact + "." + state, Known: true}
	if string(c.Key.FactID) != fact || *c.Value.Symbol != want {
		t.Fatalf("%s = %s %+v, want %+v", row, c.Key.FactID, *c.Value.Symbol, want)
	}
}

func TestV104ProtectionBitGivesItsFault(t *testing.T) {
	// Each entry is one protection bit of the page, by its byte and bit number.
	cases := []struct {
		row          string
		byteIndex    int
		bit          uint
		faults       string
		chargeFaults []string
	}{
		{"protection_soft_start_failure", 0, 0, "unspecified", []string{}},
		{"protection_module_undervoltage", 0, 1, "unspecified", []string{"battery_under_voltage"}},
		{"protection_module_overvoltage", 0, 2, "unspecified", []string{"battery_over_voltage"}},
		{"protection_cell_undervoltage", 0, 3, "unspecified", []string{"battery_under_voltage"}},
		{"protection_cell_overvoltage", 0, 4, "unspecified", []string{"battery_over_voltage"}},
		{"protection_short_circuit_discharge", 0, 5, "unspecified", []string{}},
		{"protection_charge_overcurrent", 0, 6, "unspecified", []string{"unspecified"}},
		{"protection_discharge_overcurrent", 0, 7, "unspecified", []string{}},
		{"protection_delta_voltage_failure", 1, 2, "unspecified", []string{}},
		{"protection_system_error", 1, 3, "unspecified", []string{}},
		{"protection_charge_undertemperature", 1, 4, "under_temperature", []string{"battery_too_cold"}},
		{"protection_discharge_undertemperature", 1, 5, "under_temperature", []string{}},
		{"protection_charge_overtemperature", 1, 6, "over_temperature", []string{"battery_too_hot"}},
		{"protection_discharge_overtemperature", 1, 7, "over_temperature", []string{}},
	}

	// The table above lists every protection bit row the profile has.
	var named, listed []string
	for _, row := range V104Table().Native {
		if name := rowName(row.ID); strings.HasPrefix(name, "protection_") && name != "protection_flags" {
			named = append(named, name)
		}
	}
	for _, c := range cases {
		listed = append(listed, c.row)
	}
	slices.Sort(named)
	slices.Sort(listed)
	if !slices.Equal(named, listed) {
		t.Fatalf("protection rows %v, cases %v", named, listed)
	}

	for _, c := range cases {
		t.Run(c.row, func(t *testing.T) {
			var protection [2]byte
			protection[c.byteIndex] = 1 << c.bit
			evals := protectionEvaluations(t, protectionFrame(protection[0], protection[1], 0, 0))
			bit := evals[Profile+"."+c.row].Native
			if bit == nil || bit.Value == nil || bit.Value.Quantity == nil || bit.Value.Quantity.Number.Coefficient != "1" {
				t.Fatalf("the frame does not set %s: %+v", c.row, bit)
			}
			requireFaultList(t, evals, "faults", faultsFact, []string{c.faults})
			requireFaultList(t, evals, "charge_faults", chargeFaultsFact, c.chargeFaults)
			requireStatus(t, evals, "protection_flags", "storage.status.protection", "active")
			requireStatus(t, evals, "warning_flags", "storage.status.warning", "clear")
		})
	}
}

func TestV104ProtectionBitsOfOneKindGiveOneEntry(t *testing.T) {
	cases := []struct {
		name                     string
		protection0, protection1 byte
		faults, chargeFaults     []string
	}{
		{"both over-temperatures", 0, 0xC0, []string{"over_temperature"}, []string{"battery_too_hot"}},
		{"both under-temperatures", 0, 0x30, []string{"under_temperature"}, []string{"battery_too_cold"}},
		{"cell and module over-voltage", 0x14, 0, []string{"unspecified"}, []string{"battery_over_voltage"}},
		{"cell and module under-voltage", 0x0A, 0, []string{"unspecified"}, []string{"battery_under_voltage"}},
		{"two other protections", 0x21, 0, []string{"unspecified"}, []string{}},
		{"every bit", 0xFF, 0xFF,
			[]string{"over_temperature", "under_temperature", "unspecified"},
			[]string{"battery_over_voltage", "battery_too_cold", "battery_too_hot", "battery_under_voltage", "unspecified"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			evals := protectionEvaluations(t, protectionFrame(c.protection0, c.protection1, 0, 0))
			requireFaultList(t, evals, "faults", faultsFact, c.faults)
			requireFaultList(t, evals, "charge_faults", chargeFaultsFact, c.chargeFaults)
			requireStatus(t, evals, "protection_flags", "storage.status.protection", "active")
		})
	}
}

func TestV104NoProtectionBitGivesEmptyFaultLists(t *testing.T) {
	cases := []struct {
		name                                         string
		protection0, protection1, warning0, warning1 byte
		warning                                      string
	}{
		{"nothing set", 0, 0, 0, 0, "clear"},
		{"every warning bit", 0, 0, 0xFF, 0xFF, "present"},
		{"the two bits without a meaning", 0, 0x03, 0, 0, "clear"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			evals := protectionEvaluations(t, protectionFrame(c.protection0, c.protection1, c.warning0, c.warning1))
			requireFaultList(t, evals, "faults", faultsFact, []string{})
			requireFaultList(t, evals, "charge_faults", chargeFaultsFact, []string{})
			requireStatus(t, evals, "protection_flags", "storage.status.protection", "clear")
			requireStatus(t, evals, "warning_flags", "storage.status.warning", c.warning)
		})
	}
}

// TestV104FaultListsFollowTheirPackAndCandidate varies each part of the
// identity of a list: the fact, the configured pack, the candidate identifier
// and the revision. A later reading with the same pack and identifier has the
// same key, so it replaces the earlier list.
func TestV104FaultListsFollowTheirPackAndCandidate(t *testing.T) {
	read := func(data, pack string, candidate semreg.CandidateID, revision semreg.Uint64) map[string]roweval.Evaluation {
		frame, raw := commonFrame(t, 0x312, data)
		a := acquired(raw, storageRoles(t))
		a.Coordinates = map[string]string{packSlot: pack}
		a.Template.CandidateID, a.Template.Revision = candidate, revision
		evals, err := EvaluateV104Publication(frame, a)
		if err != nil {
			t.Fatal(err)
		}
		return evals
	}
	faulty, clear := protectionFrame(0, 0x40, 0, 0), protectionFrame(0, 0, 0, 0)
	for _, name := range []string{"faults", "charge_faults"} {
		for _, pack := range []string{"pack.site-a", "pack.site-b"} {
			for _, candidate := range []semreg.CandidateID{"candidate.one", "candidate.two"} {
				before := read(faulty, pack, candidate, "7")[Profile+"."+name].Candidate
				after := read(clear, pack, candidate, "8")[Profile+"."+name].Candidate
				if before == nil || after == nil {
					t.Fatalf("%s %s %s: missing candidate", name, pack, candidate)
				}
				for _, c := range []*semreg.FactCandidate{before, after} {
					if string(c.Key.FactID) != "storage.status."+name || len(c.Key.Dimensions) != 1 ||
						c.Key.Dimensions[0].Value.Text == nil || *c.Key.Dimensions[0].Value.Text != pack {
						t.Fatalf("%s key %+v, want pack %s", name, c.Key, pack)
					}
					if want := candidate + "." + semreg.CandidateID(name); c.CandidateID != want {
						t.Fatalf("candidate %s, want %s", c.CandidateID, want)
					}
				}
				if before.Revision != "7" || after.Revision != "8" {
					t.Fatalf("%s revisions %s and %s", name, before.Revision, after.Revision)
				}
				if len(before.Value.Symbols) != 1 || after.Value.Symbols == nil || len(after.Value.Symbols) != 0 {
					t.Fatalf("%s: %+v then %+v", name, before.Value, after.Value)
				}
			}
		}
	}
}

func TestV104FaultListsNeedAnAdmittedProtectionFrameAndAPack(t *testing.T) {
	absent := func(t *testing.T, evals map[string]roweval.Evaluation) {
		t.Helper()
		for id, ev := range evals {
			if ev.Candidate != nil && (ev.Candidate.Key.FactID == faultsFact || ev.Candidate.Key.FactID == chargeFaultsFact) {
				t.Fatalf("%s published a fault list", id)
			}
		}
	}
	for name, c := range map[string]struct {
		id   uint32
		data string
	}{
		"no pack counted":  {0x312, "FFFF000000000010"},
		"no cells counted": {0x312, "FFFF000001000000"},
		"limits frame":     {0x311, "FFFF000001000010"},
		"measurements":     {0x313, "FFFF000001003232"},
	} {
		t.Run(name, func(t *testing.T) {
			frame, raw := commonFrame(t, c.id, c.data)
			evals, err := EvaluateV104Publication(frame, acquired(raw, storageRoles(t)))
			if err != nil {
				t.Fatal(err)
			}
			absent(t, evals)
		})
	}
	t.Run("no configured pack", func(t *testing.T) {
		frame, raw := commonFrame(t, 0x312, protectionFrame(0, 0x40, 0, 0))
		a := acquired(raw, storageRoles(t))
		a.Coordinates = map[string]string{packSlot: ""}
		evals, err := EvaluateV104Publication(frame, a)
		if err != nil {
			t.Fatal(err)
		}
		absent(t, evals)
	})
}
