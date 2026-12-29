package driver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus"

	canbusreg "github.com/Project-Helianthus/helianthus-canbusreg"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/gree"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/roweval"
)

// GreeZoneRelation is one configured association of a unit with a zone.
// Priority is the unit's declared priority as a source of that zone, and
// SettingOwner declares the unit the owner of the zone's setting,
// independently of any read score.
type GreeZoneRelation struct {
	Zone         string `json:"zone"`
	Basis        string `json:"basis"`
	Priority     *int32 `json:"priority,omitempty"`
	SettingOwner bool   `json:"setting_owner,omitempty"`
}

// GreeHumidityZone declares the measured zone and the installer basis for one
// humidity point as reported by a configured unit.
type GreeHumidityZone struct {
	Zone     string `json:"zone"`
	Basis    string `json:"basis"`
	Priority *int32 `json:"priority,omitempty"`
}

// GreeSystemRelation declares the system a unit belongs to. Priority is the
// unit's declared priority as a source of that system.
type GreeSystemRelation struct {
	System   string `json:"system"`
	Basis    string `json:"basis"`
	Priority *int32 `json:"priority,omitempty"`
}

// GreeCircuitRelation declares the refrigerant circuit of a unit. Priority is
// the unit's declared priority as a source of that circuit.
type GreeCircuitRelation struct {
	Circuit  string `json:"circuit"`
	Basis    string `json:"basis"`
	Priority *int32 `json:"priority,omitempty"`
}

// GreeUnit is one configured unit: the operator's equipment anchor, the
// documented unit coordinate of its register image and addressed-write target,
// and its optional air-supply, humidity, system and refrigerant-circuit
// associations.
type GreeUnit struct {
	Anchor                  string             `json:"anchor"`
	Unit                    uint8              `json:"unit"`
	Zones                   []GreeZoneRelation `json:"zones,omitempty"`
	HumiditySensorZone      *GreeHumidityZone  `json:"humidity_sensor_zone,omitempty"`
	WiredRemoteHumidityZone *GreeHumidityZone  `json:"wired_remote_humidity_zone,omitempty"`

	System             *GreeSystemRelation  `json:"system,omitempty"`
	RefrigerantCircuit *GreeCircuitRelation `json:"refrigerant_circuit,omitempty"`
}

// GreeUnits is the instance-local set of configured units.
type GreeUnits []GreeUnit

// Validate rejects an entry without an anchor, a repeated anchor, a repeated
// coordinate, a coordinate outside the seven-bit unit field, and a relation
// without a zone, system or circuit name or without a basis.
func (u GreeUnits) Validate() error {
	anchors, coords := map[string]bool{}, map[uint8]string{}
	for _, unit := range u {
		if !identityPart.MatchString(unit.Anchor) {
			return fmt.Errorf("gree unit anchor %q is not a valid token", unit.Anchor)
		}
		if unit.Unit > 0x7f {
			return fmt.Errorf("gree unit %q coordinate %d does not fit the seven-bit unit field", unit.Anchor, unit.Unit)
		}
		if anchors[unit.Anchor] {
			return fmt.Errorf("gree unit anchor %q is configured twice", unit.Anchor)
		}
		anchors[unit.Anchor] = true
		if other, dup := coords[unit.Unit]; dup {
			return fmt.Errorf("gree units %q and %q claim the same coordinate %d", other, unit.Anchor, unit.Unit)
		}
		coords[unit.Unit] = unit.Anchor
		zones := map[string]bool{}
		for _, z := range unit.Zones {
			if !identityPart.MatchString(z.Zone) || z.Basis == "" {
				return fmt.Errorf("gree unit %q has a relation without a valid zone and basis", unit.Anchor)
			}
			if zones[z.Zone] {
				return fmt.Errorf("gree unit %q relates to zone %q twice", unit.Anchor, z.Zone)
			}
			zones[z.Zone] = true
		}
		for _, z := range []*GreeHumidityZone{unit.HumiditySensorZone, unit.WiredRemoteHumidityZone} {
			if z != nil && (!identityPart.MatchString(z.Zone) || z.Basis == "") {
				return fmt.Errorf("gree unit %q has a humidity association without a valid zone and basis", unit.Anchor)
			}
		}
		if s := unit.System; s != nil && (!identityPart.MatchString(s.System) || s.Basis == "") {
			return fmt.Errorf("gree unit %q has a system relation without a valid system and basis", unit.Anchor)
		}
		if c := unit.RefrigerantCircuit; c != nil && (!identityPart.MatchString(c.Circuit) || c.Basis == "") {
			return fmt.Errorf("gree unit %q has a circuit relation without a valid circuit and basis", unit.Anchor)
		}
	}
	return nil
}

