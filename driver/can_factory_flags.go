package driver

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

// FlagInstance is one instance that the startup flags configure.
type FlagInstance struct {
	// Config is the record the factory plans. Its Instance is the profile
	// name. A refused instance has Enabled false and no operands, so nothing
	// is planned from it; its Instance is the profile it named, possibly empty.
	Config semdriver.Config
	// Position is the one-based place of the entry in -fieldbus-instances, or
	// zero for an instance of the family flags.
	Position int
	// Refusal says why the configured instance is not to be started.
	Refusal error
}

// familyFlags holds the startup flags of one family. The V1.04 family binds
// only the first three.
type familyFlags struct {
	enabled                                                          bool
	iface                                                            string
	staleAfter                                                       time.Duration
	projectCode, release, nativeProfile, scope, bank, nativeContract string
	sourceSelectors, context                                         string
}

type startupFlags struct {
	v104, pcs, link familyFlags
	declared        fieldbusFlagValue
}

// BindFlags registers the startup flags of the CAN families on the caller's
// flag set. The returned function reads them after parsing. It opens nothing
// and plans nothing.
//
// The CAN driver runs one instance per interface and profile, and a plan names
// the instance of its own configuration record, so options is a list. It holds
// every configured instance, refused ones included: the family flags in V1.04,
// PCS, LINK order, then the -fieldbus-instances entries in their order. enabled
// reports that at least one of them is to be started.
func (f *Factory) BindFlags(fs *flag.FlagSet) func() (enabled bool, options []FlagInstance) {
	flags := &startupFlags{}
	fs.Var(&flags.declared, "fieldbus-instances", "JSON array of fieldbus instances with interface and options")
	bindProjectFlags(fs, "pcs", &flags.pcs)
	bindProjectFlags(fs, "link", &flags.link)
	fs.StringVar(&flags.pcs.nativeContract, "growatt-bms-pcs-can-native-contract", "", "legacy19 or release11 when the explicit PCS selection requires disambiguation")
	fs.StringVar(&flags.link.sourceSelectors, "growatt-bms-link-can-source-selectors", "", `one ordered JSON array, 1..32 entries: [{"source":1,"project_code":"QAAA","release":"0011","contract":"release11"}] or [{"source":1,"use_default":true,"contract":"release11"}]; sources 1..254 except 244,245; no omitted source inherits defaults`)
	fs.BoolVar(&flags.v104.enabled, "growatt-bms-can-enabled", false, "enable the receive-only Growatt BMS CAN observer")
	fs.StringVar(&flags.v104.iface, "growatt-bms-can-interface", "", "Growatt BMS SocketCAN interface name")
	fs.DurationVar(&flags.v104.staleAfter, "growatt-bms-can-stale-after", 0, "maximum Growatt BMS CAN source-frame age (positive duration required when enabled)")
	return func() (bool, []FlagInstance) {
		instances := flags.instances()
		for _, instance := range instances {
			if instance.Refusal == nil {
				return true, instances
			}
		}
		return false, instances
	}
}

func bindProjectFlags(fs *flag.FlagSet, name string, c *familyFlags) {
	prefix := "growatt-bms-" + name + "-can-"
	fs.BoolVar(&c.enabled, prefix+"enabled", false, "enable this independent family (disabled by default)")
	fs.StringVar(&c.iface, prefix+"interface", "", "explicit SocketCAN interface; enabled CAN families require distinct interfaces")
	fs.DurationVar(&c.staleAfter, prefix+"stale-after", 0, "positive native cache maximum age; required when enabled")
	fs.StringVar(&c.projectCode, prefix+"project-code", "", "exact-case project code; LINK default only for use_default entries")
	fs.StringVar(&c.release, prefix+"release", "", "explicit four-digit release; LINK default only for use_default entries")
	fs.StringVar(&c.nativeProfile, prefix+"native-profile", "", "explicit PCS profile: standard, extended19, parallel (LINK peer profile)")
	fs.StringVar(&c.scope, prefix+"scope", "", "explicit local or aggregate scope; LINK requires local")
	fs.StringVar(&c.bank, prefix+"bank", "", "explicit ordinary or parallel bank matching the PCS profile")
	fs.StringVar(&c.context, prefix+"context", "", "strict JSON array of explicit route and association entries, one per selection; all keys required; see docs/growatt-can-project-runtime-v1.md Gateway flags; no traffic-derived defaults; offline classifier: go run github.com/Project-Helianthus/helianthus-canbusreg/cmd/growatt-can-classify -input synthetic.txt or -input - for stdin")
}

