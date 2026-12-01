package workspace

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/xmapst/taskflow/api"
	"github.com/xmapst/taskflow/api/httpx"
	"github.com/xmapst/taskflow/api/iproto"
	"github.com/xmapst/taskflow/api/wsrpc"
	"github.com/xmapst/taskflow/internal/storage"
)

const fileChunkSize = 256 << 10

// Handler implements workspace endpoints.
type Handler struct {
	WorkspaceDir string
}

// DeleteWorkspace 删除工作区内指定的文件或目录。
// @Summary		删除
// @Description	删除指定文件或递归删除目录。path 可重复传递以一次删除多项；单个路径失败不会中断其余路径，全部执行完后汇总失败项返回。
// @Tags		工作目录
// @Produce		application/json,application/yaml
// @Param		task path string true "任务名称"
// @Param		path query []string false "工作区相对路径，可重复传递多个" collectionFormat(multi)
// @Success		200 {object} api.Response[any]
// @Router		/api/v1/task/{task}/workspace [delete]
func (h *Handler) DeleteWorkspace(w http.ResponseWriter, r *http.Request) {
	task := r.PathValue("task")
	if task == "" {
		httpx.Send(w, r, api.WithCode[any](api.CodeNoData).WithError(errors.New("task does not exist")))
		return
	}
	paths, err := h.deletePaths(r.URL.Query()["path"])
	if err != nil {
		httpx.Send(w, r, api.WithCode[any](api.CodeNoData).WithError(err))
		return
	}
	code, err := h.removePaths(r.Context(), task, paths)
	if err != nil {
		httpx.Send(w, r, api.WithCode[any](code).WithError(err))
		return
	}
	httpx.Send(w, r, api.WithCode[any](api.CodeSuccess))
}

// GetWorkspace 列出工作区目录内容或下载文件。
// @Summary		列表或下载
// @Description	目录返回 API 包；文件直接返回字节和 Content-Disposition: attachment，Content-Type 按文件类型决定
// @Tags		工作目录
// @Produce		application/json,application/yaml,application/octet-stream
// @Param		task path string true "任务名称"
// @Param		path query string false "工作区相对路径，省略时列出根目录"
// @Success		200 {object} api.Response[iproto.SFileListRes] "目录或错误为 API 响应包；有 Content-Disposition 时为原始文件字节"
// @Header 200 {string} Content-Disposition "下载文件时返回 attachment 及文件名"
// @Router		/api/v1/task/{task}/workspace [get]
func (h *Handler) GetWorkspace(w http.ResponseWriter, r *http.Request) {
	taskName := r.PathValue("task")
	if taskName == "" {
		httpx.Send(w, r, api.WithCode[any](api.CodeNoData).WithError(errors.New("task does not exist")))
		return
	}
	root, err := h.openWorkspace(r.Context(), taskName)
	if err != nil {
		httpx.Send(w, r, api.WithCode[any](api.CodeNoData).WithError(err))
		return
	}
	defer root.Close()
	path, err := h.cleanWorkspacePath(r.URL.Query().Get("path"))
	if err != nil {
		httpx.Send(w, r, api.WithCode[any](api.CodeNoData).WithError(err))
		return
	}
	file, err := root.Open(path)
	if err != nil {
		slog.Error("operation failed", slog.Any("error", err))
		httpx.Send(w, r, api.WithCode[any](api.CodeNoData).WithError(err))
		return
	}
	defer file.Close()
	fileInfo, err := file.Stat()
	if err != nil {
		slog.Error("operation failed", slog.Any("error", err))
		httpx.Send(w, r, api.WithCode[any](api.CodeNoData).WithError(err))
		return
	}
	if !fileInfo.IsDir() {
		w.Header().Set("Content-Type", h.contentType(fileInfo.Name()))
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"", fileInfo.Name()))
		_, _ = io.Copy(w, file)
		return
	}
	infos, err := h.listDirectory(root, path, file)
	if err != nil {
		slog.Error("operation failed", slog.Any("error", err))
		httpx.Send(w, r, api.WithCode[any](api.CodeNoData).WithError(err))
		return
	}
	httpx.Send(w, r, api.WithData(infos))
}

