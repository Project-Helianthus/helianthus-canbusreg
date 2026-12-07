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

func TestHostRetriesWhenTheFirstReceiveFails(t *testing.T) {
	failed := newFakeReceiver(t, "can0", 1)
	failed.failures <- errors.New("synthetic receive failure")
	factory, err := NewFactoryWithSource(func(name string) (receiver.Receiver, error) {
		if name != "can0" {
			return nil, fmt.Errorf("unexpected receiver %q", name)
		}
		return failed, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	site, tracked := startReceiveFailureHost(t, ctx, steadyClock{at: time.Unix(0, 0).UTC()}, factory,
		hostInstance("affected", "can0", profileCommon))
	affected := life.Ref{Driver: Kind, Instance: "affected"}
	status := awaitReceiveFailure(t, site, affected)
	if status.ObservedState != life.ObservedBackoff || status.Reason != life.ReasonRetryScheduled ||
		status.DesiredState != life.DesiredRunning || status.NextAttempt != 1 ||
		status.Epoch == "" || status.Generation == 0 || status.NextAttemptUTC.IsZero() || status.SafetyQuarantined {
		t.Fatalf("after first receive: %+v", status)
	}
	if _, _, _, fenced := tracked.take("affected").namespaceState(); !fenced {
		t.Fatal("host did not fence the failed generation")
	}
	if _, err := site.SetDesired(ctx, affected, life.MethodStop, status.DesiredRevision); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the instance to stop during backoff", func() bool {
		return snapshotReceiverStatus(t, site, affected).ObservedState == life.ObservedStopped
	})
	if failed.closes() != 1 {
		t.Fatalf("explicit stop closed the failed receiver %d times", failed.closes())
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
