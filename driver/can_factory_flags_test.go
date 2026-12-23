package driver

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus/receiver"
	semhost "github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

const (
	flagPCS  = "growatt-bms-pcs-can-"
	flagLINK = "growatt-bms-link-can-"
	flagV104 = "growatt-bms-can-"

	flagGreeOptions = `{"profile":"gree-vrf-can","cache_age":30000000000,"units":[{"anchor":"outdoor-a","unit":8}]}`
	flagV104Options = `{"profile":"growatt-bms-can-v104","cache_age":1750000000}`
)

type flagDocument struct {
	Name           string                     `json:"name"`
	GatewayOptions map[string]json.RawMessage `json:"gateway_options"`
	Instance       struct {
		Kind      string          `json:"kind"`
		Instance  string          `json:"instance"`
		Enabled   bool            `json:"enabled"`
		Transport json.RawMessage `json:"transport"`
		Options   json.RawMessage `json:"options"`
	} `json:"instance"`
}

func flagDocuments(t *testing.T) map[string]flagDocument {
	t.Helper()
	raw, err := os.ReadFile("testdata/startup-flag-instances.json")
	if err != nil {
		t.Fatal(err)
	}
	var list []flagDocument
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	out := make(map[string]flagDocument, len(list))
	for _, doc := range list {
		out[doc.Name] = doc
	}
	if len(out) != 4 {
		t.Fatalf("documents = %d, want four", len(out))
	}
	return out
}

// values returns the document's flags. A string value is passed as is; any
// other JSON value is passed as its compact text.
func (doc flagDocument) values(t *testing.T) map[string]string {
	t.Helper()
	out := make(map[string]string, len(doc.GatewayOptions))
	for name, raw := range doc.GatewayOptions {
		var text string
		if json.Unmarshal(raw, &text) != nil {
			var compact bytes.Buffer
			if err := json.Compact(&compact, raw); err != nil {
				t.Fatal(err)
			}
			text = compact.String()
		}
		out[name] = text
	}
	return out
}

func flagArgs(values ...map[string]string) []string {
	var args []string
	for _, set := range values {
		for name, value := range set {
			args = append(args, "-"+name+"="+value)
		}
	}
	sort.Strings(args)
	return args
}

// familyValues returns the flags of the V1.04, PCS and LINK documents.
func familyValues(t *testing.T) map[string]string {
	t.Helper()
	docs := flagDocuments(t)
	out := map[string]string{}
	for _, name := range []string{"v104", "pcs-standard", "link-two-sources"} {
		for flagName, value := range docs[name].values(t) {
			out[flagName] = value
		}
	}
	return out
}

