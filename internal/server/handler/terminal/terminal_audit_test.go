package terminal

import (
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/xmapst/taskflow/pkg/xterm/zmodem"
)

func auditTestSession(t *testing.T, endpoint string, timeout time.Duration) *session {
	t.Helper()
	h, err := NewHandler("", endpoint, timeout)
	if err != nil {
		t.Fatal(err)
	}
	s := &session{ctx: t.Context(), auditor: h.auditor}
	h.addSession(s, "192.0.2.1:1234")
	return s
}

func TestAuditDisabled(t *testing.T) {
	s := auditTestSession(t, "", 0)
	if allow, err := s.auditCommand(t.Context(), "pwd"); !allow || err != nil {
		t.Fatalf("command: allow=%v err=%v", allow, err)
	}
	if allow, err := s.auditFile(zmodem.FileAuditEvent{Outcome: zmodem.FileOffered}); !allow || err != nil {
		t.Fatalf("file: allow=%v err=%v", allow, err)
	}
}

func TestAuditCommandDecision(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		allow  bool
	}{
		{"allow", 200, `{"allow":true}`, true},
		{"deny", 200, `{"allow":false}`, false},
		{"missing", 200, `{}`, false},
		{"null", 200, `{"allow":null}`, false},
		{"string", 200, `{"allow":"true"}`, false},
		{"duplicate", 200, `{"allow":false,"allow":true}`, false},
		{"trailing", 200, `{"allow":true}{}`, false},
		{"oversized", 200, `{"allow":true}` + strings.Repeat(" ", 8192), false},
		{"unavailable", 503, `{"allow":true}`, false},
		{"redirect", 307, `{"allow":true}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/check" {
					t.Error("followed redirect")
					return
				}
				w.Header().Set("Location", "/other")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer platform.Close()
			s := auditTestSession(t, platform.URL+"/check", time.Second)
			// Returning an error here would let the command control submit the command.
			if allow, err := s.auditCommand(t.Context(), "pwd"); allow != tc.allow || err != nil {
				t.Fatalf("allow=%v err=%v", allow, err)
			}
		})
	}
}

func TestAuditTimeout(t *testing.T) {
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer platform.Close()
	s := auditTestSession(t, platform.URL, 50*time.Millisecond)
	if allow, err := s.auditCommand(t.Context(), "pwd"); allow || err != nil {
		t.Fatalf("command: allow=%v err=%v", allow, err)
	}
	if allow, err := s.auditFile(zmodem.FileAuditEvent{Outcome: zmodem.FileOffered}); allow || err == nil {
		t.Fatalf("file: allow=%v err=%v", allow, err)
	}
}

func TestAuditSessionRequests(t *testing.T) {
	requests := make(chan auditRequest, 4)
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			t.Error("expected POST with JSON")
		}
		var req auditRequest
		if err := json.UnmarshalRead(r.Body, &req); err != nil {
			t.Error(err)
			return
		}
		requests <- req
		if req.File != nil && req.File.Direction == zmodem.TypeDownload {
			_, _ = io.WriteString(w, `{"allow":false}`)
			return
		}
		_, _ = io.WriteString(w, `{"allow":true}`)
	}))
	defer platform.Close()
	s := auditTestSession(t, platform.URL, time.Second)
	s.replayID = "replay"
	if allow, err := s.auditCommand(t.Context(), "rz"); !allow || err != nil {
		t.Fatalf("command: allow=%v err=%v", allow, err)
	}
	for _, direction := range []string{zmodem.TypeUpload, zmodem.TypeDownload} {
		event := zmodem.FileAuditEvent{TransferID: 1, Direction: direction, Filename: "a.txt", OfferedAt: time.Now(), Outcome: zmodem.FileOffered}
		if allow, err := s.auditFile(event); allow != (direction == zmodem.TypeUpload) || err != nil {
			t.Fatalf("%s: allow=%v err=%v", direction, allow, err)
		}
		event.Outcome = zmodem.FileAcknowledged
		s.auditFile(event)
	}
	if len(requests) != 3 {
		t.Fatalf("expected only command and two offers, got %d requests", len(requests))
	}
	command, upload, download := <-requests, <-requests, <-requests
	for _, req := range []auditRequest{command, upload, download} {
		if req.EventID == "" || req.SessionID != s.id || req.RemoteAddr != s.info.RemoteAddr || req.ReplayID != s.replayID || req.OccurredAt.IsZero() {
			t.Fatalf("bad event metadata: %+v", req)
		}
	}
	if command.EventType != "command" || command.Command != "rz" || command.File != nil {
		t.Fatalf("bad command: %+v", command)
	}
	for _, req := range []auditRequest{upload, download} {
		if req.EventType != "file_offered" || req.Command != "" || req.File == nil || req.File.Filename != "a.txt" || req.File.TransferID != 1 {
			t.Fatalf("bad file: %+v", req)
		}
	}
}
