package driver

import (
	"sort"
	"strconv"
	"time"

	canbusreg "github.com/Project-Helianthus/helianthus-canbusreg"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/gree"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

// greeNamedPoint is one numeric register to which the protocol pages give a
// point name. class is the class whose read row takes the register, or zero
// where every decoded class can supply it.
type greeNamedPoint struct {
	name  string
	at    gree.Coordinate
	class canbusreg.GreeVRFDeviceClass
}

// greeNamedPoints are the registers that have a retained point. A register that
// the pages leave without a name of its own has none: its dictionary label is
// not a point name.
var greeNamedPoints = []greeNamedPoint{
	{"indoor_air_temperature", gree.Coordinate{Type: 0x20, Start: 0x00, Kind: canbusreg.GreeVRFDictionaryByte}, canbusreg.GreeVRFIndoorUnit},
	{"temperature_setpoint", gree.Coordinate{Type: 0x73, Start: 0x00, Kind: canbusreg.GreeVRFDictionaryByte}, canbusreg.GreeVRFIndoorUnit},
	{"relative_humidity", gree.Coordinate{Type: 0x20, Start: 0x09, Kind: canbusreg.GreeVRFDictionaryByte}, 0},
	{"wired_remote_humidity", gree.Coordinate{Type: 0x20, Start: 0x18, Kind: canbusreg.GreeVRFDictionaryByte}, 0},
	{"module_running_capacity", gree.Coordinate{Type: 0x31, Start: 0x85, Kind: canbusreg.GreeVRFDictionaryByte}, canbusreg.GreeVRFOutdoorUnit},
}

// greePointForms is the form of each dictionary unit of the named points.
var greePointForms = map[string]pointForm{
	"℃": temperatureForm(1),
	"%": numberForm("unit.ratio", 100),
	"‰": numberForm("unit.ratio", 1000),
}

// greeDeviceClasses are the device classes as the class table spells them.
var greeDeviceClasses = map[canbusreg.GreeVRFDeviceClass]string{
	canbusreg.GreeVRFOutdoorUnit: "outdoor_unit", canbusreg.GreeVRFIndoorUnit: "indoor_unit",
	canbusreg.GreeVRFHotWaterUnit: "hot_water_unit", canbusreg.GreeVRFWaterTank: "water_tank",
}

// greeUnitPoints are the points of one unit that the data family has identified
// in this receive lifetime. The unit of an addressed frame is its destination,
// so that family gives none. A point of one class is there as soon as the class
// is known. A point that any class can supply is there once this device has sent
// it, because the class does not say that the unit has the sensor.
//
// The index is the documented number of the unit within its class. No label
// carries the unit address.
func (h *greeHold) greeUnitPoints(anchor string, key canbusreg.GreeVRFRegisterKey, subject *semdriver.NodeRef) map[retainedKey]*retainedPoint {
	h.mu.Lock()
	defer h.mu.Unlock()
	identity := h.identities[greeIdentityKey(key, h.lifetime)]
	if key.Family != canbusreg.GreeVRFData || identity == nil || identity.Class == 0 {
		return nil
	}
	points := map[retainedKey]*retainedPoint{}
	for _, one := range greeNamedPoints {
		held := greeTouchKey(anchor, canbusreg.GreeVRFTypedPoint{Key: key, Row: canbusreg.GreeVRFDictionaryRow{
			Type: one.at.Type, Coordinate: one.at.Start, Kind: one.at.Kind,
		}})
		if one.class != identity.Class && (one.class != 0 || h.seen[held].identity != identity) {
			continue
		}
		row, ok := canbusreg.LookupGreeVRFDictionary(one.at.Type, one.at.Start, one.at.Kind)
		form, scaled := greePointForms[row.Unit]
		if !ok || !scaled {
			continue
		}
		class := identity.Class
		name := retainedKey{device: greeDeviceClasses[class], name: one.name, channel: strconv.Itoa(int(identity.DisplayNumber()))}
		points[name] = &retainedPoint{
			row:     pointRow{name: name.name, channel: name.channel, unit: row.Unit, form: form, scope: "instance"},
			subject: subject,
			held:    func() ([]byte, time.Duration, bool) { return h.heldNumber(held, class, form) },
		}
	}
	return points
}

// heldNumber is the retained observation of one register as a number, for the
// class of unit that the point is about. It gives no value when the register
// holds nothing from such a unit or nothing with a valid number. The value of a
// device that has since left the address is not current.
func (h *greeHold) heldNumber(held string, class canbusreg.GreeVRFDeviceClass, form pointForm) ([]byte, time.Duration, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	item, ok := h.seen[held]
	if !ok || item.identity == nil || item.identity.Class != class || pointValidity(item.point) != "good" {
		return nil, 0, false
	}
	text, ok := ratioText(item.point.Value.Numerator, item.point.Value.Denominator)
	if !ok {
		return nil, 0, false
	}
	value, ok := form.encode(nsRow{value: &text})
	if !ok {
		return nil, 0, false
	}
	return value, item.evidence.Monotonic, item.identity == h.identities[greeIdentityKey(item.point.Key, h.lifetime)]
}

// declareGreePoints declares the points of an identified unit that are not
// declared yet. Without a registry of observed members it does nothing.
func (b *nsBook) declareGreePoints(key canbusreg.GreeVRFRegisterKey) error {
	b.mu.Lock()
	registry := b.retained.registry
	b.mu.Unlock()
	anchor, configured := b.inst.anchorOf(key.Unit)
	if registry == nil || !configured {
		return nil
	}
	// The host accepts instance keys that no equipment identity can carry. The
	// class and the number still identify the point, so it only has no subject.
	var subject *semdriver.NodeRef
	if ref, err := GreeEquipmentKey(registry.Root().Bridge, b.inst.key, anchor).Ref(); err == nil {
		subject = &ref
	}
	points := greeHoldOf(b.inst).greeUnitPoints(anchor, key, subject)
	var undeclared []retainedKey
	b.mu.Lock()
	for name, point := range points {
		if b.retained.points[name] == nil {
			b.retained.points[name] = point
		}
		if !b.retained.points[name].registered {
			undeclared = append(undeclared, name)
		}
	}
	b.mu.Unlock()
	sort.Slice(undeclared, func(a, c int) bool { return undeclared[a].name < undeclared[c].name })
	for _, name := range undeclared {
		if err := b.registerPoint(name); err != nil {
			return err
		}
	}
	return nil
}

// declareIdentifiedGreePoints declares the points of every unit that was
// identified before the namespace was registered.
func (b *nsBook) declareIdentifiedGreePoints() error {
	h := greeHoldOf(b.inst)
	h.mu.Lock()
	var keys []canbusreg.GreeVRFRegisterKey
	for scope := range h.identities {
		if scope.lifetime == h.lifetime {
			keys = append(keys, scope.register)
		}
	}
	h.mu.Unlock()
	for _, key := range keys {
		if err := b.declareGreePoints(key); err != nil {
			return err
		}
	}
	return nil
}

// nodeKind is the node kind of a point: the class of the unit it is
// about, or the battery pack.
func (k retainedKey) nodeKind() semreg.DefinitionID {
	if k.device == "" {
		return retainedPointNodeKind
	}
	return semreg.DefinitionID("native.device." + k.device)
}
