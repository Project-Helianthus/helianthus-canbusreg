package driver

import (
	"context"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus/receiver"
)

func TestGreeFrameHistoryIsBounded(t *testing.T) {
	const total, unit = 1000, 32
	const options = `{"profile":"gree-vrf-can","cache_age":30000000000,"units":[{"anchor":"terminal","unit":32,"zones":[{"zone":"room","basis":"supply","priority":1}]}]}`
	recv := newFakeReceiver(t, "can0", 1)
	factory := factoryWith(recv, nil)
	factory.write = nil
	factory.receiveOrigin = time.Unix(0, 0)
	ctx := context.Background()
	plans, err := factory.Plan(config("gree-history", `{"interface":"can0"}`, options))
	if err != nil || len(plans) != 1 {
		t.Fatalf("plan: %v, %d instances", err, len(plans))
	}
	built, err := factory.Construct(ctx, plans[0])
	if err != nil {
		t.Fatal(err)
	}
	inst := built.(*instance)
	reg, pub := &memRegistry{}, &recordingPublisher{}
	if err := inst.Start(ctx, nativeSession{feedSession: feedSession{pub: pub}, reg: reg}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { inst.Stop(ctx) })

	recv.push(1, greeDataID(unit, 0x10), true, 4, 0x40, 0x60)
	recv.push(2, greeDataID(unit, 0x1e), true, 0, 1)
	for n := 3; n <= total; n++ {
		recv.push(uint64(n), greeDataID(unit, 0x20), true, 0, byte(123+n%8))
	}
	drain := func(skipped uint64) {
		t.Helper()
		// The receive loop finishes publishing preceding records before this malformed one.
		recv.records <- receiver.Record{Interface: recv.identity, Raw: []byte{1}}
		waitFor(t, "malformed barrier", func() bool {
			_, got, _ := inst.counts()
			return got == skipped
		})
	}
	drain(1)

	if count := readReading(t, reg, "diagnostic.received"); count.Value == nil || *count.Value != "1000" {
		t.Fatalf("diagnostic.received = %+v, want 1000", count)
	}
	var temp pointBody
	readJSON(t, reg, "point.data.20.20.0000.byte", &temp)
	if !slices.Equal(temp.Raw, []int{123}) || temp.Value == nil || *temp.Value != "23" || temp.ReceivedAt != "1000000000" {
		t.Errorf("temperature point = %+v, want 23 from raw 123 at frame 1000", temp)
	}
	batches := pub.snapshot()
	if len(batches) != total {
		t.Fatalf("published %d batches, want %d", len(batches), total)
	}
	token, revision, ok := greePublishedFault(batches)
	if !ok || token != "thermal.status.terminal_unit_fault.present" || revision != "1" {
		t.Errorf("published fault = %q revision %q, want present at revision 1", token, revision)
	}
	fact := factByID(batches[len(batches)-1].FactUpserts, "thermal.measurement.air_temperature")
	if fact == nil || quantityText(t, fact.Value) != "29615e-2" || fact.Times.ReceiptMonotonic.Nanoseconds != "1000000000" {
		t.Errorf("last temperature fact = %+v, want 296.15 K at frame 1000", fact)
	}
	type document struct {
		Sequence   string `json:"sequence"`
		Monotonic  string `json:"monotonic_nanos"`
		Identifier uint32 `json:"identifier"`
		Data       []int  `json:"data"`
	}
	var docs []document
	readJSON(t, reg, "raw.documents", &docs)
	if len(docs) != rawDocumentWindow {
		t.Fatalf("raw.documents contains %d frames, want %d", len(docs), rawDocumentWindow)
	}
	for i, doc := range docs {
		n := total - rawDocumentWindow + 1 + i
		if doc.Sequence != strconv.Itoa(n) || doc.Monotonic != strconv.FormatInt((time.Duration(n)*time.Millisecond).Nanoseconds(), 10) ||
			doc.Identifier != greeDataID(unit, 0x20) || !slices.Equal(doc.Data, []int{0, 123 + n%8}) {
			t.Errorf("history frame %d = %+v, want frame %d with payload [0 %d]", i, doc, n, 123+n%8)
		}
	}

	recv.push(total+1, greeDataID(unit+1, 0x20), true, 0, 140)
	drain(2)
	var after []document
	readJSON(t, reg, "raw.documents", &after)
	if !reflect.DeepEqual(after, docs) {
		t.Fatal("an undeclared unit changed raw.documents")
	}

	for n, other := range []*fakeReceiver{
		newFakeReceiver(t, "can1", 1),
		newFakeReceiver(t, "can0", 2),
	} {
		other.push(uint64(total+2+n), greeDataID(unit, 0x20), true, 0, 140)
		recv.records <- <-other.records
		drain(uint64(3 + n))
		readJSON(t, reg, "raw.documents", &after)
		if !reflect.DeepEqual(after, docs) {
			t.Errorf("interface %s index %d changed raw.documents", other.identity.Name(), other.identity.Index())
		}
	}
}
