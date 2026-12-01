package client

import "context"

// Call performs a one-shot JSON-RPC call. Use DialStream to reuse a connection
// for multiple calls, subscriptions, or interactive terminals.
func (c *Client) Call(ctx context.Context, method string, params, out any) error {
	return c.withStream(ctx, func(ctx context.Context, s *Stream) error {
		return s.Call(ctx, method, params, out)
	})
}

// withStream runs fn on a connection that lives for that one call.
func (c *Client) withStream(ctx context.Context, fn func(context.Context, *Stream) error) error {
	if c.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.timeout)
		defer cancel()
	}
	stream, err := c.DialStream(ctx, WithReconnect(0, 0), WithPingInterval(0))
	if err != nil {
		return err
	}
	defer stream.Close()
	return fn(ctx, stream)
}

// rpc performs a one-shot call and decodes the result into a T.
func (c *Client) rpc[T any](ctx context.Context, method string, params any) (T, error) {
	var out T
	err := c.Call(ctx, method, params, &out)
	return out, err
}

// rpc performs a call on the stream and decodes the result into a T.
func (s *Stream) rpc[T any](ctx context.Context, method string, params any) (T, error) {
	var out T
	err := s.Call(ctx, method, params, &out)
	return out, err
}
