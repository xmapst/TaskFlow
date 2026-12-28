package execution

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/xmapst/taskflow/api"
	"github.com/xmapst/taskflow/api/httpx"
)

// DeleteTask 删除指定任务。
// @Summary		删除
// @Description	仅允许删除已结束的任务。等待、运行或暂停中的任务需先终止。
// @Tags		任务
// @Produce		application/json,application/yaml
// @Param		task path string true "任务名称"
// @Success		200 {object} api.Response[any]
// @Router		/api/v1/task/{task} [delete]
func (h *Handler) DeleteTask(w http.ResponseWriter, r *http.Request) {
	taskName := r.PathValue("task")
	if taskName == "" {
		httpx.Send(w, r, api.WithCode[any](api.CodeNoData).WithError(errors.New("task does not exist")))
		return
	}
	err := h.deleteTask(taskName)
	if err != nil {
		slog.Error(
			"operation failed",
			slog.Any("error", err),
		)
		httpx.Send(w, r, api.WithCode[any](api.CodeFailed).WithError(err))
		return
	}
	httpx.Send(w, r, api.WithCode[any](api.CodeSuccess))
}

func (h *Handler) deleteTask(taskName string) error {
	return h.store.Task(taskName).Remove()
}
