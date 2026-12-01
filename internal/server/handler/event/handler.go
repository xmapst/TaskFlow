package event

import (
	"context"
	"io"

	"github.com/xmapst/taskflow/api"
	"github.com/xmapst/taskflow/api/iproto"
	"github.com/xmapst/taskflow/api/wsrpc"
	"github.com/xmapst/taskflow/internal/event"
)

// Handler implements the worker event feed that the shared WebSocket exposes.
type Handler struct{}

func (h *Handler) RegisterRPC(router *wsrpc.Router) error {
	return router.Stream(api.RPCTopicEvent, func(ctx *wsrpc.Context) (wsrpc.Stream, error) {
		var request struct {
			Since uint64 `json:"since"`
		}
		if err := ctx.Bind(&request); err != nil {
			return nil, err
		}
		return h.subscribe(request.Since)
	})
}

func (h *Handler) subscribe(since uint64) (*session, error) {
	replay, err := event.SubscribeSince(since)
	if err != nil {
		return nil, err
	}
	return &session{backlog: replay.Backlog, stream: replay.Stream, id: replay.ID}, nil
}

// Event is one entry of the feed.
type Event struct {
	// Seq is the position in the stream; a jump means events were dropped or
	// aged out of the replay window.
	Seq uint64 `json:"seq"`
	// Kind says what happened, e.g. "execute", "succeeded", "failed".
	Kind iproto.EventKind `json:"kind"`
	// Task is the task the event is about.
	Task string `json:"task"`
	// Step is the step the event is about; empty for task-level events.
	Step string `json:"step,omitempty"`
	// Reason explains why: an error or result message. Empty when the kind
	// speaks for itself.
	Reason string `json:"reason,omitempty"`
	// At is the emission time in Unix nanoseconds.
	At int64 `json:"at"`
}

func frame(e event.Sequenced[event.Notice]) Event {
	return Event{
		Seq:    e.Seq,
		Kind:   e.Value.Kind,
		Task:   e.Value.Subject.Task,
		Step:   e.Value.Subject.Step,
		Reason: e.Value.Reason,
		At:     e.Value.At,
	}
}

type session struct {
	// backlog holds the retained events that predate the subscription; it is
	// drained into frames before the live stream is read.
	backlog []event.Sequenced[event.Notice]
	stream  event.Stream[event.Sequenced[event.Notice]]
	id      int64
}

func (s *session) Next(ctx context.Context) (any, error) {
	if len(s.backlog) > 0 {
		e := s.backlog[0]
		s.backlog = s.backlog[1:]
		return frame(e), nil
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case e, ok := <-s.stream:
		if !ok {
			return nil, io.EOF
		}
		return frame(e), nil
	}
}

func (s *session) Close() {
	event.Unsubscribe(s.id)
}
