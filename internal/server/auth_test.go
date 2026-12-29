package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/xmapst/taskflow/api/httpx"
	taskflowclient "github.com/xmapst/taskflow/client"
	"github.com/xmapst/taskflow/internal/config"
	"github.com/xmapst/taskflow/internal/storage"
	"github.com/xmapst/taskflow/internal/storage/models"
)

func TestOptionalAPIAuth(t *testing.T) {
	previous := config.App
	t.Cleanup(func() { config.App = previous })
	config.App.RootDir = t.TempDir()
	config.App.Token = ""
	config.App.TrustedProxies = nil
	const token = "test-token"
	db, err := storage.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	if err := storage.Init(db); err != nil {
		t.Fatal(err)
	}

	t.Run("disabled", func(t *testing.T) {
		p := New(t.Context())
		handler, err := p.newHandler()
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodGet, "/api/v1/task", nil)
		req.Header.Set("Origin", "https://other.example")
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != http.StatusOK {
			t.Fatalf("without token: %d %s", res.Code, res.Body.String())
		}
	})

	t.Run("enabled", func(t *testing.T) {
		config.App.Token = token
		p := New(t.Context())
		handler, err := p.newHandler()
		if err != nil {
			t.Fatal(err)
		}
		for _, route := range []struct{ method, path string }{
			{"GET", "/api/v1/task"},
			{"GET", "/%61pi/v%31/task"},
			{"GET", "/api/v1/ws"},
			{"GET", "/api/v1/terminal"},
			{"GET", "/api/v1/terminal/replays"},
			{"PATCH", "/api/v1/files/task/upload"},
			{"POST", "/api/v1/callback"},
			{"GET", "/debug/pprof/"},
		} {
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, httptest.NewRequest(route.method, route.path, nil))
			if res.Code != http.StatusUnauthorized || res.Header().Get("WWW-Authenticate") == "" {
				t.Errorf("%s %s: %d %s", route.method, route.path, res.Code, res.Body.String())
			}
		}
		for _, path := range []string{"/", "/healthyz", "/heartbeat", "/version"} {
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, httptest.NewRequest(http.MethodGet, path, nil))
			if res.Code != http.StatusOK {
				t.Errorf("%s: %d", path, res.Code)
			}
		}
		req := httptest.NewRequest(http.MethodGet, "/api/v1/task", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != http.StatusOK {
			t.Fatalf("valid bearer token: %d", res.Code)
		}
		req.Header.Add("Authorization", "Bearer other")
		res = httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != http.StatusUnauthorized {
			t.Fatalf("duplicate authorization: %d", res.Code)
		}
	})

	t.Run("browser login and logout", func(t *testing.T) {
		config.App.Token = token
		config.App.TrustedProxies = []string{"192.0.2.1"}
		p := New(t.Context())
		handler, err := p.newHandler()
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "http://taskflow.example/api/v1/session", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Origin", "https://other.taskflow.example")
		req.Header.Set("Sec-Fetch-Site", "same-site")
		req.Header.Set("X-Forwarded-Proto", "https")
		req.RemoteAddr = "198.51.100.1:1234"
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		cookies := res.Result().Cookies()
		if res.Code != http.StatusNoContent || len(cookies) != 1 || cookies[0].Secure {
			t.Fatal("an untrusted client must not determine the cookie transport")
		}
		req.RemoteAddr = "192.0.2.1:443"
		res = httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		cookies = res.Result().Cookies()
		if res.Code != http.StatusNoContent || len(cookies) != 1 || !cookies[0].Secure ||
			!cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
			t.Fatal("expected a secure session cookie behind the HTTPS proxy")
		}

		server := httptest.NewServer(handler)
		t.Cleanup(server.Close)
		jar, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		client := &http.Client{Jar: jar, Timeout: 5 * time.Second}
		ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
		defer cancel()
		var csrf string
		call := func(method, path, authorization string, wantStatus int) *http.Response {
			t.Helper()
			req, err := http.NewRequestWithContext(ctx, method, server.URL+path, nil)
			if err != nil {
				t.Fatal(err)
			}
			if authorization != "" {
				req.Header.Set("Authorization", authorization)
			}
			if csrf != "" {
				req.Header.Set("X-TaskFlow-CSRF", csrf)
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = resp.Body.Close() })
			if resp.StatusCode != wantStatus {
				t.Fatalf("%s %s: %d, want %d", method, path, resp.StatusCode, wantStatus)
			}
			return resp
		}
		call(http.MethodPost, "/api/v1/session", "Bearer wrong", http.StatusUnauthorized)
		call(http.MethodPost, "/api/v1/session", "Bearer "+token, http.StatusNoContent)
		resp := call(http.MethodGet, "/api/v1/session", "", http.StatusOK)
		var status struct {
			Enabled, Authenticated bool
			CSRF                   string
		}
		if err := json.NewDecoder(resp.Body).Decode(&status); err != nil || !status.Enabled || !status.Authenticated || status.CSRF == "" {
			t.Fatalf("browser session status: %+v, %v", status, err)
		}
		call(http.MethodGet, "/api/v1/task", "", http.StatusOK)
		call(http.MethodDelete, "/api/v1/session", "", http.StatusForbidden)
		_, failed, err := websocket.Dial(ctx, server.URL+"/api/v1/ws", &websocket.DialOptions{HTTPClient: client})
		if err == nil || failed == nil || failed.StatusCode != http.StatusForbidden {
			t.Fatalf("expected the cookie-only WebSocket handshake to fail: %v", err)
		}
		csrf = status.CSRF
		if err := storage.TaskCreate(&models.STask{Name: "upload", Workdir: "upload"}); err != nil {
			t.Fatal(err)
		}
		uploadReq, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/api/v1/files/", nil)
		if err != nil {
			t.Fatal(err)
		}
		uploadReq.Header.Set("Tus-Resumable", "1.0.0")
		uploadReq.Header.Set("Upload-Length", "1")
		uploadReq.Header.Set("Upload-Metadata", "task_name dXBsb2Fk")
		uploadReq.Header.Set("X-TaskFlow-CSRF", csrf)
		upload, err := client.Do(uploadReq)
		if err != nil {
			t.Fatal(err)
		}
		_ = upload.Body.Close()
		if upload.StatusCode != http.StatusCreated || !strings.HasPrefix(upload.Header.Get("Location"), "/api/v1/files/upload/") {
			t.Fatalf("authenticated upload: %d, location %q", upload.StatusCode, upload.Header.Get("Location"))
		}
		ws, _, err := websocket.Dial(ctx, server.URL+"/api/v1/ws", &websocket.DialOptions{
			HTTPClient:   client,
			HTTPHeader:   http.Header{"Origin": {"https://other.example"}},
			Subprotocols: []string{httpx.BrowserSessionProtocol, "taskflow.csrf." + csrf},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer ws.CloseNow()
		if ws.Subprotocol() != httpx.BrowserSessionProtocol {
			t.Fatalf("unexpected WebSocket subprotocol: %s", ws.Subprotocol())
		}
		call(http.MethodDelete, "/api/v1/session", "", http.StatusNoContent)
		if _, _, err := ws.Read(ctx); err == nil || errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("WebSocket was not closed by logout: %v", err)
		}
		call(http.MethodGet, "/api/v1/task", "", http.StatusUnauthorized)
	})

	t.Run("Go client", func(t *testing.T) {
		config.App.Token = token
		p := New(t.Context())
		handler, err := p.newHandler()
		if err != nil {
			t.Fatal(err)
		}
		server := httptest.NewServer(handler)
		t.Cleanup(server.Close)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		c, err := taskflowclient.New(server.URL, taskflowclient.WithBearerToken(token),
			taskflowclient.WithHeader("Origin", "https://other.example"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.ListSessions(ctx); err != nil {
			t.Fatal(err)
		}
		if err := c.Heartbeat(ctx); err != nil {
			t.Fatal(err)
		}
		shell, err := c.OpenShell(ctx, taskflowclient.ShellSize{})
		if err != nil {
			t.Fatal(err)
		}
		_ = shell.Close()
		anonymous, err := taskflowclient.New(server.URL, taskflowclient.WithBearerToken(token), taskflowclient.WithBearerToken(""))
		if err != nil {
			t.Fatal(err)
		}
		var apiErr *taskflowclient.APIError
		if _, err := anonymous.ListSessions(ctx); !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnauthorized {
			t.Fatalf("expected an unauthenticated HTTP error: %v", err)
		}
		if err := anonymous.Heartbeat(ctx); !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnauthorized {
			t.Fatalf("expected an unauthenticated WebSocket error: %v", err)
		}
	})
}
