package driver

import (
	"fmt"
	"maps"
	"math/big"
	"reflect"
	"sort"
	"sync"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus"

	canbusreg "github.com/Project-Helianthus/helianthus-canbusreg"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/certification"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/gree"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/roweval"
)

const greeThermalPack = "helianthus.pack.thermal"
const greeUnitsSeenMember = "diagnostic.units_seen"

func finishGree(iface string, o Options) (InstanceConfig, error) {
	if err := requireCache(o.CacheAge); err != nil {
		return InstanceConfig{}, err
	}
	if o.PCS != nil {
		return InstanceConfig{}, fmt.Errorf("options: pcs applies only to the PCS profile")
	}
	if len(o.Sources) != 0 {
		return InstanceConfig{}, fmt.Errorf("options: sources applies only to the LINK profile")
	}
	if err := o.Units.Validate(); err != nil {
		return InstanceConfig{}, fmt.Errorf("options: %w", err)
	}
	return InstanceConfig{Interface: iface, Options: o}, nil
}

// greeHold keeps one instance's register images apart from the instance
// struct. issued is the last candidate the host committed for each id, so a
// later observation keeps that revision when nothing else changed and advances
// it by one when the candidate changes. A rejected commit leaves it unchanged.
// samples are the source readings of the evaluation that is about to be staged.
// greeTouch is one point as observed by the fragment that covered it.
// A later fragment must not give that point its own receipt or digest.
type greeTouch struct {
	key, anchor string
	evidence    canbusreg.Evidence
	point       canbusreg.GreeVRFTypedPoint
	lifetime    *greeReceiveLifetime
	identity    *canbusreg.GreeVRFDeviceIdentity
	// cause is a second observation the candidate cites. hasCause is set when
	// the power frame is part of the mode's evidence.
	cause    canbusreg.Evidence
	hasCause bool
	freshFor time.Duration // shorter window when a fault depends on an earlier flag
	// beside are the frames of other flags that give the same fault. outlives is
	// set for a fault whose receipt is older than that of a fault that has ended.
	beside   []canbusreg.Evidence
	outlives bool
	// former is set when another device has since taken the address. The native
	// point stays readable, and no fact is evaluated from it.
	former bool
}

// greePlace is the configured unit and the point that give one candidate.
type greePlace struct {
	anchor string
	point  gree.Coordinate
}

func greePlaceOf(item greeTouch) greePlace {
	row := item.point.Row
	return greePlace{item.anchor, gree.Coordinate{Type: row.Type, Start: row.Coordinate, Kind: row.Kind}}
}

// greeRaised is the last non-halt flag that gave a fault with its own receipt, and
// the key in seen of the flag that holds the fault now, if one does.
type greeRaised struct {
	newest greeTouch
	holds  string
}

// greeHold.places is the place of every candidate evaluated and not since
// withdrawn. unstated are those that the latest evaluation left without a value.
// devices is the last complete device identifier that the data family reported for
// each anchor. raised is about each overall fault whose non-halt flags gave a
// fault with their own receipt, and window is the time for which a value is fresh.
// stated is the key in seen of the observation that each place was last evaluated
// from, chosen when its record arrived, whether or not the class was known. The
// flags change later, so that choice cannot be made again from what is retained.
//
// classes give the read facts. targets are the classes for the setting path: that
// of the last complete device identifier in either family, and none where it has
// no class.
//
// due is kept for every profile, not only for Gree: the published candidates
// that ended and whose withdrawal, or a later value, no commit has taken yet.
type greeHold struct {
	mu       sync.Mutex
	images   map[string]*canbusreg.GreeVRFRegisterImage
	classes  map[string]canbusreg.GreeVRFDeviceClass
	targets  map[string]canbusreg.GreeVRFDeviceClass
	bridge   semdriver.BridgeID
	touched  []greeTouch
	seen     map[string]greeTouch
	bindings map[semreg.NativeBindingID]semreg.ResourceID
	issued   map[semreg.CandidateID]semreg.FactCandidate
	samples  []semdriver.Sample
	places   map[semreg.CandidateID]greePlace
	unstated []semreg.CandidateID
	devices  map[string]uint16
	raised   map[string]greeRaised
	stated   map[greePlace]string
	window   time.Duration
	at       time.Duration // receive offset of the fragment being evaluated
	due      map[semreg.CandidateID]bool

	lifetime   *greeReceiveLifetime
	identities map[greeIdentityScope]*canbusreg.GreeVRFDeviceIdentity
	unitsSeen  [1 << 7]bool
}

var greeHolds sync.Map

