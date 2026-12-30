package client

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"iter"
	"math/rand/v2"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/xmapst/taskflow/api"
	"github.com/xmapst/taskflow/api/iproto"
	"github.com/xmapst/taskflow/api/wsrpc"
)

const (
	streamReadLimit  = 16 << 20
	defaultPingEvery = 30 * time.Second
)

// ErrStreamClosed is reported by calls and subscriptions once the Stream is
// closed, or when it lost the connection and reconnecting is disabled.
var ErrStreamClosed = errors.New("client: stream closed")

// Frame is one server frame with the payload left undecoded.
type Frame struct {
	ID       string         `json:"id"`
	Topic    string         `json:"topic"`
	Event    string         `json:"event"`
	Code     api.Code       `json:"code"`
	Message  string         `json:"message"`
	Data     jsontext.Value `json:"data"`
	rpcError *wsrpc.Error
}

// Update is one decoded subscription frame. Code carries the run state of what
// is watched (running, pending, paused, failed, ...).
type Update[T any] struct {
	Code    api.Code
	Message string
	Data    T
}

// StreamOption configures DialStream.
type StreamOption func(*Stream)

// WithReconnect sets the backoff between reconnect attempts. A max of zero
// disables reconnecting; the default is 500ms growing to 30s.
func WithReconnect(minDelay, maxDelay time.Duration) StreamOption {
	return func(s *Stream) { s.minDelay, s.maxDelay = minDelay, maxDelay }
}

// WithPingInterval sets how often the client probes the connection. Zero
// disables the probe; the default is 30 seconds.
func WithPingInterval(d time.Duration) StreamOption {
	return func(s *Stream) { s.pingEvery = d }
}

// WithConnectionHooks installs callbacks for connection state changes. Both
// run on the connection goroutine and must not block.
func WithConnectionHooks(onConnect func(reconnect bool), onDisconnect func(error)) StreamOption {
	return func(s *Stream) { s.onConnect, s.onDisconnect = onConnect, onDisconnect }
}

// Stream is the multiplexed WebSocket (/api/v1/ws): live subscriptions and
// one-shot calls over one connection that reconnects by itself and
// resubscribes. It is safe for concurrent use.
type Stream struct {
	c *Client

	minDelay, maxDelay time.Duration
	pingEvery          time.Duration
	onConnect          func(bool)
	onDisconnect       func(error)

	ctx    context.Context
	cancel context.CancelFunc
	finish chan struct{}

	mu      sync.Mutex
	conn    *websocket.Conn
	ready   chan struct{} // closed while a connection is up; replaced on loss
	subs    map[string]*Subscription
	calls   map[string]chan Frame
	opening map[string]*Subscription
	err     error // why the stream ended

	nextID atomic.Uint64
}

// DialStream connects the multiplexed stream. The first connection attempt is
// synchronous, so a wrong address or credentials fail here.
func (c *Client) DialStream(ctx context.Context, opts ...StreamOption) (*Stream, error) {
	s := &Stream{
		c:         c,
		minDelay:  500 * time.Millisecond,
		maxDelay:  30 * time.Second,
		pingEvery: defaultPingEvery,
		finish:    make(chan struct{}),
		ready:     make(chan struct{}),
		subs:      make(map[string]*Subscription),
		calls:     make(map[string]chan Frame),
		opening:   make(map[string]*Subscription),
	}
	for _, o := range opts {
		o(s)
	}
	conn, err := c.dialStream(ctx)
	if err != nil {
		return nil, err
	}
	// The stream outlives the dial context.
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.attach(conn, false)
	go s.run(conn)
	return s, nil
}

func (c *Client) dialStream(ctx context.Context) (*websocket.Conn, error) {
	ws, err := c.dialWS(ctx, "/api/v1/ws", nil, nil, nil)
	if err != nil {
		return nil, err
	}
	ws.SetReadLimit(streamReadLimit)
	return ws, nil
}

