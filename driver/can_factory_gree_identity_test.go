package driver

import (
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus"
	"github.com/Project-Helianthus/helianthus-canbus/periodic"
)

func TestGreeSetTemperatureFollowsCurrentCompleteDeviceIdentity(t *testing.T) {
	inst := greeReady(t, GreeUnits{{
		Anchor: "equipment", Unit: 32,
		Zones: []GreeZoneRelation{{Zone: "living", Basis: "supply", SettingOwner: true}},
	}})
	clock := liveClock()
	sender := periodic.NewSimulated(clock.Now)
	iface, err := canbus.NewInterfaceIdentity("can0", 1)
	if err != nil {
		t.Fatal(err)
	}
	path, err := NewPath(inst.config, iface, sender, clock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(path.Stop)
	inst.send = path
	zone, err := ZoneKey(testBridge, inst.key, "living").Ref()
	if err != nil {
		t.Fatal(err)
	}
	for index, row := range []struct {
		name      string
		id        uint32
		data      []byte
		wantClass bool
		wantSend  bool
	}{
		{"known addressed identity", 0x1cffd010, []byte{4, 0x40, 0x60}, true, true},
		{"unrelated addressed fragment keeps class", 0x1cffd010, []byte{2, 1, 0}, true, true},
		{"partial identifier keeps class", 0x1effd010, []byte{4, 0xff}, true, true},
		{"complete unclassified identifier clears class", 0x1effd010, []byte{4, 0x93, 0x60}, false, false},
		{"stale complete addressed image cannot restore class", 0x1cffd010, []byte{2, 1, 0}, false, false},
		{"known identifier restores class", 0x1effd010, []byte{4, 0x41, 0x60}, true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			sequence := uint64(index + 1)
			inst.retainGree(greeFrame(t, sequence, time.Duration(sequence)*time.Millisecond, row.id, row.data))
			if got := inst.greeStructureReady(); got != row.wantClass {
				t.Errorf("class-derived structure ready = %v, want %v", got, row.wantClass)
			}
			before := len(sender.Frames())
			err := path.SendSetTemperature(zone, kelvinOf("29615", -2), nil)
			after := len(sender.Frames())
			if row.wantSend && (err != nil || after != before+1) ||
				!row.wantSend && (err == nil || after != before) {
				t.Fatalf("setting error %v and %d frames, want send %v", err, after-before, row.wantSend)
			}
		})
	}
}