var (
	errFlagsOfDisabledFamily = errors.New("flags are set while the family is disabled")
	errSharedInterface       = errors.New("interface is claimed by more than one instance")
	errTakenProfile          = errors.New("profile is already configured")
)

func refusedInstance(profile string, position int, err error) FlagInstance {
	return FlagInstance{Config: semdriver.Config{Instance: profile}, Position: position, Refusal: err}
}

// instances builds one record per configured instance. An interface claimed
// twice refuses every claimant. A profile stays with its first accepted
// instance, family flags first.
func (s *startupFlags) instances() []FlagInstance {
	families := [...]struct {
		profile Profile
		flags   familyFlags
		options func(familyFlags) (Options, error)
	}{
		{ProfileV104, s.v104, lowVoltageFlagOptions},
		{ProfilePCS, s.pcs, pcsFlagOptions},
		{ProfileLINK, s.link, linkFlagOptions},
	}
	claims := make(map[string]int)
	for _, family := range families {
		if family.flags.enabled {
			claims[family.flags.iface]++
		}
	}
	for _, entry := range s.declared.entries {
		claims[entry.iface]++
	}
	var out []FlagInstance
	taken := make(map[string]bool)
	for _, family := range families {
		profile := string(family.profile)
		if !family.flags.enabled {
			if family.flags != (familyFlags{}) {
				out = append(out, refusedInstance(profile, 0, errFlagsOfDisabledFamily))
			}
			continue
		}
		config, err := familyConfig(family.flags, family.options)
		if err == nil && claims[family.flags.iface] > 1 {
			err = errSharedInterface
		}
		if err != nil {
			out = append(out, refusedInstance(profile, 0, err))
			continue
		}
		out = append(out, FlagInstance{Config: config})
		taken[profile] = true
	}
	for i, entry := range s.declared.entries {
		profile := declaredProfile(entry.options)
		var config semdriver.Config
		var err error
		switch {
		case claims[entry.iface] > 1:
			err = errSharedInterface
		case taken[profile]:
			err = errTakenProfile
		default:
			config, err = flagConfig(entry.iface, profile, bytes.Clone(entry.options))
		}
		if err != nil {
			out = append(out, refusedInstance(profile, i+1, err))
			continue
		}
		out = append(out, FlagInstance{Config: config, Position: i + 1})
		taken[profile] = true
	}
	return out
}

func familyConfig(c familyFlags, build func(familyFlags) (Options, error)) (semdriver.Config, error) {
	options, err := build(c)
	if err != nil {
		return semdriver.Config{}, err
	}
	raw, err := json.Marshal(options)
	if err != nil {
		return semdriver.Config{}, err
	}
	return flagConfig(c.iface, string(options.Profile), raw)
}

// flagConfig checks one instance with the factory's own decoder. Explicit
// enablement also needs a resolved native contract.
func flagConfig(iface, profile string, options json.RawMessage) (semdriver.Config, error) {
	transport, err := json.Marshal(TransportConfig{Interface: iface})
	if err != nil {
		return semdriver.Config{}, err
	}
	parsed, err := ParseConfig(transport, options)
	if err != nil {
		return semdriver.Config{}, err
	}
	if err := parsed.RequireResolvedSelections(); err != nil {
		return semdriver.Config{}, err
	}
	if profile == "" {
		return semdriver.Config{}, errors.New("fieldbus options require a profile")
	}
	return semdriver.Config{Instance: profile, Enabled: true, Transport: transport, Options: options}, nil
}

