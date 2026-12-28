package terminal

import (
	"sort"
	"sync"
	"time"
	"uuid"

	"github.com/xmapst/taskflow/api/iproto"
)

// Handler implements terminal and replay endpoints.
type Handler struct {
	ReplayDir string
	auditor   *auditClient

	mu       sync.Mutex
	sessions map[string]*session
}

func NewHandler(replayDir, auditURL string, timeout time.Duration) (*Handler, error) {
	h := &Handler{ReplayDir: replayDir}
	if auditURL == "" {
		return h, nil
	}
	auditor, err := newAuditClient(auditURL, timeout)
	if err != nil {
		return nil, err
	}
	h.auditor = auditor
	return h, nil
}

func (h *Handler) addSession(s *session, remoteAddr string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.sessions == nil {
		h.sessions = make(map[string]*session)
	}
	s.id = uuid.NewV7().String()
	s.info = iproto.WebShellSession{ID: s.id, Connected: time.Now().UTC(), RemoteAddr: remoteAddr}
	h.sessions[s.id] = s
	return s.id
}

// removeSession removes the session at most once, even if a forced disconnect
// races with normal WebSocket cleanup.
func (h *Handler) removeSession(id string) *session {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.sessions[id]
	delete(h.sessions, id)
	return s
}

func (h *Handler) listWebShellSessions() []iproto.WebShellSession {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sessionSnapshot()
}

// sessionSnapshot requires h.mu.
func (h *Handler) sessionSnapshot() []iproto.WebShellSession {
	result := make([]iproto.WebShellSession, 0, len(h.sessions))
	for _, s := range h.sessions {
		result = append(result, s.info)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID > result[j].ID })
	return result
}

func (h *Handler) disconnectWebShell(id string) bool {
	s := h.removeSession(id)
	if s == nil {
		return false
	}
	s.cancel()
	s.live.close()
	_ = s.ws.CloseNow()
	return true
}
