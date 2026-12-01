package iproto

// EventKind classifies a worker event. The values are part of the wire format
// of the event feed, so they are stable lowercase identifiers shared by the
// server, the Go client and the web UI.
type EventKind string

const (
	// EventQueued a task was accepted by the worker and waits for a free slot.
	EventQueued EventKind = "queued"
	// EventPreExecution a step is about to be prepared.
	EventPreExecution EventKind = "pre_execution"
	// EventExecute a task or step started running.
	EventExecute EventKind = "execute"
	// EventSucceeded a task or step finished successfully.
	EventSucceeded EventKind = "succeeded"
	// EventFailed a task or step finished with a failure.
	EventFailed EventKind = "failed"
	// EventKilled a task or step was terminated on request.
	EventKilled EventKind = "killed"
	// EventTimeout a task or step was terminated because it ran out of time.
	EventTimeout EventKind = "timeout"
	// EventRetry an attempt failed and the step goes back to waiting for a retry.
	EventRetry EventKind = "retry"
	// EventPaused a task or step was suspended.
	EventPaused EventKind = "paused"
	// EventResumed a suspended task or step was released.
	EventResumed EventKind = "resumed"
	// EventSkipped a step was skipped.
	EventSkipped EventKind = "skipped"
	// EventWaitingApproval an approval step sent its request and waits for a decision.
	EventWaitingApproval EventKind = "waiting_approval"
	// EventApproved an approval step received a positive decision.
	EventApproved EventKind = "approved"
	// EventRejected an approval step received a negative decision.
	EventRejected EventKind = "rejected"
	// EventError the worker itself could not carry out the task or step, e.g. its
	// state could not be stored.
	EventError EventKind = "error"
	// EventPostExecution a step's cleanup phase ran.
	EventPostExecution EventKind = "post_execution"
)