func (u GreeUnit) humidityZone(point gree.Coordinate) *GreeHumidityZone {
	switch point {
	case (gree.Coordinate{Type: 0x20, Start: 0x09, Kind: canbusreg.GreeVRFDictionaryByte}):
		return u.HumiditySensorZone
	case (gree.Coordinate{Type: 0x20, Start: 0x18, Kind: canbusreg.GreeVRFDictionaryByte}):
		return u.WiredRemoteHumidityZone
	}
	return nil
}

func humidityZoneBasis(unit GreeUnit, point gree.Coordinate, zone GreeHumidityZone) []semreg.EvidenceRef {
	raw := fmt.Sprintf("%s|%d|%s|%s|%s", unit.Anchor, unit.Unit, point.String(), zone.Zone, zone.Basis)
	return []semreg.EvidenceRef{{
		Owner: "driver.canbusreg", Kind: "evidence.configuration.gree_humidity_zone",
		Digest:   semreg.Digest(fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(raw)))),
		Contract: "native.can/v1", Access: semreg.EvidenceAccessPublic, Redaction: semreg.RedactionNone,
	}}
}

func (i *instance) evaluateGreeHumidity(out map[string]roweval.Evaluation, item greeTouch, row gree.ReadBinding, eq gree.Equipment, unit GreeUnit, bridge semdriver.BridgeID) {
	zone := unit.humidityZone(row.Point)
	if zone == nil || zone.Priority == nil {
		return
	}
	ref, err := ZoneKey(bridge, i.key, zone.Zone).Ref()
	if err != nil {
		return
	}
	i.admitGree(out, item, item.point, gree.ReadInput{
		Equipment: eq, Subject: ref, Dimension: string(ref.ID), Priority: zone.Priority,
		MeasuredZone: map[gree.Coordinate][]semreg.EvidenceRef{row.Point: humidityZoneBasis(unit, row.Point, *zone)},
	}, greeBindingID(string(i.key), unit.Anchor, zone.Zone, true), ref.ID, row.Subject, zone.Zone)
}

func (u GreeUnits) find(anchor string) (GreeUnit, bool) {
	for _, unit := range u {
		if unit.Anchor == anchor {
			return unit, true
		}
	}
	return GreeUnit{}, false
}

// Equipment returns the row input for one configured unit: its anchor, the
// native class the register image decoded, its data-family routing key on the
// interface, and its producer node. The class is native evidence, not
// identity.
func (u GreeUnits) Equipment(bridge semdriver.BridgeID, instance semdriver.InstanceKey, iface canbus.InterfaceIdentity, anchor string, class canbusreg.GreeVRFDeviceClass) (gree.Equipment, error) {
	unit, ok := u.find(anchor)
	if !ok {
		return gree.Equipment{}, fmt.Errorf("gree unit %q is not configured", anchor)
	}
	producer, err := GreeEquipmentKey(bridge, instance, anchor).Ref()
	if err != nil {
		return gree.Equipment{}, err
	}
	return gree.Equipment{
		Anchor: semdriver.AnchorKey{Slot: anchor}, Class: class, Producer: producer,
		Key: canbusreg.GreeVRFRegisterKey{Interface: iface, Family: canbusreg.GreeVRFData, Unit: unit.Unit},
	}, nil
}

