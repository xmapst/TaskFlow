package command

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestCommandCompletionRequiresAudit(t *testing.T) {
	for _, tc := range []struct {
		name  string
		allow bool
		err   error
	}{
		{name: "allowed", allow: true},
		{name: "denied"},
		{name: "auditor unavailable", err: errors.New("auditor unavailable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var checked []string
			control := New(80, func(ctx context.Context, command string) (bool, error) {
				if IsCompletion(ctx) != (len(checked) == 0) {
					t.Fatalf("unexpected completion flag for %q: %v", command, IsCompletion(ctx))
				}
				checked = append(checked, command)
				return tc.allow, tc.err
			}, nil, nil)
			control.ObserveOutput([]byte("$ "))
			var sent []string
			send := func(data []byte) error {
				text := string(data)
				sent = append(sent, text)
				switch text {
				case "echo ex":
					control.ObserveOutput(data)
				case "\t":
					if !slices.Equal(checked, []string{"echo ex"}) {
						t.Fatalf("Tab reached the PTY before authorization: checked %q", checked)
					}
					control.ObserveOutput([]byte("ample"))
				case string(control.cancelCommandByte()):
					control.ObserveOutput([]byte("\r\x1b[2K$ "))
				}
				return nil
			}
			var notices []string
			notice := func(data []byte) error {
				notices = append(notices, string(data))
				return nil
			}
			if err := control.Write(t.Context(), []byte("\techo ex\t\r"), send, notice); err != nil {
				t.Fatal(err)
			}
			wantSent := []string{"echo ex", string(control.cancelCommandByte())}
			wantChecked := []string{"echo ex"}
			if tc.allow {
				wantSent = []string{"echo ex", "\t", "\r"}
				wantChecked = append(wantChecked, "echo example")
				if len(notices) != 0 {
					t.Fatalf("unexpected notices %q", notices)
				}
			} else if runtime.GOOS == "windows" {
				wantSent = []string{"echo ex"}
				if !slices.Equal(notices, []string{"\a"}) {
					t.Fatalf("denied Tab moved the cursor: %q", notices)
				}
			} else if len(notices) != 1 || !strings.Contains(notices[0], "$ echo ex\r\n"+commandDenied+"\r\n$ ") {
				t.Fatalf("denial did not preserve the entered command and prompt: %q", notices)
			}
			if !slices.Equal(sent, wantSent) || !slices.Equal(checked, wantChecked) {
				t.Fatalf("sent %q, checked %q, want %q and %q", sent, checked, wantSent, wantChecked)
			}
		})
	}
}

