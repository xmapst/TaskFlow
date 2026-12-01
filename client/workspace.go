package client

import (
	"bytes"
	"context"
	"errors"
	"io"

	"github.com/xmapst/taskflow/api"
	"github.com/xmapst/taskflow/api/iproto"
)

type workspaceResult struct {
	iproto.WorkspaceFile
	iproto.SFileListRes
}

// Download is a workspace file being read. Close releases it.
type Download struct {
	Name        string
	ContentType string
	Size        int64
	io.ReadCloser
}

// workspaceReader pulls the file in bounded RPC chunks as the caller reads.
type workspaceReader struct {
	stream     *Stream
	ctx        context.Context
	task, path string
	chunk      workspaceResult
	buf        *bytes.Reader
}

func (r *workspaceReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for r.buf.Len() == 0 {
		if r.chunk.EOF {
			return 0, io.EOF
		}
		offset := r.chunk.Offset
		var chunk workspaceResult
		if err := r.stream.Call(r.ctx, api.RPCMethodWorkspaceGet, map[string]any{"task": r.task, "path": r.path, "offset": offset}, &chunk); err != nil {
			return 0, err
		}
		if chunk.Kind != "file" || (!chunk.EOF && chunk.Offset <= offset) {
			return 0, errors.New("client: invalid workspace file chunk")
		}
		r.chunk = chunk
		r.buf.Reset(chunk.Data)
	}
	return r.buf.Read(p)
}

// ownedStream closes the connection a download was opened on together with it.
type ownedStream struct {
	io.Reader
	stream *Stream
}

func (o ownedStream) Close() error { return o.stream.Close() }

// ListWorkspace lists a directory of the task workspace.
func (c *Client) ListWorkspace(ctx context.Context, task, path string) (list *iproto.SFileListRes, err error) {
	err = c.withStream(ctx, func(ctx context.Context, s *Stream) (err error) {
		list, err = s.ListWorkspace(ctx, task, path)
		return err
	})
	return list, err
}

// DownloadWorkspaceFile reads the file on demand over a connection of its own,
// which Close releases. Use Stream.DownloadWorkspaceFile to share a connection.
func (c *Client) DownloadWorkspaceFile(ctx context.Context, task, path string) (*Download, error) {
	stream, err := c.DialStream(ctx, WithReconnect(0, 0))
	if err != nil {
		return nil, err
	}
	download, err := stream.DownloadWorkspaceFile(ctx, task, path)
	if err != nil {
		_ = stream.Close()
		return nil, err
	}
	download.ReadCloser = ownedStream{Reader: download.ReadCloser, stream: stream}
	return download, nil
}

// DeleteWorkspace removes files or directories from the task workspace.
func (c *Client) DeleteWorkspace(ctx context.Context, task string, paths ...string) error {
	return c.withStream(ctx, func(ctx context.Context, s *Stream) error {
		return s.DeleteWorkspace(ctx, task, paths...)
	})
}
