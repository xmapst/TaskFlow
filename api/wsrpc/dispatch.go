package wsrpc

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/xmapst/taskflow/api"
)

type dispatchResult struct {
	response jsontext.Value
	after    []func()
	discard  []func()
	success  bool
}

// dispatchMessage handles one frame. units is the byte budget the frame holds;
// it is returned together with the frame slot once the frame is finished.
func (c *Conn) dispatchMessage(data []byte, units int) {
	entries, batch, err := c.messageEntries(data)
	if err != nil {
		c.finishFrame([]dispatchResult{{response: c.encodeResponse(NewErrorResponse(nil, err))}}, false, units)
		return
	}
	results := make([]dispatchResult, len(entries))
	var remaining atomic.Int64
	remaining.Store(int64(len(entries)))
	finish := func(i int, result dispatchResult) {
		results[i] = result
		if remaining.Add(-1) == 0 {
			c.finishFrame(results, batch, units)
		}
	}
	for i, entry := range entries {
		if c.ctx.Err() != nil {
			finish(i, dispatchResult{})
			continue
		}
		req, err := c.decodeRequest(entry)
		if err != nil {
			var result dispatchResult
			if err.Code != InvalidParams || !req.Notification() {
				result.response = c.encodeResponse(NewErrorResponse(req.ID, err))
			}
			finish(i, result)
			continue
		}
		handler, ordered := c.router.lookup(req.Method)
		if ordered {
			finish(i, c.invoke(req, handler))
			continue
		}
		// Long polls have their own slots so they cannot starve other calls.
		slots := c.pending
		if req.Method == api.RPCMethodNext {
			slots = c.polls
		}
		select {
		case slots <- struct{}{}:
			c.work.Go(func() {
				defer func() { <-slots }()
				finish(i, c.invoke(req, handler))
			})
		default:
			// Refuse the call instead of dropping the whole connection.
			var result dispatchResult
			if req.Notification() {
				slog.WarnContext(c.ctx, "websocket RPC notification dropped: too many calls in flight", "method", req.Method)
			} else {
				result.response = c.encodeResponse(NewErrorResponse(req.ID, &Error{Code: ServerBusy, Message: "server busy"}))
			}
			finish(i, result)
		}
	}
}

// finishFrame completes one dispatched frame. Writes run outside the reader so
// control frames and unsubscribe requests can be processed while the network is
// busy. Notifications run their callbacks inline so an ordered operation
// completes before reading the next frame.
func (c *Conn) finishFrame(results []dispatchResult, batch bool, units int) {
	for _, result := range results {
		if len(result.response) != 0 {
			c.work.Go(func() {
				defer c.releaseFrame(units)
				c.finishDispatch(results, batch)
			})
			return
		}
	}
	defer c.releaseFrame(units)
	c.finishDispatch(results, batch)
}

func (c *Conn) invoke(req Request, handler Handler) (result dispatchResult) {
	ctx := &Context{Context: c.ctx, Request: &req, Conn: c, Method: req.Method, Started: time.Now()}
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.ErrorContext(c.ctx, "websocket RPC handler panicked", "method", req.Method, "panic", recovered)
			if !req.Notification() {
				result.response = c.encodeResponse(NewErrorResponse(req.ID, internalError()))
			}
			result.after = nil
		}
		result.discard = ctx.discard
	}()

	if c.ctx.Err() != nil {
		return result
	}
	value, err := handler(ctx)
	if err != nil {
		rpcErr, public := publicError(err)
		if !public {
			slog.ErrorContext(c.ctx, "websocket RPC handler failed", "method", req.Method, "error", err)
		}
		if !req.Notification() {
			result.response = c.encodeResponse(NewErrorResponse(req.ID, rpcErr))
		}
		return result
	}
	if !req.Notification() {
		var marshalErr error
		result.response, marshalErr = json.Marshal(NewResponse(req.ID, value), api.JSONDuration)
		if marshalErr != nil {
			slog.ErrorContext(c.ctx, "encode websocket RPC result", "method", req.Method, "error", marshalErr)
			result.response = c.encodeResponse(NewErrorResponse(req.ID, internalError()))
			return result
		}
	}
	result.after = ctx.after
	result.success = true
	return result
}

func internalError() *Error {
	return &Error{Code: InternalError, Message: "internal error"}
}

// encodeResponse tolerates unencodable data attached to error objects.
func (c *Conn) encodeResponse(response Response) jsontext.Value {
	data, err := json.Marshal(response, api.JSONDuration)
	if err != nil {
		data, _ = json.Marshal(NewErrorResponse(response.ID, internalError()))
	}
	return data
}

func (c *Conn) finishDispatch(results []dispatchResult, batch bool) {
	responses := make([]jsontext.Value, 0, len(results))
	for _, result := range results {
		if len(result.response) != 0 {
			responses = append(responses, result.response)
		}
	}
	var err error
	switch {
	case len(responses) == 0:
		err = c.ctx.Err()
	case batch:
		var data []byte
		data, err = json.Marshal(responses)
		if err == nil {
			err = c.writeMessage(data)
		}
	default:
		err = c.writeMessage(responses[0])
	}
	for _, result := range results {
		if err != nil || !result.success {
			runCallbacks(c.ctx, result.discard)
			continue
		}
		runCallbacks(c.ctx, result.after)
	}
}

func runCallbacks(ctx context.Context, callbacks []func()) {
	for _, callback := range callbacks {
		func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					slog.ErrorContext(ctx, "websocket RPC callback panicked", "panic", recovered)
				}
			}()
			callback()
		}()
	}
}
