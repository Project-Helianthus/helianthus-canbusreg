package canbusreg

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus"
)

func TestGreeVRFRegisterImageVectors(t *testing.T) {
	var rows []struct {
		Name   string
		ID     uint32
		Bits   bool
		Frames []string
		Reads  []struct {
			Coordinate uint16
			Width      int
			Raw        string
			Receipt    int
		}
	}
	// Source: helianthus-docs-canbus @ 0579cb1b0d232dce44653ed768e5151ff2ec8ccb
	// protocols/gree/gree-vrf-can-register-model-vectors.json (formatting differs).
	data, err := os.ReadFile("testdata/gree_vrf_register_model_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(data, &rows); err != nil {
		t.Fatal(err)
	}
	iface := greeCandidateInterface(t)
	for _, row := range rows {
		t.Run(row.Name, func(t *testing.T) {
			id, ok := ClassifyGreeVRFIdentifier(mustGreeCandidateID(t, row.ID))
			if !ok {
				t.Fatal("unclassified")
			}
			image := NewGreeVRFRegisterImage(GreeVRFRegisterKey{iface, id.Family, id.Unit, id.Type})
			for index, text := range row.Frames {
				raw, err := hex.DecodeString(text)
				if err != nil {
					t.Fatal(err)
				}
				e := greeCandidateEvidence(t, iface, row.ID, raw)
				e.Monotonic = time.Duration(index+1) * time.Second
				next, applied := image.WithObservation(e, row.Bits)
				if !applied {
					t.Fatal("rejected fragment")
				}
				image = next
			}
			for _, read := range row.Reads {
				raw, received, present := image.Read(read.Coordinate, read.Width)
				if present != (read.Receipt != 0) || hex.EncodeToString(raw) != read.Raw || received != time.Duration(read.Receipt)*time.Second {
					t.Errorf("coordinate %x width %d: raw %x received %s present %v", read.Coordinate, read.Width, raw, received, present)
				}
			}
		})
	}
}

func TestGreeVRFRegisterImageKeyFences(t *testing.T) {
	iface := greeCandidateInterface(t)
	other, err := canbus.NewInterfaceIdentity("sim-other", iface.Index())
	if err != nil {
		t.Fatal(err)
	}
	indexed, err := canbus.NewInterfaceIdentity(iface.Name(), iface.Index()+1)
	if err != nil {
		t.Fatal(err)
	}
	key := GreeVRFRegisterKey{iface, GreeVRFData, 0x20, 0x21}
	image := NewGreeVRFRegisterImage(key)
	first := greeCandidateEvidence(t, iface, 0x1effd021, []byte{0, 9})
	if !image.Apply(first, false) {
		t.Fatal("rejected matching key")
	}
	for _, row := range []struct {
		name  string
		iface canbus.InterfaceIdentity
		id    uint32
	}{
		{"interface name", other, 0x1effd021},
		{"interface index", indexed, 0x1effd021},
		{"family", iface, 0x1cffd021},
		{"unit", iface, 0x1effd0a1},
		{"type", iface, 0x1effd020},
	} {
		t.Run(row.name, func(t *testing.T) {
			if image.Apply(greeCandidateEvidence(t, row.iface, row.id, []byte{0, 5}), false) {
				t.Fatal("accepted mismatched key")
			}
			if got, _, ok := image.Read(0, 1); !ok || !reflect.DeepEqual(got, []byte{9}) {
				t.Fatalf("lost last known value: %x", got)
			}
		})
	}
}

func TestGreeVRFRegisterImageWithObservationLeavesInputUnchanged(t *testing.T) {
	iface := greeCandidateInterface(t)
	image := NewGreeVRFRegisterImage(GreeVRFRegisterKey{iface, GreeVRFData, 0x20, 0x21})
	base := greeCandidateEvidence(t, iface, 0x1effd021, []byte{0x1b, 0x34, 0x12})
	base.Monotonic = time.Second
	if !image.Apply(base, false) {
		t.Fatal("rejected initial fragment")
	}
	update := greeCandidateEvidence(t, iface, 0x1effd021, []byte{0x1b, 0x78})
	update.Monotonic = 2 * time.Second
	next, ok := image.WithObservation(update, false)
	if !ok {
		t.Fatal("rejected matching fragment")
	}
	if raw, received, present := image.Read(0x1b, 1); !present || received != time.Second || hex.EncodeToString(raw) != "34" {
		t.Fatalf("input changed: %x %s %v", raw, received, present)
	}
	if raw, received, present := next.Read(0x1b, 1); !present || received != 2*time.Second || hex.EncodeToString(raw) != "78" {
		t.Fatalf("missing update: %x %s %v", raw, received, present)
	}
	if raw, received, present := next.Read(0x1b, 2); !present || received != time.Second || hex.EncodeToString(raw) != "3412" {
		t.Fatalf("lost last complete value: %x %s %v", raw, received, present)
	}
	if !image.Apply(greeCandidateEvidence(t, iface, 0x1effd021, []byte{0xff, 0x00}), false) {
		t.Fatal("original rejected a valid zero")
	}
	if _, _, present := next.Read(0xff, 1); present {
		t.Fatal("new image shares mutable fragments with its input")
	}
	if rejected, applied := next.WithObservation(greeCandidateEvidence(t, iface, 0x1effd021, []byte{0xff, 0x00, 0x01}), false); applied || rejected != nil {
		t.Fatal("accepted out-of-range fragment")
	}
}
