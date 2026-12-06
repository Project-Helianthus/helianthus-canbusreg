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

func TestInstanceStartsWhenInterfaceAppearsLater(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	const key, iface = "late-can", "can0"
	clock := &startRetryClock{steadyClock: steadyClock{at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}}
	calendar := "UTC"
	cfg := semhost.Config{
		InstallationKey: "installation.synthetic", BridgeID: "bridge.synthetic",
		StateDir: t.TempDir(), Clock: clock, Calendar: &calendar,
		Instances: []semhost.InstanceConfig{hostInstance(key, "can/0", profileMeasurement)},
	}
	recv := newFakeReceiver(t, iface, 1)
	var opens atomic.Int32
	factory, err := NewFactoryWithSource(func(name string) (receiver.Receiver, error) {
		attempt := opens.Add(1)
		if name != iface {
			return nil, errors.New("unexpected interface")
		}
		if attempt <= 2 {
			return nil, errors.New("interface not found")
		}
		return recv, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	factory.receiveOrigin = clock.Now().Add(-time.Millisecond)

	invalid, err := semhost.Open(ctx, cfg, factory)
	if invalid != nil {
		_ = invalid.Close(ctx)
	}
	if invalid != nil || err == nil || !strings.Contains(err.Error(), "invalid CAN interface") || opens.Load() != 0 {
		t.Fatalf("invalid interface should be refused before startup: host opened=%t, source opens=%d, error=%v", invalid != nil, opens.Load(), err)
	}

	cfg.Instances[0] = hostInstance(key, iface, profileMeasurement)
	site, err := semhost.Open(ctx, cfg, factory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := site.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	if err := site.Start(ctx); err != nil {
		t.Fatal(err)
	}
	ref := life.Ref{Driver: Kind, Instance: key}
	for attempt := 1; attempt <= 2; attempt++ {
		status := awaitStartRetryState(t, ctx, site, ref, life.ObservedBackoff, attempt)
		if status.Reason != life.ReasonRetryScheduled || !status.NextAttemptUTC.After(clock.Now()) || opens.Load() != int32(attempt) {
			t.Fatalf("after open %d: reason=%s, next attempt at %v, source opens=%d", attempt, status.Reason, status.NextAttemptUTC, opens.Load())
		}
		clock.offset.Add(int64(time.Millisecond))
	}
	awaitStartRetryState(t, ctx, site, ref, life.ObservedRunning, 0)
	if got := opens.Load(); got != 3 {
		t.Fatalf("running after %d opens, want 3", got)
	}
	frame := measurementFrame()
	recv.push(1, frame.ID, frame.Extended, frame.Data...)
	var facts string
	waitFor(t, "a fact from the recovered CAN instance", func() bool {
		facts = publishedLines(t, site)
		return strings.Contains(facts, "can/late-can/battery storage.state.soc ")
	})
	requirePublished(t, facts, "can/late-can/battery", "storage.state.soc", "unit.ratio", "1/2")
}

type startRetryClock struct {
	steadyClock
	offset atomic.Int64
}

func (c *startRetryClock) Now() time.Time {
	return c.steadyClock.Now().Add(time.Duration(c.offset.Load()))
}

func awaitStartRetryState(t *testing.T, ctx context.Context, site *semhost.Site, ref life.Ref, state life.ObservedState, attempt int) life.Status {
	t.Helper()
	for {
		status, changed, err := site.Watch(ref)
		if err != nil {
			t.Fatal(err)
		}
		if status.ObservedState == state && status.NextAttempt == attempt {
			return status
		}
		if status.ObservedState == life.ObservedFailed || status.ObservedState == life.ObservedRunning || (attempt != 0 && status.NextAttempt > attempt) {
			t.Fatalf("want %s with retry %d, got %s (%s) with retry %d", state, attempt, status.ObservedState, status.Reason, status.NextAttempt)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("waiting for %s with retry %d: %v", state, attempt, ctx.Err())
		case <-changed:
		}
	}
}