func (h *Handler) RegisterRPC(router *wsrpc.Router) error {
	if err := router.Handle(api.RPCMethodWorkspaceGet, h.rpcGet); err != nil {
		return err
	}
	return router.Handle(api.RPCMethodWorkspaceDelete, h.rpcDelete)
}

func (h *Handler) rpcTarget(ctx *wsrpc.Context) (iproto.WorkspaceTarget, error) {
	var target iproto.WorkspaceTarget
	if err := ctx.Bind(&target); err != nil {
		return target, err
	}
	if target.Task == "" {
		return target, wsrpc.InvalidParamsError(errors.New("task is required"))
	}
	if target.Offset < 0 {
		return target, wsrpc.InvalidParamsError(errors.New("offset must be nonnegative"))
	}
	path, err := h.cleanWorkspacePath(target.Path)
	if err != nil {
		return target, wsrpc.InvalidParamsError(err)
	}
	target.Path = path
	return target, nil
}

func (h *Handler) rpcGet(ctx *wsrpc.Context) (any, error) {
	target, err := h.rpcTarget(ctx)
	if err != nil {
		return nil, err
	}
	root, err := h.openWorkspace(ctx, target.Task)
	if err != nil {
		return nil, h.workspaceError(err)
	}
	defer root.Close()
	info, err := root.Stat(target.Path)
	if err != nil {
		return nil, h.workspaceError(err)
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		return nil, wsrpc.InvalidParamsError(errors.New("workspace path must select a directory or regular file"))
	}
	file, err := root.Open(target.Path)
	if err != nil {
		return nil, h.workspaceError(err)
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil {
		return nil, h.workspaceError(err)
	}
	if !info.IsDir() {
		return h.readFileChunk(file, info, target.Offset)
	}
	if target.Offset != 0 {
		return nil, wsrpc.InvalidParamsError(errors.New("offset applies only to files"))
	}
	list, err := h.listDirectory(root, target.Path, file)
	if err != nil {
		return nil, h.workspaceError(err)
	}
	return &iproto.WorkspaceDirectory{Kind: "directory", SFileListRes: *list}, nil
}

func (h *Handler) readFileChunk(file *os.File, info os.FileInfo, offset int64) (*iproto.WorkspaceFile, error) {
	if !info.Mode().IsRegular() {
		return nil, wsrpc.InvalidParamsError(errors.New("workspace path must select a regular file"))
	}
	size := info.Size()
	if offset > size {
		return nil, wsrpc.InvalidParamsError(errors.New("offset exceeds file size"))
	}
	data := make([]byte, min(size-offset, fileChunkSize))
	n, err := file.ReadAt(data, offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, h.workspaceError(err)
	}
	next := offset + int64(n)
	return &iproto.WorkspaceFile{
		Kind:        "file",
		Name:        info.Name(),
		ContentType: h.contentType(info.Name()),
		Size:        size,
		Offset:      next,
		EOF:         next == size || errors.Is(err, io.EOF),
		Data:        data[:n],
	}, nil
}

func (h *Handler) rpcDelete(ctx *wsrpc.Context) (any, error) {
	var request struct {
		Task  string   `json:"task"`
		Paths []string `json:"paths"`
	}
	if err := ctx.Bind(&request); err != nil {
		return nil, err
	}
	if request.Task == "" {
		return nil, wsrpc.InvalidParamsError(errors.New("task is required"))
	}
	paths, err := h.deletePaths(request.Paths)
	if err != nil {
		return nil, wsrpc.InvalidParamsError(err)
	}
	code, err := h.removePaths(ctx, request.Task, paths)
	if err != nil {
		if code == api.CodeNoData {
			return nil, h.workspaceError(err)
		}
		return nil, &wsrpc.CodeError{Code: wsrpc.ServerErrorMax, Msg: err.Error(), Data: code}
	}
	return nil, nil
}

func (h *Handler) workspaceError(err error) error {
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, storage.ErrTaskNotFound) {
		return &wsrpc.CodeError{Code: -32004, Msg: err.Error(), Data: api.CodeNoData}
	}
	return &wsrpc.CodeError{Code: wsrpc.ServerErrorMax, Msg: err.Error(), Data: api.CodeFailed}
}