func relationBasis(unit GreeUnit, z GreeZoneRelation) []semreg.EvidenceRef {
	raw := fmt.Sprintf("%s|%d|%s|%s", unit.Anchor, unit.Unit, z.Zone, z.Basis)
	return []semreg.EvidenceRef{{
		Owner: "driver.canbusreg", Kind: "evidence.configuration.gree_zone",
		Digest:   semreg.Digest(fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(raw)))),
		Contract: "native.can/v1", Access: semreg.EvidenceAccessPublic, Redaction: semreg.RedactionNone,
	}}
}

func circuitBasis(unit GreeUnit, c GreeCircuitRelation) []semreg.EvidenceRef {
	raw := fmt.Sprintf("%s|%d|%s|%s", unit.Anchor, unit.Unit, c.Circuit, c.Basis)
	return []semreg.EvidenceRef{{
		Owner: "driver.canbusreg", Kind: "evidence.configuration.gree_refrigerant_circuit",
		Digest:   semreg.Digest(fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(raw)))),
		Contract: "native.can/v1", Access: semreg.EvidenceAccessPublic, Redaction: semreg.RedactionNone,
	}}
}

// evaluateGreeSystem publishes a system point of a unit with a declared
// system. The row binding admits only the master outdoor unit.
func (i *instance) evaluateGreeSystem(out map[string]roweval.Evaluation, item greeTouch, row gree.ReadBinding, eq gree.Equipment, unit GreeUnit, bridge semdriver.BridgeID) {
	system := unit.System
	if system == nil {
		return
	}
	ref, err := SystemKey(bridge, i.key, system.System).Ref()
	if err != nil {
		return
	}
	// greeNonHaltFault adds its evidence citation to item, so it runs before
	// item is passed on.
	nonHalt, holds := i.greeNonHaltFault(&item)
	if !holds {
		return
	}
	i.admitGree(out, item, item.point, gree.ReadInput{
		Equipment: eq, Subject: ref, Dimension: string(ref.ID), Priority: system.Priority,
		NonHaltFault: nonHalt,
	}, semreg.NativeBindingID("binding."+string(i.key)+".system."+system.System), ref.ID, row.Subject, system.System)
}

// evaluateGreeCircuit publishes a circuit point of a unit with a declared
// refrigerant circuit. Every module of one circuit is its own source.
func (i *instance) evaluateGreeCircuit(out map[string]roweval.Evaluation, item greeTouch, row gree.ReadBinding, eq gree.Equipment, unit GreeUnit, bridge semdriver.BridgeID) {
	circuit := unit.RefrigerantCircuit
	if circuit == nil {
		return
	}
	ref, err := CircuitKey(bridge, i.key, circuit.Circuit).Ref()
	if err != nil {
		return
	}
	i.admitGree(out, item, item.point, gree.ReadInput{
		Equipment: eq, Subject: ref, Dimension: string(ref.ID), Priority: circuit.Priority,
		CircuitBasis: circuitBasis(unit, *circuit),
	}, semreg.NativeBindingID("binding."+string(i.key)+".circuit."+circuit.Circuit), ref.ID, row.Subject, circuit.Circuit)
}

// Relations returns the configured air-supply link of every unit and zone
// relation, in configuration order, with the configured basis.
func (u GreeUnits) Relations(bridge semdriver.BridgeID, instance semdriver.InstanceKey) ([]semdriver.LinkClaim, error) {
	var out []semdriver.LinkClaim
	for _, unit := range u {
		from, err := GreeEquipmentKey(bridge, instance, unit.Anchor).Ref()
		if err != nil {
			return nil, err
		}
		for _, z := range unit.Zones {
			to, err := ZoneKey(bridge, instance, z.Zone).Ref()
			if err != nil {
				return nil, err
			}
			link, ok := gree.Relation("air_supply", from, to, semreg.RelationConfiguration, relationBasis(unit, z))
			if !ok {
				return nil, fmt.Errorf("gree unit %q relation to zone %q is not admissible", unit.Anchor, z.Zone)
			}
			out = append(out, link)
		}
	}
	return out, nil
}

