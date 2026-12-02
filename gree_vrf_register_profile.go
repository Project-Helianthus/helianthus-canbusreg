package canbusreg

// GreeVRFRegisterProfile identifies the opt-in register identifier profile.
const GreeVRFRegisterProfile = "gree.vrf.canbus.register.v1"

// GreeVRFUnitRange describes the native address range independently of the
// device class reported in its register image.
type GreeVRFUnitRange string

// The documented register address ranges.
const (
	GreeVRFOutdoorRange    GreeVRFUnitRange = "outdoor"
	GreeVRFIndoorSideRange GreeVRFUnitRange = "indoor_side"
	GreeVRFOtherRange      GreeVRFUnitRange = "other"
)

// UnitRange reports the register unit's address range. Clock identifiers
// have no register unit.
func (id GreeVRFIdentifier) UnitRange() GreeVRFUnitRange {
	if id.Family == GreeVRFClock {
		return GreeVRFOtherRange
	}
	switch {
	case id.Unit >= 0x08 && id.Unit <= 0x0b:
		return GreeVRFOutdoorRange
	case id.Unit >= 0x20 && id.Unit <= 0x6f:
		return GreeVRFIndoorSideRange
	default:
		return GreeVRFOtherRange
	}
}

// GreeVRFRegisterProjection carries the native identifier and frame evidence.
type GreeVRFRegisterProjection struct {
	Evidence   Evidence
	Identifier GreeVRFIdentifier
}

type greeVRFRegisters struct{}

// GreeVRFRegisters returns the receive-only identifier profile for the three
// register families. It does not interpret the payload. Use it separately
// from GreeVRFCandidate in a Registry, since their matches can overlap.
func GreeVRFRegisters() Profile { return greeVRFRegisters{} }

func (greeVRFRegisters) Classify(e Evidence) Classification {
	id, ok := ClassifyGreeVRFIdentifier(e.Frame.ID())
	if !ok || id.Family == GreeVRFClock {
		return Classification{}
	}
	return Classification{
		Profile:    GreeVRFRegisterProfile,
		Projection: GreeVRFRegisterProjection{Evidence: e, Identifier: id},
	}
}