func newFlags() (*flag.FlagSet, func() (bool, []FlagInstance)) {
	fs := flag.NewFlagSet("synthetic", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs, NewFactory().BindFlags(fs)
}

func readFlags(t *testing.T, args ...string) (bool, []FlagInstance) {
	t.Helper()
	fs, read := newFlags()
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	return read()
}

func acceptedInstances(instances []FlagInstance) []string {
	var out []string
	for _, instance := range instances {
		if instance.Refusal == nil {
			out = append(out, fmt.Sprintf("%s@%d", instance.Config.Instance, instance.Position))
		}
	}
	return out
}

func refusedInstances(t *testing.T, instances []FlagInstance) []string {
	t.Helper()
	var out []string
	for _, instance := range instances {
		if instance.Refusal == nil {
			continue
		}
		c := instance.Config
		if c.Enabled || c.Transport != nil || c.Options != nil {
			t.Fatalf("refused instance keeps a plannable record: %+v", c)
		}
		if plans, _ := NewFactory().Plan(c); len(plans) != 0 {
			t.Fatalf("refused instance is planned: %v", plans)
		}
		out = append(out, fmt.Sprintf("%s@%d", c.Instance, instance.Position))
	}
	return out
}

func TestBindFlagsDeclaresTheStartupFlags(t *testing.T) {
	type declared struct{ kind, def, usage string }
	const (
		boolean  = "*flag.boolValue"
		text     = "*flag.stringValue"
		duration = "*flag.durationValue"
	)
	want := map[string]declared{
		"fieldbus-instances":          {"*driver.fieldbusFlagValue", "", "JSON array of fieldbus instances with interface and options"},
		flagV104 + "enabled":          {boolean, "false", "enable the receive-only Growatt BMS CAN observer"},
		flagV104 + "interface":        {text, "", "Growatt BMS SocketCAN interface name"},
		flagV104 + "stale-after":      {duration, "0s", "maximum Growatt BMS CAN source-frame age (positive duration required when enabled)"},
		flagPCS + "native-contract":   {text, "", "legacy19 or release11 when the explicit PCS selection requires disambiguation"},
		flagLINK + "source-selectors": {text, "", `one ordered JSON array, 1..32 entries: [{"source":1,"project_code":"QAAA","release":"0011","contract":"release11"}] or [{"source":1,"use_default":true,"contract":"release11"}]; sources 1..254 except 244,245; no omitted source inherits defaults`},
	}
	for _, prefix := range []string{flagPCS, flagLINK} {
		want[prefix+"enabled"] = declared{boolean, "false", "enable this independent family (disabled by default)"}
		want[prefix+"interface"] = declared{text, "", "explicit SocketCAN interface; enabled CAN families require distinct interfaces"}
		want[prefix+"stale-after"] = declared{duration, "0s", "positive native cache maximum age; required when enabled"}
		want[prefix+"project-code"] = declared{text, "", "exact-case project code; LINK default only for use_default entries"}
		want[prefix+"release"] = declared{text, "", "explicit four-digit release; LINK default only for use_default entries"}
		want[prefix+"native-profile"] = declared{text, "", "explicit PCS profile: standard, extended19, parallel (LINK peer profile)"}
		want[prefix+"scope"] = declared{text, "", "explicit local or aggregate scope; LINK requires local"}
		want[prefix+"bank"] = declared{text, "", "explicit ordinary or parallel bank matching the PCS profile"}
		want[prefix+"context"] = declared{text, "", "strict JSON array of explicit route and association entries, one per selection; all keys required; see docs/growatt-can-project-runtime-v1.md Gateway flags; no traffic-derived defaults; offline classifier: go run github.com/Project-Helianthus/helianthus-canbusreg/cmd/growatt-can-classify -input synthetic.txt or -input - for stdin"}
	}
	fs, _ := newFlags()
	got := map[string]declared{}
	fs.VisitAll(func(f *flag.Flag) { got[f.Name] = declared{fmt.Sprintf("%T", f.Value), f.DefValue, f.Usage} })
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("flags = %#v\nwant %#v", got, want)
	}
	fs.SetOutput(&bytes.Buffer{})
	fs.PrintDefaults()
}

func TestBindFlagsWithoutFlagsConfiguresNothing(t *testing.T) {
	for _, args := range [][]string{
		nil, {"-fieldbus-instances="}, {"-fieldbus-instances=[]"},
		{"-" + flagPCS + "enabled=false", "-" + flagLINK + "stale-after=0s", "-" + flagV104 + "interface="},
	} {
		if enabled, instances := readFlags(t, args...); enabled || len(instances) != 0 {
			t.Fatalf("%v: enabled = %t, instances = %+v", args, enabled, instances)
		}
	}
}

