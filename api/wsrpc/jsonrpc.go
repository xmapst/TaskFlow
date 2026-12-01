package wsrpc

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"

	"github.com/xmapst/taskflow/api"
)

const Version = "2.0"

// ID keeps the original JSON encoding of a string, number, or null ID.
type ID = jsontext.Value

// Request is a JSON-RPC 2.0 request. An omitted ID denotes a notification.
type Request struct {
	JSONRPC string         `json:"jsonrpc"`
	ID      ID             `json:"id,omitzero"`
	Method  string         `json:"method"`
	Params  jsontext.Value `json:"params,omitzero"`
}

func (r Request) Notification() bool { return len(r.ID) == 0 }

type Response struct {
	JSONRPC string `json:"jsonrpc"`
	ID      ID     `json:"id"`
	Result  any    `json:"result"`
	Error   *Error `json:"error,omitzero"`
}

func (r Response) MarshalJSON() ([]byte, error) {
	if len(r.ID) == 0 {
		r.ID = jsontext.Value("null")
	}
	if r.Error != nil {
		return json.Marshal(struct {
			JSONRPC string `json:"jsonrpc"`
			ID      ID     `json:"id"`
			Error   *Error `json:"error"`
		}{r.JSONRPC, r.ID, r.Error}, api.JSONDuration)
	}
	return json.Marshal(struct {
		JSONRPC string `json:"jsonrpc"`
		ID      ID     `json:"id"`
		Result  any    `json:"result"`
	}{r.JSONRPC, r.ID, r.Result}, api.JSONDuration)
}

type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitzero"`
}

func (e *Error) Error() string { return e.Message }

func NewResponse(id ID, result any) Response {
	return Response{JSONRPC: Version, ID: id, Result: result}
}

func NewErrorResponse(id ID, err *Error) Response {
	return Response{JSONRPC: Version, ID: id, Error: err}
}

// decodeRequest decodes one syntactically valid JSON value. When the request
// is invalid but carries a usable id, the returned Request keeps it so the
// error response can be matched to the call.
func (c *Conn) decodeRequest(data []byte) (Request, *Error) {
	var raw struct {
		JSONRPC jsontext.Value `json:"jsonrpc"`
		ID      jsontext.Value `json:"id"`
		Method  jsontext.Value `json:"method"`
		Params  jsontext.Value `json:"params"`
	}
	if json.Unmarshal(data, &raw) != nil {
		return Request{}, c.invalidRequest()
	}
	var req Request
	switch raw.ID.Kind() {
	case 0, jsontext.KindNull, jsontext.KindString, jsontext.KindNumber:
		req.ID = raw.ID
	default:
		return Request{}, c.invalidRequest()
	}
	if raw.JSONRPC.Kind() != jsontext.KindString || json.Unmarshal(raw.JSONRPC, &req.JSONRPC) != nil || req.JSONRPC != Version ||
		raw.Method.Kind() != jsontext.KindString || json.Unmarshal(raw.Method, &req.Method) != nil {
		return Request{ID: req.ID}, c.invalidRequest()
	}
	req.Params = raw.Params
	switch req.Params.Kind() {
	case 0, jsontext.KindBeginObject, jsontext.KindBeginArray:
	default:
		return req, &Error{Code: InvalidParams, Message: "invalid params"}
	}
	return req, nil
}

func (c *Conn) invalidRequest() *Error {
	return &Error{Code: InvalidRequest, Message: "invalid request"}
}

// messageEntries splits a frame into its requests. Validation uses the same
// strict jsontext rules as decoding, so a frame that passes here cannot fail
// later with a different kind of error. A batch is rejected as soon as it
// exceeds maxBatch entries, before the rest is read.
func (c *Conn) messageEntries(data []byte) ([]jsontext.Value, bool, *Error) {
	data = bytes.TrimSpace(data)
	parseError := &Error{Code: ParseError, Message: "parse error"}
	if len(data) == 0 || data[0] != '[' {
		if !jsontext.Value(data).IsValid() {
			return nil, false, parseError
		}
		return []jsontext.Value{data}, false, nil
	}

	dec := jsontext.NewDecoder(bytes.NewReader(data))
	if _, err := dec.ReadToken(); err != nil {
		return nil, false, parseError
	}
	var entries []jsontext.Value
	for dec.PeekKind() != ']' {
		if len(entries) == maxBatch {
			return nil, false, &Error{Code: InvalidRequest, Message: "batch too large"}
		}
		value, err := dec.ReadValue()
		if err != nil {
			return nil, false, parseError
		}
		// The decoder reuses its buffer for the next value.
		entries = append(entries, bytes.Clone(value))
	}
	if _, err := dec.ReadToken(); err != nil {
		return nil, false, parseError
	}
	if _, err := dec.ReadToken(); err != io.EOF {
		return nil, false, parseError
	}
	if len(entries) == 0 {
		return nil, false, c.invalidRequest()
	}
	return entries, true, nil
}
