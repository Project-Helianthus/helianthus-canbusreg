package canbusreg

// GreeVRFDeviceClass identifies a register-set family, not a model or write permission.
type GreeVRFDeviceClass uint8

const (
	// GreeVRFOutdoorUnit is the outdoor module class.
	GreeVRFOutdoorUnit GreeVRFDeviceClass = iota + 1
	// GreeVRFIndoorUnit is the indoor class.
	GreeVRFIndoorUnit
	// GreeVRFHotWaterUnit is the hot-water class.
	GreeVRFHotWaterUnit
	// GreeVRFWaterTank is the water tank class.
	GreeVRFWaterTank
)

// GreeVRFDeviceIdentity retains the reported versions apart from the class profile version.
type GreeVRFDeviceIdentity struct {
	Unit                                                                uint8
	Class                                                               GreeVRFDeviceClass
	Identifier, GeneralVersion, DeviceVersion, ProfileVersion           uint16
	HasIdentifier, HasGeneralVersion, HasDeviceVersion, VersionMismatch bool
}

// DeviceIdentity selects the class profile from complete values in a type 0x10 image.
func (i *GreeVRFRegisterImage) DeviceIdentity() GreeVRFDeviceIdentity {
	identity := GreeVRFDeviceIdentity{Unit: i.key.Unit}
	if i.key.Type != 0x10 || i.bits {
		return identity
	}
	identity.GeneralVersion, identity.HasGeneralVersion = i.identityWord(0)
	identity.DeviceVersion, identity.HasDeviceVersion = i.identityWord(2)
	identity.Identifier, identity.HasIdentifier = i.identityWord(4)
	if identity.HasIdentifier {
		class := greeVRFClass(identity.Identifier)
		if class != 0 && greeVRFClassUnit(class, identity.Unit) {
			identity.Class = class
			// The exact/higher/lower lookup has only one defined version per class.
			identity.ProfileVersion = 1
			identity.VersionMismatch = identity.HasGeneralVersion && identity.GeneralVersion != 1 || identity.HasDeviceVersion && identity.DeviceVersion != 1
		}
	}
	return identity
}

func (i *GreeVRFRegisterImage) identityWord(coordinate uint16) (uint16, bool) {
	raw, _, ok := i.Read(coordinate, 2)
	if !ok {
		return 0, false
	}
	return uint16(greeVRFUnsigned(raw, 2)), true
}

func greeVRFClass(id uint16) GreeVRFDeviceClass {
	return greeVRFClassByIdentifier[id]
}

func greeVRFClassUnit(class GreeVRFDeviceClass, unit uint8) bool {
	bounds, ok := greeVRFClassRanges[class]
	return ok && unit >= bounds.first && unit <= bounds.last
}

func greeVRFDisplayOffset(class GreeVRFDeviceClass) uint8 {
	return greeVRFClassRanges[class].displayOffset
}

// DisplayNumber is presentation only. An unresolved class has no display number.
func (identity GreeVRFDeviceIdentity) DisplayNumber() uint8 {
	if !greeVRFClassUnit(identity.Class, identity.Unit) {
		return 0
	}
	return identity.Unit - greeVRFDisplayOffset(identity.Class)
}

// OutdoorRegisterUnit selects the documented source of an outdoor module or system reference value.
func (identity GreeVRFDeviceIdentity) OutdoorRegisterUnit(system bool) (uint8, bool) {
	if identity.Class != GreeVRFOutdoorUnit || !greeVRFClassUnit(identity.Class, identity.Unit) {
		return 0, false
	}
	if system {
		return greeVRFOutdoorSystemUnit, true
	}
	return identity.Unit, true
}

// SelectGreeVRFProjection selects the map independently of the device class.
func SelectGreeVRFProjection(identifier uint16) GreeVRFMapProfile {
	if _, ok := greeVRFAlternateProjectionIdentifiers[identifier]; ok {
		return GreeVRFMapM115
	}
	return GreeVRFMapM94
}
