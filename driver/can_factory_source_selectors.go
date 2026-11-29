package driver

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// ParseGrowattLINKSourceSelectors parses the ordered LINK source selector flag.
// It fills Source, ProjectCode, Release and Choice. The caller supplies the
// remaining LINK configuration. An entry with use_default selects project and release.
func ParseGrowattLINKSourceSelectors(value, project, release string) ([]LINKSourceSelection, error) {
	if len(value) > 16384 {
		return nil, errors.New("source selectors exceed input bound")
	}
	dec := json.NewDecoder(strings.NewReader(value))
	if token, err := dec.Token(); err != nil || token != json.Delim('[') {
		return nil, errors.New("source selectors require an array")
	}
	var selections []LINKSourceSelection
	seen := make(map[uint8]bool)
	for dec.More() {
		if len(selections) == 32 {
			return nil, errors.New("source selector bound is 32")
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, err
		}
		selection, err := parseLINKSourceSelector(raw, project, release)
		if err != nil {
			return nil, err
		}
		if seen[selection.Source] {
			return nil, errors.New("invalid or duplicate source")
		}
		seen[selection.Source] = true
		selections = append(selections, selection)
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("trailing source selector JSON")
	}
	if len(selections) == 0 {
		return nil, errors.New("at least one source selector required")
	}
	return selections, nil
}

func parseLINKSourceSelector(raw json.RawMessage, project, release string) (LINKSourceSelection, error) {
	keys, err := parseObject(raw, "source selector")
	if err != nil {
		return LINKSourceSelection{}, err
	}
	for key := range keys {
		switch key {
		case "source", "project_code", "release", "contract", "use_default":
		default:
			return LINKSourceSelection{}, fmt.Errorf("unknown source selector key %q", key)
		}
	}
	var s LINKSourceSelection
	if err := json.Unmarshal(keys["source"], &s.Source); err != nil ||
		s.Source == 0 || s.Source == 255 || s.Source == coordinatorSource || s.Source == coordinatorDestination {
		return LINKSourceSelection{}, errors.New("invalid or duplicate source")
	}
	if json.Unmarshal(keys["contract"], &s.Choice) != nil || (s.Choice != "legacy19" && s.Choice != "release11") {
		return LINKSourceSelection{}, errors.New("explicit native contract required")
	}
	if rawDefault, defaults := keys["use_default"]; defaults {
		var use bool
		if json.Unmarshal(rawDefault, &use) != nil || !use || len(keys) != 3 {
			return LINKSourceSelection{}, errors.New("default and explicit selectors cannot mix")
		}
		s.ProjectCode, s.Release = project, release
	} else {
		if len(keys) != 4 || json.Unmarshal(keys["project_code"], &s.ProjectCode) != nil ||
			json.Unmarshal(keys["release"], &s.Release) != nil {
			return LINKSourceSelection{}, errors.New("explicit project and release required")
		}
	}
	if len(s.ProjectCode) != 4 || len(s.Release) != 4 {
		return LINKSourceSelection{}, errors.New("exact project and release required")
	}
	return s, nil
}
