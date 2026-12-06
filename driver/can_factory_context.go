package driver

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus"
	"github.com/Project-Helianthus/helianthus-canbus/receiver"

	canbusreg "github.com/Project-Helianthus/helianthus-canbusreg"
)

// associationContext is the caller's association assertion for one PCS
// selection or one LINK source. Destination, endpoint, group, slot, epoch and
// source stay on the typed selection and are not repeated here.
type associationContext struct {
	InterfaceIndex     int
	SerialSlot         uint8
	SerialSlotValid    bool
	NativeSlot         uint8
	NativeGroup        uint8
	SlotValid          bool
	GroupValid         bool
	PublisherResolved  bool
	MeasurementValid   bool
	TemperatureValid   bool
	TopologyAssociated bool
	FieldAge           time.Duration
	Cells              vectorAssertion
	Sensors            vectorAssertion
}

type vectorAssertion struct {
	Count      int
	CountValid bool
	Gates      [4]measurementGate
}

type measurementGate struct {
	Configured bool
	Valid      bool
	Status     string
	Age        time.Duration
}

var associationKeys = []string{
	"interface_index", "serial_slot", "serial_slot_valid", "native_slot", "native_group",
	"slot_valid", "group_valid", "publisher_resolved", "measurement_valid", "temperature_valid",
	"topology_associated", "field_age", "cells", "sensors",
}

var vectorKeys = []string{"count", "count_valid", "gates"}

var gateKeys = []string{"configured", "valid", "status", "age"}

func contextPresent(raw json.RawMessage) bool {
	return len(bytes.TrimSpace(raw)) != 0
}

func noteConfigured(cfg InstanceConfig) InstanceConfig {
	cfg.ConfiguredAt = receiver.MonotonicAt(time.Now())
	return cfg
}

func (c InstanceConfig) receiverIdentity() (canbus.InterfaceIdentity, error) {
	index := 1
	if len(c.Context) > 0 {
		index = c.Context[0].InterfaceIndex
	}
	return canbus.NewInterfaceIdentity(c.Interface, index)
}

func (i *instance) ownsRecord(e canbusreg.Evidence) bool {
	if e.Interface.Name() != i.config.Interface || len(i.config.Context) == 0 {
		return false
	}
	return e.Interface.Index() == i.config.Context[0].InterfaceIndex
}

func (i *instance) contextAt(index int) associationContext {
	if index < 0 || index >= len(i.config.Context) {
		return associationContext{}
	}
	elapsed := time.Duration(0)
	now := receiver.MonotonicAt(time.Now())
	if i.config.ConfiguredAt > 0 && now >= i.config.ConfiguredAt {
		elapsed = now - i.config.ConfiguredAt
	}
	return i.config.Context[index].aged(elapsed)
}

func configuredFreshness(o Options) (string, string, bool) {
	if (o.Profile != ProfileV104 && o.Profile != ProfileGree) || o.CacheAge <= 0 {
		return "", "", false
	}
	age := int64(o.CacheAge)
	return strconv.FormatInt(age, 10), strconv.FormatInt(age+1, 10), true
}

