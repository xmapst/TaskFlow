package terminal

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/xmapst/taskflow/client"
	"github.com/xmapst/taskflow/pkg/xterm/zmodem"
)

func TestAuditWithoutInlineDecisions(t *testing.T) {
	s := &session{ctx: t.Context()}
	if allow, err := s.auditCommand(t.Context(), "pwd"); !allow || err != nil {
		t.Fatalf("command: allow=%v err=%v", allow, err)
	}
	if allow, err := s.auditFile(zmodem.FileAuditEvent{Outcome: zmodem.FileOffered}); !allow || err != nil {
		t.Fatalf("file: allow=%v err=%v", allow, err)
	}
}

func TestWebShellInlineAuditDecisions(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		t.Skip("uses the Linux and Windows WebShell prompts")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/terminal", (&Handler{}).OpenTerminal)
	server := httptest.NewServer(mux)
	defer server.Close()
	c, err := client.New(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := c.DialShell(ctx, client.ShellSize{Cols: 160, Rows: 24}, client.ShellDialOptions{
		Subprotocols: []string{inlineAuditSubprotocol},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	if ws.Subprotocol() != inlineAuditSubprotocol {
		t.Fatalf("selected subprotocol %q, want %q", ws.Subprotocol(), inlineAuditSubprotocol)
	}

	readUntil := func(want string) string {
		t.Helper()
		var output strings.Builder
		for !strings.Contains(output.String(), want) {
			kind, data, err := ws.Read(ctx)
			if err != nil {
				t.Fatalf("reading %q: %v, output %q", want, err, output.String())
			}
			if kind == websocket.MessageBinary {
				output.WriteString(strings.ReplaceAll(string(data), "\r", "\n"))
			}
		}
		return output.String()
	}
	decideCommand := func(keys, action, command string, allow bool) {
		t.Helper()
		if err := ws.Write(ctx, websocket.MessageBinary, []byte(keys)); err != nil {
			t.Fatal(err)
		}
		for {
			kind, data, err := ws.Read(ctx)
			if err != nil {
				t.Fatalf("waiting for audit of %q: %v", command, err)
			}
			if kind != websocket.MessageText {
				continue
			}
			var message struct {
				Audit auditRequest `json:"audit"`
			}
			if err := json.Unmarshal(data, &message); err != nil {
				t.Fatal(err)
			}
			event := message.Audit
			if event.EventID == "" || event.SessionID == "" || event.RemoteAddr == "" || event.OccurredAt.IsZero() ||
				event.EventType != "command" || event.Action != action || event.Command != command || event.File != nil {
				t.Fatalf("unexpected audit event: %+v", event)
			}
			decision, err := json.Marshal(map[string]any{
				"audit_decision": map[string]any{"event_id": event.EventID, "allow": allow},
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := ws.Write(ctx, websocket.MessageText, decision); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
	prompt, allowedOutput := "$ ", "\nallowed\n"
	if runtime.GOOS == "windows" {
		// ConPTY can use cursor positioning instead of a trailing newline.
		prompt, allowedOutput = ">", "allowed"
	}
	readUntil(prompt)
	decideCommand("ls\t", "complete", "ls", false)
	if runtime.GOOS == "windows" {
		if out := readUntil("\a"); strings.ContainsAny(out, "\r\n") || strings.Contains(out, "Command blocked") {
			t.Fatalf("denied Tab cleared the command: %q", out)
		}
		// Only Enter was typed. The original line must still be audited.
		decideCommand("\r", "submit", "ls", false)
	} else {
		readUntil("Command blocked by policy.")
		decideCommand("echo denied\r", "submit", "echo denied", false)
	}
	output := readUntil("Command blocked by policy.")
	decideCommand("echo allowed\r", "submit", "echo allowed", true)
	output += readUntil(allowedOutput)
	if strings.Contains(output, "\ndenied\n") {
		t.Fatalf("denied command ran: %q", output)
	}
}
