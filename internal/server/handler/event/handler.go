package event

import (
	"context"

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
			Epoch string `json:"epoch"`
		}
		if err := ctx.Bind(&request); err != nil {
			return nil, err
		}
		return &session{cursor: event.SubscribeSince(request.Since, request.Epoch)}, nil
	})
}

// Event is one entry of the feed.
type Event struct {
	// Seq is the position in the stream; a jump means events were dropped or
	// aged out of the replay window.
	Seq   uint64 `json:"seq"`
	Epoch string `json:"epoch"`
	Gap   bool   `json:"gap,omitzero"`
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

type session struct {
	cursor *event.Cursor
}

func (s *session) Next(ctx context.Context) (any, error) {
	e, err := s.cursor.Next(ctx)
	if err != nil {
		return nil, err
	}
	return Event{
		Seq: e.Seq, Epoch: e.Epoch, Gap: e.Gap,
		Kind: e.Value.Kind, Task: e.Value.Subject.Task, Step: e.Value.Subject.Step,
		Reason: e.Value.Reason, At: e.Value.At,
	}, nil
}

func (s *session) Close() { s.cursor.Close() }
