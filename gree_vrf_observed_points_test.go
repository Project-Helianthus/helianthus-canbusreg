package canbusreg

import (
	"bytes"
	"testing"
	"time"
)

func TestGreeVRFTypedPointsSeparateObservedDataFromDictionary(t *testing.T) {
	iface := greeCandidateInterface(t)
	image := NewGreeVRFRegisterImage(GreeVRFRegisterKey{iface, GreeVRFData, 0x20, 0x10})
	if got := image.TypedPoints(); len(got) != 0 {
		t.Errorf("empty image exposes %d unobserved dictionary points", len(got))
	}
	for index, raw := range [][]byte{{0x1b, 0x34}, {0x1c, 0x12}, {0xfe, 0xaa, 0xbb}, {0xfe, 0}} {
		evidence := greeCandidateEvidence(t, iface, 0x1effd010, raw)
		evidence.Monotonic = time.Duration(index+1) * time.Second
		if !image.Apply(evidence, false) {
			t.Fatal("rejected fragment")
		}
	}
	got := image.TypedPoints()
	if len(got) != 2 {
		t.Fatalf("got %d points, want two observed unnamed bytes", len(got))
	}
	point := got[0]
	if !point.Present || point.Key != image.Key() || point.Row.Coordinate != 0xfe ||
		point.Row.Label != "" || point.Row.ValueType != "" || point.Row.Kind != GreeVRFDictionaryByte ||
		point.Value.Status != GreeVRFValueRaw || !bytes.Equal(point.Value.Raw, []byte{0}) || point.Received != 4*time.Second {
		t.Fatalf("observed unnamed byte: %+v", point)
	}
	if retained := got[1]; retained.Row.Coordinate != 0xff || !bytes.Equal(retained.Value.Raw, []byte{0xbb}) ||
		retained.Received != 3*time.Second {
		t.Fatalf("retained unnamed byte: %+v", retained)
	}
}

func TestGreeVRFTypedPointsPreserveObservedUnnamedBits(t *testing.T) {
	iface := greeCandidateInterface(t)
	image := NewGreeVRFRegisterImage(GreeVRFRegisterKey{iface, GreeVRFData, 0x20, 0x1f})
	evidence := greeCandidateEvidence(t, iface, 0x1effd01f, []byte{0xf8, 0x80})
	evidence.Monotonic = 4 * time.Second
	if !image.Apply(evidence, true) {
		t.Fatal("rejected fragment")
	}
	points := image.TypedPoints()
	if len(points) != 8 {
		t.Fatalf("got %d points, want eight observed unnamed bits", len(points))
	}
	for index, point := range points {
		want := byte(0)
		if index == 7 {
			want = 1
		}
		if !point.Present || point.Row.Coordinate != uint16(0xf8+index) || point.Row.Kind != GreeVRFDictionaryBit ||
			point.Row.Label != "" || point.Value.Status != GreeVRFValueRaw ||
			!bytes.Equal(point.Value.Raw, []byte{want}) || point.Received != 4*time.Second {
			t.Errorf("bit %d: %+v", index, point)
		}
	}
}

func TestGreeVRFTypedPointsDecodeDocumentedExamples(t *testing.T) {
	iface := greeCandidateInterface(t)
	for _, test := range []struct {
		name      string
		unit, typ uint8
		frame     []byte
		kind      GreeVRFDictionaryKind
		wantNum   int64
		wantDen   int64
	}{
		{"IndoorEnvTemp", 0x20, 0x20, []byte{0, 123}, GreeVRFDictionaryByte, 23, 1},
		{"SettingTemp", 0x20, 0x73, []byte{0, 230, 0}, GreeVRFDictionaryByte, 230, 10},
		{"PoweronSta", 0x20, 0x1f, []byte{0, 1}, GreeVRFDictionaryBit, 0, 0},
		{"MemoryErrorCode1", 0x08, 0x32, []byte{0x50, 0x34, 0x12}, GreeVRFDictionaryByte, 0x1234, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			key := GreeVRFRegisterKey{iface, GreeVRFData, test.unit, test.typ}
			image := NewGreeVRFRegisterImage(key)
			id := uint32(0x1effc000) | uint32(test.unit)<<7 | uint32(test.typ)
			evidence := greeCandidateEvidence(t, iface, id, test.frame)
			evidence.Monotonic = time.Second
			if !image.Apply(evidence, test.kind == GreeVRFDictionaryBit) {
				t.Fatal("rejected fragment")
			}
			for _, point := range image.TypedPoints() {
				if point.Row.Label != test.name {
					continue
				}
				if !point.Present || point.Received != time.Second || point.Row.Kind != test.kind ||
					point.Value.Status != GreeVRFValueDecoded || point.Value.Numerator != test.wantNum ||
					point.Value.Denominator != test.wantDen || test.kind == GreeVRFDictionaryBit && !point.Value.Bits[0] {
					t.Fatalf("unexpected documented point: %+v", point)
				}
				return
			}
			t.Fatal("documented point not observed")
		})
	}
}
