package driver

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus"

	canbusreg "github.com/Project-Helianthus/helianthus-canbusreg"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/pcs"
)

// pageNames is the table of the section "Defined condition names" of the PCS and
// LINK protocol pages. pageSecondOnly marks the indices the page gives to the
// QAAa9011 dictionary only.
var pageNames = map[int]string{
	0: "Cell overvoltage — condition 0", 1: "Cell overvoltage — condition 1",
	2: "Cell undervoltage — condition 2", 3: "Cell undervoltage — condition 3",
	4: "Cell-voltage spread high — condition 4", 5: "Cell-voltage spread high — condition 5",
	6: "Pack overvoltage — condition 6", 7: "Pack overvoltage — condition 7",
	8: "Pack undervoltage — condition 8", 9: "Pack undervoltage — condition 9",
	11: "Reported SOC low",
	12: "Cell temperature high — condition 12", 13: "Cell temperature high — condition 13",
	14: "Cell temperature low — condition 14", 15: "Cell temperature low — condition 15",
	16: "Cell-temperature spread high — condition 16", 17: "Cell-temperature spread high — condition 17",
	20: "Discharge current high — condition 20", 21: "Discharge current high — condition 21",
	22: "Charge current high — condition 22", 23: "Charge current high — condition 23",
	30: "Cell-voltage plausibility",
	31: "Current zero-offset calibration out of range",
	33: "Cell temperature high — condition 33", 34: "Cell temperature high — condition 34",
	35: "Measurement acquisition communication failure",
	38: "Nonvolatile storage access failure",
	39: "Charging current while a low-temperature condition is active",
	40: "Cell temperature low — condition 40", 41: "Cell temperature low — condition 41",
	42:  "Pack-voltage consistency difference",
	44:  "Configuration record failure",
	45:  "Hardware status condition",
	52:  "Output-port overvoltage",
	57:  "Charging current high — additional condition",
	58:  "Discharging current high — additional condition",
	60:  "Pack voltage exceeds port voltage",
	61:  "Port voltage exceeds pack voltage",
	62:  "Maximum cell voltage high",
	91:  "Parallel discovery/association timeout",
	93:  "Parallel peer-word spread in 61X.B4–B5",
	102: "LINK member serial conflict", 103: "Parallel member serial conflict",
	128: "Startup integrity check A failed",
	129: "Algorithm status condition — condition 129", 130: "Algorithm status condition — condition 130",
	131: "Adjacent member state mismatch",
	133: "Startup integrity check B failed",
	134: "Measurement status flag set",
	135: "Pack/port voltage difference with hardware status",
}

var pageSecondOnly = map[int]bool{31: true, 35: true, 91: true, 93: true, 102: true, 103: true, 128: true, 131: true, 133: true, 134: true, 135: true}

type pageDictionary struct {
	project, release, choice string
	second                   bool
	count                    int
}

var pageDictionaries = []pageDictionary{
	{project: "QAAA", release: "0011", count: 134},
	{project: "QAAa", release: "9011", choice: "release11", second: true, count: 136},
}

func (d pageDictionary) name(index int) string {
	if index >= d.count || pageSecondOnly[index] && !d.second {
		return ""
	}
	return pageNames[index]
}

// word is the raw selected word of an index, from the page's numeric dictionary.
func (d pageDictionary) word(index int) uint16 {
	n := 1000 + index
	if !d.second {
		return uint16(n/1000<<12 | n/100%10<<8 | n/10%10<<4 | n%10)
	}
	if index > 130 {
		return []uint16{1185, 1151, 1161, 1181, 1188}[index-131]
	}
	return uint16(n)
}

// summaryText is the text of a summary bit with the page's possible indices.
func (d pageDictionary) summaryText(indices []int) string {
	if len(indices) == 1 {
		return d.name(indices[0])
	}
	texts := make([]string, len(indices))
	for n, index := range indices {
		if texts[n] = d.name(index); texts[n] == "" {
			texts[n] = "condition " + strconv.Itoa(index)
		}
	}
	return strings.Join(texts, " OR ") + "; cause not determined"
}

