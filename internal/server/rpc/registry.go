package rpc

import (
	"runtime"

	"github.com/xmapst/taskflow/api"
	"github.com/xmapst/taskflow/api/iproto"
	"github.com/xmapst/taskflow/api/wsrpc"
	"github.com/xmapst/taskflow/pkg/utility"
)

// Registrar adds a service's methods to the server's shared router.
type Registrar interface {
	RegisterRPC(*wsrpc.Router) error
}

func Register(router *wsrpc.Router, services ...Registrar) error {
	if err := router.Handle(api.RPCMethodVersionGet, version); err != nil {
		return err
	}
	if err := router.Handle(api.RPCMethodHealthGet, health); err != nil {
		return err
	}
	for _, service := range services {
		if err := service.RegisterRPC(router); err != nil {
			return err
		}
	}
	return nil
}

func version(ctx *wsrpc.Context) (any, error) {
	if err := ctx.Bind(&struct{}{}); err != nil {
		return nil, err
	}
	return &iproto.SVersion{
		Version:   utility.Version,
		BuildTime: utility.BuildTime,
		Git: &iproto.SVersionGit{
			URL:    utility.GitUrl,
			Branch: utility.GitBranch,
			Commit: utility.GitCommit,
		},
		Go: &iproto.SVersionGO{
			Version: runtime.Version(),
			OS:      runtime.GOOS,
			Arch:    runtime.GOARCH,
		},
		User: &iproto.SVersionUser{
			Name:  utility.UserName,
			Email: utility.UserEmail,
		},
	}, nil
}

func health(ctx *wsrpc.Context) (any, error) {
	if err := ctx.Bind(&struct{}{}); err != nil {
		return nil, err
	}
	return &iproto.SHealthyz{Server: ctx.Conn.Host(), Client: ctx.Conn.RemoteAddr(), State: "Running"}, nil
}