func (h *Handler) deletePaths(queries []string) ([]string, error) {
	if len(queries) == 0 {
		return nil, errors.New("workspace path is required")
	}
	// 先整体校验再动手：路径不合法时一个都不删，避免批量请求出现删一半的局面
	paths := make([]string, len(queries))
	for i, query := range queries {
		path, err := h.cleanWorkspacePath(query)
		if err != nil {
			return nil, err
		}
		if path == "." {
			// 空路径意味着删除整个工作区，这个动作只允许显式发起，不跟随批量请求
			return nil, errors.New("workspace path is required")
		}
		paths[i] = path
	}
	return paths, nil
}

func (h *Handler) removePaths(ctx context.Context, task string, paths []string) (api.Code, error) {
	root, err := h.openWorkspace(ctx, task)
	if err != nil {
		return api.CodeNoData, err
	}
	defer root.Close()

	// 逐项删除并收集失败项：一项删不掉不应让其余选中项留在原地
	var failures []string
	for _, path := range paths {
		if err := root.RemoveAll(path); err != nil {
			slog.ErrorContext(ctx, "remove workspace path",
				slog.String("task", task), slog.String("path", path), slog.Any("error", err))
			failures = append(failures, fmt.Sprintf("%s: %v", path, err))
		}
	}
	if len(failures) > 0 {
		return api.CodeFailed, errors.New(strings.Join(failures, "; "))
	}
	return api.CodeSuccess, nil
}

func (h *Handler) contentType(name string) string {
	if kind := mime.TypeByExtension(filepath.Ext(name)); kind != "" {
		return kind
	}
	return "application/octet-stream"
}

func (h *Handler) listDirectory(root *os.Root, path string, file *os.File) (*iproto.SFileListRes, error) {
	entries, err := file.ReadDir(-1)
	if err != nil {
		return nil, err
	}

	var infos = new(iproto.SFileListRes)
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			continue
		}
		_path := filepath.Join(path, info.Name())
		isDir := info.IsDir()
		size := info.Size()
		if info.Mode()&os.ModeSymlink != 0 {
			s, err := root.Stat(_path)
			if err == nil {
				isDir = s.IsDir()
				size = s.Size()
			}
		}
		_path = "/" + filepath.ToSlash(_path)
		infos.Files = append(infos.Files, &iproto.SFileRes{
			Name:    info.Name(),
			Path:    _path,
			Size:    size,
			Mode:    info.Mode().String(),
			ModTime: info.ModTime().UnixNano(),
			IsDir:   isDir,
		})
	}
	infos.Total = len(infos.Files)
	return infos, nil
}

// openWorkspace keeps operations rooted for their entire lifetime, avoiding
// check-then-open races when a workspace contains user-controlled symlinks.
func (h *Handler) openWorkspace(ctx context.Context, task string) (*os.Root, error) {
	workdir, err := storage.Task(task).Workspace(ctx)
	if err != nil {
		if errors.Is(err, storage.ErrTaskNotFound) {
			return nil, err
		}
		slog.ErrorContext(ctx, "look up workspace task", slog.String("task", task), slog.Any("error", err))
		return nil, errors.New("could not look up task workspace")
	}
	root, err := os.OpenRoot(h.WorkspaceDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.OpenRoot(workdir)
}

// cleanWorkspacePath normalises a path relative to the task workspace.
//
// Directory listings expose paths beginning with '/'; these are relative to
// the task workspace, not absolute paths on the server. An empty path means the
// workspace root itself and is returned as ".".
func (h *Handler) cleanWorkspacePath(path string) (string, error) {
	path = strings.TrimLeft(path, "/")
	if path == "" {
		return ".", nil
	}
	if !filepath.IsLocal(path) || strings.ContainsAny(path, "\\:") {
		return "", errors.New("invalid workspace path")
	}
	for part := range strings.SplitSeq(path, "/") {
		if part == ".." {
			return "", errors.New("invalid workspace path")
		}
	}
	return filepath.Clean(path), nil
}
