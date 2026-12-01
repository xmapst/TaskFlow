package execution

import (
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
// @Description	指定任务指定步骤的执行输出。不带 offset 时返回完整快照；带 offset（已读到的最后一行行号，-1 表示从头开始）时只返回行号大于 offset 的日志，单次最多 500 行。客户端以返回的最后一行行号作为下一次的 offset 轮询；响应码为终态（成功/失败/跳过）且返回为空时表示日志已读完。服务端不主动推送。
// @Tags		步骤
// @Produce		application/json,application/yaml
// @Param		task path string true "任务名称"
// @Param		step path string true "步骤名称"
// @Param		offset query int false "已读到的最后一行行号，-1 表示从头开始；省略时返回完整快照"
// @Success		200 {object} api.Response[iproto.SStepLogsRes]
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
	code, res, err := h.readStepLog(taskName, stepName, offset)
	resp := api.WithData(res).WithCode(code)
	// 只追加消息，不能用 WithError：它会把成功码改写成失败码；err 也可能为 nil。
	if err != nil {
		resp = resp.WithMessage(err.Error())
	}
	httpx.Send(w, r, resp)
}

// readStepLog 读取步骤日志。offset 为空时返回完整快照；否则只返回行号大于
// *offset 的增量，调用方用最后一行的行号作为下一次的 offset。
func (h *Handler) readStepLog(taskName, stepName string, offset *int64) (api.Code, iproto.SStepLogsRes, error) {
	step, err := storage.Task(taskName).Step(stepName).Get()
	if err != nil {
		slog.Error(
			"step log",
			slog.String("task", taskName),
			slog.String("step", stepName),
			slog.Any("error", err),
		)
		return api.CodeFailed, nil, errors.New("step not found")
	}
	switch step.State.OrUnknown() {
	case models.StatePending:
		return api.CodePending, h.placeholderLog(offset, step.Message), errors.New(step.Message)
	case models.StatePaused:
		return api.CodePaused, h.placeholderLog(offset, "step is paused"), errors.New(step.Message)
	default:
		var latest *int64
		if offset != nil {
			// readStepLogPage 会推进游标，复制一份避免改动调用方的值。
			cursor := *offset
			latest = &cursor
		}
		res, _ := h.readStepLogPage(taskName, stepName, latest)
		return h.convertState(step.State.OrUnknown()), res, errors.New(step.Message)
	}
}

// placeholderLog 给等待中或暂停的步骤一条提示行。增量读取时没有新日志，
// 返回空，避免客户端把提示行当作真实日志推进偏移量。
func (h *Handler) placeholderLog(offset *int64, content string) iproto.SStepLogsRes {
	if offset != nil {
		return nil
	}
	return iproto.SStepLogsRes{{
		Timestamp: time.Now().UnixNano(),
		Line:      1,
		Content:   content,
	}}
}

func (h *Handler) readStepLogPage(taskName, stepName string, latestLine *int64) (res iproto.SStepLogsRes, done bool) {
	logs := storage.Task(taskName).Step(stepName).Log().List(latestLine)
	for _, v := range logs {
		if v.Content == api.ExecConsoleStart {
			continue
		}
		if v.Content == api.ExecConsoleDone {
			done = true
			continue
		}
		res = append(res, &iproto.SStepLogRes{
			Timestamp: v.Timestamp,
			Line:      *v.Line,
			Content:   v.Content,
		})
	}
	// 如果查询到有新日志，更新 latestLine 为最后一条日志的行号
	if len(logs) > 0 && latestLine != nil {
		*latestLine = *logs[len(logs)-1].Line // 更新 latestLine
	}
	return
}
