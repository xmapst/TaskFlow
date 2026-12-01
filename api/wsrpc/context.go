package wsrpc

import (
	"context"
	"encoding/json/v2"
	"time"

	"github.com/xmapst/taskflow/api"
)

// Context carries the request and its owning connection through middleware.
type Context struct {
	context.Context
	Request *Request
	Conn    *Conn
	Method  string
	Started time.Time
	after   []func()
	discard []func()
}

func (c *Context) Bind(value any) error {
	if len(c.Request.Params) == 0 {
		return nil
	}
	if err := json.Unmarshal(c.Request.Params, value, json.RejectUnknownMembers(true), api.JSONDuration); err != nil {
		return InvalidParamsError(err)
	}
	return nil
}

// RequireResponse rejects notifications for methods that require a reply.
func (c *Context) RequireResponse() error {
	if c.Request.Notification() {
		return InvalidParamsError(nil)
	}
	return nil
}

// AfterResponse schedules work after the response is written.
// A notification schedules the work after its handler returns successfully.
func (c *Context) AfterResponse(callback func()) {
	c.after = append(c.after, callback)
}

// Go starts connection-owned work. Call it from a handler or an AfterResponse
// callback. The work should stop when Conn.Context is canceled.
func (c *Context) Go(work func()) {
	c.Conn.work.Go(func() {
		runCallbacks(c.Conn.ctx, []func(){work})
	})
}