func greeHoldOf(i *instance) *greeHold {
	if v, ok := greeHolds.Load(i); ok {
		return v.(*greeHold)
	}
	h := &greeHold{
		images:     map[string]*canbusreg.GreeVRFRegisterImage{},
		classes:    map[string]canbusreg.GreeVRFDeviceClass{},
		targets:    map[string]canbusreg.GreeVRFDeviceClass{},
		seen:       map[string]greeTouch{},
		bindings:   map[semreg.NativeBindingID]semreg.ResourceID{},
		issued:     map[semreg.CandidateID]semreg.FactCandidate{},
		places:     map[semreg.CandidateID]greePlace{},
		devices:    map[string]uint16{},
		raised:     map[string]greeRaised{},
		stated:     map[greePlace]string{},
		window:     i.config.Options.CacheAge,
		due:        map[semreg.CandidateID]bool{},
		identities: map[greeIdentityScope]*canbusreg.GreeVRFDeviceIdentity{},
	}
	actual, _ := greeHolds.LoadOrStore(i, h)
	return actual.(*greeHold)
}

func (i *instance) noteBridge(session semdriver.Session) {
	lifetime := &greeReceiveLifetime{generation: greeReceiveGeneration(session)}
	h := greeHoldOf(i)
	h.mu.Lock()
	h.lifetime = lifetime
	if session != nil && session.Native() != nil {
		h.bridge = session.Native().Root().Bridge
	}
	h.mu.Unlock()
}

func (i *instance) rebindGreePath(path *Path) {
	if path == nil {
		return
	}
	h := greeHoldOf(i)
	h.mu.Lock()
	bridge := h.bridge
	targets := maps.Clone(h.targets)
	h.mu.Unlock()
	if bridge == "" {
		return
	}
	_ = path.BindGree(bridge, i.key, i.config.Options.Units, targets)
}

func (i *instance) rebindGree() {
	i.mu.Lock()
	path := i.send
	i.mu.Unlock()
	i.rebindGreePath(path)
}

func (i *instance) greeDecoder(identity canbus.InterfaceIdentity) (decoder, error) {
	return func(e canbusreg.Evidence) (any, bool) {
		if e.Interface != identity {
			return nil, false
		}
		id, ok := canbusreg.ClassifyGreeVRFIdentifier(e.Frame.ID())
		if !ok || !greeDataFamily(id.Family) {
			return nil, false
		}
		h := greeHoldOf(i)
		h.mu.Lock()
		h.unitsSeen[id.Unit] = true
		h.mu.Unlock()
		if !i.unitConfigured(id.Unit) {
			return nil, false
		}
		return id, true
	}, nil
}

func (i *instance) retainGree(evidence canbusreg.Evidence) {
	if i.config.Options.Profile != ProfileGree {
		return
	}
	h := greeHoldOf(i)
	h.mu.Lock()
	h.touched = nil
	id, ok := canbusreg.ClassifyGreeVRFIdentifier(evidence.Frame.ID())
	anchor, configured := i.anchorOf(id.Unit)
	if !ok || !configured || !greeDataFamily(id.Family) {
		h.mu.Unlock()
		return
	}
	key := canbusreg.GreeVRFRegisterKey{Interface: evidence.Interface, Family: id.Family, Unit: id.Unit, Type: id.Type}
	image := h.image(key)
	bits := greeImageBits(key)
	if !image.Apply(evidence, bits) {
		h.mu.Unlock()
		return
	}
	h.at = evidence.Monotonic
	fresh := h.noteFragment(anchor, evidence, image, bits)
	switch id.Type {
	case 0x1f:
		fresh = h.includeRetainedMode(anchor, id.Family, evidence, fresh)
	case 0x1e:
		fresh = h.includeRetainedFaults(fresh)
	}
	for _, item := range fresh {
		if !item.former {
			h.stated[greePlaceOf(item)] = item.key
		}
	}
	managed := fresh
	if identity, changed := h.observeIdentity(image, evidence); identity != nil {
		class := identity.Class
		previous := h.classes[anchor]
		if class == 0 {
			delete(h.targets, anchor)
		} else {
			h.targets[anchor] = class
		}
		// The unit of an addressed frame is its destination, and nothing names
		// the sender. Its word shows no replacement, and it gives a class only
		// where the data family gives none. This is for the read facts only.
		if id.Family == canbusreg.GreeVRFData {
			h.replaceDevice(anchor, identity.Identifier)
		} else if h.dataFamilyClass(key) != 0 {
			class = previous
		}
		if changed || previous != class {
			managed = greeTouchesFor(h.seen, anchor)
		}
		if class == 0 {
			delete(h.classes, anchor)
		} else {
			if previous == 0 {
				fresh = managed
			}
			h.classes[anchor] = class
		}
	}
	h.touched = fresh
	notes := h.managedPoints(managed, h.classes[anchor])
	h.mu.Unlock()
	for _, note := range notes {
		_ = i.noteTypedPoint(note)
	}
	i.rebindGree()
}

