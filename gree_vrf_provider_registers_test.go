package canbusreg

import "testing"

func TestGreeVRFProviderRegisterSnapshotAcrossGenerations(t *testing.T) {
	iface := greeReplayInterface(t, "can7", 7)
	provider, err := NewGreeVRFProviderWithConfig(iface, GreeVRFMapM94, 0, GreeVRFProviderConfig{MaxImages: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(provider.Stop)
	first := greeProviderNewSource()
	greeProviderStart(t, provider, first, 1)
	for index, row := range []struct {
		id      uint32
		payload []byte
	}{
		{0x1effc410, []byte{4, 0x30, 0x60}},
		{0x1effd010, []byte{4, 0x40, 0x60}},
		{0x1effd090, []byte{4, 0x41, 0x60}},
		{0x1effd071, []byte{0, 1, 0, 5}},
		{0x1effd01e, []byte{0x13, 1}},
	} {
		greeProviderSend(first, 1, greeReplayEvidence(t, iface, row.id, row.payload, uint64(index+1)))
	}
	snapshot := provider.Snapshot()
	classes := map[uint8]GreeVRFDeviceClass{8: GreeVRFOutdoorUnit, 0x20: GreeVRFIndoorUnit, 0x21: GreeVRFIndoorUnit}
	for unit, class := range classes {
		entry := snapshot.Units[GreeVRFUnitKey{GreeVRFData, unit}]
		points := entry.TypedPoints(0x10)
		if entry.Generation != 1 || entry.Identity.Class != class || len(points) == 0 {
			t.Fatalf("unit 0x%x class=%v generation=%d points=%d", unit, entry.Identity.Class, entry.Generation, len(points))
		}
	}
	indoor := GreeVRFUnitKey{GreeVRFData, 0x20}
	entry := snapshot.Units[indoor]
	if snapshot.RefusedImages != 1 || len(entry.TypedPoints(0x1e)) != 0 ||
		entry.State.Cells[0x32]&128 == 0 {
		t.Fatalf("image bound changed opaque projection: refused=%d points=%v cells=%v",
			snapshot.RefusedImages, entry.TypedPoints(0x1e), entry.State.Cells)
	}
	points := entry.TypedPoints(0x71)
	if len(points) == 0 || !points[0].Present || points[0].Value.Raw[0] != 1 {
		t.Fatalf("missing typed setting: %v", points)
	}
	points[0].Value.Raw[0] = 0xff
	if got := entry.TypedPoints(0x71)[0].Value.Raw[0]; got != 1 {
		t.Fatalf("typed view aliases retained image: %x", got)
	}
	provider.Stop()
	stopped := provider.Snapshot()
	if stopped.State != "stopped" || len(stopped.Units[indoor].TypedPoints(0x71)) == 0 {
		t.Fatal("stop lost typed historical evidence")
	}
	second := greeProviderNewSource()
	greeProviderStart(t, provider, second, 2)
	greeProviderSend(second, 1, greeReplayEvidence(t, iface, 0x1effd010, []byte{4, 0x42, 0x60}, 1))
	greeProviderSend(second, 2, greeReplayEvidence(t, iface, 0x1effd01e, []byte{0x13, 1}, 1))
	snapshot = provider.Snapshot()
	entry = snapshot.Units[indoor]
	if snapshot.Rejected != 1 || snapshot.RefusedImages != 1 || entry.Generation != 2 || entry.Identity.Class != 0 ||
		len(entry.TypedPoints(0x71)) != 0 || len(entry.TypedPoints(0x1e)) == 0 {
		t.Fatalf("restart register admission: rejected=%d refused=%d generation=%d class=%v",
			snapshot.Rejected, snapshot.RefusedImages, entry.Generation, entry.Identity.Class)
	}
}

func TestGreeVRFProviderAdmitsImageWhenUnitEvictionFreesCapacity(t *testing.T) {
	iface := greeReplayInterface(t, "can7", 7)
	provider, err := NewGreeVRFProviderWithConfig(iface, GreeVRFMapM94, 0,
		GreeVRFProviderConfig{MaxImages: GreeVRFProviderMaxUnits})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(provider.Stop)
	source := greeProviderNewSource()
	greeProviderStart(t, provider, source, 1)
	for offset := uint8(0); offset <= GreeVRFProviderMaxUnits; offset++ {
		greeProviderSend(source, 1, greeProviderFrame(t, offset, greeProviderVector, uint64(offset)+1))
	}
	snapshot := provider.Snapshot()
	unit := snapshot.Units[greeProviderUnitKey(GreeVRFProviderMaxUnits)]
	if snapshot.RefusedImages != 0 || snapshot.EvictedUnits != 1 || len(unit.TypedPoints(0x10)) == 0 {
		t.Fatalf("new unit lost its first image: refused=%d evicted=%d images=%d",
			snapshot.RefusedImages, snapshot.EvictedUnits, len(unit.Images))
	}
}