func declaredProfile(options json.RawMessage) string {
	var identity struct {
		Profile string `json:"profile"`
	}
	if json.Unmarshal(options, &identity) != nil {
		return ""
	}
	return identity.Profile
}

func lowVoltageFlagOptions(c familyFlags) (Options, error) {
	return Options{Profile: ProfileV104, CacheAge: c.staleAfter}, nil
}

func pcsFlagOptions(c familyFlags) (Options, error) {
	flavor, routes, context, err := projectFlagInputs(c)
	if err != nil {
		return Options{}, err
	}
	route := routes[0]
	return Options{Profile: ProfilePCS, CacheAge: c.staleAfter, Context: context, PCS: &PCSSelection{
		Flavor: flavor, ProjectCode: c.projectCode, Release: c.release, Choice: c.nativeContract,
		Direction: "bms-to-pcs", Scope: c.scope, Bank: c.bank,
		Endpoint: route.endpoint, Group: route.group, Slot: route.slot, Epoch: route.epoch,
		RouteSet: true, Source: route.source, Destination: route.destination,
	}}, nil
}

func linkFlagOptions(c familyFlags) (Options, error) {
	flavor, routes, context, err := projectFlagInputs(c)
	if err != nil {
		return Options{}, err
	}
	if c.scope != "local" {
		return Options{}, errors.New("LINK requires local scope and per-source contract")
	}
	sources, err := ParseLINKSourceSelectors(c.sourceSelectors, c.projectCode, c.release)
	if err != nil {
		return Options{}, err
	}
	if len(sources) != len(routes) {
		return Options{}, errors.New("one explicit context per selection required")
	}
	for i := range sources {
		entry, route := &sources[i], routes[i]
		if route.source != entry.Source {
			return Options{}, fmt.Errorf("context[%d].source must match ordered selection", i)
		}
		if route.destination != 0xF4 && route.destination != 0xF5 {
			return Options{}, errors.New("invalid LINK context")
		}
		entry.PCSFlavor, entry.Direction = flavor, "module-to-coordinator"
		entry.Scope, entry.Bank = c.scope, c.bank
		entry.Endpoint, entry.Group, entry.Slot, entry.Epoch = route.endpoint, route.group, route.slot, route.epoch
		entry.RouteSet, entry.Destination = true, route.destination
	}
	return Options{Profile: ProfileLINK, CacheAge: c.staleAfter, Sources: sources, Context: context}, nil
}

// projectFlagInputs reads what PCS and LINK share: the flavor of the native
// profile and bank, the routes and the association operand of the options.
func projectFlagInputs(c familyFlags) (string, []flagRoute, json.RawMessage, error) {
	var flavor string
	switch c.nativeProfile {
	case "standard":
		flavor = "pcs-standard"
	case "extended19":
		flavor = "pcs-extended19"
	case "parallel":
		flavor = "pcs-parallel"
	default:
		return "", nil, nil, errors.New("explicit native-profile standard, extended19 or parallel required")
	}
	if (flavor == "pcs-parallel" && c.bank != "parallel") || (flavor != "pcs-parallel" && c.bank != "ordinary") {
		return "", nil, nil, errors.New("explicit matching bank required")
	}
	routes, err := parseFlagContexts(c.context)
	if err != nil {
		return "", nil, nil, err
	}
	associations := make([]associationContext, len(routes))
	for i, route := range routes {
		associations[i] = route.association
	}
	raw, err := json.Marshal(associations)
	if err != nil {
		return "", nil, nil, err
	}
	return flavor, routes, raw, nil
}

// The context flag holds one entry per selection: the route of the selection
// and the association that the options operand carries.
const (
	flagContextBytes   = 131072
	flagContextEntries = 32
)

var flagRouteKeys = []string{"source", "destination", "endpoint", "group", "slot", "epoch"}

type flagRoute struct {
	source, destination   uint8
	endpoint, group, slot string
	epoch                 uint64
	association           associationContext
}