// SettingTargets returns the configured indoor-unit targets for the row roles,
// given the native class each configured anchor decoded. A unit with no
// decoded class has no target.
func (u GreeUnits) SettingTargets(bridge semdriver.BridgeID, instance semdriver.InstanceKey, iface canbus.InterfaceIdentity, classes map[string]canbusreg.GreeVRFDeviceClass) ([]gree.SettingTarget, error) {
	var out []gree.SettingTarget
	for _, unit := range u {
		class, ok := classes[unit.Anchor]
		if !ok {
			continue
		}
		eq, err := u.Equipment(bridge, instance, iface, unit.Anchor, class)
		if err != nil {
			return nil, err
		}
		for _, z := range unit.Zones {
			out = append(out, gree.SettingTarget{Equipment: eq, Zone: mustZone(bridge, instance, z.Zone), ZoneBasis: relationBasis(unit, z)})
		}
	}
	return out, nil
}

func mustZone(bridge semdriver.BridgeID, instance semdriver.InstanceKey, zone string) semdriver.NodeRef {
	ref, _ := ZoneKey(bridge, instance, zone).Ref()
	return ref
}

// SettingOwner returns the declared owner of a zone's setting. With no
// declaration or more than one, no owner resolves and no route exists.
func (u GreeUnits) SettingOwner(zone string) (semdriver.AnchorKey, bool) {
	var owner semdriver.AnchorKey
	for _, unit := range u {
		for _, z := range unit.Zones {
			if z.Zone == zone && z.SettingOwner {
				if owner.Slot != "" {
					return semdriver.AnchorKey{}, false
				}
				owner = semdriver.AnchorKey{Slot: unit.Anchor}
			}
		}
	}
	return owner, owner.Slot != ""
}

// Priority returns the declared priority of the unit as a source of the zone.
func (u GreeUnits) Priority(anchor, zone string) (*int32, bool) {
	unit, ok := u.find(anchor)
	if !ok {
		return nil, false
	}
	for _, z := range unit.Zones {
		if z.Zone == zone && z.Priority != nil {
			p := *z.Priority
			return &p, true
		}
	}
	return nil, false
}

// greeOverallFaults are the overall fault bits whose clear state also needs
// the non-halt flag at the next coordinate: the system and the outdoor module.
var greeOverallFaults = []uint16{0x51, 0x8a}

// faultTouch is the retained fault bit of one anchor and family.
func faultTouch(seen map[string]greeTouch, anchor string, family canbusreg.GreeVRFIdentifierFamily, coordinate uint16) (greeTouch, bool) {
	for _, item := range seen {
		point := item.point
		if !item.former && item.anchor == anchor && point.Key.Family == family && point.Key.Type == 0x1e && point.Row.Kind == canbusreg.GreeVRFDictionaryBit && point.Row.Coordinate == coordinate && point.Present {
			return item, true
		}
	}
	return greeTouch{}, false
}

// latestFaultTouch is the last observation of an overall fault bit in either
// identifier family.
func latestFaultTouch(seen map[string]greeTouch, anchor string, coordinate uint16) (greeTouch, bool) {
	var latest greeTouch
	found := false
	for _, family := range []canbusreg.GreeVRFIdentifierFamily{canbusreg.GreeVRFData, canbusreg.GreeVRFAddressedData} {
		item, ok := faultTouch(seen, anchor, family, coordinate)
		if ok && (!found || compareGreeReceipt(latest, item) < 0) {
			latest, found = item, true
		}
	}
	return latest, found
}

// givesFault reports whether a fresh overall bit gives a fault, either on its
// own or with a fresh set non-halt flag of its family.
func (h *greeHold) givesFault(overall greeTouch) bool {
	if h.agedAt(overall, h.at) {
		return false
	}
	point := overall.point
	flag, ok := faultTouch(h.seen, overall.anchor, point.Key.Family, point.Row.Coordinate+1)
	return point.Value.Bits[0] || ok && !h.agedAt(flag, h.at) && flag.point.Value.Bits[0]
}

