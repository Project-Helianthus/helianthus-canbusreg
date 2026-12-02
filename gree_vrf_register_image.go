package canbusreg

import (
	"maps"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus"
)

// GreeVRFRegisterKey names a register on one interface. Opaque is not a unit identifier.
type GreeVRFRegisterKey struct {
	Interface  canbus.InterfaceIdentity
	Family     GreeVRFIdentifierFamily
	Unit, Type uint8
}

// GreeVRFRegisterImage retains the latest fragment for each wire span. This
// preserves prior complete values when a later fragment covers only part of one.
type GreeVRFRegisterImage struct {
	key       GreeVRFRegisterKey
	fragments map[greeVRFRegisterSpan]greeVRFRegisterFragment
	latest    Evidence
	order     uint64
	bits      bool
}

type greeVRFRegisterSpan struct {
	start uint16
	width uint8
}

type greeVRFRegisterFragment struct {
	evidence Evidence
	order    uint64
}

// NewGreeVRFRegisterImage creates an empty image for one exact key.
func NewGreeVRFRegisterImage(key GreeVRFRegisterKey) *GreeVRFRegisterImage {
	return &GreeVRFRegisterImage{key: key, fragments: make(map[greeVRFRegisterSpan]greeVRFRegisterFragment)}
}

// Key returns the identity used to fence updates.
func (i *GreeVRFRegisterImage) Key() GreeVRFRegisterKey { return i.key }

// Apply records a data or addressed-data fragment using the register's
// coordinate kind. An observation from another key cannot change the image.
func (i *GreeVRFRegisterImage) Apply(e Evidence, bits bool) bool {
	span, ok := i.observationSpan(e, bits)
	if !ok {
		return false
	}
	i.recordFragment(e, bits, span)
	return true
}

// WithObservation returns a separate image with the data fragment applied.
// It returns nil and false for a rejected observation.
func (i *GreeVRFRegisterImage) WithObservation(e Evidence, bits bool) (*GreeVRFRegisterImage, bool) {
	span, ok := i.observationSpan(e, bits)
	if !ok {
		return nil, false
	}
	next := *i
	next.fragments = maps.Clone(i.fragments)
	next.recordFragment(e, bits, span)
	return &next, true
}

func (i *GreeVRFRegisterImage) observationSpan(e Evidence, bits bool) (greeVRFRegisterSpan, bool) {
	id, ok := ClassifyGreeVRFIdentifier(e.Frame.ID())
	if !ok || id.Family != GreeVRFData && id.Family != GreeVRFAddressedData ||
		(GreeVRFRegisterKey{e.Interface, id.Family, id.Unit, id.Type}) != i.key ||
		e.Frame.DLC() < 2 || e.Frame.RawDLC() != e.Frame.DLC() ||
		i.order != 0 && bits != i.bits {
		return greeVRFRegisterSpan{}, false
	}
	data := e.Frame.Data()
	width := len(data) - 1
	if bits {
		width *= 8
	}
	if int(data[0])+width > 256 {
		return greeVRFRegisterSpan{}, false
	}
	return greeVRFRegisterSpan{uint16(data[0]), uint8(width)}, true
}

func (i *GreeVRFRegisterImage) recordFragment(e Evidence, bits bool, span greeVRFRegisterSpan) {
	i.order++
	i.latest, i.bits = e, bits
	i.fragments[span] = greeVRFRegisterFragment{e, i.order}
}

// Read returns the latest complete observation spanning the coordinates, not
// a join of latest individual coordinates. A bit read returns one byte, 0 or 1.
func (i *GreeVRFRegisterImage) Read(coordinate uint16, width int) ([]byte, time.Duration, bool) {
	if i.bits && width != 1 {
		return nil, 0, false
	}
	fragment, offset, present := i.fragmentAt(coordinate, width)
	if !present {
		return nil, 0, false
	}
	data := fragment.evidence.Frame.Data()[1:]
	if i.bits {
		return []byte{greeVRFCoordinateValue(data, offset, true)}, fragment.evidence.Monotonic, true
	}
	return append([]byte(nil), data[offset:offset+width]...), fragment.evidence.Monotonic, true
}

func greeVRFCoordinateValue(data []byte, offset int, bits bool) byte {
	if bits {
		return (data[offset/8] >> (offset % 8)) & 1
	}
	return data[offset]
}

func (i *GreeVRFRegisterImage) fragmentAt(coordinate uint16, width int) (greeVRFRegisterFragment, int, bool) {
	var latest greeVRFRegisterFragment
	var offset int
	if width < 1 {
		return latest, 0, false
	}
	for span, fragment := range i.fragments {
		delta := int(coordinate) - int(span.start)
		if delta >= 0 && width <= int(span.width)-delta && fragment.order > latest.order {
			latest, offset = fragment, delta
		}
	}
	return latest, offset, latest.order != 0
}
