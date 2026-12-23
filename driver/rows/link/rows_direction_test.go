package link

import (
	"testing"

	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/pcs"
)

// Every signed binding of the LINK and PCS packages states whether its document
// gives a direction. A binding added for a signed fact, or one that loses or
// gains the mark, fails here.
func TestSignedBindingsStateTheirDirection(t *testing.T) {
	unstated := map[string]bool{
		"growatt.bms.link.1805.current":           true,
		"growatt.bms.pcs.standard.326.current":    true,
		"growatt.bms.pcs.parallel.326.current":    true,
		"growatt.bms.pcs.parallel.610.current":    true,
		"growatt.bms.pcs.standard.313.current":    false,
		"growatt.bms.pcs.extended19.1902.current": false,
	}
	seen := map[string]bool{}
	bindings := append(append(Bindings(), PCSBindings()...), pcs.Bindings()...)
	for _, b := range bindings {
		got := DirectionUnstated(b.NativeID) || pcs.DirectionUnstated(b.NativeID)
		if fact := b.Read.Fact.ID; fact != "storage.pack.current" && fact != "storage.pack.power" {
			if got {
				t.Fatalf("%s binds %s, which is not a signed flow", b.NativeID, fact)
			}
			continue
		}
		want, listed := unstated[b.NativeID]
		if !listed || got != want {
			t.Fatalf("%s: direction unstated %t, listed %t as %t", b.NativeID, got, listed, want)
		}
		seen[b.NativeID] = true
	}
	if len(seen) != len(unstated) {
		t.Fatalf("signed bindings %d, want %d: %v", len(seen), len(unstated), seen)
	}
}
