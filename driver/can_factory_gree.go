package driver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus"

	canbusreg "github.com/Project-Helianthus/helianthus-canbusreg"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/gree"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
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

// GreeUnit is one configured unit: the operator's equipment anchor, the
// documented unit coordinate of its register image and addressed-write target,
// and its optional zone relations.
type GreeUnit struct {
	Anchor string             `json:"anchor"`
	Unit   uint8              `json:"unit"`
	Zones  []GreeZoneRelation `json:"zones,omitempty"`
}

// GreeUnits is the instance-local set of configured units.
type GreeUnits []GreeUnit

// Validate rejects an entry without an anchor, a repeated anchor, a repeated
// coordinate, a coordinate outside the seven-bit unit field, and a relation
// without a zone or a basis.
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
	}
	return nil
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

// reportSlots is the burst of unrelated reports one full readback offers
// before the matching report. The channel holds that burst and one more
// report for a direct receive. A late submit return counts len(channel) once,
// so a report past that buffer is not in the count. queue keeps every report
// offered while the call waits, and the setting call reads queue. Reports
// past the channel stay on that waiter and move onto the channel as it
// drains, so a full waiter neither blocks another call nor drops a report.
const reportSlots = 128

const reportCapacity = reportSlots + 1

// reportSub is one setting call's copy of the readback stream.
// pending is that waiter's channel overflow. queue is every report offered
// to this waiter, in arrival order. pumping is set while a goroutine moves
// pending onto ch; the move does not hold the queue lock. notify wakes a
// call that found queue empty.
type reportSub struct {
	ch      chan canbusreg.GreeVRFSettingReport
	pending []canbusreg.GreeVRFSettingReport
	queue   []canbusreg.GreeVRFSettingReport
	notify  chan struct{}
	pumping bool
	gone    chan struct{}
	closed  bool
}

// reportQueue keeps setting reports only while at least one setting call is
// waiting. Each waiter has its own buffer, so a report offered during submit
// is already readable when submit returns, and one waiter cannot block another.
// pending is the undelivered backlog; delivery is per waiter, so it stays empty.
type reportQueue struct {
	mu      sync.Mutex
	pending []canbusreg.GreeVRFSettingReport
	subs    []*reportSub
	closed  bool
}

func newReportQueue() *reportQueue {
	return &reportQueue{}
}

func (q *reportQueue) subscribe() chan canbusreg.GreeVRFSettingReport {
	sub := &reportSub{
		ch:     make(chan canbusreg.GreeVRFSettingReport, reportCapacity),
		notify: make(chan struct{}, 1),
		gone:   make(chan struct{}),
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		q.closeGone(sub)
		close(sub.ch)
		return sub.ch
	}
	q.subs = append(q.subs, sub)
	return sub.ch
}

func (q *reportQueue) unsubscribe(ch chan canbusreg.GreeVRFSettingReport) {
	if q == nil || ch == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	for i, sub := range q.subs {
		if sub.ch != ch {
			continue
		}
		q.subs = append(q.subs[:i], q.subs[i+1:]...)
		q.closeGone(sub)
		return
	}
}

func (q *reportQueue) offer(report canbusreg.GreeVRFSettingReport) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed || len(q.subs) == 0 {
		return
	}
	for _, sub := range q.subs {
		q.enqueue(sub, report)
	}
}

// enqueue gives one waiter its own copy. A channel that still has room receives
// the report before offer returns. A full channel keeps the report on that
// waiter and does not wait for the waiter to read.
func (q *reportQueue) enqueue(sub *reportSub, report canbusreg.GreeVRFSettingReport) {
	select {
	case <-sub.gone:
		return
	default:
	}
	if len(sub.queue) == 0 {
		select {
		case sub.notify <- struct{}{}:
		default:
		}
	}
	sub.queue = append(sub.queue, report)
	if len(sub.pending) > 0 {
		sub.pending = append(sub.pending, report)
		q.startPump(sub)
		return
	}
	select {
	case sub.ch <- report:
	default:
		sub.pending = append(sub.pending, report)
		q.startPump(sub)
	}
}

func (q *reportQueue) startPump(sub *reportSub) {
	if sub.pumping {
		return
	}
	sub.pumping = true
	go q.pump(sub)
}

func (q *reportQueue) pump(sub *reportSub) {
	for {
		q.mu.Lock()
		if sub.closed || len(sub.pending) == 0 {
			sub.pumping = false
			q.mu.Unlock()
			return
		}
		report := sub.pending[0]
		q.mu.Unlock()
		select {
		case <-sub.gone:
			q.mu.Lock()
			sub.pumping = false
			q.mu.Unlock()
			return
		case sub.ch <- report:
			q.mu.Lock()
			if len(sub.pending) > 0 {
				sub.pending = sub.pending[1:]
			}
			q.mu.Unlock()
		}
	}
}

func (q *reportQueue) stop() {
	if q == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return
	}
	q.closed = true
	q.pending = nil
	subs := q.subs
	q.subs = nil
	for _, sub := range subs {
		q.closeGone(sub)
	}
}

func (q *reportQueue) closeGone(sub *reportSub) {
	if sub == nil || sub.closed {
		return
	}
	sub.closed = true
	close(sub.gone)
}

// await observes reports queued for one setting call. A report that did not
// fit in the channel is still in queue, so a submit that returns after the
// deadline can match it. Eligibility is the setting executor's: the receipt
// is strictly after local submit and at or before the deadline, on the same
// generation, unit, coordinate and raw value.
func (q *reportQueue) await(parent, call context.Context, reports chan canbusreg.GreeVRFSettingReport, setting canbusreg.GreeVRFAddressedSetting, submission canbusreg.GreeVRFSubmission, limit time.Duration) (canbusreg.GreeVRFWriteOutcome, error) {
	out := canbusreg.GreeVRFWriteOutcome{Submission: submission}
	sub := q.find(reports)
	if sub == nil {
		<-call.Done()
		if err := parent.Err(); err != nil {
			return out, err
		}
		out.Status = canbusreg.GreeVRFNotReported
		return out, nil
	}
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
	for {
		if call.Err() != nil {
			if err := parent.Err(); err != nil {
				return out, err
			}
			for {
				report, ok := q.pop(sub)
				if !ok {
					break
				}
				if match(report) {
					return out, nil
				}
			}
			out.Status = canbusreg.GreeVRFNotReported
			return out, nil
		}
		if report, ok := q.pop(sub); ok {
			if match(report) {
				return out, nil
			}
			continue
		}
		q.wait(sub, call)
	}
}

func (q *reportQueue) find(reports chan canbusreg.GreeVRFSettingReport) *reportSub {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, sub := range q.subs {
		if sub.ch == reports {
			return sub
		}
	}
	return nil
}

func (q *reportQueue) pop(sub *reportSub) (canbusreg.GreeVRFSettingReport, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if sub == nil || len(sub.queue) == 0 {
		return canbusreg.GreeVRFSettingReport{}, false
	}
	report := sub.queue[0]
	sub.queue[0] = canbusreg.GreeVRFSettingReport{}
	sub.queue = sub.queue[1:]
	return report, true
}

func (q *reportQueue) wait(sub *reportSub, call context.Context) {
	q.mu.Lock()
	queued := len(sub.queue) > 0
	closed := sub.closed
	q.mu.Unlock()
	if queued {
		return
	}
	if closed {
		select {
		case <-call.Done():
		case <-sub.notify:
		}
		return
	}
	select {
	case <-sub.notify:
	case <-call.Done():
	case <-sub.gone:
	}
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
