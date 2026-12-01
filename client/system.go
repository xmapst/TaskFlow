package client

import (
	"context"
	"net/http"
	
	"github.com/xmapst/taskflow/api"
	"github.com/xmapst/taskflow/api/iproto"
)

// System returns the worker pool size and the host resource metrics. Resizing
// the pool is a stream call: see Stream.ResizePool.
func (c *Client) System(ctx context.Context) (*iproto.SSystemConfig, error) {
	return c.rpc[*iproto.SSystemConfig](ctx, api.RPCMethodSystemGet, nil)
}

// Version returns the server build information.
func (c *Client) Version(ctx context.Context) (*iproto.SVersion, error) {
	return c.rpc[*iproto.SVersion](ctx, api.RPCMethodVersionGet, nil)
}

// Healthz returns the server health report.
func (c *Client) Healthz(ctx context.Context) (*iproto.SHealthyz, error) {
	return c.rpc[*iproto.SHealthyz](ctx, api.RPCMethodHealthGet, nil)
}

// Heartbeat succeeds when the server answers its liveness probe.
func (c *Client) Heartbeat(ctx context.Context) error {
	return c.Call(ctx, api.RPCMethodPing, nil, nil)
}

// Callback sends a typed callback envelope to the server.
func (c *Client) Callback(ctx context.Context, callback iproto.Callback) error {
	body, err := c.marshal(callback)
	if err != nil {
		return err
	}
	return c.callHTTP(ctx, http.MethodPost, "/api/v1/callback", nil, body, "application/json")
}
