package driver

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"

	canbusreg "github.com/Project-Helianthus/helianthus-canbusreg"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/gree"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

type typedPointNote struct {
	Class             canbusreg.GreeVRFDeviceClass
	Point             canbusreg.GreeVRFTypedPoint
	Options           canbusreg.GreeVRFPresentationOptions
	DeviceIdentifier  *string
	ReceiveGeneration *string
}

func pointFrom(note typedPointNote) pointBody {
	raw := note.Point.Value.Raw
	nums := make([]int, len(raw))
	for i, b := range raw {
		nums[i] = int(b)
	}
	body := pointBody{
		DeviceIdentifier: note.DeviceIdentifier, ReceiveGeneration: note.ReceiveGeneration,
		NativeLabel: greeEvidenceText(note.Point.Row.Label), ValueType: greeEvidenceText(note.Point.Row.ValueType),
		DeviceClass: classLabel(note.Class), Raw: nums, Unit: note.Point.Row.Unit,
		Enumeration: note.Point.EnumerationLabel, LabelOnly: note.Point.Row.LabelOnly,
		Conflict: note.Point.Row.Conflict, Validity: pointValidity(note.Point),
	}
	if note.Point.Received != 0 {
		body.ReceivedAt = strconv.FormatInt(note.Point.Received.Nanoseconds(), 10)
	}
	if text, ok := ratioText(note.Point.Value.Numerator, note.Point.Value.Denominator); ok && note.Point.Value.Status == canbusreg.GreeVRFValueDecoded {
		body.Value = &text
	}
	return body
}

func pointValidity(p canbusreg.GreeVRFTypedPoint) string {
	if !p.Present {
		return "absent"
	}
	if p.Row.Conflict != "" {
		return "conflict"
	}
	if p.Row.LabelOnly {
		return "label_only"
	}
	if p.Value.Status != canbusreg.GreeVRFValueDecoded || p.Value.Denominator == 0 {
		return "invalid"
	}
	return "good"
}

