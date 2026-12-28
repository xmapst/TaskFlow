// Package event retains a bounded, process-local history of worker events.
package event

import (
	"context"
	"io"
	"sync"
	"uuid"
)

// Record identifies an event across reconnects. Gap is set only on delivery,
// since two consumers can have different positions in the same history.
type Record struct {
	Seq   uint64
	Epoch string
	Gap   bool
	Value Notice
}

type feed struct {
	mu      sync.Mutex
	epoch   string
	latest  uint64
	records []Record
	changed chan struct{}
}

func newFeed(size int) *feed {
	return &feed{epoch: uuid.NewV7().String(), records: make([]Record, size)}
}

// Publishing never waits for a reader. All cursors share the ring and a single
// wake-up signal, including subscribers that have stopped polling.
func (f *feed) publish(value Notice) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.latest++
	f.records[(f.latest-1)%uint64(len(f.records))] = Record{Seq: f.latest, Epoch: f.epoch, Value: value}
	if f.changed != nil {
		close(f.changed)
		f.changed = nil
	}
}

type Cursor struct {
	feed   *feed
	after  uint64
	reset  bool
	closed chan struct{}
	once   sync.Once
}

func (f *feed) subscribe(since uint64, epoch string) *Cursor {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := &Cursor{feed: f, after: since, closed: make(chan struct{})}
	switch {
	case since == 0:
		c.after = f.latest
	case since > f.latest || (epoch != "" && epoch != f.epoch):
		c.after = 0
		c.reset = true
	}
	return c
}

// Next advances the cursor only on delivery. A canceled long poll can be retried.
func (c *Cursor) Next(ctx context.Context) (Record, error) {
	f := c.feed
	for {
		select {
		case <-c.closed:
			return Record{}, io.EOF
		case <-ctx.Done():
			return Record{}, ctx.Err()
		default:
		}
		f.mu.Lock()
		if c.after < f.latest {
			size := uint64(len(f.records))
			next := c.after + 1
			if f.latest-c.after > size {
				next = f.latest - size + 1
			}
			record := f.records[(next-1)%size]
			record.Gap = c.reset || next != c.after+1
			c.after, c.reset = next, false
			f.mu.Unlock()
			return record, nil
		}
		if f.changed == nil {
			f.changed = make(chan struct{})
		}
		changed := f.changed
		f.mu.Unlock()
		select {
		case <-changed:
		case <-c.closed:
			return Record{}, io.EOF
		case <-ctx.Done():
			return Record{}, ctx.Err()
		}
	}
}

func (c *Cursor) Close() {
	c.once.Do(func() { close(c.closed) })
}
