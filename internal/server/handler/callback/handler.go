package callback

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"io"
	"net/http"

	"github.com/xmapst/taskflow/api/iproto"
)

// Handler maps callback kinds to their processors. Configure it before
// serving requests. Processors return ErrInvalidPayload for invalid input.
type Handler map[string]func(context.Context, jsontext.Value) error

var ErrInvalidPayload = errors.New("invalid callback payload")

// ServeHTTP dispatches a callback payload to the processor for its kind.
// @Summary 接收通用回调
// @Description 根据 kind 分发 payload。审批回调使用 kind=approval。
// @Tags 回调
// @Accept json
// @Param callback body iproto.Callback true "通用回调"
// @Success 204 "无响应体"
// @Failure 400 "回调格式错误"
// @Failure 503 "回调服务不可用"
// @Router /api/v1/callback [post]
// @Router /api/v1/callback [put]
func (h Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	callback, err := iproto.DecodeCallback(body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	handler, ok := h[callback.Kind]
	if !ok {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if err := handler(r.Context(), callback.Payload); err != nil {
		if errors.Is(err, ErrInvalidPayload) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
