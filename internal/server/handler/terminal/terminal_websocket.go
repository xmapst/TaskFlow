package terminal

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/coder/websocket"

	"github.com/xmapst/taskflow/api/httpx"
	"github.com/xmapst/taskflow/api/iproto"
	"github.com/xmapst/taskflow/pkg/xterm"
	"github.com/xmapst/taskflow/pkg/xterm/zmodem"
)

const terminalWSReadLimit = 3 << 20 // 3 MiB per inbound WebSocket message.

// OpenTerminal upgrades a WebShell connection after the server middleware runs.
// @Summary		连接 WebShell
// @Description	通过 WebSocket 连接终端。可用查询参数 cols、rows（各 1 至 1000）指定初始尺寸，缺省或无效时为 80x24。普通二进制帧传输终端数据，客户端使用 JSON 文本帧（cols、rows）调整尺寸。服务端宣布 {"zmodem":true}，随后发送会话须知 {"banner":"本次会话正在录像，输入的命令会逐条记入审计"}（未启用录像时文案为“未录像”）；ZMODEM 帧会经过 PTY 交给 Shell 中的 rz/sz 程序；协议流由终端审计过滤器识别并从录像文本中剔除。
// @Tags		终端
// @Param		cols query int false "初始列数（1 至 1000）"
// @Param		rows query int false "初始行数（1 至 1000）"
// @Success		101 "WebSocket 升级成功"
// @Failure		400 {string} string "WebSocket 握手参数无效"
// @Failure		401 {string} string "认证失败"
// @Failure		403 {string} string "访问被拒绝"
// @Failure		426 {string} string "需要 WebSocket 升级请求"
// @Router		/api/v1/terminal [get]
func (h *Handler) OpenTerminal(w http.ResponseWriter, r *http.Request) {
	policy, err := readCommandPolicy(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	options := &websocket.AcceptOptions{
		InsecureSkipVerify: true,
		Subprotocols:       []string{httpx.BrowserSessionProtocol},
	}
	switch {
	case policy != nil:
		options.Subprotocols = []string{commandPolicySubprotocol, httpx.BrowserSessionProtocol}
	case offersSubprotocol(r, inlineAuditSubprotocol):
		options.Subprotocols = []string{inlineAuditSubprotocol}
	}
	ws, err := websocket.Accept(w, r, options)
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ws.SetReadLimit(terminalWSReadLimit)
	s := &session{ws: ws, policy: policy}
	s.ctx, s.cancel = context.WithTimeout(r.Context(), time.Hour)
	defer s.cancel()
	if ws.Subprotocol() == inlineAuditSubprotocol {
		s.inline = newInlineAudit(ws)
		go s.inline.read(s.ctx)
	}

	h.addSession(s, r.RemoteAddr)
	defer h.removeSession(s.id)
	defer s.live.close()

	go s.keepAlive()
	if err := ws.Write(s.ctx, websocket.MessageText, []byte(`{"zmodem":true}`)); err != nil {
		slog.DebugContext(s.ctx, "WebShell ZMODEM capability announcement failed", slog.Any("error", err))
		return
	}

	var recording *replayFile
	if h.ReplayDir != "" {
		recording, err = h.newReplayFile()
		if err != nil {
			slog.Warn("open WebShell recording", slog.Any("error", err))
			_ = ws.Close(websocket.StatusInternalError, "terminal recording failed")
			return
		}
		s.replayID = recording.id
	}
	if err := ws.Write(s.ctx, websocket.MessageText, bannerFrame(recording != nil)); err != nil {
		slog.DebugContext(s.ctx, "WebShell banner failed", slog.Any("error", err))
		if recording != nil {
			_ = recording.finish(true)
		}
		return
	}
	opts := []xterm.Option{xterm.WithCommandAuditor(s.auditCommand), xterm.WithFileAuditor(s.auditFile)}
	if cols, rows, ok := initialSize(r); ok {
		opts = append(opts, xterm.WithSize(cols, rows))
	}
	var sink io.Writer = &s.live
	if recording != nil {
		sink = io.MultiWriter(recording, &s.live)
	}
	opts = append(opts, xterm.WithRecording(sink))
	err = xterm.Run(s.ctx, s, opts...)
	if recording != nil {
		if finishErr := recording.finish(!errors.Is(err, xterm.ErrRecording)); finishErr != nil {
			slog.Warn("finalize WebShell recording", slog.Any("error", finishErr))
		}
	}
	if errors.Is(err, zmodem.ErrFileRejected) {
		slog.InfoContext(s.ctx, "WebShell ZMODEM transfer rejected", slog.String("session_id", s.id), slog.Any("error", err))
		return
	}
	if err != nil && s.ctx.Err() == nil && websocket.CloseStatus(err) == -1 {
		slog.Warn("WebShell session ended with an error", slog.Any("error", err))
		_ = ws.Close(websocket.StatusInternalError, "terminal session failed")
	}
}

// maxTerminalDim bounds a client-supplied dimension; it matches the limit for
// later resize messages.
const maxTerminalDim = 1000

// bannerFrame is the JSON text frame announcing the session policy right after
// the connection opens. The wording follows what the server actually does:
// commands are always audited, the recording depends on the replay directory.
func bannerFrame(recording bool) []byte {
	text := "本次会话正在录像，输入的命令会逐条记入审计"
	if !recording {
		text = "本次会话未录像，输入的命令仍会逐条记入审计"
	}
	frame, _ := json.Marshal(struct {
		Banner string `json:"banner"`
	}{text})
	return frame
}

// initialSize reads the browser's terminal size from the cols and rows query
// parameters. Both must be present and within 1..maxTerminalDim; otherwise the
// default size applies, so a stale or hostile client cannot break the session.
func initialSize(r *http.Request) (cols, rows int16, ok bool) {
	q := r.URL.Query()
	c, errC := strconv.Atoi(q.Get("cols"))
	n, errR := strconv.Atoi(q.Get("rows"))
	if errC != nil || errR != nil || c < 1 || n < 1 || c > maxTerminalDim || n > maxTerminalDim {
		return 0, 0, false
	}
	return int16(c), int16(n), true
}

type session struct {
	live     liveCast
	id       string
	info     iproto.WebShellSession
	inline   *inlineAudit
	policy   *commandPolicy
	replayID string
	ctx      context.Context
	cancel   context.CancelFunc
	ws       *websocket.Conn
}

func (s *session) keepAlive() {
	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			ping, stop := context.WithTimeout(s.ctx, 5*time.Second)
			err := s.ws.Ping(ping)
			stop()
			if err != nil {
				s.cancel()
				return
			}
		}
	}
}

