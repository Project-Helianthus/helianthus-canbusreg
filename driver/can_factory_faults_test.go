package driver

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-canbusreg/driver/replay"
	semhost "github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestV104HostClearsAPastFault(t *testing.T) {
	const key = "past-fault"
	// Charge over-temperature, then a frame without a protection bit.
	faulty := replay.Frame{ID: 0x312, Data: []byte{0, 0x40, 0, 0, 1, 0, 0, 16}, Monotonic: time.Millisecond}
	clear := replay.Frame{ID: 0x312, Data: []byte{0, 0, 0, 0, 1, 0, 0, 16}, Monotonic: 2 * time.Millisecond}
	for _, tc := range []struct {
		name   string
		frames []replay.Frame
		want   map[semreg.DefinitionID][]string
	}{
		{"fault", []replay.Frame{faulty}, map[semreg.DefinitionID][]string{
			"storage.status.faults": {"over_temperature"}, "storage.status.charge_faults": {"battery_too_hot"},
		}},
		{"fault then none", []replay.Frame{faulty, clear}, map[semreg.DefinitionID][]string{
			"storage.status.faults": {}, "storage.status.charge_faults": {},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scripts := map[string]replay.Script{"can0": scriptOf("can0", 1, tc.frames...)}
			site, tracked, sources := openHost(t, time.Unix(0, 0), scripts, []semhost.InstanceConfig{
				hostInstance(key, "can0", profileMeasurement),
			})
			waitReplay(t, sources["can0"], tracked.take(key))
			cut, err := site.Tree().SemanticInput(semdriver.Filter{}).Capture(context.Background(), semdriver.Filter{})
			if err != nil {
				t.Fatal(err)
			}
			got := map[semreg.DefinitionID][]string{}
			for _, snap := range cut.Snapshots {
				for _, env := range snap.Facts {
					for _, cand := range env.Candidates {
						if _, ok := tc.want[cand.Key.FactID]; !ok {
							continue
						}
						if _, twice := got[cand.Key.FactID]; twice || cand.Value == nil || cand.Value.Symbols == nil {
							t.Fatalf("%s: %+v", cand.Key.FactID, cand.Value)
						}
						tokens := []string{}
						for _, symbol := range cand.Value.Symbols {
							tokens = append(tokens, symbol.Token)
						}
						got[cand.Key.FactID] = tokens
					}
				}
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("fault lists %v, want %v", got, tc.want)
			}
		})
	}
}
