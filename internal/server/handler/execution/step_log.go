package execution

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/xmapst/taskflow/api"
	"github.com/xmapst/taskflow/api/httpx"
	"github.com/xmapst/taskflow/api/iproto"
	"github.com/xmapst/taskflow/internal/storage"
	"github.com/xmapst/taskflow/internal/storage/models"
)

// GetStepLog 返回指定步骤的日志，支持按偏移量增量读取。
// @Summary		日志
// @Description	指定任务指定步骤的执行输出。不带 offset 时返回完整快照；带 offset（已读到的最后一行行号，-1 表示从头开始）时只返回行号大于 offset 的日志，单次最多 500 行。以 nextOffset 为下一轮 offset，done 为 true 表示步骤已结束且日志已读完。读取失败时保留原 offset 重试。
// @Tags		步骤
// @Produce		application/json,application/yaml
// @Param		task path string true "任务名称"
// @Param		step path string true "步骤名称"
// @Param		offset query int false "已读到的最后一行行号，-1 表示从头开始；省略时返回完整快照"
// @Success		200 {object} iproto.SStepLogPageRes
// @Failure 500 {string} string "日志读取失败"
// @Router		/api/v1/task/{task}/step/{step}/log [get]
func (h *Handler) GetStepLog(w http.ResponseWriter, r *http.Request) {
	taskName := r.PathValue("task")
	stepName := r.PathValue("step")
	if taskName == "" || stepName == "" {
		httpx.Send(w, r, api.WithCode[any](api.CodeNoData).WithError(errors.New("task or step does not exist")))
		return
	}
	var offset *int64
	if raw := r.URL.Query().Get("offset"); raw != "" {
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || value < -1 {
			httpx.Send(w, r, api.WithCode[any](api.CodeFailed).WithError(errors.New("offset must be an integer not less than -1")))
			return
		}
		offset = &value
	}
	page, err := h.readStepLog(r.Context(), taskName, stepName, offset)
	if err != nil {
		slog.ErrorContext(r.Context(), "read step log", slog.String("task", taskName),
			slog.String("step", stepName), slog.Any("error", err))
		http.Error(w, "could not read step log", http.StatusInternalServerError)
		return
	}
	// Preserve the default HTTP status message when the step has none.
	if len(page.Message) == 0 {
		page.WithCode(page.Code)
	}
	httpx.Send(w, r, page)
}

// A failed query must never produce a successful empty page: existing readers
// treat that as EOF for a terminal step.
func (h *Handler) readStepLog(ctx context.Context, taskName, stepName string, offset *int64) (*iproto.SStepLogPageRes, error) {
	task := h.store.Task(taskName)
	step, err := task.Step(stepName).GetContext(ctx)
	if errors.Is(err, storage.ErrNotFound) {
		return &iproto.SStepLogPageRes{
			Response: *api.NewResult[iproto.SStepLogsRes](api.CodeFailed, nil, errors.New("step not found")),
		}, nil
	}
	if err != nil {
		return nil, err
	}

	lines, more, err := task.StepFor(step).Log().Output(ctx, offset)
	if err != nil {
		return nil, err
	}
	state := step.State.OrUnknown()
	if offset == nil && len(lines) == 0 {
		switch state {
		case models.StatePending:
			lines = placeholderLog(step.Message)
		case models.StatePaused:
			lines = placeholderLog("step is paused")
		}
	}

	page := &iproto.SStepLogPageRes{
		Response: *api.NewResult(h.convertState(state), lines, errors.New(step.Message)),
	}
	if offset != nil {
		next := *offset
		if len(lines) > 0 {
			next = lines[len(lines)-1].Line
		}
		terminal := state == models.StateStopped || state == models.StateFailed || state == models.StateSkipped
		page.NextOffset = &next
		page.Done = new(terminal && !more)
	}
	return page, nil
}

// placeholderLog describes a step whose snapshot has no output yet.
func placeholderLog(content string) iproto.SStepLogsRes {
	return iproto.SStepLogsRes{{
		Timestamp: time.Now().UnixNano(),
		Line:      1,
		Content:   content,
	}}
}
