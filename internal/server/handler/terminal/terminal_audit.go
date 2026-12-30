package terminal

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
	"uuid"

	"github.com/xmapst/taskflow/pkg/xterm/zmodem"
)

type auditClient struct {
	endpoint string
	client   http.Client
}

func newAuditClient(endpoint string, timeout time.Duration) (*auditClient, error) {
	u, err := url.ParseRequestURI(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || strings.Contains(endpoint, "#") {
		return nil, errors.New("audit_url must be an absolute HTTP(S) URL without user info or fragment")
	}
	if timeout <= 0 {
		return nil, errors.New("audit_timeout must be positive")
	}
	return &auditClient{
		endpoint: u.String(),
		client: http.Client{
			Timeout: timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

type auditRequest struct {
	EventID    string     `json:"event_id"`
	SessionID  string     `json:"session_id"`
	RemoteAddr string     `json:"remote_addr"`
	ReplayID   string     `json:"replay_id,omitempty"`
	OccurredAt time.Time  `json:"occurred_at"`
	EventType  string     `json:"event_type"`
	Command    string     `json:"command,omitempty"`
	File       *fileOffer `json:"file,omitempty"`
}

type fileOffer struct {
	TransferID   uint64 `json:"transfer_id"`
	Direction    string `json:"direction"`
	Filename     string `json:"filename"`
	DeclaredSize int64  `json:"declared_size_bytes"`
}

func (a *auditClient) decide(ctx context.Context, event auditRequest) (bool, error) {
	body, err := json.Marshal(event)
	if err != nil {
		return false, errors.New("invalid audit event")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.endpoint, bytes.NewReader(body))
	if err != nil {
		return false, errors.New("invalid audit request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := a.client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return false, context.DeadlineExceeded
		}
		if errors.Is(err, context.Canceled) {
			return false, context.Canceled
		}
		return false, errors.New("audit request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("audit HTTP status %d", resp.StatusCode)
	}

	const maxResponseSize = 8 << 10
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseSize+1))
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return false, context.DeadlineExceeded
		}
		return false, errors.New("read audit response failed")
	}
	var decision struct {
		Allow *bool `json:"allow"`
	}
	if len(data) > maxResponseSize || json.Unmarshal(data, &decision) != nil || decision.Allow == nil {
		return false, errors.New("invalid audit decision")
	}
	return *decision.Allow, nil
}

func (a *auditClient) confirmsSessionPolicy(r *http.Request) bool {
	if a == nil || r.Header.Get("Sec-WebSocket-Key") == "" {
		return false
	}
	challenge := readAuditPolicyChallenge(r)
	if challenge == "" {
		return false
	}
	const maxPolicyCheckTime = 2 * time.Second
	ctx, cancel := context.WithTimeout(r.Context(), maxPolicyCheckTime)
	defer cancel()
	allow, err := a.decide(ctx, auditRequest{
		EventType:  "session_policy_check",
		EventID:    challenge,
		OccurredAt: time.Now().UTC(),
	})
	return err == nil && allow
}

func (s *session) checkAudit(ctx context.Context, event auditRequest) (bool, error) {
	if s.auditor == nil {
		return true, nil
	}
	event.EventID = uuid.NewV7().String()
	event.SessionID = s.id
	event.RemoteAddr = s.info.RemoteAddr
	event.ReplayID = s.replayID
	allow, err := s.auditor.decide(ctx, event)
	if err != nil {
		slog.WarnContext(ctx, "WebShell audit decision failed", slog.String("event_id", event.EventID),
			slog.String("session_id", s.id), slog.String("event_type", event.EventType), slog.Any("error", err))
	}
	return allow, err
}

func (s *session) auditCommand(ctx context.Context, command string) (bool, error) {
	allow, err := s.checkAudit(ctx, auditRequest{EventType: "command", OccurredAt: time.Now().UTC(), Command: command})
	allow = allow && s.policy.allows(command)
	slog.InfoContext(ctx, "auditor command", slog.String("session_id", s.id), slog.String("input", command), slog.Bool("allow", allow))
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