// pageSummary is the release-11 column of the page's summary tables. The bit
// A/12 is "41 OR state-gated 40".
var pageSummary = map[uint32]map[string][]int{
	0x312: {
		"A/1": {9}, "A/2": {7}, "A/3": {3}, "A/4": {1, 62}, "A/5": {24}, "A/6": {23, 49, 88, 97}, "A/7": {21, 24},
		"A/10": {5}, "A/11": {87, 90, 128, 133}, "A/12": {40, 41}, "A/13": {15}, "A/14": {34}, "A/15": {13},
		"B/1": {8}, "B/2": {6}, "B/3": {2}, "B/4": {0, 98}, "B/6": {22, 89}, "B/7": {20}, "B/12": {40},
		"B/13": {14}, "B/14": {33}, "B/15": {12},
	},
	0x323: {
		"B4/2": {25, 83}, "B4/3": {27, 28, 29}, "B4/4": {38}, "B4/5": {35}, "B4/6": {30}, "B4/7": {31},
		"B5/0": {42}, "B5/1": {43}, "B5/2": {44}, "B5/3": {45}, "B5/4": {48}, "B5/5": {49}, "B5/6": {51},
		"B6/0": {53}, "B6/1": {39, 54}, "B6/2": {55}, "B6/3": {56}, "B6/4": {84}, "B6/5": {88, 97},
		"B7/2": {57}, "B7/3": {58}, "B7/4": {85}, "B7/5": {89},
	},
}

// readNamed reads one member and requires the name, or no name member at all.
func readNamed(t *testing.T, reg *memRegistry, local, value, name string) {
	t.Helper()
	var raw map[string]json.RawMessage
	readJSON(t, reg, local, &raw)
	got := readReading(t, reg, local)
	if _, present := raw["name"]; present != (name != "") || got.Name != name || got.Value == nil || *got.Value != value {
		t.Fatalf("%s: %+v value %v, want value %s name %q", local, got, got.Value, value, name)
	}
}

func namedValue(n int) string {
	text, exponent := strconv.Itoa(n), 0
	for n != 0 && strings.HasSuffix(text, "0") {
		text, exponent = text[:len(text)-1], exponent+1
	}
	if exponent != 0 {
		text += "e" + strconv.Itoa(exponent)
	}
	return text
}

func TestNamespaceLINKFaultAndSelectedCodeNames(t *testing.T) {
	const prefix = "growatt.bms.link."
	inst, reg := registerPlanned(t, "link-names", "can0", linkOptions(fineSourceList(), "["+openText(1)+","+openText(1)+"]"))
	sequence := uint64(0)
	observe := func(id uint32, data []byte) {
		sequence++
		inst.observeNamespace(nsEvidence(t, "can0", 1, sequence, time.Duration(sequence)*time.Millisecond, id, true, data))
	}
	for _, source := range []struct {
		address    uint32
		dictionary pageDictionary
	}{{2, pageDictionaries[0]}, {1, pageDictionaries[1]}} {
		d, suffix := source.dictionary, fmt.Sprintf(".%02X", source.address)
		for index := 0; index < 192; index++ {
			data := make([]byte, 8)
			data[index%64/8] = 1 << (index % 8)
			observe((0x1850+uint32(index/64))<<16|0xF400|source.address, data)
			readNamed(t, reg, prefix+"current_fault_"+strconv.Itoa(index)+suffix, "1", d.name(index))
			// The name belongs to the member, so it stays on a clear bit.
			observe((0x1850+uint32(index/64))<<16|0xF400|source.address, make([]byte, 8))
			readNamed(t, reg, prefix+"current_fault_"+strconv.Itoa(index)+suffix, "0", d.name(index))
		}
		for index := 0; index < d.count; index++ {
			other := d.count - 1 - index
			data := make([]byte, 8)
			binary.LittleEndian.PutUint16(data, d.word(index))
			binary.LittleEndian.PutUint16(data[2:], d.word(other))
			observe(0x1853F400|source.address, data)
			readNamed(t, reg, prefix+"selected_a"+suffix, namedValue(int(d.word(index))), d.name(index))
			readNamed(t, reg, prefix+"selected_a_index"+suffix, namedValue(index), d.name(index))
			readNamed(t, reg, prefix+"selected_b"+suffix, namedValue(int(d.word(other))), d.name(other))
			readNamed(t, reg, prefix+"selected_b_index"+suffix, namedValue(other), d.name(other))
		}
		// A rejected word keeps the last index together with its name. A zero
		// word selects no code and has no name.
		data := make([]byte, 8)
		binary.LittleEndian.PutUint16(data, d.word(57))
		observe(0x1853F400|source.address, data)
		readNamed(t, reg, prefix+"selected_a_index"+suffix, "57", "Charging current high — additional condition")
		binary.LittleEndian.PutUint16(data, 0xFFFF)
		observe(0x1853F400|source.address, data)
		readNamed(t, reg, prefix+"selected_a_index"+suffix, "57", "Charging current high — additional condition")
		if got := readReading(t, reg, prefix+"selected_a_index"+suffix); got.Validity != "invalid" {
			t.Fatalf("rejected index %+v", got)
		}
		readNamed(t, reg, prefix+"selected_a"+suffix, namedValue(0xFFFF), "")
		observe(0x1853F400|source.address, make([]byte, 8))
		readNamed(t, reg, prefix+"selected_a"+suffix, "0", "")
	}
}