func TestCompletionQueryPreservesCommand(t *testing.T) {
	for _, tc := range []struct {
		name        string
		frames      []string
		command     string
		splitRedraw bool
		deny        bool
	}{
		{name: "decline", frames: []string{"n", "\r"}, command: "l"},
		{name: "decline and submit together", frames: []string{"n\r"}, command: "l"},
		{name: "enter during redraw", frames: []string{"n\r"}, command: "l", splitRedraw: true},
		{name: "keep typing", frames: []string{"n", "s\r"}, command: "ls"},
		{name: "quit pager", frames: []string{"y", "q\r"}, command: "l"},
		{name: "submission denied", frames: []string{"n\r"}, command: "l", deny: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var checked []string
				control := New(80, func(ctx context.Context, command string) (bool, error) {
					checked = append(checked, command)
					return IsCompletion(ctx) || !tc.deny, nil
				}, nil, nil)
				control.ObserveOutput([]byte("$ "))
				var sent, notices strings.Builder
				send := func(data []byte) error {
					sent.Write(data)
					switch string(data) {
					case "l", "s":
						control.ObserveOutput(data)
					case "\t":
						if len(checked) == 1 {
							control.ObserveOutput([]byte("\a"))
						} else {
							control.ObserveOutput([]byte("\r\nDisplay all 225 possibilities? (y or n)"))
						}
					case "n":
						if tc.splitRedraw {
							control.ObserveOutput([]byte("\r"))
							time.AfterFunc(10*time.Millisecond, func() { control.ObserveOutput([]byte("\n$ l")) })
						} else {
							control.ObserveOutput([]byte("\r\n$ l"))
						}
					case "y":
						control.ObserveOutput([]byte("\r\nld  less  ls\r\n--More--"))
					case "q":
						control.ObserveOutput([]byte("\r\x1b[K\r$ l"))
					case "\x03":
						control.ObserveOutput([]byte("^C\r\n$ "))
					}
					return nil
				}
				notice := func(data []byte) error {
					notices.Write(data)
					return nil
				}
				for _, frame := range append([]string{"l", "\t", "\t"}, tc.frames...) {
					if err := control.Write(t.Context(), []byte(frame), send, notice); err != nil {
						t.Fatal(err)
					}
				}
				wantSent := "l\t\t" + strings.Join(tc.frames, "")
				if tc.deny {
					wantSent = strings.TrimSuffix(wantSent, "\r") + "\x03"
					if !strings.Contains(notices.String(), commandDenied) {
						t.Fatalf("missing denial, got %q", notices.String())
					}
				} else if notices.Len() != 0 {
					t.Fatalf("unexpected notice %q", notices.String())
				}
				if sent.String() != wantSent || !slices.Equal(checked, []string{"l", "l", tc.command}) {
					t.Fatalf("sent %q, checked %q, want %q and final audit of %q", sent.String(), checked, wantSent, tc.command)
				}
			})
		})
	}
}

func TestSplitCRLFBeforeInteractiveMode(t *testing.T) {
	for _, tc := range []struct {
		name, continuation string
		want               []string
	}{
		{"paired LF alone", "\n", []string{"vim", "\r", "\n"}},
		{"paired LF before another key", "\nq", []string{"vim", "\r", "q", "\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			control := New(80, func(context.Context, string) (bool, error) {
				return true, nil
			}, nil, func() bool { return true })
			control.ObserveOutput([]byte("$ "))
			var sent []string
			send := func(data []byte) error {
				text := string(data)
				sent = append(sent, text)
				switch text {
				case "vim":
					control.ObserveOutput(data)
				case "\r":
					control.ObserveOutput([]byte("\r\n\x1b[?1049h"))
				}
				return nil
			}
			notice := func(data []byte) error {
				t.Fatalf("unexpected notice %q", data)
				return nil
			}
			for _, frame := range []string{"vim\r", tc.continuation, "\n"} {
				if err := control.Write(t.Context(), []byte(frame), send, notice); err != nil {
					t.Fatal(err)
				}
			}
			if !slices.Equal(sent, tc.want) {
				t.Fatalf("sent %q, want %q", sent, tc.want)
			}
		})
	}
}

func TestResizeDoesNotRestoreAnchorAfterWrapping(t *testing.T) {
	control := New(80, func(_ context.Context, command string) (bool, error) {
		t.Fatalf("audited stale echo %q after the line could have wrapped", command)
		return false, nil
	}, nil, nil)
	control.ObserveOutput([]byte("$ "))
	send := func(data []byte) error {
		switch string(data) {
		case "echo ok":
			control.ObserveOutput(data)
		case "\x03":
			control.ObserveOutput([]byte("\r\n$ "))
		default:
			t.Fatalf("unexpected PTY input %q", data)
		}
		return nil
	}
	var message []byte
	notice := func(data []byte) error {
		message = data
		return nil
	}
	if err := control.Write(t.Context(), []byte("echo ok"), send, notice); err != nil {
		t.Fatal(err)
	}
	control.Resize(8)
	control.Resize(80)
	if err := control.Write(t.Context(), []byte("\r"), send, notice); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(message), unknownInput) {
		t.Fatalf("expected an unverified-input notice, got %q", message)
	}
}