// greeFaultKey names one overall fault of one anchor in greeHold.raised.
func greeFaultKey(anchor string, coordinate uint16) string {
	return fmt.Sprintf("%s/%02x", anchor, coordinate)
}

// includeRetainedFaults adds a retained overall fault when this fragment
// covers its non-halt flag and not the fault bit itself.
// A set flag gives a fault with the fault bit of its own family, unless the last
// observation of that bit, in the other family, already gives one that is still
// fresh: the earlier receipt would end that fault too soon. A clear flag leaves
// the state to the fault bit, so the last observation of that bit counts,
// whichever family gave it: an earlier one no longer holds.
// A set flag that gives a fault with a bit older than the last state, or with one
// that is no longer fresh, is noted in raised, because the fault then has the
// receipt of the flag. From then until the next observation of the bit, each set
// flag gives a fault of its own, and a clear flag ends only that of its family.
func (h *greeHold) includeRetainedFaults(fresh []greeTouch) []greeTouch {
	covered := len(fresh)
	for _, item := range fresh[:covered] {
		point := item.point
		if point.Key.Type != 0x1e || point.Row.Kind != canbusreg.GreeVRFDictionaryBit {
			continue
		}
		for _, overall := range greeOverallFaults {
			if point.Row.Coordinate != overall+1 {
				continue
			}
			retained, ok := faultTouch(h.seen, item.anchor, point.Key.Family, overall)
			latest, _ := latestFaultTouch(h.seen, item.anchor, overall)
			name := greeFaultKey(item.anchor, overall)
			before := h.raised[name].newest
			switch {
			case !ok:
			case !point.Value.Bits[0]:
				retained = h.standingFault(name, latest)
			case compareGreeReceipt(latest, before) >= 0 && h.givesFault(latest):
				retained = latest
			}
			if ok && point.Value.Bits[0] && retained.point.Key.Family == point.Key.Family && compareGreeReceipt(before, item) < 0 &&
				(compareGreeReceipt(retained, latest) < 0 || compareGreeReceipt(retained, before) < 0 || h.agedAt(retained, h.at)) {
				h.raised[name] = greeRaised{newest: item, holds: item.key}
			}
			if ok && !slices.ContainsFunc(fresh, func(other greeTouch) bool { return other.key == retained.key }) {
				fresh = append(fresh, retained)
			}
		}
	}
	return fresh
}

// greeNonHaltFault returns the retained non-halt flag of an overall fault bit, and
// whether the two still give a state.
// A clear overall bit takes its state from that flag, and so does a set bit that
// the other family observed again later, so the candidate also cites the frame
// that observed the flag.
//
// The host drops a value whose receipt is older than that of the value it holds.
// A set flag gives a fault whatever the bit says, so where the other family has
// given a later state, or the bit is no longer fresh, the fault has the receipt of
// the flag, and it cites every other flag that is live beside it. After such a
// fault, a bit observed before it gives no state without a live flag. A live flag
// older than that fault gives its own candidate, because the host compares receipts
// within one candidate.
func (i *instance) greeNonHaltFault(item *greeTouch) (*canbusreg.GreeVRFTypedPoint, bool) {
	point := item.point
	if point.Key.Type != 0x1e || !slices.Contains(greeOverallFaults, point.Row.Coordinate) {
		return nil, true
	}
	h := greeHoldOf(i)
	h.mu.Lock()
	defer h.mu.Unlock()
	other, ok := faultTouch(h.seen, item.anchor, point.Key.Family, point.Row.Coordinate+1)
	latest, _ := latestFaultTouch(h.seen, item.anchor, point.Row.Coordinate)
	raised := h.raised[greeFaultKey(item.anchor, point.Row.Coordinate)]
	ended := compareGreeReceipt(*item, raised.newest) < 0
	aged := h.agedAt(*item, h.at)
	if !ok || h.agedAt(other, h.at) {
		return nil, !ended && !aged
	}
	if other.point.Value.Bits[0] && (ended || aged || compareGreeReceipt(*item, latest) < 0) && compareGreeReceipt(*item, other) < 0 {
		if raised.holds != other.key {
			return nil, false
		}
		item.hasCause, item.cause, item.evidence = true, item.evidence, other.evidence
		item.outlives = compareGreeReceipt(other, raised.newest) < 0
		// Replay keeps the corroborating frames that were live at this fault's receipt.
		for _, flag := range h.liveFlags(latest, other.evidence.Monotonic) {
			if flag.key != other.key {
				item.beside = append(item.beside, flag.evidence)
			}
		}
		return &other.point, true
	}
	if ended || aged {
		return nil, false
	}
	if (!point.Value.Bits[0] || latest.key != item.key) && other.evidence.RawRecord != item.evidence.RawRecord {
		item.hasCause, item.cause = true, other.evidence
	}
	if gap := item.evidence.Monotonic - other.evidence.Monotonic; !point.Value.Bits[0] && gap > 0 {
		item.freshFor = h.window - gap
	}
	return &other.point, true
}

