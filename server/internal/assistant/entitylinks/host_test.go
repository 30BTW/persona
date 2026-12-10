package entitylinks

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// readerKey marks the context the fake's ExtensionReader hands back, so a test sees which context HidesSession got.
type readerKey struct{}

// fakeHost is the component's Host in its tests: the platform's fake (the store, the sessions each computer lists and
// the routes the component serves), the models' lock, the sessions the reading extension is not shown, and whether a
// request may write.
type fakeHost struct {
	*platformtest.FakeBase
	models   *models.Component
	hidden   map[string]bool // session ids HidesSession hides
	readOnly bool            // TodoWriter refuses every request
	asked    []string        // the session ids HidesSession was asked about, "!" before one asked outside the reader's context
}

func (h *fakeHost) ExtensionReader(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), readerKey{}, true))
}

func (h *fakeHost) HidesSession(ctx context.Context, c proto.Session) bool {
	id := c.SessionID
	if ctx.Value(readerKey{}) == nil {
		id = "!" + id
	}
	h.asked = append(h.asked, id)
	return h.hidden[c.SessionID]
}

func (h *fakeHost) Models() *models.Component { return h.models }

func (h *fakeHost) TodoWriter(*http.Request) bool { return !h.readOnly }

// newFake is the component on a fake Host, with its routes served there.
func newFake(t *testing.T) (*Component, *fakeHost) {
	t.Helper()
	h := &fakeHost{FakeBase: platformtest.NewBase(t), models: models.New(nil), hidden: map[string]bool{}}
	c := New(h)
	c.Routes()
	return c, h
}

