package zmodem

import (
	"bytes"
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

var zmodemSequence atomic.Uint64

const (
	readlinePromptStart = "\x1b[?2004h"
	// ZMODEM aborts on five consecutive CAN. Ten are sent because a peer can
	// swallow part of the run while switching protocol readers; the backspaces
	// erase the CANs a peer echoes. Both numbers only add redundancy.
	cancelSequence = "\x18\x18\x18\x18\x18\x18\x18\x18\x18\x18" + "\b\b\b\b\b\b\b\b\b\b"
	// A retry carries no backspaces: it only runs while the peer is silent, so
	// there is no echo to erase, and it must not edit a shell line.
	cancelRetry = "\x18\x18\x18\x18\x18\x18\x18\x18\x18\x18"
)

// Bounds of the drain that follows a browser cancel. Output is discarded and
// keyboard input is held back until the peer acknowledges, so every exit that
// does not depend on the peer must be time-based.
const (
	cancelOutputSettle = 250 * time.Millisecond // silence that proves the shell is back, with job control
	cancelBlindSettle  = time.Second            // same, when the platform cannot report job control
	cancelDrainTimeout = 5 * time.Second        // hard cap; the peer is not coming back
	cancelResendEvery  = 500 * time.Millisecond
	cancelResendMax    = 3
)

// Reasons a canceled transfer stops draining; reported to SetOnDrained.
const (
	DrainPeerCAN = "peer_can" // the peer echoed its own cancellation
	DrainPrompt  = "prompt"   // the shell printed its prompt
	DrainSettled = "settled"  // the peer is gone and the PTY went quiet
	DrainTimeout = "timeout"  // nothing above happened in time
	DrainClosed  = "closed"   // the stream was finished
)

// Stream observes the PTY output to keep protocol bytes out of recordings.
// With an auditor, it also holds each sender offer until authorized.
type Stream struct {
	mu                sync.Mutex
	parser            *ZmodemParser
	pending           []byte
	can               int
	oo                int
	closed            bool
	drainingCancel    bool
	cancelCAN         int
	cancelPadding     bool
	cancelPrompt      int
	cancelLastOutput  time.Time
	cancelStarted     time.Time
	cancelGen         uint64 // distinguishes drains, so a stale timer does nothing
	cancelResends     int
	cancelTimer       *time.Timer
	childInForeground func() bool
	write             func([]byte) error
	onDrained         func(reason string)
	drained           []string
	now               func() time.Time
	resendEvery       time.Duration

	auditSink Auditor
	audit     fileAudit
	gate      *offerGate
	blocked   error

	id                  uint64
	started             time.Time
	direction           string
	fromPTY, fromClient int64
	dropReason          string

	idleTimeout time.Duration
}

// DefaultIdleTimeout is how long an active transfer may stay silent before
// browser frames are dropped.
const DefaultIdleTimeout = 2 * time.Minute

// SetIdleTimeout changes the silence limit of an active transfer; d <= 0
// restores DefaultIdleTimeout. Call it before the stream is shared.
func (z *Stream) SetIdleTimeout(d time.Duration) {
	z.mu.Lock()
	defer z.mu.Unlock()
	z.idleTimeout = d
}

// SetChildInForeground supplies the PTY's job-control check for identifying
// the shell prompt after a canceled transfer. Set it before using the stream.
func (z *Stream) SetChildInForeground(check func() bool) {
	z.childInForeground = check
}

// SetCancelWriter supplies a function that writes raw bytes to the PTY, used to
// repeat the cancellation while a canceled peer stays silent. It may be called
// from a timer goroutine.
func (z *Stream) SetCancelWriter(write func([]byte) error) {
	z.mu.Lock()
	defer z.mu.Unlock()
	z.write = write
}

// SetOnDrained registers a callback for the end of a post-cancel drain, with
// one of the Drain* reasons. It runs outside the stream lock, in order, and
// before the output that follows the drain is published.
func (z *Stream) SetOnDrained(fn func(reason string)) {
	z.mu.Lock()
	defer z.mu.Unlock()
	z.onDrained = fn
}

// NewStream creates a classifier and input gate for one terminal session.
func NewStream() *Stream {
	return &Stream{parser: New(), now: time.Now, resendEvery: cancelResendEvery}
}

// NewAuditedStream additionally reports protocol-observed per-file outcomes.
// The sink runs synchronously outside parser locks; calls can be concurrent.
func NewAuditedStream(sink Auditor) *Stream {
	z := NewStream()
	z.auditSink = sink
	if sink != nil {
		z.parser.observeHeader = func(h *ZmodemHeader) { z.auditHeader(z.direction == TypeDownload, h.Type) }
		z.parser.observeOffer = func(info *ZFileInfo) {
			if z.direction == TypeDownload {
				z.auditOffer(info)
			}
		}
	}
	return z
}

// logEnd logs the end of a transfer. Called with mu held. Counts describe
// protocol traffic, not file size.
func (z *Stream) logEnd(reason string) {
	if !slog.Default().Enabled(context.Background(), slog.LevelDebug) {
		return
	}
	slog.Debug("WebShell ZMODEM transfer ended", slog.Uint64("transfer_id", z.id), slog.String("direction", z.direction),
		slog.String("reason", reason), slog.Int64("pty_bytes_observed", z.fromPTY), slog.Int64("client_bytes_accepted", z.fromClient),
		slog.Int64("elapsed_ms", time.Since(z.started).Milliseconds()))
}

// Output returns the bytes allowed to reach the browser and the text to record.
func (z *Stream) Output(data []byte) (forward, text []byte, err error) {
	z.mu.Lock()
	defer z.unlockAndPublish()
	if z.blocked != nil {
		return nil, nil, z.blocked
	}
	if z.closed {
		return data, data, nil
	}
	if z.drainingCancel || z.cancelPadding {
		data = z.drainCanceledOutput(data)
		if len(data) == 0 {
			return nil, nil, nil
		}
	}
	if z.parser.IsStartSession() {
		return z.outputTransfer(data)
	}
	// 快路径：握手头以 ZPAD 开头，没有残留前缀且本块不含 ZPAD，就不可能是握手
	// (也不可能以握手前缀结尾)，原样透传，避免对每个输出块做拷贝和扫描。
	if len(z.pending) == 0 && bytes.IndexByte(data, ZPAD) < 0 {
		return data, data, nil
	}
	raw := data
	previous := len(z.pending) // Earlier prefix bytes have already reached the browser.
	data = append(z.pending, data...)
	z.pending = nil
	var plain []byte
	prefix := HexHeaderPrefix
	for len(data) > 0 {
		i := bytes.Index(data, prefix)
		if i < 0 {
			for n := min(len(prefix)-1, len(data)); n > 0; n-- {
				if bytes.HasSuffix(data, prefix[:n]) {
					z.pending = bytes.Clone(data[len(data)-n:])
					data = data[:len(data)-n]
					break
				}
			}
			return raw, append(plain, data...), nil
		}
		plain = append(plain, data[:i]...)
		data = data[i:]
		h, end, ok := DecodeHexFrameHeader(data)
		if !ok && len(data) < 64 && bytes.IndexByte(data, '\n') < 0 && bytes.IndexByte(data, 0x8a) < 0 {
			z.pending = bytes.Clone(data)
			return raw, plain, nil
		}
		if ok && (h.Type == ZRQINIT || h.Type == ZRINIT) {
			z.can, z.oo = 0, 0
			z.id, z.started = zmodemSequence.Add(1), time.Now()
			z.direction = TypeDownload
			if h.Type == ZRINIT {
				z.direction = TypeUpload
			}
			z.startFileAudit()
			z.fromPTY, z.fromClient, z.dropReason = int64(end+1), 0, ""
			slog.Debug("WebShell ZMODEM PTY handshake detected", slog.Uint64("transfer_id", z.id),
				slog.String("direction", z.direction), slog.String("frame", FrameType(h.Type).String()), slog.Int("bytes", len(data)))
			z.parser.Parse(data[:end+1])
			wire, trailing, err := z.outputTransfer(data[end+1:])
			if err != nil {
				return nil, nil, err
			}
			n := len(plain) + end + 1 - previous
			return append(bytes.Clone(raw[:n]), wire...), append(plain, trailing...), nil
		}
		plain = append(plain, data[0])
		data = data[1:]
	}
	return raw, plain, nil
}

// startDrain begins discarding output after a browser cancel. Called with mu held.
func (z *Stream) startDrain() {
	z.stopDrainTimer()
	now := z.now()
	z.drainingCancel, z.cancelPadding = true, false
	z.cancelCAN, z.cancelPrompt, z.cancelResends = 0, 0, 0
	z.cancelStarted, z.cancelLastOutput = now, now
	z.cancelGen++
	z.scheduleTick()
}

// endDrain leaves the drain for the given reason. Called with mu held; the
// callback runs when the lock is released.
func (z *Stream) endDrain(reason string) {
	z.stopDrainTimer()
	z.drainingCancel = false
	if reason != DrainPeerCAN {
		z.cancelPadding = false
	}
	slog.Debug("WebShell ZMODEM cancel drain ended", slog.Uint64("transfer_id", z.id), slog.String("reason", reason),
		slog.Int64("elapsed_ms", z.now().Sub(z.cancelStarted).Milliseconds()), slog.Int("resends", z.cancelResends))
	z.drained = append(z.drained, reason)
}

func (z *Stream) stopDrainTimer() {
	if z.cancelTimer != nil {
		z.cancelTimer.Stop()
		z.cancelTimer = nil
	}
}

// drainExpired reports why a drain no longer needs to wait for the peer, or "".
// Called with mu held.
func (z *Stream) drainExpired() string {
	now := z.now()
	if now.Sub(z.cancelStarted) >= cancelDrainTimeout {
		return DrainTimeout
	}
	silence := now.Sub(z.cancelLastOutput)
	switch {
	case z.childInForeground == nil:
		// Without job control a silent PTY is the only evidence available.
		if silence >= cancelBlindSettle {
			return DrainSettled
		}
	case silence >= cancelOutputSettle && !z.childInForeground():
		return DrainSettled
	}
	return ""
}

func (z *Stream) scheduleTick() {
	gen := z.cancelGen
	z.cancelTimer = time.AfterFunc(z.resendEvery, func() { z.cancelTick(gen) })
}

// cancelTick ends an expired drain without waiting for input or output, and
// repeats the cancellation a few times while the peer stays silent.
func (z *Stream) cancelTick(gen uint64) {
	z.mu.Lock()
	if gen != z.cancelGen || !z.drainingCancel || z.closed {
		z.mu.Unlock()
		return
	}
	var resend []byte
	if reason := z.drainExpired(); reason != "" {
		z.endDrain(reason)
	} else {
		// Only while the job is provably alive: without job control, or once
		// it is gone, a CAN could land in a shell that is already prompting.
		if z.write != nil && z.childInForeground != nil && z.childInForeground() &&
			z.cancelResends < cancelResendMax && z.now().Sub(z.cancelLastOutput) >= z.resendEvery {
			z.cancelResends++
			resend = []byte(cancelRetry)
		}
		z.scheduleTick()
	}
	write := z.write
	z.unlockAndPublish()
	if resend != nil {
		if err := write(resend); err != nil {
			slog.Debug("WebShell ZMODEM cancel resend failed", slog.Any("error", err))
		}
	}
}

// drainCanceledOutput drains in-flight protocol bytes up to the peer's
// cancellation reply. The CAN sequence and its padding can span PTY reads or
// share a read with shell text.
func (z *Stream) drainCanceledOutput(data []byte) []byte {
	if z.drainingCancel {
		if z.now().Sub(z.cancelStarted) >= cancelDrainTimeout {
			z.endDrain(DrainTimeout)
			return data
		}
		z.cancelLastOutput = z.now()
		// The peer acknowledges with CAN, but five in a row is all that is
		// required: lrzsz answers with eight plus backspaces, which the
		// padding strip below removes.
		// Readline re-enables bracketed paste before displaying its prompt.
		// Some peers return control to the shell without writing CAN back.
		for i, b := range data {
			if b == CAN {
				z.cancelCAN++
			} else {
				z.cancelCAN = 0
			}
			if z.cancelCAN == len(AbortSession) {
				z.endDrain(DrainPeerCAN)
				z.cancelPadding = true
				data = data[i+1:]
				break
			}
			if b != readlinePromptStart[z.cancelPrompt] {
				z.cancelPrompt = 0
			}
			if b == readlinePromptStart[z.cancelPrompt] {
				z.cancelPrompt++
			}
			if z.cancelPrompt == len(readlinePromptStart) {
				z.cancelPrompt = 0
				if z.childInForeground == nil || !z.childInForeground() {
					z.endDrain(DrainPrompt)
					return append([]byte(readlinePromptStart), data[i+1:]...)
				}
			}
		}
		if z.drainingCancel {
			return nil
		}
	}
	for len(data) > 0 && (data[0] == CAN || data[0] == '\b') {
		data = data[1:]
	}
	z.cancelPadding = len(data) == 0
	return data
}

func (z *Stream) idleLimit() time.Duration {
	if z.idleTimeout > 0 {
		return z.idleTimeout
	}
	return DefaultIdleTimeout
}

func (z *Stream) outputTransfer(data []byte) (wire, text []byte, err error) {
	z.fromPTY += int64(len(data))
	wire = data
	if z.gate != nil && z.direction == TypeDownload {
		wire, err = z.filterOffer(data)
		if err != nil {
			return nil, nil, err
		}
	}
	if len(wire) == 0 {
		return wire, nil, nil
	}
	text = z.parser.Parse(wire)
	if !z.parser.IsStartSession() {
		reason := "pty_finished"
		if z.parser.AbnormalFinish {
			reason = "pty_abnormal_finish"
		}
		z.endPTYAudit(reason)
		z.logEnd(reason)
	}
	return wire, text, nil
}

func (z *Stream) endPTYAudit(reason string) {
	z.gate = nil
	if z.parser.ConsumeLastAbort() {
		z.finishFileAudit(FileAborted, "pty_cancel")
	} else {
		z.finishFileAudit(FileIncomplete, reason)
	}
	z.audit.client = ZSession{}
}

// Finish closes observation and returns a partial unclassified handshake prefix.
func (z *Stream) Finish() []byte {
	z.mu.Lock()
	defer z.unlockAndPublish()
	if z.closed {
		return nil
	}
	z.closed = true
	z.gate = nil
	if z.drainingCancel {
		z.endDrain(DrainClosed)
	}
	z.finishFileAudit(FileIncomplete, "terminal_session_closed")
	z.audit.client = ZSession{}
	if z.parser.IsStartSession() {
		z.logEnd("terminal_session_closed")
	} else if len(z.pending) > 0 {
		slog.Debug("WebShell ZMODEM incomplete PTY handshake at close", slog.Int("bytes", len(z.pending)))
	}
	pending := z.pending
	z.pending = nil
	return pending
}

// Accept returns only the portion to forward to the PTY. Bytes after a
// recognized end marker must not ride the transfer path back to the shell.
// canceled reports a browser-initiated cancellation of the active transfer.
func (z *Stream) Accept(data []byte) ([]byte, bool, error) {
	z.mu.Lock()
	defer z.unlockAndPublish()
	return z.accept(data)
}

// AcceptTerminal routes unmarked input through the same gate while a transfer
// is active. Outside a transfer the caller must use ordinary command control.
func (z *Stream) AcceptTerminal(data []byte) (handled bool, forward []byte, canceled bool, err error) {
	z.mu.Lock()
	defer z.unlockAndPublish()
	if z.drainingCancel {
		// A shell without bracketed paste may be back at its prompt without
		// a protocol reply. Resume input once the PTY has stopped emitting
		// transfer data, or the drain has run out of time.
		reason := z.drainExpired()
		if reason == "" {
			return true, nil, false, nil
		}
		z.endDrain(reason)
	}
	if z.gate == nil && z.blocked == nil {
		return false, nil, false, nil
	}
	forward, canceled, err = z.accept(data)
	return true, forward, canceled, err
}

func (z *Stream) accept(data []byte) (forward []byte, canceled bool, err error) {
	if z.blocked != nil {
		return nil, false, z.blocked
	}
	if z.closed || len(data) == 0 {
		return nil, false, nil
	}
	reason := ""
	if !z.parser.IsStartSession() {
		reason = "no_active_pty_handshake"
	} else if z.parser.IsExpired(time.Now(), z.idleLimit()) {
		reason = "idle_deadline_exceeded"
		z.finishFileAudit(FileIncomplete, reason)
		z.audit.client = ZSession{}
	}
	if reason != "" {
		if z.dropReason != reason {
			z.dropReason = reason
			slog.Debug("WebShell ZMODEM browser frame dropped", slog.Uint64("transfer_id", z.id),
				slog.String("reason", reason), slog.Int("bytes", len(data)))
		}
		return nil, false, nil
	}
	defer func() {
		if !canceled && z.gate != nil && z.direction == TypeUpload {
			forward, err = z.filterOffer(forward)
			if err != nil {
				return
			}
		}
		if z.fromClient == 0 {
			slog.Debug("WebShell ZMODEM first browser frame accepted", slog.Uint64("transfer_id", z.id),
				slog.String("direction", z.direction), slog.Int("bytes", len(forward)))
		}
		z.fromClient += int64(len(forward))
		if z.auditSink != nil {
			z.audit.client.consume(forward)
		}
		if canceled {
			z.gate = nil
			z.finishFileAudit(FileAborted, "browser_cancel")
			z.audit.client = ZSession{}
			z.logEnd("browser_cancel")
		} else if !z.parser.IsStartSession() {
			z.gate = nil
			z.finishFileAudit(FileIncomplete, "browser_final_oo")
			z.audit.client = ZSession{}
			z.logEnd("browser_final_oo")
		}
	}()
	z.parser.MarkActive()
	awaitingEnd := z.parser.AwaitingUploadEnd()
	for i, b := range data {
		if b == 0x18 {
			z.can++
		} else {
			z.can = 0
		}
		if z.can == len(AbortSession) {
			z.parser.Abort()
			z.startDrain()
			// The peer can consume a CAN while switching protocol readers.
			return []byte(cancelSequence), true, nil
		}
		if awaitingEnd && b == 'O' {
			z.oo++
			if z.oo == 2 {
				z.parser.Parse([]byte("OO"))
				return data[:i+1], false, nil
			}
		} else {
			z.oo = 0
		}
	}
	return data, false, nil
}
