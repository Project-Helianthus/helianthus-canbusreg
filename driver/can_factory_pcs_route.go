package driver

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Project-Helianthus/helianthus-canbus"

	canbusreg "github.com/Project-Helianthus/helianthus-canbusreg"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/pcs"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/roweval"
)

// requireExtendedPCSRoute refuses an extended selection whose route is unset
// or whose source or destination member is omitted. An omitted address stays
// zero on the decoded selection and is not a route: that zero would plan the
// selection and admit its clock command while the local selection decodes no
// telemetry. routeSeen is the route members still present after the options
// walk. Standard and parallel selections keep an unset route.
func requireExtendedPCSRoute(s PCSSelection, routeSeen map[string]bool) error {
	if s.Flavor != "pcs-extended19" {
		return nil
	}
	if !s.RouteSet || !routeSeen["source"] || !routeSeen["destination"] {
		return errors.New("options: pcs route is required")
	}
	return nil
}

// validatePCSRouteMembers checks source, destination and route_set on every
// pcs object the decoder merges into the selection. The decoder matches that
// member without regard to case and writes each object into the same value,
// so an empty later object leaves earlier route keys in place. A null member
// clears the selection, so those route members are no longer present. Naming
// one of them again after the null is still a duplicate: the decoder would
// otherwise keep the last source. The returned set is the route members still
// present. Unknown keys stay with the strict options decoder. Omitted keys
// stay zero. Duplicate, null and mistyped values of these three are refused;
// other pcs members keep the decoder's own handling.
func validatePCSRouteMembers(raw json.RawMessage) (map[string]bool, error) {
	dec := json.NewDecoder(bytes.NewReader(bytes.TrimSpace(raw)))
	tok, err := dec.Token()
	if err != nil {
		return nil, nil
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return nil, nil
	}
	seen := map[string]bool{}
	cleared := map[string]bool{}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, nil
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, nil
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, nil
		}
		if !strings.EqualFold(key, "pcs") {
			continue
		}
		trimmed := bytes.TrimSpace(value)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			for name := range seen {
				cleared[name] = true
			}
			seen = map[string]bool{}
			continue
		}
		if err := validatePCSRouteObject(trimmed, seen, cleared); err != nil {
			return nil, err
		}
	}
	return seen, nil
}

func validatePCSRouteObject(raw json.RawMessage, seen, cleared map[string]bool) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return errors.New("options: pcs is mistyped")
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return errors.New("options: pcs is mistyped")
	}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return errors.New("options: pcs is mistyped")
		}
		key, ok := keyTok.(string)
		if !ok {
			return errors.New("options: pcs is mistyped")
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return fmt.Errorf("options: pcs.%s is mistyped", key)
		}
		name, route := canonicalRouteKey(key)
		if !route {
			continue
		}
		if seen[name] || cleared[name] {
			return fmt.Errorf("options: pcs.%s is duplicated", name)
		}
		seen[name] = true
		if err := validateRouteValue(name, value); err != nil {
			return err
		}
	}
	end, err := dec.Token()
	if err != nil || end != json.Delim('}') {
		return errors.New("options: pcs is mistyped")
	}
	return nil
}

func canonicalRouteKey(key string) (string, bool) {
	switch {
	case strings.EqualFold(key, "source"):
		return "source", true
	case strings.EqualFold(key, "destination"):
		return "destination", true
	case strings.EqualFold(key, "route_set"):
		return "route_set", true
	default:
		return "", false
	}
}

func validateRouteValue(name string, raw json.RawMessage) error {
	if name == "route_set" {
		_, err := parseBool(raw, "pcs.route_set")
		return err
	}
	_, err := parseByte(raw, "pcs."+name)
	return err
}

