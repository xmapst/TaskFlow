package execution

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/xmapst/taskflow/api"
	"github.com/xmapst/taskflow/api/httpx"
	"github.com/xmapst/taskflow/api/iproto"
	"github.com/xmapst/taskflow/internal/storage"
	"github.com/xmapst/taskflow/internal/storage/models"
)

// GetTask 返回指定任务的详情。
// @Summary		详情
// @Description	获取任务详情；服务端不主动推送，需要实时状态时由客户端轮询
// @Tags		任务
// @Produce		application/json,application/yaml
// @Param		task path string true "任务名称"
// @Success		200 {object} api.Response[iproto.STaskRes]
// @Router		/api/v1/task/{task} [get]
func (h *Handler) GetTask(w http.ResponseWriter, r *http.Request) {
	taskName := r.PathValue("task")
	if taskName == "" {
		httpx.Send(w, r, api.WithCode[any](api.CodeNoData).WithError(errors.New("task does not exist")))
		return
	}
	code, task, err := h.queryTask(r.Context(), taskName)
	if err != nil {
		httpx.Send(w, r, api.WithCode[any](code).WithError(err))
		return
	}
	w.Header().Set(iproto.XTaskState, task.State)

	httpx.Send(w, r, api.WithData(task).WithCode(code).WithMessage(task.Message))
}

func (h *Handler) queryTask(ctx context.Context, taskName string) (api.Code, *iproto.STaskRes, error) {
	db := h.store.Task(taskName)
	task, err := db.GetContext(ctx)
	if errors.Is(err, storage.ErrNotFound) {
		return api.CodeNoData, nil, errors.New("task not found")
	}
	if err != nil {
		slog.Error(
			"task detail",
			slog.String("task", taskName),
			slog.Any("error", err),
		)
		return api.CodeFailed, nil, errors.New("could not read task")
	}

	data := &iproto.STaskRes{
		Name:    task.Name,
		Workdir: task.Workdir,
		Cleanup: task.Cleanup,
		State:   models.StateMap[task.State.OrUnknown()],
		Message: task.Message,
		Timeout: task.Timeout,
		Time: &iproto.STimeRes{
			Start: task.STimeStr(),
			End:   task.ETimeStr(),
		},
	}
	envs, err := db.Env().Load(ctx)
	if err != nil {
		return api.CodeFailed, nil, err
	}
	for _, env := range envs {
		data.Env = append(data.Env, &iproto.SEnv{
			Name:   env.Name,
			Value:  env.Value,
			Secret: env.Secret,
		})
	}

	groups, err := db.StepCounts(ctx)
	if err != nil {
		return api.CodeFailed, nil, err
	}
	for _, count := range groups {
		data.Count += count
	}
	data.Message = h.generateStateMessage(data.Message, groups)
	return h.convertState(task.State.OrUnknown()), data, nil
}
