package event

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"
)

func TestResumeAndOverflow(t *testing.T) {
	f := newFeed(3)
	f.publish(Notice{})
	slow := f.subscribe(0, "")
	current := f.subscribe(1, f.epoch)
	for i := 2; i <= 6; i++ {
		f.publish(Notice{})
		e, err := current.Next(t.Context())
		if err != nil || e.Seq != uint64(i) || e.Gap {
			t.Fatalf("live stream: %+v %v", e, err)
		}
	}
	for _, tc := range []struct {
		name   string
		cursor *Cursor
		seq    uint64
		gap    bool
	}{
		{"slow reader", slow, 4, true},
		{"expired", f.subscribe(1, f.epoch), 4, true},
		{"in window", f.subscribe(3, f.epoch), 4, false},
		{"legacy", f.subscribe(4, ""), 5, false},
		{"restart", f.subscribe(5, "previous"), 4, true},
		{"future cursor", f.subscribe(100, ""), 4, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			for i := tc.seq; i <= 6; i++ {
				e, err := tc.cursor.Next(ctx)
				if err != nil || e.Epoch != f.epoch || e.Seq != i || e.Gap != (i == tc.seq && tc.gap) {
					t.Fatalf("seq %d: %+v %v", i, e, err)
				}
			}
		})
	}
}

func TestCursorPollCancellation(t *testing.T) {
	f := newFeed(3)
	c := f.subscribe(23, "old")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.Next(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	f.publish(Notice{})
	e, err := c.Next(t.Context())
	if err != nil || e.Seq != 1 || !e.Gap {
		t.Fatalf("restart on empty feed: %+v %v", e, err)
	}
	done := make(chan error, 1)
	go func() { _, err := c.Next(t.Context()); done <- err }()
	c.Close()
	c.Close()
	select {
	case err := <-done:
		if !errors.Is(err, io.EOF) {
			t.Fatalf("closed cursor: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("reader blocked after close")
	}
}
