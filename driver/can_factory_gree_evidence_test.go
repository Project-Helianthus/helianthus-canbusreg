package driver

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus"
	"github.com/Project-Helianthus/helianthus-canbus/receiver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

func TestGreePointEvidenceFollowsCompleteScopedIdentity(t *testing.T) {
	inst := greeReady(t, GreeUnits{{Anchor: "equipment", Unit: 32}, {Anchor: "peer", Unit: 33}, {Anchor: "outdoor", Unit: 8}})
	reg := &memRegistry{}
	if err := inst.registerNamespace(reg); err != nil {
		t.Fatal(err)
	}
	const data = "point.data.20.20.0000.byte"
	const addressed = "point.addressed_data.20.20.0000.byte"
	const peer = "point.data.21.20.0000.byte"
	var seq uint64
	observe := func(id uint32, payload ...byte) {
		seq++
		inst.retainGree(greeFrame(t, seq, time.Duration(seq)*time.Millisecond, id, payload))
	}
	read := func(local string) map[string]json.RawMessage {
		t.Helper()
		var body map[string]json.RawMessage
		readJSON(t, reg, local, &body)
		return body
	}

	observe(0x1effd020, 0, 122)
	observe(0x1cffd020, 0, 123)
	observe(0x1effd0a0, 0, 124)
	assertGreeEvidenceFields(t, read(data), "null", `"IndoorEnvTemp"`, `"uint8Minus100"`, "null")
	observe(0x1effd010, 4, 0x40)
	observe(0x1effd010, 5, 0x60)
	observe(0x1effd010, 2, 0x40, 0x60)
	observe(0x1effd011, 4, 0x40, 0x60)
	assertGreeEvidenceFields(t, read(data), "null", `"IndoorEnvTemp"`, `"uint8Minus100"`, "null")

	observe(0x1effd010, 4, 0x40, 0x60)
	assertGreeEvidenceFields(t, read(data), `"0x6040"`, `"IndoorEnvTemp"`, `"uint8Minus100"`, "null")
	assertGreeEvidenceFields(t, read(addressed), "null", `"IndoorEnvTemp"`, `"uint8Minus100"`, "null")
	assertGreeEvidenceFields(t, read(peer), "null", `"IndoorEnvTemp"`, `"uint8Minus100"`, "null")
	observe(0x1cffd010, 4, 0x93, 0x60)
	body := read(addressed)
	assertGreeEvidenceFields(t, body, `"0x6093"`, `"IndoorEnvTemp"`, `"uint8Minus100"`, "null")
	assertGreePointFields(t, body, map[string]string{"device_class": `"unknown"`, "received_at": `"2000000"`, "raw": "[123]", "value": `"23"`})

	observe(0x1effd010, 4, 0x4a)
	assertGreeEvidenceFields(t, read(data), `"0x6040"`, `"IndoorEnvTemp"`, `"uint8Minus100"`, "null")
	observe(0x1effd010, 4, 0x4a, 0x60)
	body = read(data)
	assertGreeEvidenceFields(t, body, "null", `"IndoorEnvTemp"`, `"uint8Minus100"`, "null")
	assertGreePointFields(t, body, map[string]string{"received_at": `"1000000"`, "raw": "[122]", "value": `"22"`, "validity": `"good"`})
	assertGreeEvidenceFields(t, read(addressed), `"0x6093"`, `"IndoorEnvTemp"`, `"uint8Minus100"`, "null")
	observe(0x1effd010, 4, 0x40, 0x60)
	assertGreeEvidenceFields(t, read(data), "null", `"IndoorEnvTemp"`, `"uint8Minus100"`, "null")
	observe(0x1effd010, 4, 0x4a, 0x60)
	observe(0x1effd020, 0, 125)
	assertGreeEvidenceFields(t, read(data), `"0x604a"`, `"IndoorEnvTemp"`, `"uint8Minus100"`, "null")
	observe(0x1effc410, 4, 0x03, 0x06)
	observe(0x1effc428, 0x88, 42)
	body = read("point.data.08.28.0088.byte")
	assertGreeEvidenceFields(t, body, `"0x0603"`, `"VFCompressorDriverACVolt"`, `"uint8Multi2"`, "null")
	assertGreePointFields(t, body, map[string]string{"device_class": `"outdoor"`, "raw": "[42]", "value": "", "validity": `"invalid"`})

	observe(0x1effd034, 0xff, 42)
	body = read("point.data.20.34.00ff.byte")
	assertGreeEvidenceFields(t, body, `"0x604a"`, "null", "null", "null")
	assertGreePointFields(t, body, map[string]string{"raw": "[42]", "value": "", "validity": `"invalid"`})

	observe(0x1effd021, 0x11, 42)
	body = read("point.data.20.21.0011.byte")
	assertGreeEvidenceFields(t, body, `"0x604a"`, "null", "null", "null")
	assertGreePointFields(t, body, map[string]string{"raw": "[42]", "label_only": "true", "validity": `"label_only"`})
}

