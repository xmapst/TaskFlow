package wsrpc

import (
	"context"
	"slices"
)

type Handler func(*Context) (any, error)
type StreamHandler func(*Context) (Stream, error)
type Middleware func(Handler) Handler

func (r *Router) Chain(middlewares ...Middleware) Middleware {
	return func(next Handler) Handler {
		for _, middleware := range slices.Backward(middlewares) {
			next = middleware(next)
		}
		return next
	}
}

// Stream supplies one update per Next call. Next returns io.EOF at the end,
// or ctx.Err() on a canceled read that consumed no update. A read canceled
// by its deadline leaves the stream ready for another read.
// Close may run concurrently with Next and must return promptly.
type Stream interface {
	Next(context.Context) (any, error)
	Close()
}
