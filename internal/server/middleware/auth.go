package middleware

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	sessionCookie   = "taskflow_session"
	sessionLifetime = 12 * time.Hour
	maxTokenBytes   = 4096
)

var bearerToken = regexp.MustCompile(`^[a-zA-Z0-9._~+/-]+=*$`)

type APIAuth struct {
	ctx     context.Context
	digest  [sha256.Size]byte
	proxies *IPAllowlist

	mu       sync.Mutex
	sessions map[string]browserSession
}

type browserSession struct {
	ctx    context.Context
	cancel context.CancelFunc
	csrf   string
}

// NewAPIAuth configures the shared token. An empty token disables authentication.
func NewAPIAuth(ctx context.Context, token string, proxies *IPAllowlist) (*APIAuth, error) {
	if token == "" {
		return nil, nil
	}
	if len(token) > maxTokenBytes || !bearerToken.MatchString(token) {
		return nil, fmt.Errorf("token must be a valid bearer token (maximum %d bytes)", maxTokenBytes)
	}
	return &APIAuth{
		ctx: ctx, digest: sha256.Sum256([]byte(token)), proxies: proxies,
		sessions: make(map[string]browserSession),
	}, nil
}

func (a *APIAuth) validBearer(headers []string) bool {
	if len(headers) != 1 {
		return false
	}
	scheme, token, ok := strings.Cut(headers[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return false
	}
	token = strings.TrimLeft(token, " ")
	if len(token) > maxTokenBytes {
		return false
	}
	digest := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(digest[:], a.digest[:]) == 1
}

func (a *APIAuth) session(r *http.Request) browserSession {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil {
		return browserSession{}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sessions[cookie.Value]
}

func (a *APIAuth) Require(next http.Handler) http.Handler {
	if a == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		headers := r.Header.Values("Authorization")
		if len(headers) != 0 {
			if !a.validBearer(headers) {
				unauthorized(w)
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		session := a.session(r)
		if session.ctx == nil || session.ctx.Err() != nil {
			unauthorized(w)
			return
		}
		if !session.accepts(r) {
			http.Error(w, "invalid session proof", http.StatusForbidden)
			return
		}
		// Keep upgraded connections and streaming requests tied to the login.
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		stop := context.AfterFunc(session.ctx, cancel)
		defer stop()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s browserSession) accepts(r *http.Request) bool {
	// A WebSocket handshake carries a key and can perform writes once open.
	// The browser offers the proof as a protocol token since it cannot set
	// arbitrary WebSocket headers.
	if r.Header.Get("Sec-WebSocket-Key") != "" {
		proof := "taskflow.csrf." + s.csrf
		for _, header := range r.Header.Values("Sec-WebSocket-Protocol") {
			for token := range strings.SplitSeq(header, ",") {
				if subtle.ConstantTimeCompare([]byte(strings.TrimSpace(token)), []byte(proof)) == 1 {
					return true
				}
			}
		}
		return false
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	return subtle.ConstantTimeCompare([]byte(r.Header.Get("X-TaskFlow-CSRF")), []byte(s.csrf)) == 1
}

func (a *APIAuth) SessionStatus(w http.ResponseWriter, r *http.Request) {
	status := struct {
		Enabled       bool   `json:"enabled"`
		Authenticated bool   `json:"authenticated"`
		CSRF          string `json:"csrf,omitempty"`
	}{Enabled: a != nil, Authenticated: true}
	if a != nil {
		session := a.session(r)
		status.Authenticated = session.ctx != nil && session.ctx.Err() == nil
		if status.Authenticated {
			status.CSRF = session.csrf
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_ = json.NewEncoder(w).Encode(status)
}

func (a *APIAuth) Login(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !a.validBearer(r.Header.Values("Authorization")) {
		unauthorized(w)
		return
	}
	if old := a.session(r); old.cancel != nil {
		old.cancel()
	}
	id := rand.Text()
	ctx, cancel := context.WithTimeout(a.ctx, sessionLifetime)
	a.mu.Lock()
	a.sessions[id] = browserSession{ctx: ctx, cancel: cancel, csrf: rand.Text()}
	a.mu.Unlock()
	context.AfterFunc(ctx, func() {
		a.mu.Lock()
		delete(a.sessions, id)
		a.mu.Unlock()
	})

	a.setSessionCookie(w, r, id, int(sessionLifetime/time.Second))
	w.WriteHeader(http.StatusNoContent)
}

func (a *APIAuth) Logout(w http.ResponseWriter, r *http.Request) {
	if session := a.session(r); session.cancel != nil {
		session.cancel()
	}
	w.Header().Set("Cache-Control", "no-store")
	a.setSessionCookie(w, r, "", -1)
	w.WriteHeader(http.StatusNoContent)
}

func (a *APIAuth) setSessionCookie(w http.ResponseWriter, r *http.Request, id string, maxAge int) {
	// With no explicit Path, the browser scopes this cookie to the parent of
	// /api/v1/session, including any deployment prefix.
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: id, MaxAge: maxAge,
		HttpOnly: true, Secure: a.proxies.isHTTPS(r), SameSite: http.SameSiteStrictMode,
	})
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="TaskFlow"`)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = io.WriteString(w, "{\"error\":\"authentication required\"}\n")
}
