package driver

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/roweval"

	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/bms"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/link"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/pcs"
)

// publishedBy returns the storage elements the bindings give without a cell
// resource, which the driver does not configure.
func publishedBy(bindings ...[]roweval.BindingRow) []string {
	var out []string
	for _, list := range bindings {
		for _, b := range list {
			if b.Read != nil {
				out = append(out, string(b.Read.Fact.ID))
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// gatePublication returns, per profile, the elements the committed gate states
// as published: its emitted rows and its qualified pack observations.
func gatePublication(t *testing.T) map[string][]string {
	t.Helper()
	type rule struct {
		Target string `json:"target"`
	}
	var observations struct {
		Qualified []struct {
			Profile    string `json:"profile"`
			Power      rule   `json:"pack_power"`
			Operating  rule   `json:"operating"`
			Conditions struct {
				Protection rule `json:"protection"`
				Warning    rule `json:"warning"`
			} `json:"conditions"`
			Faults struct {
				Faults       rule `json:"faults"`
				ChargeFaults rule `json:"charge_faults"`
			} `json:"fault_lists"`
		} `json:"qualified_observations"`
	}
	if err := json.Unmarshal(readRepositoryFile(t, "mapping-gates", "growatt-bms-can-storage.json"), &observations); err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for _, profile := range committedGate(t).Profiles {
		out[profile.ID] = nil
		for _, f := range profile.Fields {
			if !f.Emitted {
				continue
			}
			if f.Disposition != "mapped" {
				t.Errorf("%s %s is emitted and %s", profile.ID, f.Source, f.Disposition)
			}
			out[profile.ID] = append(out[profile.ID], f.Element)
		}
	}
	for _, o := range observations.Qualified {
		for _, r := range []rule{o.Power, o.Operating, o.Conditions.Protection, o.Conditions.Warning, o.Faults.Faults, o.Faults.ChargeFaults} {
			if r.Target != "" {
				out[o.Profile] = append(out[o.Profile], r.Target)
			}
		}
	}
	for id, elements := range out {
		slices.Sort(elements)
		out[id] = slices.Compact(elements)
	}
	return out
}

// cellsOf is the voltage extremum bindings of the native rows with the prefix.
// The driver evaluates only these bindings of the cell tables.
func cellsOf(bindings []roweval.BindingRow, prefix string) []roweval.BindingRow {
	var out []roweval.BindingRow
	for _, b := range bindings {
		extremum := b.Read.Fact.ID == factCellMaximum || b.Read.Fact.ID == factCellMinimum
		if extremum && strings.HasPrefix(b.NativeID, prefix) {
			out = append(out, b)
		}
	}
	return out
}

// TestStorageGateStatesWhatTheDriverBindingsPublish compares each gate profile
// with the binding rows the factory evaluates for it.
func TestStorageGateStatesWhatTheDriverBindingsPublish(t *testing.T) {
	var monitor [][]roweval.BindingRow
	for identifier := uint32(0x04010000); identifier <= 0x04170000; identifier += 0x10000 {
		monitor = append(monitor, bms.MonitorTable(identifier).Bindings)
	}
	want := map[string][]string{
		"v1_04":        publishedBy(bms.V104PublicationBindings(), cellsOf(bms.CellBindings(), bms.Profile+".")),
		"v1_08":        publishedBy(bms.V108PublicationBindings(), cellsOf(bms.CellBindings(), bms.V108Profile+".")),
		"common":       publishedBy(bms.CommonTable(bms.ScopeMember).Bindings),
		"pcs_standard": publishedBy(pcs.BoundTable().Bindings, cellsOf(link.PCSBindings(), "growatt.bms.pcs.standard.319."), cellsOf(link.PCSBindings(), "growatt.bms.pcs.standard.327.")),
		"pcs_extended": publishedBy(pcs.BoundExtendedTable().Bindings, pcs.ExtendedCellBindings()),
		"pcs_gauge":    nil,
		"pcs_parallel": publishedBy(cellsOf(link.PCSBindings(), "growatt.bms.pcs.parallel.327.")),
		"link":         publishedBy(link.Bindings(), link.CellBindings()),
		"monitor":      publishedBy(monitor...),
	}
	got := gatePublication(t)
	if len(got) != len(want) {
		t.Fatalf("gate profiles %d, want %d", len(got), len(want))
	}
	for profile, elements := range want {
		if !slices.Equal(got[profile], elements) {
			t.Errorf("%s: gate publishes %v, driver binds %v", profile, got[profile], elements)
		}
	}
}

// TestPCSGaugeAndParallelFramesPublishNoStorageFact holds the gauge frames and
// the parallel frames 0x610 to 0x640 to the factory.
func TestPCSGaugeAndParallelFramesPublishNoStorageFact(t *testing.T) {
	parallel := standardPCS()
	parallel.Flavor, parallel.Bank, parallel.Release = "pcs-parallel", "parallel", "0011"
	for name, c := range map[string]struct {
		sel PCSSelection
		ids []uint32
	}{
		"gauge":    {standardPCS(), []uint32{0x315, 0x316, 0x317, 0x318}},
		"parallel": {parallel, []uint32{0x610, 0x620, 0x630, 0x640}},
	} {
		t.Run(name, func(t *testing.T) {
			raw, err := marshalProject(Options{Profile: ProfilePCS, CacheAge: time.Second, PCS: &c.sel})
			if err != nil {
				t.Fatal(err)
			}
			got := replayedStorage(t, name, string(raw),
				stdReplayFrame(c.ids[0], 0x02, 0x30, 0x01, 0x02, 0x03, 0xE9, 0x22, 0x0A),
				stdReplayFrame(c.ids[1], 0x02, 0x30, 0x01, 0x02, 0x03, 0xE9, 0x22, 0x0A),
				stdReplayFrame(c.ids[2], 0x02, 0x30, 0x01, 0x02, 0x03, 0xE9, 0x22, 0x0A),
				stdReplayFrame(c.ids[3], 0x02, 0x30, 0x01, 0x02, 0x03, 0xE9, 0x22, 0x0A))
			if len(got) != 0 {
				t.Fatalf("published %v", got)
			}
		})
	}
}
