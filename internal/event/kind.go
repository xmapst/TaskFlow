package event

import (
	"time"

	"github.com/xmapst/taskflow/api/iproto"
)

// Event is one thing that happened to a Subject. T identifies the subject, so
// the same emitter machinery can carry events about tasks, steps or anything
// else without a string protocol in between.
type Event[T any] struct {
	// Kind says what happened.
	Kind iproto.EventKind `json:"kind,omitempty"`
	// Subject says to whom it happened.
	Subject T `json:"subject,omitempty"`
	// Reason explains why, in free text: an error, a result message or the
	// cause of a retry. It is empty when the kind speaks for itself.
	Reason string `json:"reason,omitempty"`
	// At is the emission time in Unix nanoseconds.
	At int64 `json:"at,omitempty"`
}

// NewEvent builds an event stamped with the current time.
func NewEvent[T any](kind iproto.EventKind, subject T, reason string) Event[T] {
	return Event[T]{Kind: kind, Subject: subject, Reason: reason, At: time.Now().UnixNano()}
}

// Target identifies the step (or, with an empty Step, the task) an event is
// about.
type Target struct {
	Task string `yaml:"task"`
	Step string `yaml:"step"`
}