func parseContexts(raw json.RawMessage) ([]associationContext, error) {
	if !contextPresent(raw) {
		return nil, errors.New("options: context is required")
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, errors.New("options: context is null")
	}
	dec := json.NewDecoder(bytes.NewReader(bytes.TrimSpace(raw)))
	tok, err := dec.Token()
	if err != nil {
		return nil, errors.New("options: context is mistyped")
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '[' {
		return nil, errors.New("options: context is mistyped")
	}
	var out []associationContext
	for n := 0; dec.More(); n++ {
		var elem json.RawMessage
		if err := dec.Decode(&elem); err != nil {
			return nil, fmt.Errorf("options: context[%d] is mistyped", n)
		}
		if bytes.Equal(bytes.TrimSpace(elem), []byte("null")) {
			return nil, fmt.Errorf("options: context[%d] is null", n)
		}
		ctx, err := parseAssociation(elem, fmt.Sprintf("context[%d]", n))
		if err != nil {
			return nil, err
		}
		out = append(out, ctx)
	}
	end, err := dec.Token()
	if err != nil || end != json.Delim(']') {
		return nil, errors.New("options: context is mistyped")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("options: context has trailing data")
	}
	return out, nil
}

func parseAssociation(raw json.RawMessage, path string) (associationContext, error) {
	obj, err := parseObject(raw, path)
	if err != nil {
		return associationContext{}, err
	}
	if err := requireKeys(obj, path, associationKeys); err != nil {
		return associationContext{}, err
	}
	return associationFields(obj, path)
}

func associationFields(obj map[string]json.RawMessage, path string) (associationContext, error) {
	var ctx associationContext
	var err error
	if ctx.InterfaceIndex, err = parsePositive(obj["interface_index"], path+".interface_index"); err != nil {
		return associationContext{}, err
	}
	if ctx.SerialSlot, err = parseByte(obj["serial_slot"], path+".serial_slot"); err != nil {
		return associationContext{}, err
	}
	if ctx.SerialSlotValid, err = parseBool(obj["serial_slot_valid"], path+".serial_slot_valid"); err != nil {
		return associationContext{}, err
	}
	if ctx.NativeSlot, err = parseByte(obj["native_slot"], path+".native_slot"); err != nil {
		return associationContext{}, err
	}
	if ctx.NativeGroup, err = parseByte(obj["native_group"], path+".native_group"); err != nil {
		return associationContext{}, err
	}
	if ctx.SlotValid, err = parseBool(obj["slot_valid"], path+".slot_valid"); err != nil {
		return associationContext{}, err
	}
	if ctx.GroupValid, err = parseBool(obj["group_valid"], path+".group_valid"); err != nil {
		return associationContext{}, err
	}
	if ctx.PublisherResolved, err = parseBool(obj["publisher_resolved"], path+".publisher_resolved"); err != nil {
		return associationContext{}, err
	}
	if ctx.MeasurementValid, err = parseBool(obj["measurement_valid"], path+".measurement_valid"); err != nil {
		return associationContext{}, err
	}
	if ctx.TemperatureValid, err = parseBool(obj["temperature_valid"], path+".temperature_valid"); err != nil {
		return associationContext{}, err
	}
	if ctx.TopologyAssociated, err = parseBool(obj["topology_associated"], path+".topology_associated"); err != nil {
		return associationContext{}, err
	}
	if ctx.FieldAge, err = parseAge(obj["field_age"], path+".field_age"); err != nil {
		return associationContext{}, err
	}
	if ctx.Cells, err = parseVector(obj["cells"], path+".cells", 16); err != nil {
		return associationContext{}, err
	}
	if ctx.Sensors, err = parseVector(obj["sensors"], path+".sensors", 8); err != nil {
		return associationContext{}, err
	}
	return ctx, nil
}

func parseVector(raw json.RawMessage, path string, max int) (vectorAssertion, error) {
	obj, err := parseObject(raw, path)
	if err != nil {
		return vectorAssertion{}, err
	}
	if err := requireKeys(obj, path, vectorKeys); err != nil {
		return vectorAssertion{}, err
	}
	count, err := parseBounded(obj["count"], path+".count", max)
	if err != nil {
		return vectorAssertion{}, err
	}
	valid, err := parseBool(obj["count_valid"], path+".count_valid")
	if err != nil {
		return vectorAssertion{}, err
	}
	if valid && count == 0 {
		return vectorAssertion{}, fmt.Errorf("options: %s.count_valid requires a positive count", path)
	}
	gates, err := parseGates(obj["gates"], path+".gates")
	if err != nil {
		return vectorAssertion{}, err
	}
	return vectorAssertion{Count: count, CountValid: valid, Gates: gates}, nil
}

func parseGates(raw json.RawMessage, path string) ([4]measurementGate, error) {
	var zero [4]measurementGate
	trimmed := bytes.TrimSpace(raw)
	if bytes.Equal(trimmed, []byte("null")) {
		return zero, fmt.Errorf("options: %s is null", path)
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil {
		return zero, fmt.Errorf("options: %s is mistyped", path)
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '[' {
		return zero, fmt.Errorf("options: %s is mistyped", path)
	}
	var gates []measurementGate
	for n := 0; dec.More(); n++ {
		var elem json.RawMessage
		if err := dec.Decode(&elem); err != nil {
			return zero, fmt.Errorf("options: %s[%d] is mistyped", path, n)
		}
		gate, err := parseGate(elem, fmt.Sprintf("%s[%d]", path, n))
		if err != nil {
			return zero, err
		}
		gates = append(gates, gate)
	}
	end, err := dec.Token()
	if err != nil || end != json.Delim(']') {
		return zero, fmt.Errorf("options: %s is mistyped", path)
	}
	if _, err := dec.Token(); err != io.EOF {
		return zero, fmt.Errorf("options: %s has trailing data", path)
	}
	if len(gates) != 4 {
		return zero, fmt.Errorf("options: %s requires four entries", path)
	}
	copy(zero[:], gates)
	return zero, nil
}

func parseGate(raw json.RawMessage, path string) (measurementGate, error) {
	obj, err := parseObject(raw, path)
	if err != nil {
		return measurementGate{}, err
	}
	if err := requireKeys(obj, path, gateKeys); err != nil {
		return measurementGate{}, err
	}
	var gate measurementGate
	if gate.Configured, err = parseBool(obj["configured"], path+".configured"); err != nil {
		return measurementGate{}, err
	}
	if gate.Valid, err = parseBool(obj["valid"], path+".valid"); err != nil {
		return measurementGate{}, err
	}
	if gate.Status, err = parseStatus(obj["status"], path+".status"); err != nil {
		return measurementGate{}, err
	}
	if gate.Age, err = parseAge(obj["age"], path+".age"); err != nil {
		return measurementGate{}, err
	}
	return gate, nil
}

func parseObject(raw json.RawMessage, path string) (map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if bytes.Equal(trimmed, []byte("null")) {
		return nil, fmt.Errorf("options: %s is null", path)
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("options: %s is mistyped", path)
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return nil, fmt.Errorf("options: %s is mistyped", path)
	}
	obj := map[string]json.RawMessage{}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("options: %s is mistyped", path)
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, fmt.Errorf("options: %s is mistyped", path)
		}
		if _, exists := obj[key]; exists {
			return nil, fmt.Errorf("options: %s.%s is duplicated", path, key)
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, fmt.Errorf("options: %s.%s is mistyped", path, key)
		}
		obj[key] = value
	}
	end, err := dec.Token()
	if err != nil || end != json.Delim('}') {
		return nil, fmt.Errorf("options: %s is mistyped", path)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("options: %s has trailing data", path)
	}
	return obj, nil
}

func requireKeys(obj map[string]json.RawMessage, path string, keys []string) error {
	known := map[string]struct{}{}
	for _, key := range keys {
		known[key] = struct{}{}
		if _, ok := obj[key]; !ok {
			return fmt.Errorf("options: %s.%s is required", path, key)
		}
	}
	for key := range obj {
		if _, ok := known[key]; !ok {
			return fmt.Errorf("options: %s.%s is unknown", path, key)
		}
	}
	return nil
}

func parseBool(raw json.RawMessage, path string) (bool, error) {
	s := bytes.TrimSpace(raw)
	switch string(s) {
	case "true":
		return true, nil
	case "false":
		return false, nil
	case "null":
		return false, fmt.Errorf("options: %s is null", path)
	default:
		return false, fmt.Errorf("options: %s is mistyped", path)
	}
}

func parsePositive(raw json.RawMessage, path string) (int, error) {
	n, err := parseInt(raw, path)
	if err != nil {
		return 0, err
	}
	if n <= 0 || n > int64(math.MaxInt) {
		return 0, fmt.Errorf("options: %s must be positive", path)
	}
	return int(n), nil
}

func parseByte(raw json.RawMessage, path string) (uint8, error) {
	n, err := parseInt(raw, path)
	if err != nil {
		return 0, err
	}
	if n < 0 || n > 255 {
		return 0, fmt.Errorf("options: %s is outside 0..255", path)
	}
	return uint8(n), nil
}

func parseBounded(raw json.RawMessage, path string, max int) (int, error) {
	n, err := parseInt(raw, path)
	if err != nil {
		return 0, err
	}
	if n < 0 || n > int64(max) {
		return 0, fmt.Errorf("options: %s is outside 0..%d", path, max)
	}
	return int(n), nil
}

func parseInt(raw json.RawMessage, path string) (int64, error) {
	s := bytes.TrimSpace(raw)
	if bytes.Equal(s, []byte("null")) {
		return 0, fmt.Errorf("options: %s is null", path)
	}
	if len(s) == 0 || s[0] == '"' || s[0] == '{' || s[0] == '[' || s[0] == 't' || s[0] == 'f' {
		return 0, fmt.Errorf("options: %s is mistyped", path)
	}
	dec := json.NewDecoder(bytes.NewReader(s))
	var num json.Number
	if err := dec.Decode(&num); err != nil {
		return 0, fmt.Errorf("options: %s is mistyped", path)
	}
	if _, err := dec.Token(); err != io.EOF {
		return 0, fmt.Errorf("options: %s has trailing data", path)
	}
	if strings.ContainsAny(num.String(), ".eE") {
		return 0, fmt.Errorf("options: %s is mistyped", path)
	}
	n, err := num.Int64()
	if err != nil {
		return 0, fmt.Errorf("options: %s is mistyped", path)
	}
	return n, nil
}

func parseAge(raw json.RawMessage, path string) (time.Duration, error) {
	s := bytes.TrimSpace(raw)
	if bytes.Equal(s, []byte("null")) {
		return 0, fmt.Errorf("options: %s is null", path)
	}
	if len(s) == 0 || s[0] != '"' {
		return 0, fmt.Errorf("options: %s is mistyped", path)
	}
	var text string
	if err := json.Unmarshal(s, &text); err != nil {
		return 0, fmt.Errorf("options: %s is mistyped", path)
	}
	age, err := time.ParseDuration(text)
	if err != nil {
		return 0, fmt.Errorf("options: %s is mistyped", path)
	}
	if age < 0 {
		return 0, fmt.Errorf("options: %s is negative", path)
	}
	return age, nil
}

func parseStatus(raw json.RawMessage, path string) (string, error) {
	s := bytes.TrimSpace(raw)
	if bytes.Equal(s, []byte("null")) {
		return "", fmt.Errorf("options: %s is null", path)
	}
	if len(s) == 0 || s[0] != '"' {
		return "", fmt.Errorf("options: %s is mistyped", path)
	}
	var text string
	if err := json.Unmarshal(s, &text); err != nil {
		return "", fmt.Errorf("options: %s is mistyped", path)
	}
	switch text {
	case "", "absent", "invalid", "unsupported", "stale", "conflict":
		return text, nil
	default:
		return "", fmt.Errorf("options: %s is not a measurement status", path)
	}
}

func addAge(base, elapsed time.Duration) time.Duration {
	if base < 0 {
		base = 0
	}
	if elapsed <= 0 {
		return base
	}
	if base > time.Duration(math.MaxInt64)-elapsed {
		return time.Duration(math.MaxInt64)
	}
	return base + elapsed
}

func (c associationContext) aged(elapsed time.Duration) associationContext {
	c.FieldAge = addAge(c.FieldAge, elapsed)
	for n := range c.Cells.Gates {
		c.Cells.Gates[n].Age = addAge(c.Cells.Gates[n].Age, elapsed)
	}
	for n := range c.Sensors.Gates {
		c.Sensors.Gates[n].Age = addAge(c.Sensors.Gates[n].Age, elapsed)
	}
	return c
}

func (c associationContext) summaryGates() canbusreg.SummaryGates {
	return canbusreg.SummaryGates{
		FineTemperatureValid: c.TemperatureValid,
		Maximum:              c.Sensors.Gates[0].native(),
		Minimum:              c.Sensors.Gates[1].native(),
		Mean:                 c.Sensors.Gates[2].native(),
		Contributors: canbusreg.VectorSnapshot{
			Kind: "temperatures", ConfiguredCount: c.Sensors.Count, CountValid: c.Sensors.CountValid, AddressableSlots: 4,
		},
	}
}

func (c associationContext) cellGates() [4]canbusreg.MeasurementGate {
	return nativeGates(c.Cells.Gates)
}

func (c associationContext) sensorGates() [4]canbusreg.MeasurementGate {
	return nativeGates(c.Sensors.Gates)
}

func nativeGates(gates [4]measurementGate) [4]canbusreg.MeasurementGate {
	var out [4]canbusreg.MeasurementGate
	for n, gate := range gates {
		out[n] = gate.native()
	}
	return out
}

func (g measurementGate) native() canbusreg.MeasurementGate {
	return canbusreg.MeasurementGate{Configured: g.Configured, Valid: g.Valid, Status: g.Status, Age: g.Age}
}

func identityInput(in canbusreg.PCSStandardPCSInput, ctx associationContext) canbusreg.PCSIdentityPCSInput {
	return canbusreg.PCSIdentityPCSInput{
		PCSStandardPCSInput: in, SerialSlot: ctx.SerialSlot, SerialSlotValid: ctx.SerialSlotValid,
	}
}

func slotInput(in canbusreg.PCSStandardPCSInput, ctx associationContext) canbusreg.PCSSlotPCSInput {
	return canbusreg.PCSSlotPCSInput{
		PCSIdentityPCSInput: identityInput(in, ctx),
		SlotValid:           ctx.SlotValid, GroupValid: ctx.GroupValid,
		NativeSlot: ctx.NativeSlot, NativeGroup: ctx.NativeGroup,
	}
}

func openContext(index int) associationContext {
	return associationContext{InterfaceIndex: index, PublisherResolved: true, MeasurementValid: true}
}

func (c associationContext) MarshalJSON() ([]byte, error) {
	return json.Marshal(contextWire{
		InterfaceIndex: c.InterfaceIndex, SerialSlot: int(c.SerialSlot), SerialSlotValid: c.SerialSlotValid,
		NativeSlot: int(c.NativeSlot), NativeGroup: int(c.NativeGroup), SlotValid: c.SlotValid, GroupValid: c.GroupValid,
		PublisherResolved: c.PublisherResolved, MeasurementValid: c.MeasurementValid, TemperatureValid: c.TemperatureValid,
		TopologyAssociated: c.TopologyAssociated, FieldAge: c.FieldAge.String(),
		Cells: c.Cells.wire(), Sensors: c.Sensors.wire(),
	})
}

func (v vectorAssertion) wire() vectorWire {
	var gates [4]gateWire
	for n, gate := range v.Gates {
		gates[n] = gateWire{Configured: gate.Configured, Valid: gate.Valid, Status: gate.Status, Age: gate.Age.String()}
	}
	return vectorWire{Count: v.Count, CountValid: v.CountValid, Gates: gates}
}

type contextWire struct {
	InterfaceIndex     int        `json:"interface_index"`
	SerialSlot         int        `json:"serial_slot"`
	SerialSlotValid    bool       `json:"serial_slot_valid"`
	NativeSlot         int        `json:"native_slot"`
	NativeGroup        int        `json:"native_group"`
	SlotValid          bool       `json:"slot_valid"`
	GroupValid         bool       `json:"group_valid"`
	PublisherResolved  bool       `json:"publisher_resolved"`
	MeasurementValid   bool       `json:"measurement_valid"`
	TemperatureValid   bool       `json:"temperature_valid"`
	TopologyAssociated bool       `json:"topology_associated"`
	FieldAge           string     `json:"field_age"`
	Cells              vectorWire `json:"cells"`
	Sensors            vectorWire `json:"sensors"`
}

type vectorWire struct {
	Count      int         `json:"count"`
	CountValid bool        `json:"count_valid"`
	Gates      [4]gateWire `json:"gates"`
}

type gateWire struct {
	Configured bool   `json:"configured"`
	Valid      bool   `json:"valid"`
	Status     string `json:"status"`
	Age        string `json:"age"`
}

func openContextList(index, count int) (json.RawMessage, error) {
	if count < 1 {
		count = 1
	}
	list := make([]associationContext, count)
	for n := range list {
		list[n] = openContext(index)
	}
	return json.Marshal(list)
}

func attachContexts(raw []byte, index, count int) ([]byte, error) {
	if bytes.Contains(raw, []byte(`"context"`)) {
		return raw, nil
	}
	list, err := openContextList(index, count)
	if err != nil {
		return nil, err
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[len(raw)-1] != '}' {
		return nil, errors.New("options object is incomplete")
	}
	out := make([]byte, 0, len(raw)+len(list)+12)
	out = append(out, raw[:len(raw)-1]...)
	out = append(out, []byte(`,"context":`)...)
	out = append(out, list...)
	out = append(out, '}')
	return out, nil
}