func (s *Stream) attach(conn *websocket.Conn, reconnect bool) {
	s.mu.Lock()
	s.conn = conn
	close(s.ready)
	subs := make([]*Subscription, 0, len(s.subs))
	for _, sub := range s.subs {
		subs = append(subs, sub)
	}
	s.mu.Unlock()
	if s.onConnect != nil {
		s.onConnect(reconnect)
	}
	for _, sub := range subs {
		_ = s.sendWatch(s.ctx, conn, sub)
	}
}

// run owns the connection: read until it breaks, then redial.
func (s *Stream) run(conn *websocket.Conn) {
	defer close(s.finish)
	for {
		stopPing := s.startPing(conn)
		err := s.readLoop(conn)
		stopPing()
		_ = conn.CloseNow()

		s.mu.Lock()
		s.conn = nil
		s.ready = make(chan struct{})
		for id, ch := range s.calls {
			close(ch)
			delete(s.calls, id)
		}
		clear(s.opening)
		for _, sub := range s.subs {
			if sub.cancelRead != nil {
				sub.cancelRead()
				sub.cancelRead = nil
			}
			sub.remote = ""
		}
		s.mu.Unlock()
		if s.onDisconnect != nil {
			s.onDisconnect(err)
		}
		if s.ctx.Err() != nil || s.maxDelay <= 0 {
			s.shutdown(err)
			return
		}
		next, ok := s.redial()
		if !ok {
			s.shutdown(s.ctx.Err())
			return
		}
		conn = next
		s.attach(conn, true)
	}
}

func (s *Stream) redial() (*websocket.Conn, bool) {
	delay := s.minDelay
	for {
		wait := delay + rand.N(delay/2+1)
		select {
		case <-time.After(wait):
		case <-s.ctx.Done():
			return nil, false
		}
		dialCtx, cancel := context.WithTimeout(s.ctx, 15*time.Second)
		conn, err := s.c.dialStream(dialCtx)
		cancel()
		if err == nil {
			return conn, true
		}
		var ae *APIError
		if errors.As(err, &ae) && (ae.Status == 401 || ae.Status == 403) {
			s.shutdown(err) // credentials will not fix themselves
			return nil, false
		}
		delay = min(delay*2, s.maxDelay)
	}
}

func (s *Stream) startPing(conn *websocket.Conn) (stop func()) {
	if s.pingEvery <= 0 {
		return func() {}
	}
	done := make(chan struct{})
	go func() {
		t := time.NewTicker(s.pingEvery)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				ctx, cancel := context.WithTimeout(s.ctx, s.pingEvery)
				err := conn.Ping(ctx)
				cancel()
				if err != nil {
					_ = conn.CloseNow()
					return
				}
			}
		}
	}()
	return func() { close(done) }
}

func (s *Stream) readLoop(conn *websocket.Conn) error {
	for {
		kind, data, err := conn.Read(s.ctx)
		if err != nil {
			return err
		}
		if kind != websocket.MessageText {
			continue
		}
		var msg rpcMessage
		if err := json.Unmarshal(data, &msg); err == nil && msg.Version == wsrpc.Version {
			s.dispatch(conn, msg)
		}
	}
}

type rpcMessage struct {
	Version string         `json:"jsonrpc"`
	ID      string         `json:"id"`
	Method  string         `json:"method"`
	Params  jsontext.Value `json:"params"`
	Result  jsontext.Value `json:"result"`
	Error   *wsrpc.Error   `json:"error"`
}