// noteFragment records points this fragment covers. A point retained from an
// earlier span stays with that span's evidence.
func (h *greeHold) noteFragment(anchor string, evidence canbusreg.Evidence, image *canbusreg.GreeVRFRegisterImage, bits bool) []greeTouch {
	var fresh []greeTouch
	for _, point := range image.TypedPoints() {
		if !point.Present || !greeFragmentCovers(evidence, point, bits) {
			continue
		}
		item := greeTouch{key: greeTouchKey(anchor, point), anchor: anchor, evidence: evidence, point: point, lifetime: h.lifetime}
		h.seen[item.key] = item
		fresh = append(fresh, item)
	}
	return fresh
}

// greeTouchesFor returns one anchor's retained points, oldest receipt first.
func greeTouchesFor(seen map[string]greeTouch, anchor string) []greeTouch {
	fresh := make([]greeTouch, 0, len(seen))
	for _, item := range seen {
		if item.anchor == anchor {
			fresh = append(fresh, item)
		}
	}
	sort.Slice(fresh, func(a, b int) bool {
		if order := compareGreeReceipt(fresh[a], fresh[b]); order != 0 {
			return order < 0
		}
		return fresh[a].key < fresh[b].key
	})
	return fresh
}

func greeTouchKey(anchor string, point canbusreg.GreeVRFTypedPoint) string {
	return fmt.Sprintf("%s/%d/%s", anchor, point.Key.Family, greePointLabel(point))
}

// greeFragmentCovers reports whether this frame's span includes the point's
// whole width. The first byte is the start coordinate and a bit image counts
// eight coordinates per payload byte. Covering only the first coordinate of a
// wider point does not observe that point.
func greeFragmentCovers(evidence canbusreg.Evidence, point canbusreg.GreeVRFTypedPoint, bits bool) bool {
	data := evidence.Frame.Data()
	if len(data) < 2 {
		return false
	}
	start := int(data[0])
	width := len(data) - 1
	if bits {
		width *= 8
	}
	coord := int(point.Row.Coordinate)
	need := point.Row.Width
	if point.Row.Kind == canbusreg.GreeVRFDictionaryContainer {
		need = 8
	}
	if need < 1 {
		need = 1
	}
	return coord >= start && coord+need <= start+width
}

// includeRetainedMode adds the retained indoor mode when this fragment covers
// its power bit. The mode keeps the evidence of the frame that observed it.
// The power frame is what makes that retained mode publishable, so the
// candidate also cites this frame, whether the bit is on or clear. The
// mode's own evidence stays the mode frame. The power citation is stored on
// the retained record: a later identity replay reads h.seen, and a citation
// kept only on the fresh copy would be dropped.
func (h *greeHold) includeRetainedMode(anchor string, family canbusreg.GreeVRFIdentifierFamily, evidence canbusreg.Evidence, fresh []greeTouch) []greeTouch {
	power := canbusreg.GreeVRFTypedPoint{Row: canbusreg.GreeVRFDictionaryRow{Coordinate: 0, Width: 1, Kind: canbusreg.GreeVRFDictionaryBit}}
	if !greeFragmentCovers(evidence, power, true) {
		return fresh
	}
	mode, found := retainedMode(h.seen, anchor, family)
	if !found {
		return fresh
	}
	for _, item := range fresh {
		if item.key == mode.key {
			return fresh
		}
	}
	if cause, ok := powerFrameCause(fresh, evidence); ok {
		mode.hasCause = true
		mode.cause = cause
		h.seen[mode.key] = mode
	}
	return append(fresh, mode)
}

// clearedPowerEvidence is the frame that observed a cleared indoor power bit.
// An off mode cites that frame. The mode frame does not carry the power state,
// whichever of the two arrived first. The bit of an earlier device at the
// address is not the state of this one.
func clearedPowerEvidence(seen map[string]greeTouch, anchor string, family canbusreg.GreeVRFIdentifierFamily) (canbusreg.Evidence, bool) {
	for _, item := range seen {
		point := item.point
		if item.former || item.anchor != anchor || point.Key.Family != family || point.Key.Type != 0x1f || point.Row.Kind != canbusreg.GreeVRFDictionaryBit || point.Row.Coordinate != 0 || !point.Present {
			continue
		}
		on, ok := point.Value.Bits[0]
		if !ok || on {
			return canbusreg.Evidence{}, false
		}
		return item.evidence, true
	}
	return canbusreg.Evidence{}, false
}

// powerFrameCause reports this fragment when it carries the indoor power bit.
// The mode frame does not carry that state, so a mode published from it cites
// this frame. A clear bit and a set bit are both that observation.
func powerFrameCause(fresh []greeTouch, evidence canbusreg.Evidence) (canbusreg.Evidence, bool) {
	for _, item := range fresh {
		point := item.point
		if point.Key.Type != 0x1f || point.Row.Kind != canbusreg.GreeVRFDictionaryBit || point.Row.Coordinate != 0 || !point.Present {
			continue
		}
		if _, ok := point.Value.Bits[0]; !ok {
			return canbusreg.Evidence{}, false
		}
		return evidence, true
	}
	return canbusreg.Evidence{}, false
}

