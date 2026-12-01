package wsrpc

import (
	"context"
	"errors"
	"fmt"
)

const (
	ParseError     = -32700
	InvalidRequest = -32600
	MethodNotFound = -32601
	InvalidParams  = -32602
	InternalError  = -32603
	ServerErrorMin = -32099
	ServerErrorMax = -32000
	// ServerBusy reports that a per-connection limit was reached. The request
	// was not run, so the caller may retry it later.
	ServerBusy = -32001
)

type CodeError struct {
	Code int
	Msg  string
	Data any
}

func (e *CodeError) Error() string { return e.Msg }

// UserError marks err's text as safe to show to the client. Errors that are
// not marked are reported as a generic internal error and only logged, so
// paths, SQL and other internals never reach the peer.
func UserError(err error) error {
	if err == nil {
		return nil
	}
	return &CodeError{Code: ServerErrorMax, Msg: err.Error()}
}

// UserErrorf is UserError for a formatted message.
func UserErrorf(format string, args ...any) error {
	return &CodeError{Code: ServerErrorMax, Msg: fmt.Sprintf(format, args...)}
}

// RPCError converts err to its wire form. Only *Error and *CodeError values
// keep their text; anything else becomes a generic internal error.
func RPCError(err error) *Error {
	rpcErr, _ := publicError(err)
	return rpcErr
}

// publicError reports whether the wire error was written for the client. A
// false result means err carries internal detail the caller should log.
func publicError(err error) (*Error, bool) {
	if err == nil {
		return nil, true
	}
	if rpc, ok := errors.AsType[*Error](err); ok {
		return rpc, true
	}
	if coded, ok := errors.AsType[*CodeError](err); ok {
		return &Error{Code: coded.Code, Message: coded.Msg, Data: coded.Data}, true
	}
	switch {
	case errors.Is(err, context.Canceled):
		return &Error{Code: ServerErrorMax, Message: "request canceled"}, true
	case errors.Is(err, context.DeadlineExceeded):
		return &Error{Code: ServerErrorMax, Message: "request timed out"}, true
	}
	return internalError(), false
}

func InvalidParamsError(err error) error {
	if err == nil {
		return &CodeError{Code: InvalidParams, Msg: "invalid params"}
	}
	return &CodeError{Code: InvalidParams, Msg: err.Error()}
}
