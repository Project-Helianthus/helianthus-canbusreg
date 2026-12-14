package driver

import (
	"reflect"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/catalog"
)

func TestFactoryDescriptorCoversEveryGrowattStorageSelector(t *testing.T) {
	const (
		v104Family = "growatt-bms-can-v104"
		pcsFamily  = "growatt-bms-can-pcs"
		linkFamily = "growatt-bms-can-link"
	)
	standard, extended, parallel := standardPCS(), extendedRouteSelection(), standardPCS()
	parallel.Flavor, parallel.Bank, parallel.Release = "pcs-parallel", "parallel", "0011"
	cases := []struct {
		id, selector, family string
		options              Options
	}{
		{"v1_04", "growatt.bms.low_voltage.can.v1_04", v104Family, Options{Profile: ProfileV104}},
		{"pcs_standard", "growatt.bms.low_voltage.can.pcs.standard", pcsFamily, Options{Profile: ProfilePCS, PCS: &standard}},
		{"pcs_extended", "growatt.bms.low_voltage.can.pcs.extended", pcsFamily, Options{Profile: ProfilePCS, PCS: &extended}},
		// Gauge telemetry uses 0x316 under the standard PCS selection.
		{"pcs_gauge", "growatt.bms.low_voltage.can.pcs.gauge", pcsFamily, Options{Profile: ProfilePCS, PCS: &standard}},
		{"pcs_parallel", "growatt.bms.low_voltage.can.pcs.parallel", pcsFamily, Options{Profile: ProfilePCS, PCS: &parallel}},
		// LINK's mapped cell quantities stay on the cell dimension even when the gate emits no fields.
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
			tc.options.CacheAge = time.Second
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

func TestLINKStorageGateMapsCellsWithoutEmittingModulePackFacts(t *testing.T) {
	var cellExtremum, moduleVoltage bool
	for _, profile := range committedGate(t).Profiles {
		if profile.ID != "link" {
			continue
		}
		for _, field := range profile.Fields {
			if field.Emitted {
				t.Errorf("LINK gate emits %s", field.Source)
			}
			switch field.Source {
			case "maximum_cell_voltage":
				cellExtremum = field.Frame == "0x1806" && field.Element == "storage.cell.voltage_maximum" &&
					field.Dimension == "cell" && field.Disposition == "mapped"
			case "module_voltage":
				moduleVoltage = field.Frame == "0x1805" && field.Element == "" && field.Dimension == "module" &&
					field.Disposition == "not_admitted" && field.Reason == "module_report_is_not_the_pack"
			}
		}
	}
	if !cellExtremum || !moduleVoltage {
		t.Fatalf("LINK gate mapped cell extremum: %t, excluded module voltage: %t", cellExtremum, moduleVoltage)
	}
}

func TestPCSGaugeCycleCountUsesTheStandardPCSSelection(t *testing.T) {
	frame := nsEvidence(t, "can0", 1, 1, time.Millisecond, 0x316, false,
		[]byte{0x13, 0x88, 0x00, 0x2a, 0x00, 0x35, 0x00, 0x43})
	rows := gaugeCells(t, "pcs-gauge", pcsSelectionJSON, openText(1), frame)
	assertNativeQuantity(t, rows["growatt.bms.pcs.standard.316.l2.cycles"], "5.3")
}
