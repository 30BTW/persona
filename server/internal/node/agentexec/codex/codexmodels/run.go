package codexmodels

import (
	"context"
	"os"

	"github.com/nwverse/persona/server/internal/modelhttp/sourceproxy"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/proto"
)

// Invoker answers one request via `codex exec` in a fresh directory and Codex home.
type Invoker struct{ deps modelpool.CodexRunDeps }

var _ agentexec.ModelInvoker = Invoker{}

// NewInvoker is the invoker of one node. deps builds the audited command of a launcher.
func NewInvoker(deps modelpool.CodexRunDeps) Invoker { return Invoker{deps: deps} }

func (v Invoker) Invoke(ctx context.Context, req agentexec.ModelInvokeRequest) (proto.ModelRunAnswer, error) {
	dir, err := modelpool.NewRunDir()
	if err != nil {
		return proto.ModelRunAnswer{}, err
	}
	defer os.RemoveAll(dir)
	return modelpool.RunCodexModel(sourceproxy.WithSource(ctx, sourceproxy.BackgroundSource(req.Params.Purpose)), req.Params, dir, req.Timeout, v.deps)
}