func (s *session) OnReceive(ctx context.Context) (xterm.Input, error) {
	if s.inline != nil {
		return s.inline.receive(ctx)
	}
	for {
		kind, data, err := s.ws.Read(ctx)
		if err != nil {
			slog.DebugContext(ctx, "WebShell WebSocket read stopped", slog.Int("close_code", int(websocket.CloseStatus(err))),
				slog.Int("read_limit_bytes", terminalWSReadLimit), slog.Any("error", err))
			return xterm.Input{}, err
		}
		if input, ok := terminalInput(kind, data); ok {
			return input, nil
		}
	}
}

func terminalInput(kind websocket.MessageType, data []byte) (xterm.Input, bool) {
	if kind == websocket.MessageBinary {
		if len(data) > 0 && data[0] == 0 {
			return xterm.Input{Data: data[1:], Transfer: true}, true
		}
		return xterm.Input{Data: data}, true
	}
	var size struct{ Cols, Rows int16 }
	if json.Unmarshal(data, &size) == nil && size.Cols >= 1 && size.Rows >= 1 && size.Cols <= maxTerminalDim && size.Rows <= maxTerminalDim {
		return xterm.Input{Cols: size.Cols, Rows: size.Rows}, true
	}
	return xterm.Input{}, false
}

func (s *session) OnSend(ctx context.Context, data []byte) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return s.ws.Write(ctx, websocket.MessageBinary, data)
}

// OnCancelDrained tells the browser that a cancelled ZMODEM transfer has been
// fully drained, so it can accept keyboard input again. It is a JSON text frame
// on the same WebSocket: {"zmodemCancelDone":true,"reason":"..."}.
func (s *session) OnCancelDrained(reason string) {
	payload, err := json.Marshal(struct {
		CancelDone bool   `json:"zmodemCancelDone"`
		Reason     string `json:"reason,omitempty"`
	}{true, reason})
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
	defer cancel()
	if err := s.ws.Write(ctx, websocket.MessageText, payload); err != nil {
		slog.DebugContext(s.ctx, "WebShell ZMODEM cancel notification failed", slog.Any("error", err))
	}
}

func (s *session) OnFinish(err error) {
	switch {
	case err == nil:
		_ = s.ws.Close(websocket.StatusNormalClosure, "terminal exited")
	case errors.Is(err, zmodem.ErrFileRejected):
		_ = s.ws.Close(websocket.StatusPolicyViolation, "ZMODEM file transfer rejected")
	default:
		_ = s.ws.Close(websocket.StatusInternalError, "terminal recording stopped")
	}
}
