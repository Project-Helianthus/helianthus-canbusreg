package driver

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus/receiver"
	semhost "github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
)

func TestInstanceResumesWhenInterfaceReturns(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	first := newFakeReceiver(t, "can0", 1)
	returned := newFakeReceiver(t, "can0", 3)
	healthy := newFakeReceiver(t, "can1", 2)
	var opens atomic.Int32
	var interfaceReturned atomic.Bool
	factory, err := NewFactoryWithSource(func(name string) (receiver.Receiver, error) {
		switch name {
		case "can0":
			if opens.Add(1) == 1 {
				return first, nil
			}
			if interfaceReturned.Load() {
				return returned, nil
			}
			return nil, errors.New("interface not found")
		case "can1":
			return healthy, nil
		default:
			return nil, errors.New("unexpected interface")
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	clock := &startRetryClock{steadyClock: steadyClock{at: time.Unix(0, 0).UTC()}}
	factory.receiveOrigin = clock.Now().Add(-time.Millisecond)
	site, tracked := startReceiveFailureHost(t, ctx, clock, factory,
		hostInstance("affected", "can0", profileMeasurement), hostInstance("peer", "can1", profileCommon))
	if err := site.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	affected := life.Ref{Driver: Kind, Instance: "affected"}
	peer := life.Ref{Driver: Kind, Instance: "peer"}
	before := snapshotReceiverStatus(t, site, affected)
	peerBefore, peerChanged, err := site.Watch(peer)
	if err != nil {
		t.Fatal(err)
	}
	if before.ObservedState != life.ObservedRunning || peerBefore.ObservedState != life.ObservedRunning {
		t.Fatalf("before loss: affected = %+v, peer = %+v", before, peerBefore)
	}
	assertPeerRunning := func() {
		t.Helper()
		select {
		case <-peerChanged:
			t.Fatal("peer lifecycle changed during recovery")
		default:
		}
		status := snapshotReceiverStatus(t, site, peer)
		if status.ObservedState != peerBefore.ObservedState || status.Epoch != peerBefore.Epoch ||
			status.Generation != peerBefore.Generation || healthy.closes() != 0 {
			t.Fatalf("peer = %+v, before = %+v, closes = %d", status, peerBefore, healthy.closes())
		}
	}
	initialInstance := tracked.take("affected")
	initialSignal := initialInstance.TerminalFailure()

	first.failures <- errors.New("synthetic receive failure")
	status := awaitReceiveFailure(t, site, affected)
	if status.ObservedState != life.ObservedBackoff || status.Reason != life.ReasonRetryScheduled ||
		status.NextAttempt != 1 || !status.NextAttemptUTC.After(clock.Now()) {
		t.Fatalf("after receive failure: state=%s reason=%s attempt=%d due=%v, want BACKOFF/RETRY_SCHEDULED with a future attempt", status.ObservedState, status.Reason, status.NextAttempt, !status.NextAttemptUTC.IsZero())
	}
	if status.Epoch != before.Epoch || status.Generation != before.Generation || status.DesiredState != life.DesiredRunning {
		t.Fatalf("first backoff = %+v, admitted = %+v", status, before)
	}
	if _, _, _, fenced := initialInstance.namespaceState(); !fenced {
		t.Fatal("host did not fence the failed generation")
	}
	if txn, err := initialInstance.session.Publisher().Begin(ctx); err == nil {
		_ = txn.Abort(ctx)
		t.Fatal("failed generation can still begin publication")
	}
	assertPeerRunning()

	for attempt := 2; attempt <= 3; attempt++ {
		clock.offset.Add(int64(time.Millisecond))
		previousDue := status.NextAttemptUTC
		status = awaitStartRetryState(t, ctx, site, affected, life.ObservedBackoff, attempt)
		if status.Reason != life.ReasonRetryScheduled || !status.NextAttemptUTC.After(previousDue) || opens.Load() != int32(attempt) {
			t.Fatalf("while absent: backoff=%+v, previous due=%v, opens=%d", status, previousDue, opens.Load())
		}
		assertPeerRunning()
	}

	interfaceReturned.Store(true)
	clock.offset.Add(int64(time.Millisecond))
	status = awaitStartRetryState(t, ctx, site, affected, life.ObservedRunning, 0)
	if status.DesiredRevision != before.DesiredRevision || !status.NextAttemptUTC.IsZero() || opens.Load() != 4 {
		t.Fatalf("after reopen: running=%+v, admitted=%+v, opens=%d", status, before, opens.Load())
	}
	// The host keeps the lifecycle correlation across native retries. Each
	// native generation is constructed with its own terminal failure signal.
	replacement := tracked.take("affected")
	if replacement == nil || replacement == initialInstance {
		t.Fatal("reopen did not start a fresh CAN generation")
	}
	if signal := replacement.TerminalFailure(); signal == nil || signal == initialSignal {
		t.Fatal("reopened instance has no fresh failure signal")
	}
	assertPeerRunning()
	frame := measurementFrame()
	returned.push(1, frame.ID, frame.Extended, frame.Data...)
	var facts string
	waitFor(t, "a fact from the reopened receiver", func() bool {
		facts = publishedLines(t, site)
		return strings.Contains(facts, "can/affected/battery storage.state.soc ")
	})
	requirePublished(t, facts, "can/affected/battery", "storage.state.soc", "unit.ratio", "1/2")
	if first.closes() != 1 {
		t.Fatalf("first receiver closed %d times, want 1", first.closes())
	}
	assertPeerRunning()
}

func startReceiveFailureHost(t *testing.T, ctx context.Context, clock life.Clock, factory *Factory, instances ...semhost.InstanceConfig) (*semhost.Site, *hostFactory) {
	t.Helper()
	tracked := &hostFactory{Factory: factory, built: map[string]*instance{}}
	calendar := "UTC"
	site, err := semhost.Open(ctx, semhost.Config{
		InstallationKey: "installation.synthetic", BridgeID: "bridge.synthetic", StateDir: t.TempDir(),
		Clock: clock, Calendar: &calendar, Instances: instances,
	}, tracked)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := site.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	if err := site.Start(ctx); err != nil {
		t.Fatal(err)
	}
	return site, tracked
}

func awaitReceiveFailure(t *testing.T, site *semhost.Site, ref life.Ref) life.Status {
	t.Helper()
	var status life.Status
	waitFor(t, "host to report the receive failure", func() bool {
		status = snapshotReceiverStatus(t, site, ref)
		return status.ObservedState == life.ObservedBackoff || status.ObservedState == life.ObservedFailed
	})
	return status
}