// extendedRouteDecodes reports whether DecodePCSExtended accepts a frame
// addressed to the selection's own route as a write route. An ordinary
// record and the state record are enough: every ordinary kind shares the
// route gate, and the state record is the only other kind the decoder can
// accept. Eight zero bytes are still accepted when the route matches and
// rejected when it does not. A route that matches neither admits no
// extended clock. Acceptance of the gateway-state record kept raw is not
// that route: the record status is accepted and every field stays raw.
func extendedRouteDecodes(sel canbusreg.Selection) bool {
	c := sel.SelectionSpecValue()
	var payload [8]byte
	for _, kind := range []uint32{0x1902, 0x1910} {
		id, err := canbus.NewExtendedID(kind<<16 | uint32(c.Destination)<<8 | uint32(c.Source))
		if err != nil {
			continue
		}
		frame, err := canbus.NewFrame(id, payload[:])
		if err != nil {
			continue
		}
		in := canbusreg.LINKInput{
			Evidence:  canbusreg.Evidence{Frame: frame, Interface: c.Interface, Sequence: 1},
			Epoch:     c.Epoch,
			Direction: c.Direction,
			Scope:     c.Scope,
			Bank:      c.Bank,
			Endpoint:  c.Endpoint,
			Group:     c.Group,
			Slot:      c.Slot,
		}
		decoded := canbusreg.DecodePCSExtended(sel, in)
		if decoded.Status != "accepted" {
			continue
		}
		if kind == 0x1910 && !extendedStateFieldAccepted(decoded) {
			continue
		}
		return true
	}
	return false
}

// extendedStateFieldAccepted reports a state-record field the decoder
// accepted. A raw-only gateway record has none: its fields stay raw.
func extendedStateFieldAccepted(decoded canbusreg.NativeResult) bool {
	for _, field := range decoded.Fields {
		if field.Status == "accepted" {
			return true
		}
	}
	return false
}

// evaluatePCSExtended returns the rows of the extended evaluations when the
// selection's flavor is the extended one and the frame's route matches.
// Another flavor, a route that does not match, and a frame neither evaluation
// turns into rows give nothing. The decoder status is not a row.
func (i *instance) evaluatePCSExtended(sel canbusreg.Selection, in canbusreg.PCSStandardPCSInput, e canbusreg.Evidence) (map[string]roweval.Evaluation, roweval.Reason, error) {
	if i.config.Options.PCS == nil || i.config.Options.PCS.Flavor != "pcs-extended19" {
		return nil, "", nil
	}
	linkIn := in.LINKInput
	observed, reason, err := pcs.EvaluateExtended(sel, linkIn)
	if err != nil {
		return nil, "", err
	}
	if reason == "" && len(observed.Rows) > 0 {
		return i.attachExtendedCandidates(sel, linkIn, e, observed.Rows, pcs.ExtendedQualifiers)
	}
	faults, reason, err := pcs.EvaluateExtendedFaults(sel, linkIn)
	if err != nil {
		return nil, "", err
	}
	if reason == "" && len(faults.Rows) > 0 {
		return i.attachExtendedCandidates(sel, linkIn, e, faults.Rows, pcs.ExtendedFaultQualifiers)
	}
	return nil, "", nil
}

// attachExtendedCandidates keeps the evaluator's rows and attaches a candidate
// only where the extended binding table already admits that row's selector.
// The selector is the one the row declares, with the route bytes zero; the
// frame identifier is not rebuilt here.
func (i *instance) attachExtendedCandidates(sel canbusreg.Selection, in canbusreg.LINKInput, e canbusreg.Evidence, rows map[string]roweval.Evaluation, qualifiers func(canbusreg.Selection, canbusreg.LINKInput, uint32) roweval.Qualifiers) (map[string]roweval.Evaluation, roweval.Reason, error) {
	table := pcs.BoundExtendedTable()
	admitted := map[pcs.Selector]struct{}{}
	var kind uint32
	for _, row := range table.Native {
		if row.ID == "" {
			continue
		}
		if _, ok := rows[row.ID]; !ok {
			continue
		}
		admitted[row.At] = struct{}{}
		kind = row.At.Identifier >> 16
	}
	if len(admitted) == 0 {
		return rows, "", nil
	}
	extra, err := candidatesOf(table, e, qualifiers(sel, in, kind), pcs.Descriptors(), i.projectTemplate(e, policyOf(table.Bindings), ""), projectRoles(i.key, "", table.Bindings), func(at pcs.Selector) bool {
		_, ok := admitted[at]
		return ok
	})
	if err != nil {
		return nil, "", err
	}
	return mergeCandidates(rows, extra), "", nil
}