func (s *Stream) dispatch(conn *websocket.Conn, msg rpcMessage) {
	if msg.ID == "" {
		return // no server-initiated notifications on this connection
	}
	s.mu.Lock()
	if sub := s.opening[msg.ID]; sub != nil {
		delete(s.opening, msg.ID)
		var ack struct {
			Subscription string `json:"subscription"`
		}
		err := json.Unmarshal(msg.Result, &ack)
		active := s.subs[sub.id] == sub
		if active && msg.Error == nil && err == nil && ack.Subscription != "" {
			sub.remote = ack.Subscription
			ctx, cancel := context.WithCancel(s.ctx)
			sub.cancelRead = cancel
			s.mu.Unlock()
			go sub.pull(ctx, conn, ack.Subscription)
			return
		}
		s.mu.Unlock()
		if msg.Error != nil && active {
			sub.end(rpcAPIError(msg.Error))
		} else if active {
			sub.end(errors.New("client: invalid subscription result"))
		} else if ack.Subscription != "" {
			_ = s.sendOn(s.ctx, conn, wsrpc.Request{Method: api.RPCMethodUnsubscribe, Params: unsubscribeParams(ack.Subscription)})
		}
		return
	}
	ch := s.calls[msg.ID]
	delete(s.calls, msg.ID)
	s.mu.Unlock()
	if ch != nil {
		ch <- Frame{ID: msg.ID, Event: "result", Data: msg.Result, rpcError: msg.Error}
		close(ch)
	}
}

func rpcAPIError(err *wsrpc.Error) error {
	if err == nil {
		return errors.New("client: subscription failed")
	}
	code := api.CodeFailed
	if err.Code == -32004 {
		code = api.CodeNoData
	}
	return &APIError{Code: code, Message: err.Message, rpcErr: err}
}

// shutdown ends the stream and everything attached to it.
func (s *Stream) shutdown(err error) {
	s.mu.Lock()
	if s.err == nil {
		if err == nil || errors.Is(err, context.Canceled) {
			err = ErrStreamClosed
		}
		s.err = err
	}
	subs := s.subs
	s.subs = make(map[string]*Subscription)
	s.mu.Unlock()
	s.cancel()
	for _, sub := range subs {
		sub.finish(s.err)
	}
}

// Close ends the stream, all subscriptions and pending calls.
func (s *Stream) Close() error {
	s.shutdown(ErrStreamClosed)
	s.mu.Lock()
	conn := s.conn
	s.mu.Unlock()
	if conn != nil {
		_ = conn.Close(websocket.StatusNormalClosure, "")
	}
	<-s.finish
	return nil
}

// Done is closed when the stream has ended for good.
func (s *Stream) Done() <-chan struct{} { return s.finish }

// Err is why the stream ended, or nil while it runs.
func (s *Stream) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func (s *Stream) newID() string { return strconv.FormatUint(s.nextID.Add(1), 36) }

func (s *Stream) waitReady(ctx context.Context) (*websocket.Conn, error) {
	for {
		s.mu.Lock()
		conn, ready, err := s.conn, s.ready, s.err
		s.mu.Unlock()
		if err != nil {
			return nil, err
		}
		if conn != nil {
			return conn, nil
		}
		select {
		case <-ready:
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-s.finish:
			return nil, s.Err()
		}
	}
}

func (s *Stream) sendOn(ctx context.Context, conn *websocket.Conn, req wsrpc.Request) error {
	req.JSONRPC = wsrpc.Version
	data, err := json.Marshal(req)
	if err != nil {
		return err
	}
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return conn.Write(wctx, websocket.MessageText, data)
}

func (s *Stream) Notify(ctx context.Context, method string, params any) error {
	raw, err := s.rawParams(params)
	if err != nil {
		return err
	}
	conn, err := s.waitReady(ctx)
	if err != nil {
		return err
	}
	return s.sendOn(ctx, conn, wsrpc.Request{Method: method, Params: raw})
}

func requestID(id string) jsontext.Value { return jsontext.Value(strconv.Quote(id)) }

func (s *Stream) rawParams(params any) (jsontext.Value, error) {
	if params == nil {
		return jsontext.Value("{}"), nil
	}
	b, err := s.c.marshal(params)
	if err != nil {
		return nil, err
	}
	return jsontext.Value(b), nil
}

