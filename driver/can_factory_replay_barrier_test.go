package driver

import (
	"context"
	"testing"

	"github.com/Project-Helianthus/helianthus-canbus/receiver"
	"github.com/Project-Helianthus/helianthus-canbusreg/driver/replay"
)

type replayBarrier struct {
	*replay.Source
	records []receiver.Record
	count   int
	done    chan struct{}
}

func (s *replayBarrier) Receive(ctx context.Context) (receiver.Record, error) {
	// The driver completes the preceding frame's publication before entering
	// Receive again, including when a frame binds nothing.
	if len(s.records) == s.count {
		close(s.done)
		s.count = -1
	}
	record, err := s.Source.Receive(ctx)
	if err == nil {
		s.records = append(s.records, record)
	}
	return record, err
}

func waitReplay(t *testing.T, source *replayBarrier, inst *instance) {
	t.Helper()
	ctx := context.Background()
	if deadline, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}
	select {
	case <-source.done:
	case <-inst.TerminalFailure():
		t.Fatal("driver stopped before completing the replay")
	case <-ctx.Done():
		t.Fatal("driver did not complete the replay before the test deadline")
	}
}
