package driver

import (
	"context"
	"errors"
	"time"

	"github.com/Project-Helianthus/helianthus-canbus"
	"github.com/Project-Helianthus/helianthus-canbus/receiver"
)

// RecordedReceive reads one native-endian SocketCAN record and transfers the
// raw bytes to the driver. The sequence belongs to this open and monotonic is
// the receipt offset from the factory's origin. Receive must honor ctx.
type RecordedReceive = func(ctx context.Context) (raw []byte, sequence uint64, monotonic time.Duration, err error)

// NewFactoryWithRecordedSource adapts an explicitly supplied recording to the
// registered driver. Each successful open supplies the configured interface's
// index and a fresh pair of receive and close callbacks for that generation.
// The driver owns the open input and calls close once, possibly while receive
// is returning from cancellation. The origin is the wall time at offset zero
// for receipt timestamps and retained observation age.
// The factory has no live receiver or writer.
func NewFactoryWithRecordedSource(
	origin time.Time,
	open func(name string) (index int, receive RecordedReceive, closeInput func() error, err error),
) (*Factory, error) {
	if open == nil {
		return nil, errors.New("recorded input opener is required")
	}
	if origin.IsZero() {
		return nil, errors.New("recorded receive clock origin is required")
	}
	factory, err := NewFactoryWithSource(func(name string) (receiver.Receiver, error) {
		index, receive, closeInput, err := open(name)
		if err != nil {
			return nil, err
		}
		identity, err := canbus.NewInterfaceIdentity(name, index)
		if err == nil && (receive == nil || closeInput == nil) {
			err = errors.New("recorded input requires receive and close callbacks")
		}
		if err != nil {
			if closeInput != nil {
				err = errors.Join(err, closeInput())
			}
			return nil, err
		}
		return &recordedReceiver{identity: identity, receive: receive, close: closeInput}, nil
	})
	if err != nil {
		return nil, err
	}
	factory.receiveOrigin = origin
	factory.clock.Now = func() time.Duration { return time.Since(origin) }
	return factory, nil
}

type recordedReceiver struct {
	identity canbus.InterfaceIdentity
	receive  RecordedReceive
	close    func() error
}

func (r *recordedReceiver) Identity() canbus.InterfaceIdentity { return r.identity }

func (r *recordedReceiver) Receive(ctx context.Context) (receiver.Record, error) {
	if err := ctx.Err(); err != nil {
		return receiver.Record{}, err
	}
	raw, sequence, monotonic, err := r.receive(ctx)
	if canceled := ctx.Err(); canceled != nil {
		return receiver.Record{}, canceled
	}
	if err != nil {
		return receiver.Record{}, err
	}
	return receiver.Record{
		Interface: r.identity, Raw: raw, Sequence: sequence, Monotonic: monotonic,
	}, nil
}

func (r *recordedReceiver) Close() error { return r.close() }