func greeEvidenceText(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

// The receive lifetime belongs to the started instance. Its generation is
// the ownership stamp prepared by that instance's session before it receives.
type greeReceiveLifetime struct {
	generation *string
}

func greeReceiveGeneration(session semdriver.Session) *string {
	if session == nil {
		return nil
	}
	// Preparing obtains the session's ownership stamp without staging a publication.
	batch, err := session.Prepare(func(*semreg.PublicationBatch) {})
	if err != nil {
		return nil
	}
	generation, err := strconv.ParseUint(string(batch.DriverGeneration), 10, 64)
	if err != nil || generation == 0 {
		return nil
	}
	return greeEvidenceText(strconv.FormatUint(generation, 10))
}

type greeIdentityScope struct {
	register canbusreg.GreeVRFRegisterKey
	lifetime *greeReceiveLifetime
}

func greeIdentityKey(key canbusreg.GreeVRFRegisterKey, lifetime *greeReceiveLifetime) greeIdentityScope {
	key.Type = 0x10
	return greeIdentityScope{register: key, lifetime: lifetime}
}

// observeIdentity uses one complete word. A replacement gets a distinct
// association even if a later device reports the original identifier again.
func (h *greeHold) observeIdentity(image *canbusreg.GreeVRFRegisterImage, evidence canbusreg.Evidence) (*canbusreg.GreeVRFDeviceIdentity, bool) {
	key := image.Key()
	payload := evidence.Frame.Data()
	if key.Type != 0x10 || payload[0] > 4 || int(payload[0])+len(payload)-1 < 6 {
		return nil, false
	}
	identity := image.DeviceIdentity()
	if !identity.HasIdentifier {
		return nil, false
	}
	scope := greeIdentityKey(key, h.lifetime)
	previous := h.identities[scope]
	if previous != nil && previous.Identifier == identity.Identifier {
		return previous, false
	}
	h.identities[scope] = &identity
	return &identity, true
}

// dataFamilyClass is the class that the data family reports for the unit of the
// key in this receive lifetime.
func (h *greeHold) dataFamilyClass(key canbusreg.GreeVRFRegisterKey) canbusreg.GreeVRFDeviceClass {
	key.Family = canbusreg.GreeVRFData
	if identity := h.identities[greeIdentityKey(key, h.lifetime)]; identity != nil {
		return identity.Class
	}
	return 0
}

// replaceDevice ends the readings retained from an earlier device when the data
// family reports another identifier at the anchor's address. The replacement
// supplies its own.
func (h *greeHold) replaceDevice(anchor string, identifier uint16) {
	before, known := h.devices[anchor]
	h.devices[anchor] = identifier
	if !known || before == identifier {
		return
	}
	for key, item := range h.seen {
		if item.anchor == anchor {
			item.former = true
			h.seen[key] = item
		}
	}
}

// compareGreeReceipt orders two observations by their receipt.
func compareGreeReceipt(a, b greeTouch) int {
	return cmp.Or(cmp.Compare(a.evidence.Monotonic, b.evidence.Monotonic), cmp.Compare(a.evidence.Sequence, b.evidence.Sequence))
}

// agedAt reports whether a value with the receipt of the item is no longer fresh
// when the later observation arrives.
func (h *greeHold) agedAt(item, later greeTouch) bool {
	return later.evidence.Monotonic-item.evidence.Monotonic >= h.window
}

// liveFlags are the set non-halt flags that each give a fault of their own beside
// the last observation of the overall fault bit: received after it, in a family
// with a fault bit, and still fresh at the given observation. The newest is first.
func (h *greeHold) liveFlags(latest, at greeTouch) []greeTouch {
	var live []greeTouch
	coordinate := latest.point.Row.Coordinate
	for _, family := range []canbusreg.GreeVRFIdentifierFamily{canbusreg.GreeVRFData, canbusreg.GreeVRFAddressedData} {
		_, known := faultTouch(h.seen, latest.anchor, family, coordinate)
		flag, ok := faultTouch(h.seen, latest.anchor, family, coordinate+1)
		if known && ok && flag.point.Value.Bits[0] && compareGreeReceipt(latest, flag) < 0 && !h.agedAt(flag, at) {
			live = append(live, flag)
		}
	}
	slices.SortFunc(live, func(a, b greeTouch) int { return compareGreeReceipt(b, a) })
	return live
}

// standingFault is the overall bit that gives the state after a clear non-halt
// flag. That is the last observation of the bit while it holds. After a fault
// raised since, or once that observation is no longer fresh, it is the bit in the
// family of the newest flag that is still live, and that flag is noted in raised.
func (h *greeHold) standingFault(name string, latest, cleared greeTouch) greeTouch {
	raised := h.raised[name]
	if compareGreeReceipt(latest, raised.newest) >= 0 && !h.agedAt(latest, cleared) {
		return latest
	}
	live := h.liveFlags(latest, cleared)
	if len(live) == 0 {
		h.raised[name] = greeRaised{newest: raised.newest}
		return latest
	}
	if compareGreeReceipt(raised.newest, live[0]) < 0 {
		raised.newest = live[0]
	}
	h.raised[name] = greeRaised{newest: raised.newest, holds: live[0].key}
	bit, _ := faultTouch(h.seen, latest.anchor, live[0].point.Key.Family, latest.point.Row.Coordinate)
	return bit
}

// citeGreeFrames adds frames to an evidence set. A candidate admits the set only
// in canonical digest order and without a repeated frame.
func citeGreeFrames(base, cited []semreg.EvidenceRef) []semreg.EvidenceRef {
	refs := append(slices.Clone(base), cited...)
	slices.SortFunc(refs, func(a, b semreg.EvidenceRef) int { return cmp.Compare(a.Digest, b.Digest) })
	return slices.CompactFunc(refs, func(a, b semreg.EvidenceRef) bool { return a.Digest == b.Digest })
}

// retainedMode is the retained indoor mode of one anchor and family.
func retainedMode(seen map[string]greeTouch, anchor string, family canbusreg.GreeVRFIdentifierFamily) (greeTouch, bool) {
	for _, item := range seen {
		point := item.point
		if item.anchor == anchor && point.Key.Family == family && point.Key.Type == 0x21 && point.Row.Coordinate == 0 && point.Row.Kind == canbusreg.GreeVRFDictionaryByte && point.Present {
			return item, true
		}
	}
	return greeTouch{}, false
}

func (h *greeHold) managedPoints(items []greeTouch, class canbusreg.GreeVRFDeviceClass) []typedPointNote {
	notes := make([]typedPointNote, 0, len(items))
	for _, item := range items {
		note := typedPointNote{Class: class, Point: item.point}
		if item.lifetime != nil {
			note.ReceiveGeneration = item.lifetime.generation
		}
		current := h.identities[greeIdentityKey(item.point.Key, item.lifetime)]
		if item.identity == nil && current != nil {
			item.identity = current
			h.seen[item.key] = item
		}
		if current != nil && item.identity == current {
			note.DeviceIdentifier = greeEvidenceText(fmt.Sprintf("0x%04x", current.Identifier))
			note.Class = current.Class
		}
		notes = append(notes, note)
	}
	return notes
}

// greeClassGives reports whether a unit of the decoded class supplies the point.
// A unit without a decoded class supplies none.
func greeClassGives(class canbusreg.GreeVRFDeviceClass, point gree.Coordinate) bool {
	return class != 0 && slices.ContainsFunc(gree.ReadRows(), func(row gree.ReadBinding) bool {
		return row.Point == point && (row.Class == 0 || row.Class == class)
	})
}

// greeUnstated returns the candidates that the latest evaluation leaves without
// a value: the frame covers their point and the point gives none, another device
// has taken the address, or the unit no longer has the class that supplies them.
func (i *instance) greeUnstated() []semreg.CandidateID {
	if i.config.Options.Profile != ProfileGree {
		return nil
	}
	h := greeHoldOf(i)
	h.mu.Lock()
	defer h.mu.Unlock()
	unstated := slices.Clone(h.unstated)
	slices.Sort(unstated)
	return unstated
}

// forgetGree drops the withdrawn candidates. The host holds none of them, so a
// later observation starts again at the first revision.
func (i *instance) forgetGree(withdrawn []semreg.CandidateID) {
	if i.config.Options.Profile != ProfileGree || len(withdrawn) == 0 {
		return
	}
	h := greeHoldOf(i)
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, id := range withdrawn {
		delete(h.issued, id)
		delete(h.places, id)
	}
}