func pcsNamedOptions(d pageDictionary) string {
	selection := strings.Replace(pcsSelectionJSON, `"project_code":"QAAA","release":"0006"`, `"project_code":"`+d.project+`","release":"`+d.release+`","choice":"`+d.choice+`"`, 1)
	return `{"profile":"growatt-bms-can-pcs","cache_age":1000000000,"pcs":` + selection + `,"context":[` + openText(1) + `]}`
}

func TestNamespacePCSSummaryBitNames(t *testing.T) {
	for _, d := range pageDictionaries {
		t.Run(d.project, func(t *testing.T) {
			inst, reg := registerPlanned(t, "pcs-summary-names", "can0", pcsNamedOptions(d))
			sequence := uint64(0)
			for frame, bits := range pageSummary {
				for key, indices := range bits {
					word, number, _ := strings.Cut(key, "/")
					bit, err := strconv.Atoi(number)
					if err != nil {
						t.Fatal(err)
					}
					offset := map[string]int{"A": 0, "B": 16, "B4": 32, "B5": 40, "B6": 48, "B7": 56}[word] + bit
					data := make([]byte, 8)
					data[offset/8] = 1 << (offset % 8)
					local := fmt.Sprintf("growatt.bms.pcs.standard.%X.%s", frame, key)
					for _, value := range []string{"1", "0"} {
						sequence++
						inst.observeNamespace(nsEvidence(t, "can0", 1, sequence, time.Duration(sequence)*time.Millisecond, frame, false, data))
						want := ""
						if value == "1" {
							want = d.summaryText(indices)
						}
						readNamed(t, reg, local, value, want)
						clear(data)
					}
				}
			}
		})
	}
}

func TestNamespacePCSRetainedFaultBitNames(t *testing.T) {
	for _, d := range pageDictionaries {
		t.Run(d.project, func(t *testing.T) {
			inst, reg := registerPlanned(t, "pcs-retained-names", "can0", pcsNamedOptions(d))
			for index := 0; index < 112; index++ {
				frame := uint32(0x318 - index/64)
				data := make([]byte, 8)
				data[index%64/8] = 1 << (index % 8)
				inst.observeNamespace(nsEvidence(t, "can0", 1, uint64(index+1), time.Duration(index+1)*time.Millisecond, frame, false, data))
				readNamed(t, reg, fmt.Sprintf("growatt.bms.pcs.standard.%X.other.retained_fault_bit_%d", frame, index), "1", d.name(index))
			}
			// No reporting member is configured for 0x333, so no word is read
			// under a dictionary and no member of it has a name.
			inst.observeNamespace(nsEvidence(t, "can0", 1, 200, 200*time.Millisecond, 0x333, false, []byte{0, 1, 0x10, 0x57, 0x10, 0x57, 0, 0}))
			for _, field := range []string{"dtc_a", "dtc_b", "dtc_a_index", "dtc_b_index"} {
				if got := readReading(t, reg, "growatt.bms.pcs.standard.333."+field); got.Name != "" || got.Value != nil {
					t.Fatalf("%s %+v", field, got)
				}
			}
		})
	}
}

func TestNamespaceExtendedFaultBitsHaveNoName(t *testing.T) {
	// The extended selection admits no dictionary, so the page names no bit.
	inst := planRoute(t, "extended-names", extendedRouteSelection())
	reg := &memRegistry{}
	if err := inst.registerNamespace(reg); err != nil {
		t.Fatal(err)
	}
	full := []byte{255, 255, 255, 255, 255, 255, 255, 255}
	for n, frame := range []uint32{0x1907, 0x1908} {
		inst.observeNamespace(nsEvidence(t, "can0", 1, uint64(n+1), time.Duration(n+1)*time.Millisecond, frame<<16|0xF202, true, full))
		for index := n * 64; index < n*64+64; index++ {
			readNamed(t, reg, fmt.Sprintf("growatt.bms.pcs.extended19.%X.current_fault_bit_%d", frame, index), "1", "")
		}
	}
}