// Call invokes a server method and decodes its result into out (nil to
// discard). A failing call returns *APIError.
func (s *Stream) Call(ctx context.Context, method string, params, out any) error {
	raw, err := s.rawParams(params)
	if err != nil {
		return err
	}
	return s.callRPC(ctx, method, raw, out)
}

func (s *Stream) callRPC(ctx context.Context, method string, raw jsontext.Value, out any) error {
	conn, err := s.waitReady(ctx)
	if err != nil {
		return err
	}
	return s.callOn(ctx, conn, method, raw, out)
}

func (s *Stream) callOn(ctx context.Context, conn *websocket.Conn, method string, raw jsontext.Value, out any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	id := s.newID()
	ch := make(chan Frame, 1)
	s.mu.Lock()
	if s.conn != conn || s.err != nil {
		s.mu.Unlock()
		return ErrStreamClosed
	}
	s.calls[id] = ch
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.calls, id)
		s.mu.Unlock()
	}()
	if err := s.sendOn(ctx, conn, wsrpc.Request{ID: requestID(id), Method: method, Params: raw}); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		_ = conn.CloseNow()
		return fmt.Errorf("client: send %s: %w", method, errors.Join(ErrStreamClosed, err))
	}
	select {
	case f, ok := <-ch:
		if !ok {
			return fmt.Errorf("client: connection lost during %s: %w", method, ErrStreamClosed)
		}
		if f.rpcError != nil {
			return rpcAPIError(f.rpcError)
		}
		if out == nil || len(f.Data) == 0 {
			return nil
		}
		return json.Unmarshal(f.Data, out, api.JSONDuration)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Stream) Ping(ctx context.Context) (time.Duration, error) {
	start := time.Now()
	err := s.Call(ctx, api.RPCMethodPing, nil, nil)
	return time.Since(start), err
}

// Subscription is a live topic subscription delivering raw frames. Use the
// typed Watch* methods unless you need the raw payload.
type Subscription struct {
	s          *Stream
	id         string
	topic      string
	remote     string             // protected by the Stream mutex
	cancelRead context.CancelFunc // protected by the Stream mutex
	frames     chan Frame

	deliveryMu sync.Mutex
	ended      bool
	mu         sync.Mutex
	params     jsontext.Value
	err        error
	track      func(*Subscription, Frame)
}

func (s *Stream) sendWatch(ctx context.Context, conn *websocket.Conn, sub *Subscription) error {
	// Finish tracking any frame delivered by the previous connection before
	// reading the cursor for the new one.
	sub.deliveryMu.Lock()
	sub.mu.Lock()
	params := sub.params
	sub.mu.Unlock()
	sub.deliveryMu.Unlock()
	id := s.newID()
	s.mu.Lock()
	if s.conn != conn || s.subs[sub.id] != sub {
		s.mu.Unlock()
		return ErrStreamClosed
	}
	sub.remote = ""
	s.opening[id] = sub
	s.mu.Unlock()
	err := s.sendOn(ctx, conn, wsrpc.Request{ID: requestID(id), Method: sub.topic, Params: params})
	if err != nil {
		s.mu.Lock()
		delete(s.opening, id)
		s.mu.Unlock()
	}
	return err
}

func unsubscribeParams(id string) jsontext.Value {
	data, _ := json.Marshal(map[string]string{"subscription": id})
	return data
}

