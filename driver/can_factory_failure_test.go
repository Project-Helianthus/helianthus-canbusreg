package driver

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus/receiver"
	semhost "github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestReceiveFailureSignalSurvivesLoopExit(t *testing.T) {
	terminal := errors.New("synthetic receive failure")
	for _, tc := range []struct {
		name   string
		err    error
		fence  bool
		failed bool
	}{
		{name: "immediate error", err: terminal, failed: true},
		{name: "wrapped cancellation", err: fmt.Errorf("receive: %w", context.Canceled)},
		{name: "withdrawal", err: terminal, fence: true},
		{name: "stop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newFakeReceiver(t, "can0", 1)
			if tc.failed {
				r.failures <- tc.err
			}
			inst := startedInstance(t, factoryWith(r, nil), config("receiver", `{"interface":"can0"}`, profileCommon))
			done := inst.done
			if tc.fence {
				inst.FenceWithdrawal()
			}
			switch {
			case tc.err == nil:
				if report := inst.Stop(context.Background()); !report.Confirmed || report.Err != nil || r.closes() != 1 {
					t.Fatalf("normal stop = %+v, closes = %d", report, r.closes())
				}
			case !tc.failed:
				r.failures <- tc.err
			}
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("receive loop did not exit")
			}
			source, ok := any(inst).(semdriver.TerminalFailureSource)
			if !ok {
				t.Fatal("CAN instance does not implement TerminalFailureSource")
			}
			signal := source.TerminalFailure()
			if signal == nil || source.TerminalFailure() != signal {
				t.Fatal("instance did not return a stable failure signal")
			}
			select {
			case <-signal:
				if !tc.failed {
					t.Fatal("normal termination signaled provider failure")
				}
			default:
				if tc.failed {
					t.Fatal("terminal error was lost before the observer attached")
				}
			}
		})
	}
}

func TestHostWithdrawsOnlyTheFailedReceiveGeneration(t *testing.T) {
	for _, when := range []string{"first receive", "after admission"} {
		t.Run(when, func(t *testing.T) {
			failed := newFakeReceiver(t, "can0", 1)
			healthy := newFakeReceiver(t, "can1", 2)
			terminal := errors.New("synthetic receive failure")
			if when == "first receive" {
				failed.failures <- terminal
			}
			factory, err := NewFactoryWithSource(func(name string) (receiver.Receiver, error) {
				switch name {
				case "can0":
					return failed, nil
				case "can1":
					return healthy, nil
				default:
					return nil, fmt.Errorf("unexpected receiver %q", name)
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			calendar := "UTC"
			tracked := &hostFactory{Factory: factory, built: map[string]*instance{}}
			site, err := semhost.Open(ctx, semhost.Config{
				InstallationKey: "installation.synthetic", BridgeID: "bridge.synthetic", StateDir: t.TempDir(),
				Clock: steadyClock{at: time.Unix(0, 0).UTC()}, Calendar: &calendar,
				Instances: []semhost.InstanceConfig{hostInstance("affected", "can0", profileCommon), hostInstance("peer", "can1", profileCommon)},
			}, tracked)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = site.Close(context.Background()) })
			if err := site.Start(ctx); err != nil {
				t.Fatal(err)
			}
			if err := site.WaitInitial(ctx); err != nil {
				t.Fatal(err)
			}
			affected := life.Ref{Driver: Kind, Instance: "affected"}
			peer := life.Ref{Driver: Kind, Instance: "peer"}
			peerBefore := snapshotReceiverStatus(t, site, peer)
			if peerBefore.ObservedState != life.ObservedRunning {
				t.Fatalf("peer before failure = %+v", peerBefore)
			}
			before := snapshotReceiverStatus(t, site, affected)
			if when == "after admission" {
				if before.ObservedState != life.ObservedRunning {
					t.Fatalf("affected instance before failure = %+v", before)
				}
				failed.failures <- terminal
			}
			var status life.Status
			waitFor(t, "failed generation to be reported", func() bool {
				status = snapshotReceiverStatus(t, site, affected)
				return status.ObservedState == life.ObservedFailed
			})
			if status.Reason != life.ReasonProviderUnavailable || status.DesiredState != life.DesiredRunning ||
				status.Epoch == "" || status.Generation == 0 || status.NextAttempt != 0 || !status.NextAttemptUTC.IsZero() ||
				status.SafetyQuarantined {
				t.Fatalf("affected instance = %+v", status)
			}
			if when == "after admission" && (status.Epoch != before.Epoch || status.Generation != before.Generation) {
				t.Fatalf("failed correlation = %+v, admitted = %+v", status, before)
			}
			if _, _, _, fenced := tracked.take("affected").namespaceState(); !fenced {
				t.Fatal("host did not fence the failed generation")
			}
			peerAfter := snapshotReceiverStatus(t, site, peer)
			if peerAfter.ObservedState != life.ObservedRunning || peerAfter.Epoch != peerBefore.Epoch ||
				peerAfter.Generation != peerBefore.Generation || healthy.closes() != 0 {
				t.Fatalf("peer after failure = %+v, before = %+v, closes = %d", peerAfter, peerBefore, healthy.closes())
			}
			if _, err := site.SetDesired(ctx, affected, life.MethodStop, status.DesiredRevision); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "failed generation to stop", func() bool {
				return snapshotReceiverStatus(t, site, affected).ObservedState == life.ObservedStopped
			})
			if failed.closes() != 1 {
				t.Fatalf("explicit stop closed the failed receiver %d times", failed.closes())
			}
		})
	}
}

func snapshotReceiverStatus(t *testing.T, site *semhost.Site, ref life.Ref) life.Status {
	t.Helper()
	status, err := site.Snapshot(ref)
	if err != nil {
		t.Fatal(err)
	}
	return status
}
