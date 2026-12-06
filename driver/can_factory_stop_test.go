package driver

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus"
	"github.com/Project-Helianthus/helianthus-canbus/periodic"
	"github.com/Project-Helianthus/helianthus-canbus/receiver"

	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/link"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/rows/pcs"
	semdriver "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

type closeUnblocksReceiver struct {
	*fakeReceiver
	stopCtx  context.Context
	entered  chan struct{}
	closed   chan struct{}
	barrier  <-chan struct{}
	once     sync.Once
	closeErr error
}

func (r *closeUnblocksReceiver) Submit(canbus.Frame) (periodic.Submission, error) {
	close(r.entered)
	<-r.closed
	if r.barrier != nil {
		<-r.barrier
	}
	return periodic.Submission{Accepted: true, Monotonic: time.Millisecond}, nil
}

func (r *closeUnblocksReceiver) Close() error {
	err := r.fakeReceiver.Close()
	r.once.Do(func() {
		if r.stopCtx != nil {
			r.closeErr = r.stopCtx.Err()
		}
		close(r.closed)
	})
	return err
}

func TestStopDeadlineClosesReceiverBeforeWaitingForSubmit(t *testing.T) {
	sel := standardPCS()
	for _, tc := range []struct {
		options Options
		method  string
		body    string
	}{
		{Options{Profile: ProfilePCS, CacheAge: time.Second, PCS: &sel}, pcs.Commands()[0].ID,
			`{"year":26,"month":11,"day":26,"hour":13,"minute":45,"second":30}`},
		{Options{Profile: ProfileLINK, CacheAge: time.Second, Sources: twoSources()}, link.Commands()[0].ID,
			`{"destination":245,"source":1,"year":2026,"month":11,"day":26,"hour":13,"minute":45,"second":30,"extra":7}`},
		{Options{Profile: ProfileGree, CacheAge: 30 * time.Second}, "time",
			`{"year":24,"month":12,"day":31,"hour":23,"minute":59,"second":58,"weekday":7}`},
	} {
		t.Run(string(tc.options.Profile), func(t *testing.T) {
			recv := &closeUnblocksReceiver{
				fakeReceiver: newFakeReceiver(t, "can0", 1),
				entered:      make(chan struct{}),
				closed:       make(chan struct{}),
			}
			release := sync.OnceFunc(func() {})
			if tc.options.Profile == ProfileGree {
				barrier := make(chan struct{})
				recv.barrier = barrier
				release = sync.OnceFunc(func() { close(barrier) })
			}
			factory := NewFactory()
			factory.open = func(string) (receiver.Receiver, error) { return recv, nil }
			body, err := marshalProject(tc.options)
			if err != nil {
				t.Fatal(err)
			}
			plans, err := factory.Plan(config("stop-close", `{"interface":"can0"}`, string(body)))
			if err != nil || len(plans) != 1 {
				t.Fatalf("plan: %v %v", plans, err)
			}
			built, err := factory.Construct(context.Background(), plans[0])
			if err != nil {
				t.Fatal(err)
			}
			inst := built.(*instance)
			reg := &memRegistry{}
			if err := inst.Start(context.Background(), nativeSession{reg: reg}); err != nil {
				t.Fatal(err)
			}
			called := make(chan error, 1)
			go func() {
				_, err := reg.call(tc.method, []byte(tc.body))
				called <- err
			}()
			t.Cleanup(func() {
				release()
				recv.once.Do(func() { close(recv.closed) })
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				inst.Stop(ctx)
			})
			select {
			case <-recv.entered:
			case err := <-called:
				t.Fatalf("command returned before Submit: %v", err)
			case <-time.After(time.Second):
				t.Fatal("Submit did not start")
			}
			loopDone := inst.done
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
			defer cancel()
			recv.stopCtx = ctx
			first := inst.Stop(ctx)
			if first.Confirmed || !errors.Is(first.Err, context.DeadlineExceeded) {
				t.Errorf("first Stop = %+v, want unconfirmed deadline", first)
			}
			inst.mu.Lock()
			shutdownDone := inst.stopWait
			inst.mu.Unlock()
			select {
			case <-recv.closed:
				if !errors.Is(recv.closeErr, context.DeadlineExceeded) {
					t.Errorf("receiver closed before the deadline: %v", recv.closeErr)
				}
			case <-time.After(time.Second):
				t.Fatal("shutdown did not close the receiver while Submit waited for Close")
			}
			if recv.barrier != nil {
				wait, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
				defer cancel()
				if rep := inst.Stop(wait); rep.Confirmed || !errors.Is(rep.Err, context.DeadlineExceeded) {
					t.Errorf("Stop with Submit still held after Close = %+v", rep)
				}
			}
			release()
			select {
			case err := <-called:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				t.Fatal("Submit did not return after Close and barrier release")
			}
			wait, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if shutdownDone != nil {
				select {
				case <-shutdownDone:
				case <-wait.Done():
					t.Fatal("shutdown did not settle on its own")
				}
			}
			if rep := inst.Stop(wait); !rep.Confirmed || rep.Err != nil || recv.closes() != 1 {
				t.Fatalf("settled Stop = %+v, closes = %d", rep, recv.closes())
			}
			select {
			case <-loopDone:
			default:
				t.Fatal("Stop confirmed before the receive loop exited")
			}
		})
	}
}

func TestStopWithoutDeadlineClosesReceiverBeforeWaitingForSubmit(t *testing.T) {
	barrier := make(chan struct{})
	release := sync.OnceFunc(func() { close(barrier) })
	recv := &closeUnblocksReceiver{
		fakeReceiver: newFakeReceiver(t, "can0", 1),
		entered:      make(chan struct{}),
		closed:       make(chan struct{}),
		barrier:      barrier,
	}
	factory := NewFactory()
	factory.open = func(string) (receiver.Receiver, error) { return recv, nil }
	inst := startedInstance(t, factory, config("stop-close", `{"interface":"can0"}`, `{"profile":"gree-vrf-can","cache_age":30000000000}`))
	t.Cleanup(func() {
		release()
		recv.once.Do(func() { close(recv.closed) })
	})
	path, loopDone := inst.send, inst.done
	called := make(chan error, 1)
	go func() {
		_, err, _ := path.invokeNamed(context.Background(), "time",
			[]byte(`{"year":24,"month":12,"day":31,"hour":23,"minute":59,"second":58,"weekday":7}`))
		called <- err
	}()
	select {
	case <-recv.entered:
	case err := <-called:
		t.Fatalf("command returned before Submit: %v", err)
	case <-time.After(time.Second):
		t.Fatal("Submit did not start")
	}
	stopped := make(chan semdriver.CloseReport, 1)
	go func() { stopped <- inst.Stop(context.Background()) }()
	select {
	case <-recv.closed:
	case <-time.After(time.Second):
		t.Fatal("Stop without a deadline did not close the receiver while Submit waited for Close")
	}
	wait, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if rep := inst.Stop(wait); rep.Confirmed || !errors.Is(rep.Err, context.DeadlineExceeded) {
		t.Errorf("Stop with Submit still held after Close = %+v", rep)
	}
	release()
	select {
	case err := <-called:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Submit did not return after Close and barrier release")
	}
	select {
	case rep := <-stopped:
		if !rep.Confirmed || rep.Err != nil || recv.closes() != 1 {
			t.Fatalf("settled Stop = %+v, closes = %d", rep, recv.closes())
		}
	case <-time.After(time.Second):
		t.Fatal("Stop did not settle after Submit returned")
	}
	select {
	case <-loopDone:
	default:
		t.Fatal("Stop confirmed before the receive loop exited")
	}
}
