package wsrpc

import (
	"context"
	"net/http"
	"sync"

	"github.com/coder/websocket"
)

// Hub tracks active connections for server shutdown.
type Hub struct {
	mu      sync.Mutex
	conns   map[*Conn]struct{}
	closing bool
}

func (h *Hub) register(c *Conn) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closing {
		return false
	}
	if h.conns == nil {
		h.conns = make(map[*Conn]struct{})
	}
	h.conns[c] = struct{}{}
	return true
}

func (h *Hub) unregister(c *Conn) {
	h.mu.Lock()
	delete(h.conns, c)
	h.mu.Unlock()
}

func (h *Hub) Shutdown(ctx context.Context) error {
	h.mu.Lock()
	h.closing = true
	conns := make([]*Conn, 0, len(h.conns))
	for c := range h.conns {
		conns = append(conns, c)
	}
	h.mu.Unlock()
	for _, c := range conns {
		c.Close()
	}
	for _, c := range conns {
		select {
		case <-c.Done():
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

type Server struct {
	Router        *Router
	Hub           Hub
	AcceptOptions *websocket.AcceptOptions
}

func NewServer(router *Router) *Server { return &Server{Router: router} }

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.Router == nil {
		http.Error(w, "websocket router is not configured", http.StatusInternalServerError)
		return
	}
	ws, err := websocket.Accept(w, r, s.AcceptOptions)
	if err != nil {
		return
	}
	conn := newConn(r, ws, s.Router)
	if !s.Hub.register(conn) {
		conn.Close()
		_ = ws.CloseNow()
		return
	}
	defer s.Hub.unregister(conn)
	conn.serve()
}

func (s *Server) Shutdown(ctx context.Context) error { return s.Hub.Shutdown(ctx) }
