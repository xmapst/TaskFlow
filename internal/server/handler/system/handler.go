package system

import (
	"context"
	"errors"
	"math"
	"net/http"
	"reflect"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/mem"

	"github.com/xmapst/taskflow/api"
	"github.com/xmapst/taskflow/api/httpx"
	"github.com/xmapst/taskflow/api/iproto"
	"github.com/xmapst/taskflow/api/wsrpc"
	"github.com/xmapst/taskflow/internal/chanrpc"
)

// Handler implements system endpoints.
type Handler struct{}

// GetSystemConfig 返回已应用的工作池大小及本机资源指标。
// @Summary 获取系统状态
// @Description 返回已生效的工作池大小及 CPU、内存、磁盘指标。容量单位为字节，使用率为百分比，无法读取的指标为 null。实时指标订阅走 /api/v1/ws 的 system.watch。
// @Tags 系统
// @Produce application/json,application/yaml
// @Success 200 {object} api.Response[iproto.SSystemConfig]
// @Failure 503 {string} string "工作池查询不可用或超时"
// @Router /api/v1/system [get]
func (h *Handler) GetSystemConfig(w http.ResponseWriter, r *http.Request) {
	result, err := h.snapshot(r.Context())
	if r.Context().Err() != nil {
		return
	}
	if err != nil {
		http.Error(w, "worker pool query unavailable or timed out", http.StatusServiceUnavailable)
		return
	}
	httpx.Send(w, r, api.WithData(result))
}

func (h *Handler) RegisterRPC(router *wsrpc.Router) error {
	if err := router.Handle(api.RPCMethodSystemGet, func(ctx *wsrpc.Context) (any, error) {
		if err := ctx.Bind(&struct{}{}); err != nil {
			return nil, err
		}
		return h.snapshot(ctx)
	}); err != nil {
		return err
	}
	if err := router.Handle(api.RPCMethodSystemUpdate, func(ctx *wsrpc.Context) (any, error) {
		var request iproto.WorkerPoolMessage
		if err := ctx.Bind(&request); err != nil {
			return nil, err
		}
		if err := request.Validate(); err != nil {
			return nil, wsrpc.InvalidParamsError(err)
		}
		return nil, h.resizePool(ctx, request)
	}); err != nil {
		return err
	}
	return router.Stream(api.RPCTopicSystem, func(ctx *wsrpc.Context) (wsrpc.Stream, error) {
		if err := ctx.Bind(&struct{}{}); err != nil {
			return nil, err
		}
		return h.watchSystem(), nil
	})
}

// systemWatchInterval 是 system.watch 的采样间隔。
const systemWatchInterval = 3 * time.Second

func (h *Handler) watchSystem() wsrpc.Stream {
	return &systemStream{handler: h}
}

// systemStream 定时采样系统指标，只在读数变化时返回新帧。
// 首次读取立即返回；之后每次先等待一个采样间隔。
type systemStream struct {
	handler *Handler
	last    *api.Response[*iproto.SSystemConfig]
	started bool
}

func (s *systemStream) Next(ctx context.Context) (any, error) {
	for {
		if s.started {
			timer := time.NewTimer(systemWatchInterval)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		frame := s.read(ctx)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !s.started || !s.sameReading(frame) {
			s.started = true
			s.last = frame
			return frame, nil
		}
		s.started = true
	}
}

// Close 无需清理：采样不持有超出订阅 context 生命周期的资源。
func (s *systemStream) Close() {}

// sameReading 比较两次采样的内容；时间戳每次都不同，不参与比较。
func (s *systemStream) sameReading(frame *api.Response[*iproto.SSystemConfig]) bool {
	if s.last == nil {
		return false
	}
	return s.last.Code == frame.Code &&
		s.last.Message.String() == frame.Message.String() &&
		reflect.DeepEqual(s.last.Data, frame.Data)
}

func (s *systemStream) read(ctx context.Context) *api.Response[*iproto.SSystemConfig] {
	result, err := s.handler.snapshot(ctx)
	if err != nil {
		return api.NewResult[*iproto.SSystemConfig](api.CodeNoData, nil, errors.New("暂时无法读取工作池状态"))
	}
	return api.NewResult(api.CodeSuccess, &result, nil)
}

func (h *Handler) resizePool(ctx context.Context, message iproto.WorkerPoolMessage) error {
	if err := chanrpc.Submit(ctx, message); err != nil {
		return errors.New("worker pool resize unavailable or already in progress")
	}
	return nil
}

func (h *Handler) snapshot(ctx context.Context) (iproto.SSystemConfig, error) {
	queryCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	size, err := chanrpc.Call[int](queryCtx, iproto.WorkerPoolSizeQuery{})
	cancel()
	if err != nil {
		return iproto.SSystemConfig{}, err
	}
	result := h.systemMetrics(ctx)
	result.PoolSize = size
	return result, nil
}

func (h *Handler) systemMetrics(ctx context.Context) iproto.SSystemConfig {
	result := iproto.SSystemConfig{Disks: []iproto.SSystemDisk{}}
	if count, err := cpu.CountsWithContext(ctx, true); err == nil && count > 0 {
		result.CPUCores = &count
	}
	if values, err := cpu.PercentWithContext(ctx, 200*time.Millisecond, false); err == nil && len(values) > 0 {
		result.CPUUsagePercent = h.validPercent(values[0])
	}
	if usage, err := mem.VirtualMemoryWithContext(ctx); err == nil && usage.Total != 0 {
		result.MemoryTotalBytes = &usage.Total
		result.MemoryUsedPercent = h.validPercent(usage.UsedPercent)
	}
	partitions, err := disk.PartitionsWithContext(ctx, false)
	if err != nil {
		result.Disks = nil
		return result
	}
	for _, partition := range partitions {
		if ctx.Err() != nil {
			break
		}
		entry := iproto.SSystemDisk{Device: partition.Device, Mountpoint: partition.Mountpoint, FSType: partition.Fstype}
		if usage, err := disk.UsageWithContext(ctx, partition.Mountpoint); err == nil && usage.Total != 0 {
			entry.TotalBytes = &usage.Total
			entry.UsedBytes = &usage.Used
			entry.UsedPercent = h.validPercent(usage.UsedPercent)
		}
		result.Disks = append(result.Disks, entry)
	}
	return result
}

func (h *Handler) validPercent(value float64) *float64 {
	if math.IsNaN(value) || value < 0 || value > 100 {
		return nil
	}
	return &value
}