// reportSub holds one setting call's readback backlog and a wake-up signal.
type reportSub struct {
	queue  []canbusreg.GreeVRFSettingReport
	notify chan struct{}
}

// reportQueue delivers reports to active setting calls. Each call owns its
// subscription, so stopping delivery leaves its existing backlog available.
type reportQueue struct {
	mu     sync.Mutex
	subs   []*reportSub
	closed bool
}

func newReportQueue() *reportQueue {
	return &reportQueue{}
}

func (q *reportQueue) subscribe() *reportSub {
	sub := &reportSub{notify: make(chan struct{}, 1)}
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.closed {
		q.subs = append(q.subs, sub)
	}
	return sub
}

// unsubscribe stops delivery and takes ownership of the remaining backlog.
func (q *reportQueue) unsubscribe(sub *reportSub) []canbusreg.GreeVRFSettingReport {
	q.mu.Lock()
	defer q.mu.Unlock()
	if i := slices.Index(q.subs, sub); i >= 0 {
		q.subs = slices.Delete(q.subs, i, i+1)
	}
	backlog := sub.queue
	sub.queue = nil
	return backlog
}

func (q *reportQueue) offer(report canbusreg.GreeVRFSettingReport) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, sub := range q.subs {
		if len(sub.queue) == 0 {
			select {
			case sub.notify <- struct{}{}:
			default:
			}
		}
		sub.queue = append(sub.queue, report)
	}
}

func (q *reportQueue) stop() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	q.subs = nil
}

// await matches reports using their original receipt offsets. After expiry it
// scans only the backlog detached from the subscription.
func (q *reportQueue) await(parent, call context.Context, sub *reportSub, setting canbusreg.GreeVRFAddressedSetting, submission canbusreg.GreeVRFSubmission, limit time.Duration) (canbusreg.GreeVRFWriteOutcome, error) {
	out := canbusreg.GreeVRFWriteOutcome{Submission: submission}
	_, point, ok := canbusreg.EncodeGreeVRFAddressedWrite(setting)
	if !ok {
		return out, errors.New("invalid gree VRF addressed setting")
	}
	raw := point.Value.Raw
	key := setting.Key
	key.Family = canbusreg.GreeVRFData
	match := func(report canbusreg.GreeVRFSettingReport) bool {
		got := report.Point
		if submission.Monotonic <= 0 || got.Received <= submission.Monotonic || got.Received > limit ||
			report.Generation != setting.Generation || got.Key != key || got.Row.Coordinate != setting.Coordinate ||
			!got.Present || !bytes.Equal(got.Value.Raw, raw) {
			return false
		}
		copied := report
		out.Status, out.Report = canbusreg.GreeVRFReported, &copied
		return true
	}
	for call.Err() == nil {
		if report, ok := q.pop(sub); ok {
			if match(report) {
				return out, nil
			}
			continue
		}
		select {
		case <-sub.notify:
		case <-call.Done():
		}
	}
	for _, report := range q.unsubscribe(sub) {
		if err := parent.Err(); err != nil {
			return out, err
		}
		if match(report) {
			return out, nil
		}
	}
	if err := parent.Err(); err != nil {
		return out, err
	}
	out.Status = canbusreg.GreeVRFNotReported
	return out, nil
}