func assertGreeEvidenceFields(t *testing.T, body map[string]json.RawMessage, id, label, typ, gen string) {
	t.Helper()
	assertGreePointFields(t, body, map[string]string{
		"device_identifier": id, "native_label": label, "value_type": typ, "receive_generation": gen,
	})
}

func assertGreePointFields(t *testing.T, body map[string]json.RawMessage, expected map[string]string) {
	t.Helper()
	for key, want := range expected {
		if got := string(body[key]); got != want {
			t.Errorf("%s = %q, want %q (body: %s)", key, got, want, body)
		}
	}
}

func TestGreeHostedPointEvidenceRetainsObservedGeneration(t *testing.T) {
	const instanceName = "gree-receipt"
	const data = "point.data.20.1e.0000.bit"
	const addressed = "point.addressed_data.20.1e.0000.bit"
	recv := newPushReceiver(t, "can0", 1)
	options := greeUnitsJSON(t, GreeUnits{{Anchor: "equipment", Unit: 32}})
	site, tracked := openPushHost(t, instanceName, options, recv)
	inst := tracked.take(instanceName)
	status := snapshotReceiverStatus(t, site, life.Ref{Driver: Kind, Instance: instanceName})
	wantGeneration := strconv.Quote(strconv.FormatUint(uint64(status.Generation), 10))
	if status.Generation == 0 {
		t.Fatal("host did not start a receive generation")
	}

	recv.push(1, recv.identity, 0x1effd01e, []byte{0, 1})
	recv.push(2, recv.identity, 0x1cffd01e, []byte{0, 0})
	for _, peer := range []struct {
		name  string
		index int
	}{{"can1", 1}, {"can0", 2}} {
		iface, err := canbus.NewInterfaceIdentity(peer.name, peer.index)
		if err != nil {
			t.Fatal(err)
		}
		recv.push(3, iface, 0x1effd010, []byte{4, 0x4a, 0x60})
	}
	recv.push(3, recv.identity, 0x1effd01e, []byte{1, 0})
	book := bookFor(inst)
	waitGreeEvidenceFrame(t, book, 3)
	before := captureSessionNative(t, site, book)
	if _, exists := before.members["point.data.20.10.0004.byte"]; exists {
		t.Fatal("foreign interface registered an identity member")
	}
	var beforeIdentity map[string]json.RawMessage
	sessionDecode(t, before.read(t, data).Encoded, &beforeIdentity)
	assertGreeEvidenceFields(t, beforeIdentity, "null", `"IDUTotalSta"`, `"bits"`, wantGeneration)

	recv.push(4, recv.identity, 0x1effd010, []byte{4, 0x21, 0x40})
	recv.push(5, recv.identity, 0x1cffd010, []byte{4, 0x40, 0x60})
	waitGreeEvidenceFrame(t, book, 5)
	native := captureSessionNative(t, site, book)
	for _, entry := range []struct {
		member, id, label, receipt, raw string
	}{
		{data, `"0x4021"`, `"Error"`, `"1000000"`, "[1]"},
		{addressed, `"0x6040"`, `"Normal"`, `"2000000"`, "[0]"},
	} {
		var body map[string]json.RawMessage
		sessionDecode(t, native.read(t, entry.member).Encoded, &body)
		assertGreeEvidenceFields(t, body, entry.id, `"IDUTotalSta"`, `"bits"`, wantGeneration)
		assertGreePointFields(t, body, map[string]string{
			"enumeration": entry.label, "received_at": entry.receipt, "raw": entry.raw, "validity": `"invalid"`,
		})
	}
	var bit, container map[string]json.RawMessage
	sessionDecode(t, native.read(t, "point.data.20.1e.0001.bit").Encoded, &bit)
	sessionDecode(t, native.read(t, "point.data.20.1e.0000.container").Encoded, &container)
	assertGreeEvidenceFields(t, bit, `"0x4021"`, `"IDUSta"`, `"bits"`, wantGeneration)
	assertGreeEvidenceFields(t, container, `"0x4021"`, "null", `"bits"`, wantGeneration)
	assertGreePointFields(t, container, map[string]string{"received_at": `"1000000"`, "raw": "[1]"})
}

