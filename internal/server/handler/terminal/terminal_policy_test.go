package terminal

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestRejectMalformedCommandPolicyHandshake(t *testing.T) {
	valid := base64.RawURLEncoding.EncodeToString([]byte(`{"deny":["^pwd$"]}`))
	for _, tc := range []struct {
		name   string
		offer  bool
		values []string
	}{
		{"missing policy", true, nil},
		{"missing subprotocol", false, []string{valid}},
		{"duplicate header", true, []string{valid, valid}},
		{"invalid encoding", true, []string{"!*"}},
		{"empty policy", true, []string{base64.RawURLEncoding.EncodeToString([]byte(`{}`))}},
		{"invalid regexp", true, []string{base64.RawURLEncoding.EncodeToString([]byte(`{"allow":["["]}`))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/terminal", nil)
			if tc.offer {
				req.Header.Set("Sec-WebSocket-Protocol", commandPolicySubprotocol)
			}
			for _, value := range tc.values {
				req.Header.Add(commandPolicyHeader, value)
			}
			w := httptest.NewRecorder()
			(&Handler{}).OpenTerminal(w, req)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("got HTTP %d, want 400", w.Code)
			}
		})
	}
}

func TestWebShellFiltersCommandsBeforeExecution(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses the Linux WebShell prompt and line endings")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	h := &Handler{}
	server := httptest.NewServer(http.HandlerFunc(h.OpenTerminal))
	defer server.Close()
	header := http.Header{}
	header.Set(commandPolicyHeader, base64.RawURLEncoding.EncodeToString([]byte(`{
		"allow":["^echo (allowed|denied)$"],"deny":["^echo denied$"]
	}`)))
	ws, _, err := websocket.Dial(ctx, server.URL+"?cols=100&rows=24", &websocket.DialOptions{
		HTTPHeader:   header,
		Subprotocols: []string{commandPolicySubprotocol},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	if ws.Subprotocol() != commandPolicySubprotocol {
		t.Fatalf("node selected subprotocol %q", ws.Subprotocol())
	}
	var output strings.Builder
	readUntil := func(want string) {
		t.Helper()
		start := output.Len()
		for !strings.Contains(strings.ReplaceAll(output.String()[start:], "\r", "\n"), want) {
			kind, data, err := ws.Read(ctx)
			if err != nil {
				t.Fatalf("reading %q: %v, output %q", want, err, output.String())
			}
			if kind == websocket.MessageBinary {
				output.Write(data)
			}
		}
	}
	writeCommand := func(command string) {
		t.Helper()
		if err := ws.Write(ctx, websocket.MessageBinary, []byte(command+"\r")); err != nil {
			t.Fatal(err)
		}
	}
	readUntil("$ ")
	writeCommand("echo denied")
	readUntil("Command blocked by policy.")
	writeCommand("echo other")
	readUntil("Command blocked by policy.")
	writeCommand("echo allowed")
	readUntil("\nallowed\n")
	lines := strings.ReplaceAll(output.String(), "\r", "\n")
	for _, blocked := range []string{"denied", "other"} {
		if strings.Contains(lines, "\n"+blocked+"\n") {
			t.Fatalf("blocked command produced output %q", blocked)
		}
	}
}
