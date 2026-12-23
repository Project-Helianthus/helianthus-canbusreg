package driver

import (
	"reflect"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/catalog"
)

func TestFactoryDescriptorCoversEveryGrowattStorageSelector(t *testing.T) {
	const (
		v104Family    = "growatt-bms-can-v104"
		pcsFamily     = "growatt-bms-can-pcs"
		linkFamily    = "growatt-bms-can-link"
		v108Family    = "growatt-bms-can-v108"
		commonFamily  = "growatt-bms-can-common"
		monitorFamily = "growatt-bms-can-monitor"
	)
	standard, extended, parallel := standardPCS(), extendedRouteSelection(), standardPCS()
	parallel.Flavor, parallel.Bank, parallel.Release = "pcs-parallel", "parallel", "0011"
	cases := []struct {
		id, selector, family string
		options              Options
	}{
		{"v1_04", "growatt.bms.low_voltage.can.v1_04", v104Family, Options{Profile: ProfileV104}},
		{"v1_08", "growatt.bms.low_voltage.can.v1_08", v108Family, Options{Profile: ProfileV108}},
		{"common", "growatt.bms.low_voltage.can.common_projection.v1", commonFamily, Options{Profile: ProfileCommon, Selection: &CommonSelection{Flavor: "pcs-standard", ProjectCode: "QAAA", Release: "0006", Direction: "bms-to-pcs", Scope: "local", Bank: "ordinary", Endpoint: "coordinator", Epoch: 1}}},
		{"monitor", "growatt.bms.low_voltage.can.addressed_monitor.v1", monitorFamily, Options{Profile: ProfileMonitor}},
		{"pcs_standard", "growatt.bms.low_voltage.can.pcs.standard", pcsFamily, Options{Profile: ProfilePCS, PCS: &standard}},
		{"pcs_extended", "growatt.bms.low_voltage.can.pcs.extended", pcsFamily, Options{Profile: ProfilePCS, PCS: &extended}},
		// Gauge telemetry uses 0x316 under the standard PCS selection.
		{"pcs_gauge", "growatt.bms.low_voltage.can.pcs.gauge", pcsFamily, Options{Profile: ProfilePCS, PCS: &standard}},
		{"pcs_parallel", "growatt.bms.low_voltage.can.pcs.parallel", pcsFamily, Options{Profile: ProfilePCS, PCS: &parallel}},
		{"link", "growatt.bms.low_voltage.can.link", linkFamily, Options{Profile: ProfileLINK, Sources: twoSources()[:1]}},
	}
	gate := committedGate(t)
	if len(gate.Profiles) != len(cases) {
		t.Fatalf("gate has %d profiles, covered %d", len(gate.Profiles), len(cases))
	}
	factory := NewFactory()
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			if got, err := gate.selectorOf(tc.id); err != nil || got != tc.selector {
				t.Fatalf("gate selector %q, want %q (%v)", got, tc.selector, err)
			}
			if profile := tc.options.Profile; profile == ProfileV104 || profile == ProfilePCS || profile == ProfileLINK {
				tc.options.CacheAge = time.Second
			}
			raw, err := marshalProject(tc.options)
			if err != nil {
				t.Fatal(err)
			}
			plans, err := factory.Plan(config(tc.id, `{"interface":"can0"}`, string(raw)))
			if err != nil || len(plans) != 1 || string(plans[0].Instance) != tc.id {
				t.Fatalf("configured profile %q: plans %v, error %v", tc.options.Profile, plans, err)
			}
			if got := factory.planned[plans[0].Instance].Options.Profile; string(got) != tc.family {
				t.Fatalf("configured profile %q, want family %q", got, tc.family)
			}
			if err := coversGate(factory.Descriptor(), tc.family, gate); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestFactoryDeclaresPCSAndLINKWithTheirOwnEvidence(t *testing.T) {
	descriptor := NewFactory().Descriptor()
	for _, id := range []string{"growatt-bms-can-pcs", "growatt-bms-can-link"} {
		t.Run(id, func(t *testing.T) {
			if err := coversGate(descriptor, id, committedGate(t)); err != nil {
				t.Fatal(err)
			}
			for _, got := range descriptor.Families {
				if got.FamilyID != id {
					continue
				}
				if want := committedFamily(t, id+".json"); !reflect.DeepEqual(got, want) {
					t.Fatalf("family differs from the committed document:\n got %+v\nwant %+v", got, want)
				}
				if got.State != "qualified" || got.Reason != catalog.ReasonDeclaredBySpecification ||
					got.Composition != catalog.CompositionNotComposed || got.CompositionVerified ||
					got.Module != "" || got.Version != "" || got.Verification != catalog.VerificationNotTestedOnHardware ||
					got.NativeOwner != "Project-Helianthus/helianthus-canbusreg" {
					t.Fatalf("unexpected family declaration: %+v", got)
				}
			}
		})
	}
}

// A LINK pack fact is the pack of the sending module. The 0x1806 frame numbers
// the cell of the lowest voltage and none for the highest, so the lowest is the
// one cell value LINK publishes.
func TestLINKStorageGatePublishesModulePackFactsAndTheNumberedCell(t *testing.T) {
	var maximumCell, minimumCell, moduleVoltage bool
	for _, profile := range committedGate(t).Profiles {
		if profile.ID != "link" {
			continue
		}
		for _, field := range profile.Fields {
			if field.Emitted && field.Dimension != "pack" && field.Source != "minimum_cell_voltage" {
				t.Errorf("LINK gate emits %s on %s", field.Source, field.Dimension)
			}
			switch field.Source {
			case "maximum_cell_voltage":
				maximumCell = field.Frame == "0x1806" && field.Element == "" && field.Dimension == "cell" &&
					field.Disposition == "not_admitted" && field.Reason == "frame_states_no_index_for_the_maximum_cell" && !field.Emitted
			case "minimum_cell_voltage":
				minimumCell = field.Frame == "0x1806" && field.Element == "storage.cell.voltage_minimum" &&
					field.Dimension == "cell" && field.Disposition == "mapped" && field.Emitted
			case "module_voltage":
				moduleVoltage = field.Frame == "0x1805" && field.Element == "storage.pack.voltage" &&
					field.Dimension == "pack" && field.Disposition == "mapped" && field.Emitted
			}
		}
	}
	if !maximumCell || !minimumCell || !moduleVoltage {
		t.Fatalf("LINK gate maximum cell %t, minimum cell %t, module voltage %t", maximumCell, minimumCell, moduleVoltage)
	}
}

func TestPCSGaugeCycleCountUsesTheStandardPCSSelection(t *testing.T) {
	frame := nsEvidence(t, "can0", 1, 1, time.Millisecond, 0x316, false,
		[]byte{0x13, 0x88, 0x00, 0x2a, 0x00, 0x35, 0x00, 0x43})
	rows := gaugeCells(t, "pcs-gauge", pcsSelectionJSON, openText(1), frame)
	assertNativeQuantity(t, rows["growatt.bms.pcs.standard.316.l2.cycles"], "5.3")
}
