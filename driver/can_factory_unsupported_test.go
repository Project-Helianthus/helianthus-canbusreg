package driver

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus"
	"github.com/Project-Helianthus/helianthus-canbus/receiver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestInstanceRejectsUnsupportedReceiverPlatform(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	const key, iface = "unsupported-can", "can0"
	clock := &startRetryClock{steadyClock: steadyClock{at: time.Unix(0, 0).UTC()}}
	nativeErr := fmt.Errorf("synthetic receiver refusal: %w", canbus.ErrUnsupportedPlatform)
	var opens atomic.Int32
	factory, err := NewFactoryWithSource(func(name string) (receiver.Receiver, error) {
		opens.Add(1)
		if name != iface {
			return nil, fmt.Errorf("unexpected interface %q", name)
		}
		return nil, nativeErr
	})
	if err != nil {
		t.Fatal(err)
	}
	options := greeUnitsJSON(t, GreeUnits{{Anchor: "equip-one", Unit: 32}})
	site, _ := startReceiveFailureHost(t, ctx, clock, factory, hostInstance(key, iface, options))
	if err := site.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	status, changed, err := site.Watch(life.Ref{Driver: Kind, Instance: key})
	if err != nil {
		t.Fatal(err)
	}
	if status.ObservedState != life.ObservedFailed || status.Reason != life.ReasonConfigInvalid ||
		status.NextAttempt != 0 || !status.NextAttemptUTC.IsZero() {
		t.Fatalf("got %s/%s with next attempt %d (scheduled=%t), want FAILED/CONFIG_INVALID without a retry",
			status.ObservedState, status.Reason, status.NextAttempt, !status.NextAttemptUTC.IsZero())
	}
	if status.LastFailureClass != "" || status.LastFailureCause != "" {
		t.Fatalf("unexpected public failure detail: %q, %q", status.LastFailureClass, status.LastFailureCause)
	}
	clock.offset.Add(int64(time.Minute))
	// The host waits on a real timer, so observe it past the first retry interval.
	select {
	case <-changed:
		t.Fatal("lifecycle changed after the unsupported start settled")
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-time.After(2 * time.Second):
	}
	if got := opens.Load(); got != 1 {
		t.Fatalf("receiver opened %d times, want one", got)
	}
	if got := publishedLines(t, site); got != "" {
		t.Fatalf("unsupported start published facts: %s", got)
	}
}

func TestStartPreservesUnsupportedReceiverCause(t *testing.T) {
	cause := fmt.Errorf("synthetic receiver refusal: %w", canbus.ErrUnsupportedPlatform)
	err := startFailing(t, factoryWith(nil, cause))
	if !errors.Is(err, cause) || !errors.Is(err, canbus.ErrUnsupportedPlatform) {
		t.Fatalf("start error lost its receiver cause: %v", err)
	}
	var rejected semdriver.RejectedConfiguration
	if !errors.As(err, &rejected) || !rejected.ConfigRejected() {
		t.Fatalf("start error did not reject configuration: %v", err)
	}
	var retryable interface{ Retryable() bool }
	if errors.As(err, &retryable) && retryable.Retryable() {
		t.Fatalf("start error is retryable: %v", err)
	}
}