func decodedJSON(t *testing.T, raw []byte) any {
	t.Helper()
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

func TestBindFlagsBuildsTheGatewayInstanceDocuments(t *testing.T) {
	for name, doc := range flagDocuments(t) {
		t.Run(name, func(t *testing.T) {
			enabled, instances := readFlags(t, flagArgs(doc.values(t))...)
			if !enabled || len(instances) != 1 || instances[0].Refusal != nil || instances[0].Position != 0 {
				t.Fatalf("enabled = %t, instances = %+v", enabled, instances)
			}
			got := instances[0].Config
			if got.Instance != doc.Instance.Instance || !got.Enabled || got.SecretRef != "" ||
				!reflect.DeepEqual(decodedJSON(t, got.Transport), decodedJSON(t, doc.Instance.Transport)) ||
				!reflect.DeepEqual(decodedJSON(t, got.Options), decodedJSON(t, doc.Instance.Options)) {
				t.Fatalf("config = %+v\noptions = %s\nwant %s", got, got.Options, doc.Instance.Options)
			}
		})
	}
}

// startConfigs starts the records on one host with synthetic receivers. It
// returns the started instance configurations and the opened interfaces.
func startConfigs(t *testing.T, configs []semdriver.Config) (map[string]InstanceConfig, []string) {
	t.Helper()
	indexes := map[string]int{"synthetic-pcs": 7, "synthetic-ext": 8, "synthetic-link": 9}
	factory := NewFactory()
	factory.write = nil
	opened := make(chan string, 2*len(configs))
	factory.open = func(name string) (receiver.Receiver, error) {
		index, ok := indexes[name]
		if !ok {
			index = 1
		}
		opened <- name
		return newFakeReceiver(t, name, index), nil
	}
	instances := make([]semhost.InstanceConfig, len(configs))
	for n, c := range configs {
		instances[n] = semhost.InstanceConfig{
			Kind: Kind, Instance: semdriver.InstanceKey(c.Instance), Enabled: c.Enabled,
			Transport: c.Transport, Options: c.Options,
		}
	}
	_, tracked := openConfiguredHost(t, time.Unix(1_700_000_000, 0).UTC(), factory, instances)
	started := map[string]InstanceConfig{}
	var names []string
	for _, c := range configs {
		inst := tracked.take(c.Instance)
		if inst == nil {
			t.Fatalf("instance %s was not built", c.Instance)
		}
		inst.mu.Lock()
		running, config := inst.started, inst.config
		inst.mu.Unlock()
		if !running {
			t.Fatalf("instance %s did not start", c.Instance)
		}
		config.ConfiguredAt = 0
		// The association operand is compared as JSON: the parsed association
		// is config.Context, and only the spelling of the operand differs.
		if len(config.Options.Context) != 0 {
			raw, err := json.Marshal(decodedJSON(t, config.Options.Context))
			if err != nil {
				t.Fatal(err)
			}
			config.Options.Context = raw
		}
		started[c.Instance] = config
	}
	for len(opened) > 0 {
		names = append(names, <-opened)
	}
	sort.Strings(names)
	return started, names
}

func TestBindFlagsInstancesStartAsTheGatewayOptionsDo(t *testing.T) {
	docs := flagDocuments(t)
	gree := config("gree-vrf-can", `{"interface":"synthetic-gree"}`, flagGreeOptions)
	declaration := fmt.Sprintf(`-fieldbus-instances=[{"interface":"synthetic-gree","options":%s}]`, flagGreeOptions)
	for _, tc := range []struct {
		name      string
		documents []string
		declared  []semdriver.Config
		args      []string
	}{
		{"standard PCS with every family", []string{"v104", "pcs-standard", "link-two-sources"}, []semdriver.Config{gree}, []string{declaration}},
		{"extended PCS", []string{"pcs-extended"}, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := slices.Clone(tc.args)
			var want []semdriver.Config
			for _, name := range tc.documents {
				doc := docs[name]
				args = append(args, flagArgs(doc.values(t))...)
				want = append(want, config(doc.Instance.Instance, string(doc.Instance.Transport), string(doc.Instance.Options)))
			}
			want = append(want, tc.declared...)
			enabled, instances := readFlags(t, args...)
			if !enabled || len(instances) != len(want) {
				t.Fatalf("enabled = %t, instances = %+v", enabled, instances)
			}
			got := make([]semdriver.Config, len(instances))
			for n, instance := range instances {
				if instance.Refusal != nil {
					t.Fatal(instance.Refusal)
				}
				got[n] = instance.Config
				gotPlans, gotErr := NewFactory().Plan(got[n])
				wantPlans, wantErr := NewFactory().Plan(want[n])
				if gotErr != nil || wantErr != nil || len(gotPlans) != 1 || !reflect.DeepEqual(gotPlans, wantPlans) {
					t.Fatalf("plans = %v %v, want %v %v", gotPlans, gotErr, wantPlans, wantErr)
				}
			}
			gotStarted, gotOpened := startConfigs(t, got)
			wantStarted, wantOpened := startConfigs(t, want)
			if len(gotOpened) != len(want) || !slices.Equal(gotOpened, wantOpened) {
				t.Fatalf("opened = %v, want %v", gotOpened, wantOpened)
			}
			if !reflect.DeepEqual(gotStarted, wantStarted) {
				t.Fatalf("started = %+v\nwant %+v", gotStarted, wantStarted)
			}
		})
	}
}

