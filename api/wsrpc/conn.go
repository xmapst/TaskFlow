package wsrpc

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/xmapst/taskflow/api"
)

const (
	// maxPending bounds the unordered calls running at once on a connection.
	// A call over the limit is answered with ServerBusy; the connection stays up.
	maxPending = 128
	// maxSubscriptions bounds the open subscriptions of a connection. Each one
	// holds a stream, and each can have one rpc.next long poll pending, which is
	// why polls get slots of their own and cannot crowd out ordinary calls.
	maxSubscriptions = 64
	// maxBatch bounds the entries of one batch request.
	maxBatch = 100
	// maxFrames bounds the frames whose responses are not yet written. A peer
	// that exceeds it is not reading its responses and is disconnected.
	maxFrames = maxPending + maxSubscriptions + 16
	// maxFrameSize is the largest accepted frame. The biggest legitimate request
	// is terminal.input: 3 MiB of data, which is 4 MiB as base64.
	maxFrameSize = 5 << 20
	// maxFrameBytes bounds the request bytes in flight across all frames.
	maxFrameBytes = 32 << 20
	writeTimeout  = 10 * time.Second
	pingInterval  = 30 * time.Second
)

type Conn struct {
	ws      *websocket.Conn
	router  *Router
	ctx     context.Context
	cancel  context.CancelFunc
	frames  chan struct{}
	pending chan struct{}
	polls   chan struct{}
	inBytes atomic.Int64
	done    chan struct{}
	host    string
	remote  string
	seq     atomic.Uint64
	work    sync.WaitGroup

	subMu sync.Mutex
	subs  map[string]*subscription
}

func newConn(r *http.Request, ws *websocket.Conn, router *Router) *Conn {
	ctx, cancel := context.WithCancel(r.Context())
	return &Conn{
		ws: ws, router: router, ctx: ctx, cancel: cancel,
		frames:  make(chan struct{}, maxFrames),
		pending: make(chan struct{}, maxPending), polls: make(chan struct{}, maxSubscriptions),
		done: make(chan struct{}),
		host: r.Host, remote: r.RemoteAddr, subs: make(map[string]*subscription),
	}
}

func (c *Conn) Context() context.Context { return c.ctx }
func (c *Conn) Host() string             { return c.host }
func (c *Conn) RemoteAddr() string       { return c.remote }
func (c *Conn) Done() <-chan struct{}    { return c.done }

// Notify sends a JSON-RPC notification to the client and waits for the write.
func (c *Conn) Notify(method string, params any) error {
	if method == "" {
		return errors.New("missing notification method")
	}
	request := Request{JSONRPC: Version, Method: method}
	if params != nil {
		data, err := json.Marshal(params, api.JSONDuration)
		if err != nil {
			return err
		}
		request.Params = data
		if kind := request.Params.Kind(); kind != jsontext.KindBeginObject && kind != jsontext.KindBeginArray {
			return errors.New("notification params must be an object or array")
		}
	}
	data, err := json.Marshal(request)
	if err != nil {
		return err
	}
	return c.writeMessage(data)
}

func (c *Conn) writeMessage(data []byte) error {
	ctx, cancel := context.WithTimeout(c.ctx, writeTimeout)
	defer cancel()
	// coder/websocket serializes concurrent writes with its own lock; the
	// context only bounds the wait. A canceled write closes the connection.
	if err := c.ws.Write(ctx, websocket.MessageText, data); err != nil {
		c.Close()
		return err
	}
	return nil
}

func (c *Conn) serve() {
	defer close(c.done)
	c.ws.SetReadLimit(maxFrameSize)
	c.work.Go(c.heartbeat)
	defer func() {
		c.Close()
		c.closeSubscriptions()
		_ = c.ws.CloseNow()
		c.work.Wait()
	}()
	for {
		kind, data, err := c.ws.Read(c.ctx)
		if err != nil {
			return
		}
		units := len(data)
		if !c.acquireFrame(units) {
			// The peer floods requests without reading responses.
			return
		}
		if kind != websocket.MessageText {
			c.finishFrame([]dispatchResult{{response: c.encodeResponse(NewErrorResponse(nil, c.invalidRequest()))}}, false, units)
			continue
		}
		c.dispatchMessage(data, units)
	}
}

// acquireFrame reserves a frame slot and units bytes of the in-flight budget.
func (c *Conn) acquireFrame(units int) bool {
	select {
	case c.frames <- struct{}{}:
	default:
		return false
	}
	if c.inBytes.Add(int64(units)) > maxFrameBytes {
		c.releaseFrame(units)
		return false
	}
	return true
}

func (c *Conn) releaseFrame(units int) {
	c.inBytes.Add(-int64(units))
	<-c.frames
}

func (c *Conn) heartbeat() {
	ticker := time.NewTicker(pingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-ticker.C:
			// Control frames can run alongside the serialized application writes.
			ctx, cancel := context.WithTimeout(c.ctx, writeTimeout)
			err := c.ws.Ping(ctx)
			cancel()
			if err != nil {
				c.Close()
				return
			}
		}
	}
}

// Close cancels the connection and schedules cleanup. Done closes after cleanup.
func (c *Conn) Close() { c.cancel() }