// serve is r answered by the routes the component served on h, as the hub relays it.
func (h *fakeHost) serve(r *http.Request) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	for _, p := range h.Patterns() {
		mux.HandleFunc(p, h.Route(p))
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

// request is a request with no role header, a test's own: a full device's.
func request(h *fakeHost, method, path, body string) *httptest.ResponseRecorder {
	return h.serve(httptest.NewRequest(method, path, strings.NewReader(body)))
}

// requestAs is a request with role in its role header.
func requestAs(h *fakeHost, role, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set(assistantwire.RoleHeader, role)
	return h.serve(r)
}

// New builds the component on a fake Host alone, so the component's tests compile and run without the assistant's root
// package, which is what a component is for (docs/server/architecture.md "The assistant root package"). It serves the
// graph's six routes.
func TestNewTakesNoService(t *testing.T) {
	c, h := newFake(t)
	if c.host.Store() == nil {
		t.Fatal("the component's Host hands it no store")
	}
	want := []string{
		"GET /api/v1/entities/resources", "PUT /api/v1/entities/resources/{id}", "DELETE /api/v1/entities/resources/{id}",
		"GET /api/v1/entities/links", "PUT /api/v1/entities/links/{id}", "DELETE /api/v1/entities/links/{id}",
	}
	if got := h.Patterns(); !slices.Equal(got, want) {
		t.Fatalf("routes = %q, want %q", got, want)
	}
}

// A request TodoWriter refuses changes nothing: each of the four writes answers 403, and the graph keeps its revision.
func TestEntityWritesNeedAWriter(t *testing.T) {
	c, h := newFake(t)
	if w := request(h, http.MethodPut, "/api/v1/entities/resources/rfc", `{"kind":"doc","title":"RFC"}`); w.Code != http.StatusOK {
		t.Fatalf("PUT resource: %d %s", w.Code, w.Body.String())
	}
	if w := request(h, http.MethodPut, "/api/v1/entities/links/l-1", `{"from":"session:box/s1","to":"resource:rfc"}`); w.Code != http.StatusOK {
		t.Fatalf("PUT link: %d %s", w.Code, w.Body.String())
	}
	h.readOnly = true
	for _, call := range []struct{ method, path, body string }{
		{http.MethodPut, "/api/v1/entities/resources/other", `{"kind":"doc","title":"Other"}`},
		{http.MethodDelete, "/api/v1/entities/resources/rfc", ""},
		{http.MethodPut, "/api/v1/entities/links/l-2", `{"from":"session:box/s2","to":"resource:rfc"}`},
		{http.MethodDelete, "/api/v1/entities/links/l-1", ""},
	} {
		if w := request(h, call.method, call.path, call.body); w.Code != http.StatusForbidden {
			t.Errorf("%s %s by a request that may not write = %d %s, want 403", call.method, call.path, w.Code, w.Body.String())
		}
	}
	v, err := c.listEntityLinks(t.Context(), "", "", "", "")
	if err != nil || v.Revision != 2 || len(v.Links) != 1 || len(v.Resources) != 1 {
		t.Fatalf("refused writes changed the graph: %+v, %v", v, err)
	}
}

// A token that is not a full device's is shown no link with an end in a session the Host hides from the reader, nor one
// its computer does not list, nor a resource only such links name; the Host is asked under the reader's context. A
// full device reads all of it and asks nothing.
func TestEntityReadsLeaveOutTheSessionsTheHostHides(t *testing.T) {
	_, h := newFake(t)
	h.SetSessions("box", proto.Session{MachineID: "box", SessionID: "open"}, proto.Session{MachineID: "box", SessionID: "secret"})
	h.hidden["secret"] = true
	for id, body := range map[string]string{
		"rfc":    `{"kind":"doc","title":"RFC"}`,
		"budget": `{"kind":"doc","title":"Budget"}`,
		"loose":  `{"kind":"note","title":"Loose note"}`,
	} {
		if w := request(h, http.MethodPut, "/api/v1/entities/resources/"+id, body); w.Code != http.StatusOK {
			t.Fatalf("PUT resource %s: %d %s", id, w.Code, w.Body.String())
		}
	}
	for id, body := range map[string]string{
		"l-open":   `{"from":"session:box/open","to":"resource:rfc","relation":"references"}`,
		"l-secret": `{"from":"session:box/secret","to":"resource:budget","relation":"produced"}`,
		"l-gone":   `{"from":"session:box/open","to":"session:box/unlisted","relation":"parent"}`,
		"l-ext":    `{"from":"ext:board/card","to":"resource:rfc","relation":"relates"}`,
	} {
		if w := request(h, http.MethodPut, "/api/v1/entities/links/"+id, body); w.Code != http.StatusOK {
			t.Fatalf("PUT link %s: %d %s", id, w.Code, w.Body.String())
		}
	}
	ids := func(w *httptest.ResponseRecorder) string {
		t.Helper()
		var v struct {
			Links     []proto.EntityLink     `json:"links"`
			Resources []proto.ResourceEntity `json:"resources"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || w.Code != http.StatusOK {
			t.Fatalf("GET: %d %s (%v)", w.Code, w.Body.String(), err)
		}
		var out []string
		for _, l := range v.Links {
			out = append(out, string(l.ID))
		}
		for _, r := range v.Resources {
			out = append(out, string(r.ID))
		}
		return strings.Join(out, ",")
	}
	if got := ids(request(h, http.MethodGet, "/api/v1/entities/links", "")); got != "l-ext,l-gone,l-open,l-secret,budget,rfc" {
		t.Fatalf("a full device reads %q, want every link and the resources they name", got)
	}
	if got := ids(request(h, http.MethodGet, "/api/v1/entities/resources", "")); got != "budget,loose,rfc" {
		t.Fatalf("a full device lists %q, want every resource", got)
	}
	if len(h.asked) != 0 {
		t.Fatalf("a full device's read asked the Host about %q", h.asked)
	}
	if got := ids(requestAs(h, "extension", http.MethodGet, "/api/v1/entities/links", "")); got != "l-ext,l-open,rfc" {
		t.Fatalf("an extension reads %q, want l-ext, l-open and rfc", got)
	}
	if !slices.Contains(h.asked, "open") || !slices.Contains(h.asked, "secret") || slices.ContainsFunc(h.asked, func(id string) bool {
		return strings.HasPrefix(id, "!")
	}) {
		t.Fatalf("HidesSession was asked about %q, want open and secret, under the reader's context", h.asked)
	}
	if got := ids(requestAs(h, "scoped", http.MethodGet, "/api/v1/entities/resources", "")); got != "loose,rfc" {
		t.Fatalf("a scoped device lists %q, want loose and rfc", got)
	}
}