func (h *greeHold) image(key canbusreg.GreeVRFRegisterKey) *canbusreg.GreeVRFRegisterImage {
	id := greeImageKey(key)
	image := h.images[id]
	if image == nil {
		image = canbusreg.NewGreeVRFRegisterImage(key)
		h.images[id] = image
	}
	return image
}

func greeImageKey(key canbusreg.GreeVRFRegisterKey) string {
	return fmt.Sprintf("%s/%d/%d/%d/%d", key.Interface.Name(), key.Interface.Index(), key.Family, key.Unit, key.Type)
}

func greeImageBits(key canbusreg.GreeVRFRegisterKey) bool {
	rows := canbusreg.GreeVRFDictionaryRows(key.Type)
	return len(rows) != 0 && rows[0].Kind != canbusreg.GreeVRFDictionaryByte
}

func greeDataFamily(family canbusreg.GreeVRFIdentifierFamily) bool {
	return family == canbusreg.GreeVRFData || family == canbusreg.GreeVRFAddressedData
}

func (i *instance) anchorOf(unit uint8) (string, bool) {
	for _, one := range i.config.Options.Units {
		if one.Unit == unit {
			return one.Anchor, true
		}
	}
	return "", false
}

func (i *instance) unitConfigured(unit uint8) bool {
	_, ok := i.anchorOf(unit)
	return ok
}

func (i *instance) otherProfileEvaluation(e canbusreg.Evidence) (map[string]roweval.Evaluation, roweval.Reason, error) {
	if i.config.Options.Profile != ProfileGree {
		return i.projectProfileEvaluation(e)
	}
	if !i.greeFrameConfigured(e) {
		return nil, "", nil
	}
	return map[string]roweval.Evaluation{"admitted": {}}, "", nil
}

func (i *instance) greeFrameConfigured(e canbusreg.Evidence) bool {
	id, ok := canbusreg.ClassifyGreeVRFIdentifier(e.Frame.ID())
	return ok && greeDataFamily(id.Family) && i.unitConfigured(id.Unit)
}

func (i *instance) profileFacts(evidence canbusreg.Evidence) (map[string]roweval.Evaluation, error) {
	if i.config.Options.Profile == ProfileGree {
		return i.greeEvaluations()
	}
	return i.projectEvaluations(evidence)
}