func (q *reportQueue) pop(sub *reportSub) (canbusreg.GreeVRFSettingReport, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(sub.queue) == 0 {
		return canbusreg.GreeVRFSettingReport{}, false
	}
	report := sub.queue[0]
	sub.queue[0] = canbusreg.GreeVRFSettingReport{}
	sub.queue = sub.queue[1:]
	return report, true
}

func (p *Path) greeUnitAdmitted(unit byte) error {
	if p == nil || p.config.Options.Profile != ProfileGree {
		return nil
	}
	if p.unitConfigured(unit) {
		return nil
	}
	return fmt.Errorf("gree unit coordinate %d is not configured", unit)
}

func (p *Path) greeSettingRefused(unit byte) error {
	if err := p.callerRefused(); err != nil {
		return err
	}
	return p.greeUnitAdmitted(unit)
}

func (p *Path) sendConfiguredProperty(property uint8, seed uint32, unit uint8, value uint16) error {
	if err := p.greeUnitAdmitted(unit); err != nil {
		return err
	}
	return gree.SendProperty(property, seed, unit, value, p.sendGree)
}

func (p *Path) unitConfigured(unit uint8) bool {
	for _, one := range p.config.Options.Units {
		if one.Unit == unit {
			return true
		}
	}
	return false
}

func (i *instance) greeUnitNumbersSeen() []int {
	units := make([]int, 0)
	if v, ok := greeHolds.Load(i); ok {
		h := v.(*greeHold)
		h.mu.Lock()
		defer h.mu.Unlock()
		for unit, seen := range h.unitsSeen {
			if seen {
				units = append(units, unit)
			}
		}
	}
	return units
}

// offerGreeReports forwards decoded setting reports from the receive loop.
// The queue keeps a report only while a setting call is waiting, so a report
// that arrives during submit is kept and an idle report is not.
func (i *instance) offerGreeReports(evidence canbusreg.Evidence) {
	if i == nil || i.config.Options.Profile != ProfileGree {
		return
	}
	reports := canbusreg.DecodeGreeVRFSettingReports(canbusreg.GreeVRFObservation{
		Generation: sendGeneration, Evidence: evidence,
	})
	if len(reports) == 0 {
		return
	}
	i.mu.Lock()
	path := i.send
	i.mu.Unlock()
	for _, report := range reports {
		if path != nil {
			path.OfferGreeReport(report)
		}
	}
}

func (p *Path) invokeGreeNamed(ctx context.Context, name string, raw []byte) ([]byte, error, bool) {
	if p == nil {
		return nil, nil, false
	}
	for _, row := range gree.CommandRows() {
		if row.Name != name {
			continue
		}
		kind := kindGreeClock
		switch {
		case row.Setting != nil && row.SynchronousReadback:
			kind = kindGreeSetting
		case row.Setting != nil:
			kind = kindGreeOnce
		case row.Property != nil:
			kind = kindGreeProperty
		}
		out, err := p.dispatch(ctx, kind, row, raw)
		return out, err, true
	}
	return nil, nil, false
}

func pointLocal(note typedPointNote) string {
	family := "unknown"
	switch note.Point.Key.Family {
	case canbusreg.GreeVRFData:
		family = "data"
	case canbusreg.GreeVRFAddressedData:
		family = "addressed_data"
	}
	return fmt.Sprintf("point.%s.%02x.%02x.%04x.%s", family, note.Point.Key.Unit, note.Point.Row.Type, note.Point.Row.Coordinate, kindLabel(note.Point.Row.Kind))
}
