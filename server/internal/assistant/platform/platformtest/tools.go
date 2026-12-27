package platformtest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
)

// ToolCaller calls a registered tool as conversation session on machine, as package assistant does once its checks
// have passed. A name no module registered is an error.
type ToolCaller func(ctx context.Context, machine, session, name, args string) (string, error)

// RegisterTools registers modules in a kernel of their own and returns what calls their tools.
func RegisterTools(modules ...seam.Module) ToolCaller {
	var p kernelPorts
	reg := seam.NewRegistry(p, p, p, p)
	for _, m := range modules {
		reg.Register(m)
	}
	return func(ctx context.Context, machine, session, name, args string) (string, error) {
		out, ok, err := reg.RunTool(platform.WithToolCaller(ctx, machine, session), name, json.RawMessage(args))
		if !ok {
			return "", fmt.Errorf("no module registered the tool %s", name)
		}
		return out, err
	}
}

// kernelPorts are a kernel's ports for modules that register tools alone.
type kernelPorts struct{}

func (kernelPorts) Install(seam.Route)                      {}
func (kernelPorts) Full(*http.Request) bool                 { return false }
func (kernelPorts) Write(http.ResponseWriter, error, error) {}
func (kernelPorts) Report(*http.Request, defect.Defect)     {}
