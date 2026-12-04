package knowledge

import (
	"net/http"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
)

// Module is the knowledge base as a module of the assistant's kernel (kernel/seam; docs/server/architecture.md "The
// assistant root package"): the component, built with New, registers its routes through the Kernel the registry
// gives it, so they are this module's and are served under the kernel's catch site. The route handlers read Full and
// BodyError from the same Kernel, so the component asks its Host for nothing the kernel offers.
//
// What does not come through the kernel yet, and why (#22547 names the follow-up):
//   - the internal path-only fallbacks (Host.HandleFallback): seam.NewRoute takes only a pattern the hub relays;
//   - the hub's kb.* calls and events (Component.Request and Event, BusHub's central dispatch): the calls share one
//     strict parameter decoder with the apps' and MCP's own entry (DecodeParams), which seam.NewBusMethod's decoder
//     would loosen, and the kernel registers no event;
//   - the archive and history loops, which the assistant starts where it starts its own (schedule.go): the kernel has
//     no loop slot.
//
// The zero Module has no component; only NewModule makes one.
type Module struct{ c *Component }

// NewModule is the knowledge base c as a module of the kernel. A nil c is a defect.
func NewModule(c *Component) Module {
	if c == nil {
		defect.Raise("knowledge.NewModule", "the component is nil: build it with New")
	}
	return Module{c: c}
}

// Name is the knowledge base's name in the kernel.
func (Module) Name() seam.ModuleName { return seam.NewModuleName("knowledge") }

// Register adds the knowledge base's routes through k. A zero Module, or a second Register, is a defect.
func (m Module) Register(k seam.Kernel) {
	const op = "knowledge.Module.Register"
	if m.c == nil {
		defect.Raise(op, "a Module comes from NewModule")
	}
	if m.c.kernel != nil {
		defect.Raise(op, "the knowledge base registered through a kernel already")
	}
	m.c.kernel = &k
	m.c.routes()
}

// kern is the Kernel the component registered through. Reaching it before Register is a defect: the component's
// routes and its route handlers only exist once the registry has given it one.
func (c *Component) kern(op string) seam.Kernel {
	if c.kernel == nil {
		defect.Raise(op, "the knowledge base reaches its kernel only once the assistant registered its Module "+
			"(knowledge.NewModule)")
	}
	return *c.kernel
}

// route serves one of the routes the hub relays, as this module's, under the kernel's catch site.
func (c *Component) route(pattern string, fn http.HandlerFunc) {
	c.kern("knowledge.Component.route").Route(seam.NewRoute(pattern, fn))
}

// full says whether r came from a device that may do everything (assistantwire.RoleHeader).
func (c *Component) full(r *http.Request) bool { return c.kern("knowledge.Component.full").Full(r) }

// bodyError answers a request body that could not be read: 413 for one over the limit, else 400 with bad.
func (c *Component) bodyError(w http.ResponseWriter, err, bad error) {
	c.kern("knowledge.Component.bodyError").BodyError(w, err, bad)
}
