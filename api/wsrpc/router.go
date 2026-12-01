package wsrpc

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/xmapst/taskflow/api"
)

type routeEntry struct {
	handler     Handler
	middlewares []Middleware
	ordered     bool
}

// route is a handler with all middleware applied.
type route struct {
	handler Handler
	ordered bool
}

// Router maps JSON-RPC method names to handlers, with global and local middleware.
type Router struct {
	mu          sync.RWMutex
	middlewares []Middleware
	handlers    map[string]routeEntry
	routes      map[string]route // built lazily; reset when middleware changes
}

func NewRouter() *Router { return &Router{handlers: make(map[string]routeEntry)} }

func (r *Router) Use(middlewares ...Middleware) *Router {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.middlewares = append(r.middlewares, middlewares...)
	clear(r.routes)
	return r
}

func (r *Router) Handle(method string, handler Handler, middlewares ...Middleware) error {
	return r.register(method, handler, false, middlewares)
}

// HandleOrdered runs short operations serially in arrival order within a connection.
func (r *Router) HandleOrdered(method string, handler Handler, middlewares ...Middleware) error {
	return r.register(method, handler, true, middlewares)
}

func (r *Router) Stream(method string, handler StreamHandler, middlewares ...Middleware) error {
	if handler == nil {
		return errors.New("missing stream handler")
	}
	return r.Handle(method, adaptStream(handler), middlewares...)
}

func (r *Router) register(method string, handler Handler, ordered bool, middlewares []Middleware) error {
	if method == "" || strings.HasPrefix(method, api.RPCReservedPrefix) || handler == nil {
		return fmt.Errorf("invalid method registration: %q", method)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.handlers[method]; exists {
		return fmt.Errorf("duplicate method registration: %q", method)
	}
	if r.handlers == nil {
		r.handlers = make(map[string]routeEntry)
	}
	r.handlers[method] = routeEntry{handler, append([]Middleware(nil), middlewares...), ordered}
	clear(r.routes)
	return nil
}

func (r *Router) Methods() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	result := make([]string, 0, len(r.handlers))
	for name := range r.handlers {
		result = append(result, name)
	}
	sort.Strings(result)
	return result
}

type Group struct {
	router      *Router
	middlewares []Middleware
}

func (r *Router) Group(middlewares ...Middleware) *Group {
	return &Group{router: r, middlewares: append([]Middleware(nil), middlewares...)}
}

func (g *Group) Use(middlewares ...Middleware) *Group {
	g.middlewares = append(g.middlewares, middlewares...)
	return g
}

func (g *Group) Handle(method string, handler Handler, middlewares ...Middleware) error {
	return g.router.Handle(method, handler, g.chain(middlewares)...)
}

func (g *Group) HandleOrdered(method string, handler Handler, middlewares ...Middleware) error {
	return g.router.HandleOrdered(method, handler, g.chain(middlewares)...)
}

func (g *Group) Stream(method string, handler StreamHandler, middlewares ...Middleware) error {
	return g.router.Stream(method, handler, g.chain(middlewares)...)
}

func (g *Group) chain(middlewares []Middleware) []Middleware {
	return append(append([]Middleware(nil), g.middlewares...), middlewares...)
}

func (r *Router) lookup(method string) (Handler, bool) {
	r.mu.RLock()
	cached, ok := r.routes[method]
	r.mu.RUnlock()
	if ok {
		return cached.handler, cached.ordered
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	entry, ok := r.handlers[method]
	if !ok {
		switch method {
		case api.RPCMethodPing:
			entry.handler = func(*Context) (any, error) { return nil, nil }
		case api.RPCMethodNext:
			entry.handler = r.nextSubscription
		case api.RPCMethodUnsubscribe:
			entry.handler = r.unsubscribe
			entry.ordered = true
		default:
			// Unknown names are not cached: the peer chooses them.
			return func(*Context) (any, error) {
				return nil, &CodeError{Code: MethodNotFound, Msg: fmt.Sprintf("method not found: %s", method)}
			}, false
		}
	}
	middlewares := append(slices.Clone(r.middlewares), entry.middlewares...)
	built := route{handler: r.Chain(middlewares...)(entry.handler), ordered: entry.ordered}
	if r.routes == nil {
		r.routes = make(map[string]route)
	}
	r.routes[method] = built
	return built.handler, built.ordered
}

func (r *Router) Dispatch(c *Context) (any, error) {
	handler, _ := r.lookup(c.Method)
	return handler(c)
}
