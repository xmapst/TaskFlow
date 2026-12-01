package event

import "github.com/xmapst/taskflow/api/iproto"

// Notice is the event type of the process-wide feed.
type Notice = Event[Target]

var (
	channel    = make(chan Notice, defaultBufferSize)
	observable = New[Notice](channel)
)

// Send publishes that kind happened to the step of a task. Pass an empty step
// for task-level events and an empty reason when the kind says it all. It never
// blocks: when the buffer is full the event is dropped.
func Send(kind iproto.EventKind, task, step, reason string) {
	notice := NewEvent(kind, Target{Task: task, Step: step}, reason)
	select {
	case channel <- notice:
	default:
		// 丢弃或处理缓冲区满时的情况
	}
}

// SubscribeSince subscribes from a sequence cursor; 0 means "only new events".
func SubscribeSince(since uint64) (Replay[Notice], error) {
	return observable.SubscribeSince(since)
}

func Unsubscribe(id int64) {
	observable.Unsubscribe(id)
}