func (i *instance) greeEvaluations() (map[string]roweval.Evaluation, error) {
	h := greeHoldOf(i)
	h.mu.Lock()
	h.bindings = map[semreg.NativeBindingID]semreg.ResourceID{}
	h.samples = nil
	touched := append([]greeTouch(nil), h.touched...)
	bridge := h.bridge
	classes := maps.Clone(h.classes)
	stated := maps.Clone(h.stated)
	h.mu.Unlock()
	out := map[string]roweval.Evaluation{}
	if bridge == "" {
		return out, nil
	}
	observed := map[greePlace]bool{}
	for _, item := range touched {
		anchor, ok := i.anchorOf(item.point.Key.Unit)
		row, bound := greeReadBinding(item.point)
		place := greePlaceOf(item)
		// Another observation of this point, in the other family, does not hold.
		if !ok || !bound || item.former || stated[place] != item.key {
			continue
		}
		observed[place] = true
		i.evaluateGreePoint(out, item, row, anchor, classes[anchor], bridge)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	held := map[greePlace]bool{}
	for _, item := range h.seen {
		if !item.former {
			held[greePlaceOf(item)] = true
		}
	}
	h.unstated = nil
	for id, place := range h.places {
		if _, stated := out[string(id)]; !stated && (observed[place] || !held[place] || !greeClassGives(classes[place.anchor], place.point)) {
			h.unstated = append(h.unstated, id)
		}
	}
	return out, nil
}

func greeReadBinding(point canbusreg.GreeVRFTypedPoint) (gree.ReadBinding, bool) {
	want := gree.Coordinate{Type: point.Row.Type, Start: point.Row.Coordinate, Kind: point.Row.Kind}
	for _, row := range gree.ReadRows() {
		if row.Point == want {
			return row, true
		}
	}
	return gree.ReadBinding{}, false
}

func (i *instance) evaluateGreePoint(out map[string]roweval.Evaluation, item greeTouch, row gree.ReadBinding, anchor string, class canbusreg.GreeVRFDeviceClass, bridge semdriver.BridgeID) {
	evidence, point := item.evidence, item.point
	if point.Key.Type == 0x21 && point.Row.Coordinate == 0 && point.Row.Kind == canbusreg.GreeVRFDictionaryByte {
		h := greeHoldOf(i)
		h.mu.Lock()
		cause, off := clearedPowerEvidence(h.seen, anchor, point.Key.Family)
		h.mu.Unlock()
		if off {
			item.hasCause = true
			item.cause = cause
		}
	}
	eq, err := i.config.Options.Units.Equipment(bridge, i.key, evidence.Interface, anchor, class)
	if err != nil {
		return
	}
	if row.Field == gree.ModuleOperation || row.Field == gree.ModuleFault {
		priority := certification.LowestPriority
		nonHalt, holds := i.greeNonHaltFault(&item)
		if !holds {
			return
		}
		i.admitGree(out, item, point, gree.ReadInput{
			Equipment: eq, Subject: eq.Producer, Dimension: string(eq.Producer.ID), Priority: &priority,
			NonHaltFault: nonHalt,
		}, greeBindingID(string(i.key), anchor, "", false), eq.Producer.ID, row.Subject, "")
		return
	}
	if row.Subject == "terminal_unit" {
		priority := greeDeclaredPriority(i.config.Options.Units, anchor)
		i.admitGree(out, item, point, gree.ReadInput{
			Equipment: eq, Subject: eq.Producer, Dimension: string(eq.Producer.ID),
			Priority: priority, Power: i.greePower(evidence, anchor, point.Key.Family, point.Key.Unit),
		}, greeBindingID(string(i.key), anchor, "", false), eq.Producer.ID, row.Subject, "")
		return
	}
	unit, _ := i.config.Options.Units.find(anchor)
	switch row.Subject {
	case "system":
		i.evaluateGreeSystem(out, item, row, eq, unit, bridge)
		return
	case "refrigerant_circuit":
		i.evaluateGreeCircuit(out, item, row, eq, unit, bridge)
		return
	}
	if row.Field == gree.ZoneHumidity {
		i.evaluateGreeHumidity(out, item, row, eq, unit, bridge)
		return
	}
	for _, zone := range unit.Zones {
		priority, ok := i.config.Options.Units.Priority(anchor, zone.Zone)
		ref, err := ZoneKey(bridge, i.key, zone.Zone).Ref()
		if !ok || err != nil {
			continue
		}
		i.admitGree(out, item, point, gree.ReadInput{
			Equipment: eq, Subject: ref, Dimension: string(ref.ID),
			ZoneBasis: relationBasis(unit, zone), Priority: priority,
		}, greeBindingID(string(i.key), anchor, zone.Zone, true), ref.ID, row.Subject, zone.Zone)
	}
}

func (i *instance) admitGree(out map[string]roweval.Evaluation, item greeTouch, point canbusreg.GreeVRFTypedPoint, in gree.ReadInput, binding semreg.NativeBindingID, resource semreg.ResourceID, subject, zone string) {
	in.Roles = greeRoles(string(i.key), subject)
	tpl := i.greeTemplate(item.evidence, binding, greeCandidateID(string(i.key), in.Equipment.Anchor.Slot, subject, zone, point))
	if item.freshFor > 0 {
		tpl.FreshnessPolicy.FreshForNS = semreg.Uint64(fmt.Sprint(item.freshFor.Nanoseconds()))
		tpl.FreshnessPolicy.RetainForNS = semreg.Uint64(fmt.Sprint(item.freshFor.Nanoseconds() + 1))
	}
	if item.outlives {
		tpl.CandidateID += "/standing"
	}
	if item.hasCause {
		cited := []semreg.EvidenceRef{frameEvidence(item.cause.RawRecord[:])}
		for _, frame := range item.beside {
			cited = append(cited, frameEvidence(frame.RawRecord[:]))
		}
		tpl.Evidence = citeGreeFrames(tpl.Evidence, cited)
		tpl.Origin.Evidence = citeGreeFrames(tpl.Origin.Evidence, cited)
	}
	in.Template = tpl
	result, err := gree.Evaluate(point, in)
	if err != nil || result.Evaluation.Candidate == nil {
		return
	}
	h := greeHoldOf(i)
	h.mu.Lock()
	at := gree.Coordinate{Type: point.Row.Type, Start: point.Row.Coordinate, Kind: point.Row.Kind}
	issued := h.issue(declareGreeQuality(at, *result.Evaluation.Candidate))
	result.Evaluation.Candidate = &issued
	h.bindings[binding] = resource
	h.places[issued.CandidateID] = greePlace{in.Equipment.Anchor.Slot, at}
	if result.Source != nil {
		h.samples = append(h.samples, semdriver.Sample{
			From: *result.Source, Candidate: issued,
			Receipt: semdriver.ReceiptStamp{At: issued.Times.ReceiptMonotonic},
		})
	}
	h.mu.Unlock()
	out[string(issued.CandidateID)] = result.Evaluation
}

// issue assigns the candidate revision the host accepts: the first committed
// observation is 1, an unchanged observation keeps its revision, and a changed
// observation advances by one. The frame sequence is not a candidate revision.
// The assigned revision is remembered in acceptGreeRevisions only after the
// host commits it. Replayed observations of one candidate in the same
// publication therefore share that next revision, and the publication keeps
// the latest of them.
func (h *greeHold) issue(fact semreg.FactCandidate) semreg.FactCandidate {
	prev, ok := h.issued[fact.CandidateID]
	if !ok {
		fact.Revision = "1"
		return fact
	}
	kept := prev.Revision
	prev.Revision = "0"
	fact.Revision = "0"
	if reflect.DeepEqual(prev, fact) {
		fact.Revision = kept
	} else {
		fact.Revision = nextGreeRevision(kept)
	}
	return fact
}

// acceptGreeRevisions records the candidates a commit accepted. A rejected
// commit leaves the previous revision in place, so the next changed reading
// reuses it instead of skipping ahead.
func (i *instance) acceptGreeRevisions(facts []semreg.FactCandidate) {
	if i == nil || i.config.Options.Profile != ProfileGree || len(facts) == 0 {
		return
	}
	h := greeHoldOf(i)
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, fact := range facts {
		h.issued[fact.CandidateID] = fact
	}
}

func nextGreeRevision(v semreg.Uint64) semreg.Uint64 {
	n := new(big.Int)
	if _, ok := n.SetString(string(v), 10); !ok {
		return "1"
	}
	return semreg.Uint64(n.Add(n, big.NewInt(1)).String())
}

func (i *instance) takeGreeSamples() []semdriver.Sample {
	if i == nil || i.config.Options.Profile != ProfileGree {
		return nil
	}
	v, ok := greeHolds.Load(i)
	if !ok {
		return nil
	}
	h := v.(*greeHold)
	h.mu.Lock()
	defer h.mu.Unlock()
	samples := h.samples
	h.samples = nil
	return samples
}

// greeReceiveAdmitted reports whether a Gree record belongs to the interface
// opened for this instance. A direct evaluation before Start has no binding
// and keeps the record. Any other profile is unchanged.
func (i *instance) greeReceiveAdmitted(evidence canbusreg.Evidence) bool {
	if i.config.Options.Profile != ProfileGree {
		return true
	}
	i.mu.Lock()
	bound := i.bound
	i.mu.Unlock()
	return bound.Name() == "" || evidence.Interface == bound
}

func (i *instance) greeTemplate(evidence canbusreg.Evidence, binding semreg.NativeBindingID, id semreg.CandidateID) semreg.FactCandidate {
	tpl := i.template(evidence)
	tpl.CandidateID = id
	tpl.BindingID = &binding
	tpl.Origin.BindingID = &binding
	return tpl
}

// greePower is the retained indoor power bit of the device that has the address
// now. The register image outlives a replacement, so a bit that only the earlier
// device reported gives no power state.
func (i *instance) greePower(evidence canbusreg.Evidence, anchor string, family canbusreg.GreeVRFIdentifierFamily, unit uint8) *canbusreg.GreeVRFTypedPoint {
	h := greeHoldOf(i)
	h.mu.Lock()
	defer h.mu.Unlock()
	key := canbusreg.GreeVRFRegisterKey{Interface: evidence.Interface, Family: family, Unit: unit, Type: 0x1f}
	image := h.images[greeImageKey(key)]
	if image == nil {
		return nil
	}
	for _, point := range image.TypedPoints() {
		if point.Present && point.Row.Kind == canbusreg.GreeVRFDictionaryBit && point.Row.Coordinate == 0 && !h.seen[greeTouchKey(anchor, point)].former {
			copy := point
			return &copy
		}
	}
	return nil
}

// greeDeclaredPriority is the one priority declared for every zone of the unit.
// A missing priority, or two different priorities, withholds terminal-unit facts.
func greeDeclaredPriority(units GreeUnits, anchor string) *int32 {
	unit, ok := units.find(anchor)
	if !ok || len(unit.Zones) == 0 {
		return nil
	}
	first := unit.Zones[0].Priority
	if first == nil {
		return nil
	}
	for _, zone := range unit.Zones[1:] {
		if zone.Priority == nil || *zone.Priority != *first {
			return nil
		}
	}
	copied := *first
	return &copied
}

func greeBindingID(instance, anchor, zone string, zoneSubject bool) semreg.NativeBindingID {
	if zoneSubject {
		return semreg.NativeBindingID("binding." + instance + ".zone." + zone)
	}
	return semreg.NativeBindingID("binding." + instance + ".equipment." + anchor)
}

func greeCandidateID(instance, anchor, subject, zone string, point canbusreg.GreeVRFTypedPoint) semreg.CandidateID {
	return semreg.CandidateID("candidate/" + instance + "/" + anchor + "/" + subject + "/" + zone + "/" + greePointLabel(point))
}

func greePointLabel(point canbusreg.GreeVRFTypedPoint) string {
	return fmt.Sprintf("%02x.%04x.%s", point.Row.Type, point.Row.Coordinate, kindLabel(point.Row.Kind))
}

var (
	greeCatalogOnce sync.Once
	greeCatalog     []semreg.DefinitionIndex
)

// greeRoles lists the thermal definitions the read rows already name. The
// driver does not import the pack implementation; resolve only needs those
// names to be present.
func greeRoles(instance, role string) roweval.Roles {
	greeCatalogOnce.Do(func() { greeCatalog = []semreg.DefinitionIndex{greeRoleIndex()} })
	return roweval.Roles{
		Subjects: map[string]roweval.RoleBinding{
			role: {ServiceInstance: semreg.ServiceInstanceID("service." + instance + "." + role)},
		},
		Catalog: append([]semreg.DefinitionIndex(nil), greeCatalog...),
	}
}

func greeRoleIndex() semreg.DefinitionIndex {
	pack := semreg.PackRef{ID: greeThermalPack, Version: "1.0.0"}
	ref := func(id semreg.DefinitionID) semreg.DefinitionRef {
		return semreg.DefinitionRef{Pack: pack, ID: id, Version: pack.Version}
	}
	idx := semreg.DefinitionIndex{
		Pack: pack, Fields: []semreg.DefinitionRef{}, Services: []semreg.DefinitionRef{},
		Capabilities: []semreg.DefinitionRef{}, Operations: []semreg.DefinitionRef{},
	}
	seen := map[semreg.DefinitionID]bool{}
	for _, row := range gree.ReadRows() {
		if seen[row.Field] {
			continue
		}
		seen[row.Field] = true
		idx.Fields = append(idx.Fields, ref(row.Field))
	}
	for _, role := range []string{"terminal_unit", "zone", "system", "heat_generator", "refrigerant_circuit"} {
		idx.Services = append(idx.Services, ref(semreg.DefinitionID("thermal.service."+role)))
		idx.Capabilities = append(idx.Capabilities, ref(semreg.DefinitionID("thermal.capability.read."+role)))
	}
	return idx
}

func (i *instance) greeStructureReady() bool {
	if i == nil || i.config.Options.Profile != ProfileGree {
		return false
	}
	v, ok := greeHolds.Load(i)
	if !ok {
		return false
	}
	h := v.(*greeHold)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.bridge == "" {
		return false
	}
	for _, class := range h.classes {
		if class == canbusreg.GreeVRFIndoorUnit {
			return true
		}
	}
	return false
}

func (i *instance) greeRecords() ([]semreg.Resource, []semreg.RelationInstance) {
	h := greeHoldOf(i)
	h.mu.Lock()
	bridge := h.bridge
	classes := maps.Clone(h.classes)
	h.mu.Unlock()
	if bridge == "" {
		return nil, nil
	}
	var resources []semreg.Resource
	var relations []semreg.RelationInstance
	zones := map[string]semreg.ResourceID{}
	systems := map[string]semreg.ResourceID{}
	circuits := map[string]semreg.ResourceID{}
	for _, unit := range i.config.Options.Units {
		class := classes[unit.Anchor]
		if class == 0 {
			continue
		}
		from, err := GreeEquipmentKey(bridge, i.key, unit.Anchor).Ref()
		if err != nil {
			continue
		}
		for _, zone := range []*GreeHumidityZone{unit.HumiditySensorZone, unit.WiredRemoteHumidityZone} {
			if zone != nil && zone.Priority != nil {
				if to, err := ZoneKey(bridge, i.key, zone.Zone).Ref(); err == nil {
					zones[zone.Zone] = to.ID
				}
			}
		}
		if class == canbusreg.GreeVRFOutdoorUnit {
			resources = append(resources, greeEquipmentResource(string(i.key), unit.Anchor, from.ID, "resource.heat_generator"))
			if system := unit.System; system != nil && system.Priority != nil {
				if to, err := SystemKey(bridge, i.key, system.System).Ref(); err == nil {
					systems[system.System] = to.ID
				}
			}
			if circuit := unit.RefrigerantCircuit; circuit != nil && circuit.Priority != nil {
				if to, err := CircuitKey(bridge, i.key, circuit.Circuit).Ref(); err == nil {
					circuits[circuit.Circuit] = to.ID
				}
			}
		}
		if class != canbusreg.GreeVRFIndoorUnit {
			continue
		}
		resources = append(resources, greeEquipmentResource(string(i.key), unit.Anchor, from.ID, "resource.terminal_unit"))
		for _, zone := range unit.Zones {
			to, err := ZoneKey(bridge, i.key, zone.Zone).Ref()
			if err != nil {
				continue
			}
			zones[zone.Zone] = to.ID
			relations = append(relations, greeAirSupply(string(i.key), unit, zone, from.ID, to.ID))
		}
	}
	for zone, id := range zones {
		resources = append(resources, greeZoneResource(string(i.key), zone, id))
	}
	for system, id := range systems {
		resources = append(resources, greeFunctionResource(string(i.key), "system", system, id, "resource.thermal_system"))
	}
	for circuit, id := range circuits {
		resources = append(resources, greeFunctionResource(string(i.key), "circuit", circuit, id, "resource.refrigerant_circuit"))
	}
	sort.Slice(resources, func(a, b int) bool { return resources[a].ResourceID < resources[b].ResourceID })
	sort.Slice(relations, func(a, b int) bool {
		if relations[a].From != relations[b].From {
			return relations[a].From < relations[b].From
		}
		return relations[a].To < relations[b].To
	})
	if len(resources) == 0 {
		return nil, nil
	}
	if len(relations) == 0 {
		return resources, nil
	}
	return resources, relations
}

func greeEquipmentResource(instance, anchor string, id semreg.ResourceID, kind semreg.DefinitionID) semreg.Resource {
	evidence := greeConfigEvidence("gree-equipment." + instance + "." + anchor)
	return semreg.Resource{
		ResourceID: id, Kind: kind,
		Anchor: semreg.ResourceAnchor{
			Class: semreg.AnchorEquipment, Basis: semreg.AnchorOperatorSlot,
			Slot: textPtr(anchor), Evidence: []semreg.EvidenceRef{evidence},
		},
		State: semreg.ResourceCurrent, Revision: "1",
		Origin: greeOperatorOrigin("equipment."+instance+"."+anchor, evidence),
	}
}

func greeZoneResource(instance, zone string, id semreg.ResourceID) semreg.Resource {
	return greeFunctionResource(instance, "zone", zone, id, "resource.zone")
}

// greeFunctionResource is the resource of one declared zone, system or
// refrigerant circuit.
func greeFunctionResource(instance, subject, name string, id semreg.ResourceID, kind semreg.DefinitionID) semreg.Resource {
	evidence := greeConfigEvidence("gree-" + subject + "." + instance + "." + name)
	return semreg.Resource{
		ResourceID: id, Kind: kind,
		Anchor: semreg.ResourceAnchor{
			Class: semreg.AnchorFunction, Basis: semreg.AnchorOperatorSlot,
			Slot: textPtr(name), Evidence: []semreg.EvidenceRef{evidence},
		},
		State: semreg.ResourceCurrent, Revision: "1",
		Origin: greeOperatorOrigin(subject+"."+instance+"."+name, evidence),
	}
}

func greeAirSupply(instance string, unit GreeUnit, zone GreeZoneRelation, from, to semreg.ResourceID) semreg.RelationInstance {
	basis := relationBasis(unit, zone)
	return semreg.RelationInstance{
		Definition: semreg.PackElement(semreg.DefinitionRef{
			Pack: semreg.PackRef{ID: greeThermalPack, Version: "1.0.0"},
			ID:   "thermal.relation.air_supply", Version: "1.0.0",
		}),
		From: from, To: to, State: semreg.LinkQualified,
		BasisClass: semreg.RelationConfiguration, Basis: basis, Revision: "1",
		Origin: greeOperatorOrigin("relation."+instance+"."+unit.Anchor+"."+zone.Zone, basis[0]),
	}
}

func greeOperatorOrigin(label string, evidence semreg.EvidenceRef) semreg.OriginRef {
	return semreg.OriginRef{
		OriginID: semreg.OriginID("origin.operator." + label),
		Kind:     semreg.OriginOperator,
		Evidence: []semreg.EvidenceRef{evidence},
	}
}

func greeConfigEvidence(label string) semreg.EvidenceRef {
	return frameEvidence([]byte(label))
}

func textPtr(value string) *string { return &value }

func (i *instance) greeIdentityLinks(asset semreg.AssetID, facts []semreg.FactCandidate) []semreg.IdentityLink {
	h := greeHoldOf(i)
	h.mu.Lock()
	defer h.mu.Unlock()
	seen := map[semreg.NativeBindingID]bool{}
	links := []semreg.IdentityLink{}
	for _, fact := range facts {
		if fact.BindingID == nil || seen[*fact.BindingID] {
			continue
		}
		resource, ok := h.bindings[*fact.BindingID]
		if !ok {
			continue
		}
		seen[*fact.BindingID] = true
		links = append(links, semreg.IdentityLink{
			AssetID: asset, BindingID: *fact.BindingID, State: semreg.LinkQualified,
			Basis:    []semreg.EvidenceRef{greeConfigEvidence("gree-link." + string(i.key) + "." + string(resource))},
			Revision: "1", Resource: textResource(resource),
		})
	}
	sort.Slice(links, func(a, b int) bool { return links[a].BindingID < links[b].BindingID })
	return links
}

func textResource(id semreg.ResourceID) *semreg.ResourceID { return &id }

func (i *instance) publicationBatchFor(evidence canbusreg.Evidence, facts []semreg.FactCandidate) (semreg.PublicationBatch, error) {
	batch, err := i.publicationBatch(evidence, facts)
	if err != nil || i.config.Options.Profile != ProfileGree {
		return batch, err
	}
	batch.ResourceUpserts, batch.RelationUpserts = i.greeRecords()
	batch.IdentityLinkUpserts = i.greeIdentityLinks(batch.AssetID, facts)
	digest, err := batch.ComputedDigest()
	if err != nil {
		return semreg.PublicationBatch{}, err
	}
	batch.BatchDigest = digest
	return batch, nil
}
