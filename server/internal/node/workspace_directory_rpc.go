package node

import (
	"context"
	"encoding/json"
)

type workspaceResolveParams struct {
	Path string `json:"path"`
}

type workspaceCreateParams struct {
	Path             string   `json:"path"`
	Name             string   `json:"name"`
	DesktopApp       string   `json:"desktop_app"`
	IdempotencyKey   string   `json:"idempotency_key"`
	CreateDirectory  bool     `json:"create_directory"`
	BoundDirectories []string `json:"bound_directories"`
}

func init() {
	nodeRequest("workspace.resolve", func(n *Node, _ context.Context, raw json.RawMessage) (any, error) {
		var p workspaceResolveParams
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
		}
		var terminal struct {
			Terminal bool `json:"terminal"` // cwd as a terminal here opens it (workspaces.go)
		}
		_ = json.Unmarshal(raw, &terminal)
		return n.localWorkspace().ResolveWorkspace(localWorkspaceHost{n}, p.Path, terminal.Terminal)
	})
	nodeRequest("workspace.create", func(n *Node, ctx context.Context, raw json.RawMessage) (any, error) {
		var p workspaceCreateParams
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
		}
		return n.localWorkspace().CreateWorkspaceProject(ctx, localWorkspaceHost{n}, p.Path, p.Name, p.DesktopApp, p.IdempotencyKey, p.CreateDirectory, p.BoundDirectories)
	})
}