func TestGreePointReceiptSurvivesPartialUpdateFenceAndRestart(t *testing.T) {
	const member = "point.data.20.10.0000.byte"
	var generation atomic.Uint64
	generation.Store(17)
	inst, recv, reg := startGreeEvidenceReceiver(t, &generation)
	recv.push(1, 0x1effd010, true, 0, 1, 0, 1, 0, 0x40, 0x60)
	waitGreeEvidenceFrame(t, bookFor(inst), 1)
	var observed map[string]json.RawMessage
	readJSON(t, reg, member, &observed)
	assertGreeEvidenceFields(t, observed, `"0x6040"`, `"TempProtVer"`, `"uint16"`, `"17"`)
	assertGreePointFields(t, observed, map[string]string{"received_at": `"1000000"`, "raw": "[1,0]", "value": `"1"`, "validity": `"good"`})

	generation.Store(26)
	recv.push(2, 0x1effd010, true, 0, 2)
	recv.push(3, 0x1cffd020, true, 0, 125)
	waitGreeEvidenceFrame(t, bookFor(inst), 3)
	var kept map[string]json.RawMessage
	readJSON(t, reg, member, &kept)
	if !reflect.DeepEqual(observed, kept) {
		t.Fatalf("partial and unrelated frames changed point from %s to %s", observed, kept)
	}

	inst.FenceWithdrawal()
	readJSON(t, reg, member, &kept)
	assertGreePointFields(t, kept, map[string]string{"validity": `"stale"`})
	kept["validity"] = observed["validity"]
	if !reflect.DeepEqual(observed, kept) {
		t.Fatalf("fence changed observation evidence from %s to %s", observed, kept)
	}
	if report := inst.Stop(context.Background()); !report.Confirmed || report.Err != nil {
		t.Fatalf("stop: %+v", report)
	}
	if _, err := reg.find(member).read(context.Background()); !errors.Is(err, errNamespaceStopped) {
		t.Fatalf("stopped read: %v", err)
	}

	next, nextRecv, nextReg := startGreeEvidenceReceiver(t, &generation)
	nextRecv.push(1, 0x1effd010, true, 0, 2)
	waitGreeEvidenceFrame(t, bookFor(next), 1)
	if nextReg.find(member).read != nil {
		t.Fatal("restart completed a point from the previous receive lifetime")
	}
	nextRecv.push(2, 0x1effd010, true, 0, 2, 0)
	waitGreeEvidenceFrame(t, bookFor(next), 2)
	var received map[string]json.RawMessage
	readJSON(t, nextReg, member, &received)
	assertGreeEvidenceFields(t, received, "null", `"TempProtVer"`, `"uint16"`, `"26"`)
	assertGreePointFields(t, received, map[string]string{"received_at": `"2000000"`, "raw": "[2,0]", "value": `"2"`, "validity": `"good"`})
}

type greeEvidenceSession struct {
	nativeSession
	generation *atomic.Uint64
}

func (s greeEvidenceSession) Prepare(mutate func(*semreg.PublicationBatch)) (semreg.PublicationBatch, error) {
	var batch semreg.PublicationBatch
	mutate(&batch)
	batch.DriverGeneration = semreg.Uint64(strconv.FormatUint(s.generation.Load(), 10))
	return batch, nil
}

func startGreeEvidenceReceiver(t *testing.T, generation *atomic.Uint64) (*instance, *fakeReceiver, *memRegistry) {
	t.Helper()
	inst := greeReady(t, GreeUnits{{Anchor: "equipment", Unit: 32}})
	recv := newFakeReceiver(t, "can0", 1)
	source := &recordingSource{Receiver: recv}
	inst.open = func(string) (receiver.Receiver, error) { return source, nil }
	reg := &memRegistry{}
	session := greeEvidenceSession{nativeSession: nativeSession{reg: reg}, generation: generation}
	if err := inst.Start(context.Background(), session); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if report := inst.Stop(context.Background()); !report.Confirmed || report.Err != nil {
			t.Errorf("stop: %+v", report)
		}
		if sent := len(source.sent()); sent != 0 {
			t.Errorf("read-only observations transmitted %d frames", sent)
		}
	})
	return inst, recv, reg
}

func waitGreeEvidenceFrame(t *testing.T, book *nsBook, sequence uint64) {
	t.Helper()
	want := strconv.FormatUint(sequence, 10)
	waitFor(t, "namespace to record the synthetic frame", func() bool {
		raw, err := book.read("raw.sequence")
		var sequences []string
		return err == nil && json.Unmarshal(raw, &sequences) == nil &&
			len(sequences) > 0 && sequences[len(sequences)-1] == want
	})
}
