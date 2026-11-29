package driver

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

const (
	defaultLINKSelector   = `[{"source":1,"use_default":true,"contract":"release11"}]`
	explicitLINKSelectors = `[{"source":1,"project_code":"QAAA","release":"0005","contract":"legacy19"},{"source":2,"project_code":"QAAa","release":"9011","contract":"release11"}]`
)

func TestParseGrowattLINKSourceSelectorsKeepsOrderedAssertions(t *testing.T) {
	for _, tc := range []struct {
		name, value, project, release string
		want                          []LINKSourceSelection
	}{
		{"explicit", explicitLINKSelectors, "", "", []LINKSourceSelection{
			{Source: 1, ProjectCode: "QAAA", Release: "0005", Choice: "legacy19"},
			{Source: 2, ProjectCode: "QAAa", Release: "9011", Choice: "release11"},
		}},
		{"default", defaultLINKSelector, "QAAA", "0011", []LINKSourceSelection{
			{Source: 1, ProjectCode: "QAAA", Release: "0011", Choice: "release11"},
		}},
		{"mixed with descending sources", `[{"source":254,"project_code":"QA\u0041a","release":"9011","contract":"legacy19"},{"source":1,"use_default":true,"contract":"release11"}]`,
			"QAAA", "0011", []LINKSourceSelection{
				{Source: 254, ProjectCode: "QAAa", Release: "9011", Choice: "legacy19"},
				{Source: 1, ProjectCode: "QAAA", Release: "0011", Choice: "release11"},
			}},
		{"native resolution deferred", `[{"source":2,"project_code":"ZZzz","release":"abcd","contract":"legacy19"}]`, "", "", []LINKSourceSelection{
			{Source: 2, ProjectCode: "ZZzz", Release: "abcd", Choice: "legacy19"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseGrowattLINKSourceSelectors(tc.value, tc.project, tc.release)
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("selections = %+v, error = %v, want %+v", got, err, tc.want)
			}
		})
	}
}

func TestParseGrowattLINKSourceSelectorsRejectsInvalidForms(t *testing.T) {
	for _, tc := range []struct {
		name, value, project, release string
	}{
		{"empty array", `[]`, "QAAA", "0011"},
		{"null array", `null`, "QAAA", "0011"},
		{"object instead of array", `{}`, "QAAA", "0011"},
		{"open array", `[`, "QAAA", "0011"},
		{"trailing array", explicitLINKSelectors + ` []`, "QAAA", "0011"},
		{"trailing null", explicitLINKSelectors + ` null`, "QAAA", "0011"},
		{"truncated array", strings.TrimSuffix(explicitLINKSelectors, "]"), "QAAA", "0011"},
		{"null entry", `[null]`, "QAAA", "0011"},
		{"duplicate key", `[{"source":1,"source":2,"use_default":true,"contract":"release11"}]`, "QAAA", "0011"},
		{"escaped duplicate key", `[{"source":1,"sourc\u0065":2,"use_default":true,"contract":"release11"}]`, "QAAA", "0011"},
		{"decimal source", `[{"source":1.0,"use_default":true,"contract":"release11"}]`, "QAAA", "0011"},
		{"false default", `[{"source":1,"use_default":false,"contract":"release11"}]`, "QAAA", "0011"},
		{"explicit project with default", `[{"source":1,"use_default":true,"project_code":"QAAA","contract":"release11"}]`, "QAAA", "0011"},
		{"explicit release with default", `[{"source":1,"use_default":true,"release":"0011","contract":"release11"}]`, "QAAA", "0011"},
		{"wrong contract case", `[{"source":1,"use_default":true,"contract":"Release11"}]`, "QAAA", "0011"},
		{"unknown contract", `[{"source":1,"use_default":true,"contract":"auto"}]`, "QAAA", "0011"},
		{"unknown key", `[{"source":1,"use_default":true,"contract":"release11","extra":0}]`, "QAAA", "0011"},
		{"wrong key case", `[{"Source":1,"use_default":true,"contract":"release11"}]`, "QAAA", "0011"},
		{"duplicate source", `[{"source":1,"use_default":true,"contract":"release11"},{"source":1,"use_default":true,"contract":"release11"}]`, "QAAA", "0011"},
		{"duplicate source with different selection", `[{"source":1,"use_default":true,"contract":"release11"},{"source":1,"project_code":"QAAa","release":"9011","contract":"legacy19"}]`, "QAAA", "0011"},
		{"missing default project", defaultLINKSelector, "", "0011"},
		{"missing default release", defaultLINKSelector, "QAAA", ""},
		{"missing explicit project", `[{"source":1,"release":"0011","contract":"release11"}]`, "QAAA", "0011"},
		{"missing explicit release", `[{"source":1,"project_code":"QAAA","contract":"release11"}]`, "QAAA", "0011"},
		{"missing contract", `[{"source":1,"use_default":true}]`, "QAAA", "0011"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseGrowattLINKSourceSelectors(tc.value, tc.project, tc.release)
			if err == nil || got != nil {
				t.Fatalf("selections = %+v, error = %v, want refusal", got, err)
			}
		})
	}
}

func TestParseGrowattLINKSourceSelectorsKeepsFlagBounds(t *testing.T) {
	for _, tc := range []struct {
		source int
		valid  bool
	}{
		{0, false}, {1, true}, {243, true}, {244, false}, {245, false},
		{246, true}, {254, true}, {255, false}, {256, false},
	} {
		t.Run(fmt.Sprintf("source %d", tc.source), func(t *testing.T) {
			value := fmt.Sprintf(`[{"source":%d,"use_default":true,"contract":"release11"}]`, tc.source)
			got, err := ParseGrowattLINKSourceSelectors(value, "QAAA", "0011")
			if (err == nil) != tc.valid || (tc.valid && (len(got) != 1 || int(got[0].Source) != tc.source)) {
				t.Fatalf("selections = %+v, error = %v, want accepted = %t", got, err, tc.valid)
			}
		})
	}
	for _, count := range []int{32, 33} {
		t.Run(fmt.Sprintf("count %d", count), func(t *testing.T) {
			entries := make([]string, count)
			for i := range entries {
				entries[i] = fmt.Sprintf(`{"source":%d,"use_default":true,"contract":"release11"}`, i+1)
			}
			got, err := ParseGrowattLINKSourceSelectors("["+strings.Join(entries, ",")+"]", "QAAA", "0011")
			if (err == nil) != (count == 32) || (count == 32 && len(got) != count) {
				t.Fatalf("selections = %d, error = %v", len(got), err)
			}
		})
	}
	for _, size := range []int{16384, 16385} {
		t.Run(fmt.Sprintf("bytes %d", size), func(t *testing.T) {
			value := defaultLINKSelector + strings.Repeat(" ", size-len(defaultLINKSelector))
			_, err := ParseGrowattLINKSourceSelectors(value, "QAAA", "0011")
			if (err == nil) != (size == 16384) {
				t.Fatalf("size %d: %v", size, err)
			}
		})
	}
}