func TestBindFlagsRefusesAtParseTime(t *testing.T) {
	const array = "fieldbus instances require a JSON array"
	cases := []struct{ name, arg, want string }{
		{"non-array", `-fieldbus-instances={}`, array},
		{"null", `-fieldbus-instances=null`, array},
		{"trailing data", `-fieldbus-instances=[{"interface":"a","options":{}}] []`, array},
		{"malformed array", `-fieldbus-instances=[{"interface":"a","options":{}}`, array},
		{"non-object entry", `-fieldbus-instances=[null]`, "fieldbus instance 1: entry must be an object"},
		{"second entry", `-fieldbus-instances=[{"interface":"a","options":{}},1]`, "fieldbus instance 2: entry must be an object"},
		{"unknown member", `-fieldbus-instances=[{"interface":"a","options":{},"extra":0}]`, "unknown member"},
		{"mis-cased interface", `-fieldbus-instances=[{"Interface":"a","options":{}}]`, "unknown member"},
		{"mis-cased options", `-fieldbus-instances=[{"interface":"a","Options":{}}]`, "unknown member"},
		{"duplicate interface", `-fieldbus-instances=[{"interface":"a","interface":"b","options":{}}]`, `duplicate "interface" member`},
		{"duplicate options", `-fieldbus-instances=[{"interface":"a","options":{},"options":{}}]`, `duplicate "options" member`},
		{"missing interface", `-fieldbus-instances=[{"options":{}}]`, "interface must be a string"},
		{"null interface", `-fieldbus-instances=[{"interface":null,"options":{}}]`, "interface must be a string"},
		{"non-string interface", `-fieldbus-instances=[{"interface":1,"options":{}}]`, "interface must be a string"},
		{"missing options", `-fieldbus-instances=[{"interface":"a"}]`, "options must be an object"},
		{"non-object options", `-fieldbus-instances=[{"interface":"a","options":[]}]`, "options must be an object"},
		{"null options", `-fieldbus-instances=[{"interface":"a","options":null}]`, "options must be an object"},
		{"PCS source selectors", "-" + flagPCS + "source-selectors=[]", "not defined"},
		{"LINK native contract", "-" + flagLINK + "native-contract=release11", "not defined"},
	}
	for _, prefix := range []string{flagV104, flagPCS, flagLINK} {
		cases = append(cases,
			struct{ name, arg, want string }{prefix + "enabled", "-" + prefix + "enabled=yes", "invalid boolean value"},
			struct{ name, arg, want string }{prefix + "stale-after", "-" + prefix + "stale-after=2", "invalid value"})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fs, _ := newFlags()
			if err := fs.Parse([]string{tc.arg}); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

// Each flag of a disabled family is set on its own: dropping any one member
// from the check of the disabled family fails its case.
func TestBindFlagsRefusesEveryFlagOfADisabledFamily(t *testing.T) {
	cases := map[string]Profile{}
	for _, suffix := range []string{"interface", "stale-after"} {
		cases[flagV104+suffix] = ProfileV104
	}
	for _, suffix := range []string{"interface", "stale-after", "project-code", "release", "native-profile", "scope", "bank", "context"} {
		cases[flagPCS+suffix] = ProfilePCS
		cases[flagLINK+suffix] = ProfileLINK
	}
	cases[flagPCS+"native-contract"] = ProfilePCS
	cases[flagLINK+"source-selectors"] = ProfileLINK
	for name, profile := range cases {
		t.Run(name, func(t *testing.T) {
			value := "x"
			if strings.HasSuffix(name, "stale-after") {
				value = "1s"
			}
			enabled, instances := readFlags(t, "-"+name+"="+value)
			if enabled || len(instances) != 1 || instances[0].Refusal != errFlagsOfDisabledFamily {
				t.Fatalf("enabled = %t, instances = %+v", enabled, instances)
			}
			if got := refusedInstances(t, instances); !slices.Equal(got, []string{string(profile) + "@0"}) {
				t.Fatalf("refused = %v", got)
			}
		})
	}
}

func TestBindFlagsRefusesAFamilyAndKeepsItsSiblings(t *testing.T) {
	const (
		v104, pcs, link = "v104", "pcs-standard", "link-two-sources"
		first           = `{"source":1,"project_code":"QAAA","release":"0005","contract":"legacy19"}`
		second          = `{"source":2,"project_code":"QAAa","release":"9011","contract":"release11"}`
	)
	docs := flagDocuments(t)
	linkContext := docs[link].values(t)[flagLINK+"context"]
	pcsContext := docs[pcs].values(t)[flagPCS+"context"]
	var two []json.RawMessage
	if err := json.Unmarshal([]byte(linkContext), &two); err != nil {
		t.Fatal(err)
	}
	// edit changes one member of the second LINK route.
	edit := func(from, to string) string {
		changed := strings.Replace(string(two[1]), from, to, 1)
		if changed == string(two[1]) {
			t.Fatalf("context has no %s", from)
		}
		return "[" + string(two[0]) + "," + changed + "]"
	}
	double := "[" + strings.Trim(pcsContext, "[]") + "," + strings.Trim(pcsContext, "[]") + "]"
	type refusal struct{ name, document, flag, value, want string }
	cases := []refusal{
		{"V1.04 zero age", v104, flagV104 + "stale-after", "0s", "cache_age is required"},
		{"V1.04 negative age", v104, flagV104 + "stale-after", "-1s", "cache_age is required"},
		{"V1.04 no interface", v104, flagV104 + "interface", "", "invalid CAN interface name"},
		{"V1.04 bad interface", v104, flagV104 + "interface", "a/b", "invalid CAN interface name"},
		{"V1.04 flags while disabled", v104, flagV104 + "enabled", "false", "disabled"},
		{"PCS choice conflict", pcs, flagPCS + "native-contract", "legacy19", "conflicts with"},
		{"PCS unsupported release", pcs, flagPCS + "release", "1234", "unsupported explicit native selection"},
		{"PCS scope", pcs, flagPCS + "scope", "plant", "scope"},
		{"PCS two entries", pcs, flagPCS + "context", double, "context requires one entry"},
		{"LINK aggregate scope", link, flagLINK + "scope", "aggregate", "LINK requires local scope"},
		{"LINK no selectors", link, flagLINK + "source-selectors", "", "source selectors require an array"},
		{"LINK empty selectors", link, flagLINK + "source-selectors", "[]", "at least one source selector required"},
		{"LINK one selector", link, flagLINK + "source-selectors", "[" + first + "]", "one explicit context per selection required"},
		{"LINK selector order", link, flagLINK + "source-selectors", "[" + second + "," + first + "]", "context[0].source must match ordered selection"},
		{"LINK unsupported second selection", link, flagLINK + "source-selectors", "[" + first + "," + strings.Replace(second, "QAAa", "ZZZZ", 1) + "]", "unsupported explicit native selection"},
		{"LINK route source", link, flagLINK + "context", edit(`"source":2`, `"source":1`), "context[1].source must match ordered selection"},
		{"LINK destination", link, flagLINK + "context", edit(`"destination":244`, `"destination":0`), "invalid LINK context"},
		{"LINK conflicting destination", link, flagLINK + "context", edit(`"destination":244`, `"destination":245`), "shared member destination"},
		{"LINK conflicting epoch", link, flagLINK + "context", edit(`"epoch":6`, `"epoch":7`), "shared member epoch"},
		{"LINK endpoint", link, flagLINK + "context", edit(`"endpoint":"02"`, `"endpoint":"01"`), "must equal its own source"},
		{"LINK interface index", link, flagLINK + "context", edit(`"interface_index":9`, `"interface_index":8`), "interface_index differs"},
	}
	for _, family := range []struct{ name, document, prefix string }{{"PCS", pcs, flagPCS}, {"LINK", link, flagLINK}} {
		for _, c := range []struct{ name, suffix, value, want string }{
			{"zero age", "stale-after", "0s", "cache_age is required"},
			{"no interface", "interface", "", "invalid CAN interface name"},
			{"no native profile", "native-profile", "", "explicit native-profile"},
			{"unknown native profile", "native-profile", "Standard", "explicit native-profile"},
			{"no bank", "bank", "", "explicit matching bank required"},
			{"standard with parallel bank", "bank", "parallel", "explicit matching bank required"},
			{"parallel with ordinary bank", "native-profile", "parallel", "explicit matching bank required"},
			{"no context", "context", "", "context requires a JSON array"},
		} {
			cases = append(cases, refusal{family.name + " " + c.name, family.document, family.prefix + c.suffix, c.value, c.want})
		}
	}
	siblings := map[string]Profile{v104: ProfileV104, pcs: ProfilePCS, link: ProfileLINK}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			values := familyValues(t)
			values[tc.flag] = tc.value
			enabled, instances := readFlags(t, flagArgs(values)...)
			var want []string
			for _, name := range []string{v104, pcs, link} {
				if name != tc.document {
					want = append(want, string(siblings[name])+"@0")
				}
			}
			if !enabled || !slices.Equal(acceptedInstances(instances), want) {
				t.Fatalf("enabled = %t, accepted = %v, want %v", enabled, acceptedInstances(instances), want)
			}
			if got := refusedInstances(t, instances); !slices.Equal(got, []string{string(siblings[tc.document]) + "@0"}) {
				t.Fatalf("refused = %v", got)
			}
			for _, instance := range instances {
				if instance.Refusal != nil && !strings.Contains(instance.Refusal.Error(), tc.want) {
					t.Fatalf("refusal = %v, want %q", instance.Refusal, tc.want)
				}
			}
		})
	}
}