func (sub *Subscription) pull(ctx context.Context, conn *websocket.Conn, remote string) {
	params := unsubscribeParams(remote)
	for ctx.Err() == nil {
		var result struct {
			Data jsontext.Value `json:"data"`
			Idle bool           `json:"idle"`
			Done bool           `json:"done"`
		}
		err := sub.s.callOn(ctx, conn, api.RPCMethodNext, params, &result)
		if err != nil || result.Done {
			sub.endRead(conn, remote, err)
			return
		}
		if result.Idle {
			continue
		}
		frame := Frame{ID: sub.id, Topic: sub.topic, Event: "update", Data: result.Data}
		// system.watch 的数据带 {code,message,data} 包络，需要拆开
		if sub.topic == api.RPCTopicSystem {
			var value Frame
			if err := json.Unmarshal(result.Data, &value); err != nil {
				sub.endRead(conn, remote, err)
				_ = sub.s.sendOn(sub.s.ctx, conn, wsrpc.Request{Method: api.RPCMethodUnsubscribe, Params: params})
				return
			}
			frame.Code, frame.Message, frame.Data = value.Code, value.Message, value.Data
		}
		sub.deliver(ctx, frame)
	}
}

func (sub *Subscription) endRead(conn *websocket.Conn, remote string, err error) {
	s := sub.s
	s.mu.Lock()
	if s.conn != conn || s.subs[sub.id] != sub || sub.remote != remote || errors.Is(err, ErrStreamClosed) {
		s.mu.Unlock()
		return
	}
	delete(s.subs, sub.id)
	sub.cancelRead()
	s.mu.Unlock()
	sub.finish(err)
}

func (sub *Subscription) deliver(ctx context.Context, f Frame) {
	sub.deliveryMu.Lock()
	defer sub.deliveryMu.Unlock()
	if sub.ended || ctx.Err() != nil {
		return
	}
	select {
	case sub.frames <- f:
		if sub.track != nil {
			sub.track(sub, f)
		}
	case <-ctx.Done():
	}
}

// end finishes the subscription and unregisters it.
func (sub *Subscription) end(err error) {
	sub.s.mu.Lock()
	if sub.s.subs[sub.id] == sub {
		delete(sub.s.subs, sub.id)
		if sub.cancelRead != nil {
			sub.cancelRead()
		}
	}
	sub.s.mu.Unlock()
	sub.finish(err)
}

func (sub *Subscription) finish(err error) {
	sub.deliveryMu.Lock()
	defer sub.deliveryMu.Unlock()
	if sub.ended {
		return
	}
	sub.mu.Lock()
	sub.err = err
	sub.mu.Unlock()
	sub.ended = true
	close(sub.frames)
}

// Frames returns the delivery channel. The next update is pulled after the
// consumer reads the current frame.
func (sub *Subscription) Frames() <-chan Frame { return sub.frames }

// Err is why the subscription ended; nil for a normal end or while it runs.
func (sub *Subscription) Err() error {
	sub.mu.Lock()
	defer sub.mu.Unlock()
	return sub.err
}

// Close unsubscribes.
func (sub *Subscription) Close(ctx context.Context) error {
	s := sub.s
	s.mu.Lock()
	conn, remote := s.conn, sub.remote
	if s.subs[sub.id] == sub {
		delete(s.subs, sub.id)
		if sub.cancelRead != nil {
			sub.cancelRead()
		}
	} else {
		remote = ""
	}
	s.mu.Unlock()
	sub.finish(nil)
	if conn == nil || remote == "" {
		return nil
	}
	return s.sendOn(ctx, conn, wsrpc.Request{Method: api.RPCMethodUnsubscribe, Params: unsubscribeParams(remote)})
}

// next waits for a frame; ok is false when the subscription is over.
func (sub *Subscription) next(ctx context.Context) (Frame, bool, error) {
	select {
	case f, ok := <-sub.frames:
		if !ok {
			return Frame{}, false, sub.Err()
		}
		return f, true, nil
	case <-ctx.Done():
		return Frame{}, false, ctx.Err()
	}
}

// Subscribe opens a subscription to a topic with the given params.
func (s *Stream) Subscribe(ctx context.Context, topic string, params any) (*Subscription, error) {
	return s.subscribe(ctx, topic, params, nil)
}

