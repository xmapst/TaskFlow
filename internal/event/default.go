package event

import "github.com/xmapst/taskflow/api/iproto"

// Notice is the event type of the process-wide feed.
type Notice = Event[Target]

// The retained history also absorbs bursts from slow subscribers.
var observable = newFeed(4096)

func Send(kind iproto.EventKind, task, step, reason string) {
	observable.publish(NewEvent(kind, Target{Task: task, Step: step}, reason))
}

// SubscribeSince accepts a sequence from the previous connection and its
// optional process epoch. A zero sequence follows only new events.
func SubscribeSince(since uint64, epoch string) *Cursor {
	return observable.subscribe(since, epoch)
}
