package driver

import (
	"context"
	"slices"
	"testing"

	"github.com/Project-Helianthus/helianthus-canbus/receiver"
)

func TestGreeUnitNumbersSeenAreListed(t *testing.T) {
	const member = "diagnostic.units_seen"
	const options = `"profile":"gree-vrf-can","cache_age":30000000000`
	for _, tt := range []struct {
		name, options string
		units         []int
		feed          func(*testing.T, *fakeReceiver)
		received      string
		declared      bool
	}{
		{
			name: "without declarations", options: "{" + options + "}", units: []int{8, 32, 33}, received: "4",
			feed: func(_ *testing.T, recv *fakeReceiver) {
				recv.push(1, 0x1effd090, true, 4, 0x40, 0x60)
				recv.push(2, 0x1effc431, true, 0x85, 1, 0)
				recv.push(3, 0x1cffd020, true, 0, 60)
				recv.push(4, 0x1effc410, true, 4, 0x30, 0x60)
			},
		},
		{
			name: "with a declaration", options: "{" + options + `,"units":[{"anchor":"terminal","unit":32}]}`,
			units: []int{32}, received: "5", declared: true,
			feed: func(t *testing.T, recv *fakeReceiver) {
				recv.push(1, 0x1effd020, true, 0, 60)
				recv.push(2, 0x1eff9120, true, 0, 60) // Unit 34, other opaque field.
				recv.push(3, 0x1edfd120, true, 0, 60) // Unit 34, other class.
				for n, other := range []*fakeReceiver{
					newFakeReceiver(t, "can1", 1),
					newFakeReceiver(t, "can0", 2),
				} {
					other.push(uint64(4+n), 0x1effd120, true, 0, 60)
					recv.records <- <-other.records
				}
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			recv := newFakeReceiver(t, "can0", 1)
			factory := factoryWith(recv, nil)
			factory.write = nil
			plans, err := factory.Plan(config("gree-discovery", `{"interface":"can0"}`, tt.options))
			if err != nil || len(plans) != 1 {
				t.Fatalf("plan: %v, %d instances", err, len(plans))
			}
			built, err := factory.Construct(context.Background(), plans[0])
			if err != nil {
				t.Fatal(err)
			}
			inst := built.(*instance)
			reg, pub := &memRegistry{}, &recordingPublisher{}
			if err := inst.Start(context.Background(), nativeSession{feedSession: feedSession{pub: pub}, reg: reg}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { inst.Stop(context.Background()) })

			if spec := reg.find(member).spec; spec.Mode != "read" || spec.Scope != "instance" {
				t.Fatalf("%s must be an instance read, got %+v", member, spec)
			}
			var got []int
			readJSON(t, reg, member, &got)
			if got == nil || len(got) != 0 {
				t.Fatalf("before receipt %s = %v, want an empty array", member, got)
			}
			memberCount, methodCount := len(reg.members), len(reg.methods)
			tt.feed(t, recv)
			// Receiving this malformed record follows all preceding publication.
			recv.records <- receiver.Record{Interface: recv.identity, Raw: []byte{1, 2, 3}}
			waitFor(t, "malformed record", func() bool {
				_, skipped, _ := inst.counts()
				return skipped == 1
			})

			readJSON(t, reg, member, &got)
			if !slices.Equal(got, tt.units) {
				t.Fatalf("%s = %v, want %v", member, got, tt.units)
			}
			if count := readReading(t, reg, "diagnostic.received"); count.Value == nil || *count.Value != tt.received {
				t.Fatalf("diagnostic.received = %+v, want %s", count, tt.received)
			}
			if tt.declared {
				var point pointBody
				readJSON(t, reg, "point.data.20.20.0000.byte", &point)
				if !slices.Equal(point.Raw, []int{60}) {
					t.Fatalf("declared unit point raw value = %v, want [60]", point.Raw)
				}
				return
			}
			if len(reg.members) != memberCount || len(reg.methods) != methodCount {
				t.Fatal("undeclared units exposed additional native members or methods")
			}
			var raw []any
			readJSON(t, reg, "raw.documents", &raw)
			if len(raw) != 0 || len(pub.snapshot()) != 0 {
				t.Fatal("undeclared units exposed raw documents or published facts")
			}
		})
	}
}
