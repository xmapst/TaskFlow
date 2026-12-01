package wsrpc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

const pollTimeout = 20 * time.Second

type subscription struct {
	id     string
	method string
	stream Stream
	ctx    context.Context
	cancel context.CancelFunc
	once   sync.Once
	busy   atomic.Bool
}

func (s *subscription) close() {
	s.once.Do(func() {
		s.cancel()
		defer func() {
			if recovered := recover(); recovered != nil {
				slog.ErrorContext(s.ctx, "websocket RPC subscription cleanup panicked", "method", s.method, "panic", recovered)
			}
		}()
		s.stream.Close()
	})
}

func adaptStream(handler StreamHandler) Handler {
	return func(c *Context) (any, error) {
		if err := c.RequireResponse(); err != nil {
			return nil, err
		}
		stream, err := handler(c)
		if err != nil {
			return nil, err
		}
		return c.Subscribe(stream)
	}
}

type SubscriptionResult struct {
	Subscription string `json:"subscription"`
}

// Subscribe returns a handle that the client uses with rpc.next.
func (c *Context) Subscribe(stream Stream) (SubscriptionResult, error) {
	if stream == nil {
		return SubscriptionResult{}, internalError()
	}
	if err := c.RequireResponse(); err != nil {
		stream.Close()
		return SubscriptionResult{}, err
	}
	conn := c.Conn
	id := "sub-" + strconv.FormatUint(conn.seq.Add(1), 10)
	ctx, cancel := context.WithCancel(conn.ctx)
	sub := &subscription{id: id, method: c.Method, stream: stream, ctx: ctx, cancel: cancel}

	conn.subMu.Lock()
	err := conn.ctx.Err()
	if err == nil && len(conn.subs) >= maxSubscriptions {
		err = &CodeError{Code: ServerBusy, Msg: "too many subscriptions"}
	}
	if err == nil {
		conn.subs[id] = sub
	}
	conn.subMu.Unlock()
	if err != nil {
		sub.close()
		return SubscriptionResult{}, err
	}

	c.discard = append(c.discard, func() { conn.removeSubscription(sub) })
	return SubscriptionResult{Subscription: id}, nil
}

func (s *subscription) read() (value any, idle bool, err error) {
	ctx, cancel := context.WithTimeout(s.ctx, pollTimeout)
	defer cancel()
	value, err = s.stream.Next(ctx)
	// Some streams use EOF to report cancellation. A poll timeout leaves
	// the stream available for the next request, including its read position.
	if errors.Is(ctx.Err(), context.DeadlineExceeded) &&
		(errors.Is(err, io.EOF) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)) {
		return nil, true, nil
	}
	return value, false, err
}

func (r *Router) nextSubscription(c *Context) (any, error) {
	if err := c.RequireResponse(); err != nil {
		return nil, err
	}
	var params SubscriptionResult
	if err := c.Bind(&params); err != nil {
		return nil, err
	}
	conn := c.Conn
	conn.subMu.Lock()
	sub := conn.subs[params.Subscription]
	conn.subMu.Unlock()
	if sub == nil {
		return nil, subscriptionNotFound(params.Subscription)
	}
	if !sub.busy.CompareAndSwap(false, true) {
		return nil, InvalidParamsError(errors.New("subscription already has a pending read"))
	}
	keep := false
	defer func() {
		if !keep {
			conn.removeSubscription(sub)
		}
		sub.busy.Store(false)
	}()
	if err := sub.ctx.Err(); err != nil {
		return nil, err
	}
	value, idle, err := sub.read()
	if cancelErr := sub.ctx.Err(); cancelErr != nil {
		return nil, cancelErr
	}
	switch {
	case idle:
		keep = true
		return struct {
			Idle bool `json:"idle"`
		}{true}, nil
	case err == nil:
		keep = true
		c.discard = append(c.discard, func() { conn.removeSubscription(sub) })
		return struct {
			Data any `json:"data"`
		}{value}, nil
	case errors.Is(err, io.EOF):
		return struct {
			Done bool `json:"done"`
		}{true}, nil
	default:
		return nil, err
	}
}

func (c *Conn) removeSubscription(sub *subscription) {
	c.subMu.Lock()
	if c.subs[sub.id] == sub {
		delete(c.subs, sub.id)
	}
	c.subMu.Unlock()
	sub.close()
}

func (r *Router) unsubscribe(c *Context) (any, error) {
	var params SubscriptionResult
	if err := c.Bind(&params); err != nil {
		return nil, err
	}
	conn := c.Conn
	conn.subMu.Lock()
	sub := conn.subs[params.Subscription]
	delete(conn.subs, params.Subscription)
	conn.subMu.Unlock()
	if sub == nil {
		return nil, subscriptionNotFound(params.Subscription)
	}
	sub.close()
	return nil, nil
}

func subscriptionNotFound(id string) error {
	return InvalidParamsError(fmt.Errorf("subscription not found: %s", id))
}

func (c *Conn) closeSubscriptions() {
	c.subMu.Lock()
	subs := c.subs
	c.subs = nil
	c.subMu.Unlock()
	for _, sub := range subs {
		sub.close()
	}
}
