package terminal

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/xmapst/taskflow/client"
	"github.com/xmapst/taskflow/pkg/xterm/parser"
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
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request auditRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			http.Error(w, "invalid audit request", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]bool{"allow": request.Command != "echo 远程"})
	}))
	defer platform.Close()
	h, err := NewHandler("", platform.URL, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /node/api/v1/terminal", h.OpenTerminal)
	server := httptest.NewTLSServer(mux)
	defer server.Close()
	c, err := client.New(server.URL+"/node", client.WithHTTPClient(server.Client()))
	if err != nil {
		t.Fatal(err)
	}
	header := http.Header{}
	header.Set(commandPolicyHeader, base64.RawURLEncoding.EncodeToString([]byte(`{
		"allow":["^echo (allowed|denied|远程)$","^ls$"],"deny":["^echo denied$","^ls$"]
	}`)))
	ws, err := c.DialShell(ctx, client.ShellSize{Cols: 100, Rows: 24}, client.ShellDialOptions{
		Header:       header,
		Subprotocols: []string{commandPolicySubprotocol},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	if ws.Subprotocol() != commandPolicySubprotocol {
		t.Fatalf("node selected subprotocol %q", ws.Subprotocol())
	}
	for _, want := range []string{`{"zmodem":true}`, string(bannerFrame(false))} {
		kind, data, err := ws.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if kind != websocket.MessageText || string(data) != want {
			t.Fatalf("got %v message %q, want text message %q", kind, data, want)
		}
	}
	var output strings.Builder
	var screen parser.Screen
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
				screen.Feed(data)
			}
		}
	}
	writeInput := func(keys string) {
		t.Helper()
		if err := ws.Write(ctx, websocket.MessageBinary, []byte(keys)); err != nil {
			t.Fatal(err)
		}
	}
	readDenial := func(command string) {
		t.Helper()
		const denied = "Command blocked by policy."
		readUntil(denied)
		line, col, row, _, ready := screen.EchoLine()
		if !ready || line != "$ " || col != 2 {
			t.Fatalf("after denial: cursor at column %d on line %q (ready=%t), output %q", col, line, ready, output.String())
		}
		if row < 2 || screen.Rows[row-2].String() != denied {
			t.Fatalf("denial did not occupy the line above the prompt: %q", output.String())
		}
		if row < 3 || screen.Rows[row-3].String() != "$ "+command {
			t.Fatalf("denied input %q is missing above the notice: %q", command, output.String())
		}
	}
	readUntil("$ ")
	writeInput("echo denied\r")
	readDenial("echo denied")
	writeInput("echo other\r")
	readDenial("echo other")
	writeInput("ls ")
	readUntil("ls ")
	writeInput("\t")
	readDenial("ls ")
	writeInput("echo 远程\t")
	readDenial("echo 远程")
	writeInput("echo allowed")
	readUntil("echo allowed")
	if err := ws.Write(ctx, websocket.MessageText, []byte(`{"cols":96,"rows":23}`)); err != nil {
		t.Fatal(err)
	}
	writeInput("\r")
	readUntil("\nallowed\n")
	lines := strings.ReplaceAll(output.String(), "\r", "\n")
	for _, blocked := range []string{"denied", "other"} {
		if strings.Contains(lines, "\n"+blocked+"\n") {
			t.Fatalf("blocked command produced output %q", blocked)
		}
	}
}