// Watch opens a server stream and resubscribes when the connection returns.
func (s *Stream) Watch(ctx context.Context, method string, params any) (*Subscription, error) {
	return s.Subscribe(ctx, method, params)
}

func (s *Stream) subscribe(ctx context.Context, topic string, params any, track func(*Subscription, Frame)) (*Subscription, error) {
	raw, err := s.rawParams(params)
	if err != nil {
		return nil, err
	}
	sub := &Subscription{
		s: s, id: s.newID(), topic: topic, params: raw, track: track,
		frames: make(chan Frame),
	}
	conn, err := s.waitReady(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if s.err != nil {
		err := s.err
		s.mu.Unlock()
		return nil, err
	}
	s.subs[sub.id] = sub
	s.mu.Unlock()
	if err := s.sendWatch(ctx, conn, sub); err != nil {
		sub.end(err)
		return nil, err
	}
	return sub, nil
}

// Feed is a typed subscription.
type Feed[T any] struct{ sub *Subscription }

// Subscription exposes the raw subscription.
func (f *Feed[T]) Subscription() *Subscription { return f.sub }

// Close unsubscribes.
func (f *Feed[T]) Close(ctx context.Context) error { return f.sub.Close(ctx) }

// Err is why the feed ended; nil for a normal end.
func (f *Feed[T]) Err() error { return f.sub.Err() }

// Next returns the next update. ok is false once the feed is over, with err
// set if it ended abnormally.
func (f *Feed[T]) Next(ctx context.Context) (u Update[T], ok bool, err error) {
	fr, ok, err := f.sub.next(ctx)
	if !ok {
		return u, false, err
	}
	u.Code, u.Message = fr.Code, fr.Message
	if len(fr.Data) > 0 {
		if err := json.Unmarshal(fr.Data, &u.Data, api.JSONDuration); err != nil {
			return u, true, fmt.Errorf("client: decode %s frame: %w", fr.Topic, err)
		}
	}
	return u, true, nil
}

// All iterates over the updates until the feed ends or ctx is cancelled. An
// abnormal end is yielded once as a final error.
func (f *Feed[T]) All(ctx context.Context) iter.Seq2[Update[T], error] {
	return func(yield func(Update[T], error) bool) {
		for {
			u, ok, err := f.Next(ctx)
			if !ok {
				if err != nil {
					yield(u, err)
				}
				return
			}
			if !yield(u, err) {
				return
			}
		}
	}
}

// watch opens a subscription whose frames decode into T.
func (s *Stream) watch[T any](ctx context.Context, topic string, params any, track func(*Subscription, Frame)) (*Feed[T], error) {
	sub, err := s.subscribe(ctx, topic, params, track)
	if err != nil {
		return nil, err
	}
	return &Feed[T]{sub: sub}, nil
}

// Event is one worker event. Kind takes the iproto.Event* values.
type Event struct {
	// Seq is the position in the event stream; a jump means events were dropped.
	Seq uint64 `json:"seq"`
	// Epoch identifies the server process. Gap means history was truncated
	// or the server restarted. Refresh task state if completeness matters.
	Epoch string `json:"epoch,omitempty"`
	Gap   bool   `json:"gap,omitzero"`
	// Kind says what happened.
	Kind iproto.EventKind `json:"kind"`
	// Task is the task the event is about.
	Task string `json:"task"`
	// Step is the step the event is about; empty for task-level events.
	Step string `json:"step,omitempty"`
	// Reason explains why (an error or result message); empty when the kind
	// speaks for itself.
	Reason string `json:"reason,omitempty"`
	// At is the emission time in Unix nanoseconds.
	At int64 `json:"at"`
}

// WatchEvents follows worker events. since replays what was emitted after that
// sequence number; after a reconnect the feed resumes from the last event it
// delivered.
func (s *Stream) WatchEvents(ctx context.Context, since uint64) (*Feed[Event], error) {
	track := func(sub *Subscription, f Frame) {
		var e Event
		if json.Unmarshal(f.Data, &e) != nil {
			return
		}
		cursor := map[string]any{"since": e.Seq}
		if e.Epoch != "" {
			cursor["epoch"] = e.Epoch
		}
		raw, _ := s.rawParams(cursor)
		sub.mu.Lock()
		sub.params = raw
		sub.mu.Unlock()
	}
	return s.watch[Event](ctx, api.RPCTopicEvent, map[string]uint64{"since": since}, track)
}

// WatchSystem follows worker pool size and host metrics.
func (s *Stream) WatchSystem(ctx context.Context) (*Feed[iproto.SSystemConfig], error) {
	return s.watch[iproto.SSystemConfig](ctx, api.RPCTopicSystem, nil, nil)
}

type target struct {
	Task   string `json:"task"`
	Step   string `json:"step,omitempty"`
	Offset *int64 `json:"offset,omitempty"`
}

// CreateTask submits a task definition.
func (s *Stream) CreateTask(ctx context.Context, task *iproto.STaskReq) (*iproto.STaskCreateRes, error) {
	body, err := s.c.marshal(task)
	if err != nil {
		return nil, err
	}
	return s.createTask(ctx, "json", string(body))
}

// CreateTaskYAML submits a task definition written as YAML.
func (s *Stream) CreateTaskYAML(ctx context.Context, definition string) (*iproto.STaskCreateRes, error) {
	return s.createTask(ctx, "yaml", definition)
}

func (s *Stream) createTask(ctx context.Context, format, content string) (*iproto.STaskCreateRes, error) {
	out := new(iproto.STaskCreateRes)
	err := s.Call(ctx, api.RPCMethodTaskCreate, map[string]string{"format": format, "content": content}, out)
	return out, err
}

// ManageTask kills, pauses or resumes a task; see Client.ManageTask.
func (s *Stream) ManageTask(ctx context.Context, task string, action Action, pauseFor time.Duration) error {
	return s.Call(ctx, api.RPCMethodTaskManage, map[string]string{
		"task": task, "action": string(action), "duration": s.c.pauseValue(pauseFor),
	}, nil)
}

// ManageStep kills, pauses or resumes a step.
func (s *Stream) ManageStep(ctx context.Context, task, step string, action Action, pauseFor time.Duration) error {
	return s.Call(ctx, api.RPCMethodStepManage, map[string]string{
		"task": task, "step": step, "action": string(action), "duration": s.c.pauseValue(pauseFor),
	}, nil)
}

// DeleteTask removes a task.
func (s *Stream) DeleteTask(ctx context.Context, task string) error {
	return s.Call(ctx, api.RPCMethodTaskDelete, target{Task: task}, nil)
}

// DumpTask exports a task definition as YAML.
func (s *Stream) DumpTask(ctx context.Context, task string) (string, error) {
	var out string
	err := s.Call(ctx, api.RPCMethodTaskDump, target{Task: task}, &out)
	return out, err
}

// ResizePool changes the worker pool size. Shrinking may wait for workers to
// finish their current task, so allow the context enough time.
func (s *Stream) ResizePool(ctx context.Context, size int) error {
	return s.Call(ctx, api.RPCMethodSystemUpdate, map[string]int{"size": size}, nil)
}

// ListTasks returns one page of tasks.
func (s *Stream) ListTasks(ctx context.Context, opts ListTasksOptions) (*iproto.STaskListDetailRes, error) {
	return s.rpc[*iproto.STaskListDetailRes](ctx, api.RPCMethodTaskList, iproto.SPageReq{Page: opts.Page, Size: opts.Size, Prefix: opts.Prefix})
}

// GetTask returns a task. The result code is the run state of the task.
func (s *Stream) GetTask(ctx context.Context, task string) (*api.Response[*iproto.STaskRes], error) {
	return s.rpc[*api.Response[*iproto.STaskRes]](ctx, api.RPCMethodTaskGet, target{Task: task})
}

// ListSteps returns the steps of a task. The result code is the task state.
func (s *Stream) ListSteps(ctx context.Context, task string) (*api.Response[iproto.SStepsRes], error) {
	return s.rpc[*api.Response[iproto.SStepsRes]](ctx, api.RPCMethodStepList, target{Task: task})
}

// GetStep returns one step. The result code is the run state of the step.
func (s *Stream) GetStep(ctx context.Context, task, step string) (*api.Response[*iproto.SStepRes], error) {
	return s.rpc[*api.Response[*iproto.SStepRes]](ctx, api.RPCMethodStepGet, target{Task: task, Step: step})
}

// StepLog reads the step output; see Client.StepLog for the offset semantics.
func (s *Stream) StepLog(ctx context.Context, task, step string, offset *int64) (*api.Response[iproto.SStepLogsRes], error) {
	return s.rpc[*api.Response[iproto.SStepLogsRes]](ctx, api.RPCMethodStepLog, target{Task: task, Step: step, Offset: offset})
}

// StepLogPage reads one page of step output; see Client.StepLogPage.
func (s *Stream) StepLogPage(ctx context.Context, task, step string, offset int64) (*iproto.SStepLogPageRes, error) {
	return s.rpc[*iproto.SStepLogPageRes](ctx, api.RPCMethodStepLog, target{Task: task, Step: step, Offset: &offset})
}

// System returns the worker pool size and the host resource metrics.
func (s *Stream) System(ctx context.Context) (*iproto.SSystemConfig, error) {
	return s.rpc[*iproto.SSystemConfig](ctx, api.RPCMethodSystemGet, nil)
}

// Version returns the server build information.
func (s *Stream) Version(ctx context.Context) (*iproto.SVersion, error) {
	return s.rpc[*iproto.SVersion](ctx, api.RPCMethodVersionGet, nil)
}

// Healthz returns the server health report.
func (s *Stream) Healthz(ctx context.Context) (*iproto.SHealthyz, error) {
	return s.rpc[*iproto.SHealthyz](ctx, api.RPCMethodHealthGet, nil)
}

// ListWorkspace lists a directory of the task workspace.
func (s *Stream) ListWorkspace(ctx context.Context, task, path string) (*iproto.SFileListRes, error) {
	result, err := s.rpc[workspaceResult](ctx, api.RPCMethodWorkspaceGet, map[string]string{"task": task, "path": path})
	if err != nil {
		return nil, err
	}
	if result.Kind != "directory" {
		return nil, errors.New("client: workspace path is a file; use DownloadWorkspaceFile")
	}
	return &result.SFileListRes, nil
}

// DeleteWorkspace removes files or directories from the task workspace.
func (s *Stream) DeleteWorkspace(ctx context.Context, task string, paths ...string) error {
	if len(paths) == 0 {
		return errors.New("client: at least one path is required")
	}
	return s.Call(ctx, api.RPCMethodWorkspaceDelete, map[string]any{"task": task, "paths": paths}, nil)
}

// DownloadWorkspaceFile reads the file on demand in bounded RPC chunks over this
// stream. Closing the returned Download leaves the stream open.
func (s *Stream) DownloadWorkspaceFile(ctx context.Context, task, path string) (*Download, error) {
	r := &workspaceReader{stream: s, ctx: ctx, task: task, path: path}
	if err := s.Call(ctx, api.RPCMethodWorkspaceGet, map[string]string{"task": task, "path": path}, &r.chunk); err != nil {
		return nil, err
	}
	if r.chunk.Kind != "file" {
		return nil, errors.New("client: workspace path is a directory; use ListWorkspace")
	}
	r.buf = bytes.NewReader(r.chunk.Data)
	return &Download{Name: r.chunk.Name, ContentType: r.chunk.ContentType, Size: r.chunk.Size, ReadCloser: io.NopCloser(r)}, nil
}
