package terminal

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
	"uuid"

	"github.com/coder/websocket"

	"github.com/xmapst/taskflow/pkg/xterm"
	"github.com/xmapst/taskflow/pkg/xterm/zmodem"
)

const (
	inlineAuditSubprotocol = "taskflow.terminal.inline-audit.v1"
	inlineAuditTimeout     = 5 * time.Second
	maxQueuedInputs        = 64
	maxQueuedInputBytes    = 12 << 20
)

var errInputQueueFull = errors.New("terminal input queue is full")

type auditRequest struct {
	EventID    string     `json:"event_id"`
	SessionID  string     `json:"session_id"`
	RemoteAddr string     `json:"remote_addr"`
	ReplayID   string     `json:"replay_id,omitempty"`
	OccurredAt time.Time  `json:"occurred_at"`
	EventType  string     `json:"event_type"`
	Action     string     `json:"action,omitempty"`
	Command    string     `json:"command,omitempty"`
	File       *fileOffer `json:"file,omitempty"`
}

type fileOffer struct {
	TransferID   uint64 `json:"transfer_id"`
	Direction    string `json:"direction"`
	Filename     string `json:"filename"`
	DeclaredSize int64  `json:"declared_size_bytes"`
}

type inlineAudit struct {
	ws          *websocket.Conn
	inputs      chan xterm.Input
	queuedBytes atomic.Int64
	done        chan struct{}
	readErr     error // Published by closing done.

	mu      sync.Mutex
	pending map[string]chan bool
}

func newInlineAudit(ws *websocket.Conn) *inlineAudit {
	return &inlineAudit{
		ws:      ws,
		inputs:  make(chan xterm.Input, maxQueuedInputs),
		done:    make(chan struct{}),
		pending: make(map[string]chan bool),
	}
}

func (a *inlineAudit) decide(ctx context.Context, event auditRequest) (bool, error) {
	select {
	case <-a.done:
		return false, io.ErrClosedPipe
	default:
	}
	ctx, cancel := context.WithTimeout(ctx, inlineAuditTimeout)
	defer cancel()
	message, err := json.Marshal(struct {
		Audit auditRequest `json:"audit"`
	}{event})
	if err != nil {
		return false, err
	}
	answer := make(chan bool, 1)
	a.mu.Lock()
	a.pending[event.EventID] = answer
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		delete(a.pending, event.EventID)
		a.mu.Unlock()
	}()
	if err := a.ws.Write(ctx, websocket.MessageText, message); err != nil {
		return false, err
	}
	select {
	case <-a.done:
		return false, io.ErrClosedPipe
	case <-ctx.Done():
		return false, ctx.Err()
	case allow := <-answer:
		select {
		case <-a.done:
			return false, io.ErrClosedPipe
		default:
		}
		if err := ctx.Err(); err != nil {
			return false, err
		}
		return allow, nil
	}
}

// read owns all WebSocket reads in inline mode, including while the terminal
// input or output pump is waiting for a policy decision.
func (a *inlineAudit) read(ctx context.Context) {
	defer close(a.done)
	for {
		kind, data, err := a.ws.Read(ctx)
		if err != nil {
			a.readErr = err
			return
		}
		if kind == websocket.MessageText {
			var fields map[string]jsontext.Value
			if json.Unmarshal(data, &fields) != nil {
				continue
			}
			if decision, ok := fields["audit_decision"]; ok {
				if len(fields) == 1 {
					a.acceptDecision(decision)
				}
				continue
			}
		}
		if input, ok := terminalInput(kind, data); ok && !a.enqueue(input) {
			a.readErr = errInputQueueFull
			return
		}
	}
}

func (a *inlineAudit) acceptDecision(data []byte) {
	var decision struct {
		EventID string `json:"event_id"`
		Allow   *bool  `json:"allow"`
	}
	if err := json.Unmarshal(data, &decision, json.RejectUnknownMembers(true)); err != nil || decision.EventID == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if answer := a.pending[decision.EventID]; answer != nil {
		delete(a.pending, decision.EventID)
		answer <- decision.Allow != nil && *decision.Allow
	}
}

func (a *inlineAudit) enqueue(input xterm.Input) bool {
	size := int64(len(input.Data))
	if a.queuedBytes.Add(size) <= maxQueuedInputBytes {
		select {
		case a.inputs <- input:
			return true
		default:
		}
	}
	a.queuedBytes.Add(-size)
	return false
}

func (a *inlineAudit) receive(ctx context.Context) (xterm.Input, error) {
	select {
	case <-a.done:
		return xterm.Input{}, a.readErr
	case <-ctx.Done():
		return xterm.Input{}, ctx.Err()
	case input := <-a.inputs:
		a.queuedBytes.Add(-int64(len(input.Data)))
		select {
		case <-a.done:
			return xterm.Input{}, a.readErr
		default:
			return input, nil
		}
	}
}

func (s *session) checkAudit(ctx context.Context, event auditRequest) (bool, error) {
	if s.inline == nil {
		return true, nil
	}
	event.EventID = uuid.NewV7().String()
	event.SessionID = s.id
	event.RemoteAddr = s.info.RemoteAddr
	event.ReplayID = s.replayID
	allow, err := s.inline.decide(ctx, event)
	if err != nil {
		slog.WarnContext(ctx, "WebShell audit decision failed", slog.String("event_id", event.EventID),
			slog.String("session_id", s.id), slog.String("event_type", event.EventType), slog.Any("error", err))
	}
	return allow, err
}

func (s *session) auditCommand(ctx context.Context, command string) (bool, error) {
	action := "submit"
	if xterm.IsCommandCompletion(ctx) {
		action = "complete"
	}
	allow, err := s.checkAudit(ctx, auditRequest{EventType: "command", Action: action, OccurredAt: time.Now().UTC(), Command: command})
	allow = allow && s.policy.allows(command)
	slog.InfoContext(ctx, "auditor command", slog.String("session_id", s.id), slog.String("action", action),
		slog.String("input", command), slog.Bool("allow", allow))
	// The command control treats an auditor error as permission to proceed.
	// Convert a failed decision into an explicit denial.
	return allow && err == nil, nil
}

func (s *session) auditFile(event zmodem.FileAuditEvent) (bool, error) {
	slog.InfoContext(s.ctx, "WebShell ZMODEM file audit",
		slog.String("session_id", s.id), slog.String("remote_addr", s.info.RemoteAddr),
		slog.Uint64("transfer_id", event.TransferID), slog.String("direction", event.Direction),
		slog.String("filename", event.Filename), slog.Int64("declared_size_bytes", event.DeclaredSize),
		slog.Time("offered_at", event.OfferedAt), slog.String("outcome", string(event.Outcome)), slog.String("reason", event.Reason))
	if event.Outcome != zmodem.FileOffered {
		return true, nil
	}
	return s.checkAudit(s.ctx, auditRequest{
		EventType:  "file_offered",
		OccurredAt: event.OfferedAt.UTC(),
		File: &fileOffer{
			TransferID:   event.TransferID,
			Direction:    event.Direction,
			Filename:     event.Filename,
			DeclaredSize: event.DeclaredSize,
		},
	})
}