// contextEntry returns the first route of the two-source LINK document.
func contextEntry(t *testing.T) map[string]any {
	t.Helper()
	doc := flagDocuments(t)["link-two-sources"]
	entries := decodedJSON(t, []byte(doc.values(t)[flagLINK+"context"])).([]any)
	return entries[0].(map[string]any)
}

// contextObjects returns the entry and every object below it, by path.
func contextObjects(entry map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{"entry": entry}
	for _, vector := range []string{"cells", "sensors"} {
		object := entry[vector].(map[string]any)
		out[vector] = object
		for n, gate := range object["gates"].([]any) {
			out[fmt.Sprintf("%s.gates[%d]", vector, n)] = gate.(map[string]any)
		}
	}
	return out
}

// Every member of every object of a context entry is omitted, nulled and
// mistyped in turn: a member that the decoder stops requiring or typing fails.
func TestBindFlagsContextRequiresEveryTypedMember(t *testing.T) {
	paths := contextObjects(contextEntry(t))
	if len(paths) != 11 || len(paths["entry"]) != 20 || len(paths["cells"]) != 3 || len(paths["cells.gates[0]"]) != 4 {
		t.Fatalf("context shape changed: %v", paths)
	}
	encode := func(entry map[string]any) string {
		raw, err := json.Marshal([]any{entry})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	if _, err := parseFlagContexts(encode(contextEntry(t))); err != nil {
		t.Fatal(err)
	}
	for path, object := range paths {
		for key := range object {
			for name, change := range map[string]func(map[string]any){
				"omitted":  func(o map[string]any) { delete(o, key) },
				"null":     func(o map[string]any) { o[key] = nil },
				"mistyped": func(o map[string]any) { o[key] = map[string]any{} },
				"mis-cased": func(o map[string]any) {
					o[strings.ToUpper(key)] = o[key]
					delete(o, key)
				},
			} {
				entry := contextEntry(t)
				change(contextObjects(entry)[path])
				if _, err := parseFlagContexts(encode(entry)); err == nil {
					t.Errorf("%s.%s %s was accepted", path, key, name)
				}
			}
		}
		entry := contextEntry(t)
		contextObjects(entry)[path]["extra"] = 0
		if _, err := parseFlagContexts(encode(entry)); err == nil {
			t.Errorf("%s unknown member was accepted", path)
		}
	}
}

func TestBindFlagsContextRefusals(t *testing.T) {
	entry, err := json.Marshal(contextEntry(t))
	if err != nil {
		t.Fatal(err)
	}
	one := "[" + string(entry) + "]"
	many := func(n int) string {
		return "[" + strings.TrimSuffix(strings.Repeat(string(entry)+",", n), ",") + "]"
	}
	if _, err := parseFlagContexts(many(32)); err != nil {
		t.Fatal(err)
	}
	if _, err := parseFlagContexts(one + strings.Repeat(" ", 131072-len(one))); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{
		"input bound": one + strings.Repeat(" ", 131073-len(one)),
		"empty text":  "",
		"not array":   string(entry),
		"null":        "null",
		"null entry":  "[null]",
		"no entry":    "[]",
		"33 entries":  many(33),
		"trailing":    one + "[]",
	} {
		if _, err := parseFlagContexts(value); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	// member rewrites the first occurrence of a member.
	member := func(from, to string) string {
		changed := strings.Replace(one, from, to, 1)
		if changed == one {
			t.Fatalf("context has no %s", from)
		}
		return changed
	}
	replace := map[string][2]string{
		"duplicate member":     {`"epoch":6`, `"epoch":6,"epoch":6`},
		"duplicate vector":     {`"count":8`, `"count":8,"count":8`},
		"duplicate gate":       {`"status":""`, `"status":"","status":""`},
		"zero interface index": {`"interface_index":9`, `"interface_index":0`},
		"cell count bound":     {`"count":8`, `"count":17`},
		"sensor count bound":   {`"count":4`, `"count":9`},
		"valid zero count":     {`"count":8`, `"count":0`},
		"field age":            {`"field_age":"0s"`, `"field_age":"-1s"`},
		"gate age":             {`"age":"0s"`, `"age":"soon"`},
		"gate status":          {`"status":""`, `"status":"good"`},
		"fraction":             {`"serial_slot":1`, `"serial_slot":1.0`},
		"negative epoch":       {`"epoch":6`, `"epoch":-1`},
		"source range":         {`"source":1`, `"source":256`},
		"negative zero source": {`"source":1`, `"source":-0`},
		"negative zero target": {`"destination":244`, `"destination":-0`},
		"negative zero epoch":  {`"epoch":6`, `"epoch":-0`},
		"negative zero serial": {`"serial_slot":1`, `"serial_slot":-0`},
		"negative zero slot":   {`"native_slot":1`, `"native_slot":-0`},
		"negative zero group":  {`"native_group":1`, `"native_group":-0`},
		"native slot range":    {`"native_slot":1`, `"native_slot":256`},
		"native group range":   {`"native_group":1`, `"native_group":256`},
		"serial slot range":    {`"serial_slot":1`, `"serial_slot":256`},
		"destination range":    {`"destination":244`, `"destination":256`},
		"three gates":          {`"gates":[{"age":"0s","configured":true,"status":"","valid":true},`, `"gates":[`},
		"five gates":           {`"gates":[`, `"gates":[{"age":"0s","configured":true,"status":"","valid":true},`},
	}
	for name, change := range replace {
		if _, err := parseFlagContexts(member(change[0], change[1])); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestBindFlagsRefusesASharedInterface(t *testing.T) {
	families := []struct {
		prefix  string
		profile Profile
	}{{flagV104, ProfileV104}, {flagPCS, ProfilePCS}, {flagLINK, ProfileLINK}}
	for _, pair := range [][2]int{{0, 1}, {0, 2}, {1, 2}} {
		values := familyValues(t)
		values[families[pair[0]].prefix+"interface"] = "synthetic-shared"
		values[families[pair[1]].prefix+"interface"] = "synthetic-shared"
		_, instances := readFlags(t, flagArgs(values)...)
		want := []string{string(families[pair[0]].profile) + "@0", string(families[pair[1]].profile) + "@0"}
		if got := refusedInstances(t, instances); !slices.Equal(got, want) || len(acceptedInstances(instances)) != 1 {
			t.Fatalf("refused = %v, want %v", got, want)
		}
	}
	for _, family := range families {
		values := familyValues(t)
		declaration := fmt.Sprintf(`-fieldbus-instances=[{"interface":%q,"options":%s}]`, values[family.prefix+"interface"], flagGreeOptions)
		_, instances := readFlags(t, append(flagArgs(values), declaration)...)
		want := []string{string(family.profile) + "@0", "gree-vrf-can@1"}
		if got := refusedInstances(t, instances); !slices.Equal(got, want) || len(acceptedInstances(instances)) != 2 {
			t.Fatalf("refused = %v, want %v", got, want)
		}
	}
	declared := fmt.Sprintf(`-fieldbus-instances=[{"interface":"test-a","options":%s},{"interface":"test-a","options":%s}]`, flagV104Options, flagGreeOptions)
	enabled, instances := readFlags(t, declared)
	want := []string{"growatt-bms-can-v104@1", "gree-vrf-can@2"}
	if got := refusedInstances(t, instances); enabled || !slices.Equal(got, want) {
		t.Fatalf("enabled = %t, refused = %v", enabled, got)
	}
	// A disabled family claims no interface.
	_, instances = readFlags(t, "-"+flagPCS+"interface=test-a",
		fmt.Sprintf(`-fieldbus-instances=[{"interface":"test-a","options":%s}]`, flagGreeOptions))
	if got := acceptedInstances(instances); !slices.Equal(got, []string{"gree-vrf-can@1"}) {
		t.Fatalf("accepted = %v", got)
	}
}

func TestBindFlagsDeclaredInstances(t *testing.T) {
	v104 := flagDocuments(t)["v104"]
	for _, tc := range []struct{ name, options, profile string }{
		{"unknown profile", `{"profile":"unsupported-profile"}`, "unsupported-profile"},
		{"profile already planned", flagV104Options, "growatt-bms-can-v104"},
		{"profile absent", `{}`, ""},
		{"profile ill-typed", `{"profile":false}`, ""},
		{"zero age", `{"profile":"gree-vrf-can","cache_age":0}`, "gree-vrf-can"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, instances := readFlags(t, fmt.Sprintf(`-fieldbus-instances=[{"interface":"test-a","options":%s},{"interface":"test-b","options":%s}]`, flagV104Options, tc.options))
			if got := acceptedInstances(instances); !slices.Equal(got, []string{"growatt-bms-can-v104@1"}) {
				t.Fatalf("accepted = %v", got)
			}
			if got := refusedInstances(t, instances); !slices.Equal(got, []string{tc.profile + "@2"}) {
				t.Fatalf("refused = %v", got)
			}
		})
	}

	// The family flags keep their profile over a declaration.
	_, instances := readFlags(t, append(flagArgs(v104.values(t)),
		fmt.Sprintf(`-fieldbus-instances=[{"interface":"test-alt","options":%s}]`, flagV104Options))...)
	if len(instances) != 2 || instances[1].Refusal != errTakenProfile || instances[1].Position != 1 {
		t.Fatalf("instances = %+v", instances)
	}

	// A refused family and a refused declaration take no profile.
	refused := v104.values(t)
	refused[flagV104+"stale-after"] = "0s"
	_, instances = readFlags(t, append(flagArgs(refused), fmt.Sprintf(
		`-fieldbus-instances=[{"interface":"test-b","options":{"profile":"growatt-bms-can-v104","cache_age":0}},{"interface":"test-a","options":%s}]`, flagV104Options))...)
	if got := acceptedInstances(instances); !slices.Equal(got, []string{"growatt-bms-can-v104@2"}) {
		t.Fatalf("accepted = %v", got)
	}
	if got := refusedInstances(t, instances); !slices.Equal(got, []string{"growatt-bms-can-v104@0", "growatt-bms-can-v104@1"}) {
		t.Fatalf("refused = %v", got)
	}

	// The declared operands reach the record unchanged.
	options := `{"cache_age": 1000000000, "profile": "growatt-bms-can-v104"}`
	_, instances = readFlags(t, fmt.Sprintf(`-fieldbus-instances=[{"options": %s, "interface":"test-alt"}]`, options))
	if len(instances) != 1 || string(instances[0].Config.Options) != options ||
		string(instances[0].Config.Transport) != `{"interface":"test-alt"}` {
		t.Fatalf("instances = %+v", instances)
	}
}

func TestBindFlagsReadsAreIndependent(t *testing.T) {
	const declaration = `-fieldbus-instances=[{"interface":"%s","options":%s}]`
	fs, read := newFlags()
	other, readOther := newFlags()
	if err := fs.Parse([]string{fmt.Sprintf(declaration, "test-a", flagGreeOptions), fmt.Sprintf(declaration, "test-b", flagGreeOptions)}); err != nil {
		t.Fatal(err)
	}
	if err := other.Parse(nil); err != nil {
		t.Fatal(err)
	}
	_, first := read()
	if len(first) != 1 || string(first[0].Config.Transport) != `{"interface":"test-b"}` {
		t.Fatalf("the last occurrence did not replace the first: %+v", first)
	}
	first[0].Config.Options[0] = 'x'
	if _, second := read(); string(second[0].Config.Options) != flagGreeOptions {
		t.Fatalf("a caller changed the parsed options: %s", second[0].Config.Options)
	}
	if enabled, instances := readOther(); enabled || len(instances) != 0 {
		t.Fatalf("flag sets share state: %+v", instances)
	}
}
