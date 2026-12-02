package driver

import (
	"testing"
	"time"

	canbusreg "github.com/Project-Helianthus/helianthus-canbusreg"
)

func TestGreePointMemberSeparatesFamiliesAndKeepsClassAsEvidence(t *testing.T) {
	inst := greeReady(t, GreeUnits{{Anchor: "equipment", Unit: 32}})
	reg := &memRegistry{}
	if err := inst.registerNamespace(reg); err != nil {
		t.Fatal(err)
	}
	dict, ok := canbusreg.LookupGreeVRFDictionary(0x20, 0, canbusreg.GreeVRFDictionaryByte)
	if !ok {
		t.Fatal("missing Gree temperature fixture row")
	}
	dataNote := typedPoint(0, 0x20, dict, 1, time.Millisecond, nil)
	dataNote.Point.Key.Family = canbusreg.GreeVRFData
	addressedNote := dataNote
	addressedNote.Point.Key.Family = canbusreg.GreeVRFAddressedData
	broadcast := pointLocal(dataNote)
	addressed := pointLocal(addressedNote)
	inst.retainGree(greeFrame(t, 1, time.Millisecond, 0x1effd020, []byte{0, 60}))
	inst.retainGree(greeFrame(t, 2, 2*time.Millisecond, 0x1cffd020, []byte{0, 65}))
	for _, point := range []struct {
		member, stable string
		wantRaw        int
	}{
		{broadcast, "point.data.20.20.0000.byte", 60},
		{addressed, "point.addressed_data.20.20.0000.byte", 65},
	} {
		var body pointBody
		readJSON(t, reg, point.member, &body)
		if len(body.Raw) != 1 || body.Raw[0] != point.wantRaw {
			t.Errorf("%s raw = %v, want %d", point.member, body.Raw, point.wantRaw)
		}
		if point.member != point.stable || body.DeviceClass != "unknown" {
			t.Errorf("member %s with class %q, want %s and unknown", point.member, body.DeviceClass, point.stable)
		}
	}
	inst.retainGree(greeFrame(t, 3, 3*time.Millisecond, 0x1effd010, []byte{4, 0x40, 0x60}))
	for _, member := range []string{broadcast, addressed} {
		var body pointBody
		readJSON(t, reg, member, &body)
		if body.DeviceClass != "indoor" {
			t.Errorf("%s class = %q after identification", member, body.DeviceClass)
		}
	}
}
