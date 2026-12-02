package canbusreg

import (
	"reflect"
	"testing"
)

func TestGreeVRFRegisterProfile(t *testing.T) {
	iface := greeCandidateInterface(t)
	registry := NewRegistry(GreeVRFRegisters())
	for _, row := range []struct {
		raw       uint32
		want      GreeVRFIdentifier
		unitRange GreeVRFUnitRange
	}{
		{0x1effc420, GreeVRFIdentifier{GreeVRFData, 0xf7, 0x7f, 0x08, 0x20}, GreeVRFOutdoorRange},
		{0x1effc5a0, GreeVRFIdentifier{GreeVRFData, 0xf7, 0x7f, 0x0b, 0x20}, GreeVRFOutdoorRange},
		{0x1cffd020, GreeVRFIdentifier{GreeVRFAddressedData, 0xe7, 0x7f, 0x20, 0x20}, GreeVRFIndoorSideRange},
		{0x1cbff7f3, GreeVRFIdentifier{GreeVRFAddressedWrite, 0xe5, 0x7f, 0x6f, 0x73}, GreeVRFIndoorSideRange},
		{0x1efff820, GreeVRFIdentifier{GreeVRFData, 0xf7, 0x7f, 0x70, 0x20}, GreeVRFOtherRange},
	} {
		evidence := greeCandidateEvidence(t, iface, row.raw, []byte{0x07, 0xaa})
		got := registry.Classify(evidence)
		projection, ok := got.Projection.(GreeVRFRegisterProjection)
		if got.Profile != GreeVRFRegisterProfile || !ok {
			t.Errorf("%08x: got %+v", row.raw, got)
			continue
		}
		if projection.Identifier != row.want || projection.Identifier.UnitRange() != row.unitRange || !reflect.DeepEqual(projection.Evidence, evidence) {
			t.Errorf("%08x: got %+v, want identifier %+v and unit range %s", row.raw, projection, row.want, row.unitRange)
		}
	}
	for _, raw := range []uint32{0x04820084, 0x04820000, 0x1edfd020, 0x1eff9020} {
		if got := registry.Classify(greeCandidateEvidence(t, iface, raw, nil)); got.Profile != "" || got.Projection != nil {
			t.Errorf("%08x: unexpectedly classified as a register: %+v", raw, got)
		}
	}
}
