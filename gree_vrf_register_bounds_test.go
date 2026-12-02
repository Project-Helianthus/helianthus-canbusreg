package canbusreg

import "testing"

func TestGreeVRFRegisterImageRejectsMalformedFragmentsBeforeMutation(t *testing.T) {
	iface := greeCandidateInterface(t)
	for _, test := range []struct {
		name      string
		bits      bool
		id        uint32
		valid     []byte
		malformed [][]byte
	}{
		{"byte span", false, 0x1effd021, []byte{0xff, 9}, [][]byte{{0xff}, {0xff, 1, 2}}},
		{"bit span", true, 0x1cffd01e, []byte{0xf8, 0x80}, [][]byte{{0xf8}, {0xf9, 0}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			id, ok := ClassifyGreeVRFIdentifier(mustGreeCandidateID(t, test.id))
			if !ok {
				t.Fatal("invalid fixture identifier")
			}
			image := NewGreeVRFRegisterImage(GreeVRFRegisterKey{iface, id.Family, id.Unit, id.Type})
			valid := greeCandidateEvidence(t, iface, test.id, test.valid)
			if !image.Apply(valid, test.bits) {
				t.Fatal("valid fragment ending at 0xff was refused")
			}
			for _, data := range test.malformed {
				if image.Apply(greeCandidateEvidence(t, iface, test.id, data), test.bits) {
					t.Errorf("malformed fragment %x admitted", data)
				}
			}
			raw, _, exists := image.Read(0xff, 1)
			want := byte(9)
			if test.bits {
				want = 1
			}
			if !exists || len(raw) != 1 || raw[0] != want || image.order != 1 || image.latest != valid {
				t.Fatalf("malformed fragments changed image: raw=%x exists=%v order=%d", raw, exists, image.order)
			}
		})
	}
}

func TestGreeVRFProviderRejectsMalformedRegisterBeforePublishing(t *testing.T) {
	provider := greeProviderNew(t, GreeVRFMapM94, 0)
	source := greeProviderNewSource()
	greeProviderStart(t, provider, source, 1)
	iface := greeReplayInterface(t, "can7", 7)
	for index, data := range [][]byte{{0xff}, {0xff, 1, 2}} {
		greeProviderSend(source, 1, greeReplayEvidence(t, iface, 0x1effd021, data, uint64(index+1)))
	}
	snapshot := provider.Snapshot()
	if snapshot.Admitted != 0 || snapshot.Unsupported != 2 || len(snapshot.Units) != 0 || !snapshot.HasRaw {
		t.Fatalf("admitted=%d unsupported=%d units=%d hasRaw=%v",
			snapshot.Admitted, snapshot.Unsupported, len(snapshot.Units), snapshot.HasRaw)
	}
}