func parseFlagContexts(value string) ([]flagRoute, error) {
	if len(value) > flagContextBytes {
		return nil, errors.New("context exceeds input bound")
	}
	dec := json.NewDecoder(strings.NewReader(value))
	var entries []json.RawMessage
	if err := dec.Decode(&entries); err != nil {
		return nil, errors.New("context requires a JSON array")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("trailing context JSON")
	}
	if len(entries) < 1 || len(entries) > flagContextEntries {
		return nil, errors.New("context requires 1..32 entries")
	}
	routes := make([]flagRoute, len(entries))
	for i, entry := range entries {
		var err error
		if routes[i], err = parseFlagContext(entry, fmt.Sprintf("context[%d]", i)); err != nil {
			return nil, err
		}
	}
	return routes, nil
}

func parseFlagContext(raw json.RawMessage, path string) (flagRoute, error) {
	obj, err := parseObject(raw, path)
	if err != nil {
		return flagRoute{}, err
	}
	keys := append(append([]string(nil), flagRouteKeys...), associationKeys...)
	if err := requireKeys(obj, path, keys); err != nil {
		return flagRoute{}, err
	}
	var route flagRoute
	// The slot and group members are decoded here too: an unsigned member of
	// the flag refuses -0, which the options decoder reads as zero.
	for _, member := range []struct {
		key  string
		into any
	}{
		{"source", &route.source}, {"destination", &route.destination},
		{"endpoint", &route.endpoint}, {"group", &route.group}, {"slot", &route.slot},
		{"epoch", &route.epoch},
		{"serial_slot", new(uint8)}, {"native_slot", new(uint8)}, {"native_group", new(uint8)},
	} {
		value := obj[member.key]
		if string(value) == "null" || json.Unmarshal(value, member.into) != nil {
			return flagRoute{}, fmt.Errorf("options: %s.%s is null, mistyped or out of range", path, member.key)
		}
	}
	if route.association, err = associationFields(obj, path); err != nil {
		return flagRoute{}, err
	}
	return route, nil
}

type fieldbusEntry struct {
	iface   string
	options json.RawMessage
}

// fieldbusFlagValue is the value of -fieldbus-instances. The last occurrence
// of the flag replaces the earlier ones.
type fieldbusFlagValue struct {
	text    string
	entries []fieldbusEntry
}

func (v *fieldbusFlagValue) String() string { return v.text }

func (v *fieldbusFlagValue) Set(input string) error {
	entries, err := parseFieldbusEntries(input)
	if err != nil {
		return err
	}
	*v = fieldbusFlagValue{text: input, entries: entries}
	return nil
}

func parseFieldbusEntries(input string) ([]fieldbusEntry, error) {
	input = strings.TrimSpace(input)
	if input == "" {
		return nil, nil
	}
	var raws []json.RawMessage
	if input[0] != '[' || json.Unmarshal([]byte(input), &raws) != nil {
		return nil, errors.New("fieldbus instances require a JSON array")
	}
	entries := make([]fieldbusEntry, 0, len(raws))
	for i, raw := range raws {
		entry, err := parseFieldbusEntry(raw)
		if err != nil {
			return nil, fmt.Errorf("fieldbus instance %d: %w", i+1, err)
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

func parseFieldbusEntry(raw json.RawMessage) (fieldbusEntry, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if first, err := decoder.Token(); err != nil || first != json.Delim('{') {
		return fieldbusEntry{}, errors.New("entry must be an object")
	}
	members := make(map[string]json.RawMessage, 2)
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return fieldbusEntry{}, err
		}
		key, ok := token.(string)
		if !ok || (key != "interface" && key != "options") {
			return fieldbusEntry{}, errors.New("entry contains an unknown member")
		}
		if _, exists := members[key]; exists {
			return fieldbusEntry{}, fmt.Errorf("duplicate %q member", key)
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return fieldbusEntry{}, err
		}
		members[key] = value
	}
	var iface *string
	if err := json.Unmarshal(members["interface"], &iface); err != nil || iface == nil {
		return fieldbusEntry{}, errors.New("interface must be a string")
	}
	options := members["options"]
	if len(options) == 0 || options[0] != '{' {
		return fieldbusEntry{}, errors.New("options must be an object")
	}
	return fieldbusEntry{iface: *iface, options: options}, nil
}
