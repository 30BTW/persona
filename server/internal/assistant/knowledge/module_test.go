package knowledge

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
)

// kernelRoutes are a test registry's ports: the patterns installed, in order, and nothing else.
type kernelRoutes struct{ routes []string }

func (p *kernelRoutes) Install(r seam.Route) { r.Accept(p) }
func (p *kernelRoutes) VisitRoute(pattern string, _ http.HandlerFunc) {
	p.routes = append(p.routes, pattern)
}
func (p *kernelRoutes) Full(*http.Request) bool                 { return true }
func (p *kernelRoutes) Write(http.ResponseWriter, error, error) {}
func (p *kernelRoutes) Report(*http.Request, defect.Defect)     {}

// The component's own routes go through the kernel, each one the hub relays, and each only once. The route families
// the Host registers for the assistant (the recording module's and the task lessons') stay the assistant's and are
// not among them.
func TestModuleRegistersItsRoutesThroughTheKernel(t *testing.T) {
	f := newFakeHub()
	c := New(f, Options{Dir: t.TempDir()})
	t.Cleanup(c.End)
	p := &kernelRoutes{}
	reg := seam.NewRegistry(p, p, p, p)
	reg.Register(NewModule(c))
	reg.Seal()

	if len(p.routes) == 0 {
		t.Fatal("the knowledge base registered no route through the kernel")
	}
	for _, pattern := range p.routes {
		if !slices.Contains(assistantwire.Routes, pattern) && !slices.Contains(assistantwire.InboxRoutes, pattern) {
			t.Errorf("%q is no route the hub relays", pattern)
		}
		if !strings.Contains(pattern, "/kb") && !strings.Contains(pattern, "/recordings/") {
			t.Errorf("%q is not one of the knowledge base's own routes", pattern)
		}
	}
	sorted := slices.Clone(p.routes)
	slices.Sort(sorted)
	if once := slices.Compact(sorted); len(once) != len(p.routes) {
		t.Errorf("a route is registered twice: %v", p.routes)
	}
}

// A component reaches no kernel before the assistant registered its Module, and registers through only one.
func TestModuleRegistersOnce(t *testing.T) {
	f := newFakeHub()
	c := New(f, Options{Dir: t.TempDir()})
	t.Cleanup(c.End)
	raises(t, "registered its Module", func() { c.route("GET /api/v1/kb-trash", func(http.ResponseWriter, *http.Request) {}) })

	p := &kernelRoutes{}
	reg := seam.NewRegistry(p, p, p, p)
	reg.Register(NewModule(c))
	second := seam.NewRegistry(p, p, p, p)
	raises(t, "through a kernel already", func() { second.Register(NewModule(c)) })
	raises(t, "the component is nil", func() { NewModule(nil) })
}

// raises runs f and fails unless it raised a defect whose message says want.
func raises(t *testing.T, want string, f func()) {
	t.Helper()
	defer func() {
		t.Helper()
		d, isDefect := recover().(defect.Defect)
		switch {
		case !isDefect:
			t.Errorf("want a defect.Defect containing %q, got none", want)
		case !strings.Contains(d.Error(), want):
			t.Errorf("defect %q does not say %q", d.Error(), want)
		}
	}()
	f()
}