func TestPCSRowResultsCarryDecoderNames(t *testing.T) {
	// The driver evaluates neither these selected words nor the QAAA0006
	// summary, so the rows are read from their results.
	identity, err := canbus.NewInterfaceIdentity("can0", 1)
	if err != nil {
		t.Fatal(err)
	}
	input := func(spec canbusreg.SelectionSpec, id uint32, extended bool, data []byte) (canbusreg.Selection, canbusreg.LINKInput) {
		s, err := canbusreg.NewSelection(spec)
		if err != nil {
			t.Fatal(err)
		}
		return s, linkContext(spec, nsEvidence(t, "can0", 1, 1, time.Millisecond, id, extended, data))
	}
	for _, d := range pageDictionaries {
		for _, family := range []struct {
			flavor, bank, token string
			id                  uint32
			offset, at          int
		}{
			{"pcs-standard", "ordinary", "pcs.standard.333", 0x333, 2, 2},
			{"pcs-parallel", "parallel", "pcs.parallel.52X", 0x523, 1, 1},
			{"link", "ordinary", "link.1853", 0x1853F402, 0, 0},
		} {
			spec := canbusreg.SelectionSpec{Interface: identity, Flavor: family.flavor, ProjectCode: d.project, Release: d.release, Choice: d.choice,
				Direction: "bms-to-pcs", Scope: "local", Bank: family.bank, Endpoint: "coordinator", Group: "3", Slot: "1", Epoch: 1}
			var order binary.ByteOrder = binary.BigEndian
			extended := family.flavor == "link"
			if extended {
				order = binary.LittleEndian
				spec.PCSFlavor, spec.Direction, spec.Endpoint = "pcs-standard", "module-to-coordinator", "02"
				spec.RouteSet, spec.Destination, spec.Source = true, 0xF4, 2
			}
			for index := 0; index < d.count; index++ {
				data := make([]byte, 8)
				if family.flavor == "pcs-standard" {
					data[0], data[1] = 3, 1
				}
				if family.flavor == "pcs-parallel" {
					data[0] = 1
				}
				order.PutUint16(data[family.at:], d.word(index))
				s, in := input(spec, family.id, extended, data)
				res, reason, err := pcs.EvaluateDTC(s, in, family.offset)
				if err != nil || reason != "" {
					t.Fatalf("%s %d: %q %v", family.token, index, reason, err)
				}
				for _, key := range []string{"selected_word", "numeric_index"} {
					row := fmt.Sprintf("growatt.bms.%s.offset%d.%s", family.token, family.offset, key)
					if res.Rows[row].Native == nil || res.Names[row] != d.name(index) {
						t.Fatalf("%s %s index %d: %q, want %q", d.project, row, index, res.Names[row], d.name(index))
					}
				}
			}
		}
	}

	// QAAA0006 has no numeric dictionary: several conditions are listed by
	// index and one condition gives no name.
	spec := canbusreg.SelectionSpec{Interface: identity, Flavor: "pcs-standard", ProjectCode: "QAAA", Release: "0006",
		Direction: "bms-to-pcs", Scope: "local", Bank: "ordinary", Endpoint: "coordinator", Epoch: 1}
	s, in := input(spec, 0x312, false, []byte{1<<1 | 1<<4, 1 << 3, 0, 0, 0, 0, 0, 0})
	res, reason, err := pcs.EvaluateSummaryBits(s, canbusreg.PCSSummaryPCSInput{
		PCSStandardPCSInput: canbusreg.PCSStandardPCSInput{LINKInput: in, PublisherResolved: true}, LocalSummaryQualified: true,
	})
	want := map[string]string{
		"growatt.bms.pcs.standard.312.A/4":  "condition 1 OR condition 62 OR condition 99; cause not determined",
		"growatt.bms.pcs.standard.312.A/11": "condition 87 OR condition 90; cause not determined",
	}
	if err != nil || reason != "" || !reflect.DeepEqual(res.Names, want) {
		t.Fatalf("legacy summary %q %v %v", reason, err, res.Names)
	}
}
