// Package client is the Go client of the TaskFlow API.
//
// Create a [Client] with [New]. It covers every server interface:
//
//   - tasks and steps: [Client.ListTasks], [Client.CreateTask],
//     [Client.CreateTaskYAML], [Client.GetTask], [Client.ManageTask],
//     [Client.DeleteTask], [Client.DumpTask], [Client.ListSteps],
//     [Client.GetStep], [Client.ManageStep] and [Client.StepLog]. StepLog
//     reads incrementally: pass the last line number received as offset.
//   - workspaces: [Client.ListWorkspace], [Client.DownloadWorkspaceFile] and
//     [Client.DeleteWorkspace]; uploads resume through [Client.UploadFile],
//     [Client.CreateUpload] and [Client.ResumeUpload].
//   - service: [Client.System], [Client.Version], [Client.Healthz] and
//     [Client.Heartbeat].
//   - callbacks: [Client.Callback] sends a typed envelope to
//     /api/v1/callback;
//   - terminals: [Client.OpenShell] opens an interactive session,
//     [Client.DialShell] negotiates subprotocols and exposes WebSocket messages.
//     Use [Client.ListSessions], [Client.DisconnectSession], [Client.ListReplays],
//     [Client.OpenReplay] and [Client.WatchSession] to administer sessions.
//
// For a server with shared-token authentication, pass [WithBearerToken] to
// [New]. Leave the option out or supply an empty token for unauthenticated use.
//
// The task, step, workspace (except uploads) and service calls are JSON-RPC:
// each dials a WebSocket of its own for that one call, and [Client.Call] does
// the same for any method by name. Uploads, callbacks and terminal
// administration use HTTP.
//
// To make several RPC calls over one connection, use [Client.DialStream]. A
// [Stream] has the same task, step, workspace and service methods (Heartbeat
// is [Stream.Ping]), plus
// [Stream.WatchEvents] and [Stream.WatchSystem], the only two subscriptions the
// server offers. Both return a [Feed] that resumes after a reconnect: events
// continue from the last sequence number delivered. [Stream.ResizePool] is
// available on a stream only. Event kinds are the iproto.EventKind constants
// of package api/iproto.
//
// The server does not push task, step or log changes. Follow them by polling
// [Stream.GetTask] or [Stream.StepLog], or react to [Stream.WatchEvents].
package client
