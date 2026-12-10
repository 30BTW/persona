package assistant

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A token that is not a full device's reads no link that names a session it is not shown: a space's hidden from it, or
// one its computer does not list. The full device reads them all.
func TestEntityLinksHideSessionsExtensionsAreNotShown(t *testing.T) {
	s, _ := trackConversationsService(t)
	open, finance, gone := proto.SessionEntityRef("server", "main-0000-0000"), proto.SessionEntityRef("server", "fin-00-0000"),
		proto.SessionEntityRef("server", "not-listed-0000")
	if w := request(s, http.MethodPut, "/api/v1/entities/resources/budget", `{"kind":"doc","title":"Budget sheet"}`); w.Code != http.StatusOK {
		t.Fatalf("PUT resource: %d %s", w.Code, w.Body.String())
	}
	if w := request(s, http.MethodPut, "/api/v1/entities/resources/rfc", `{"kind":"doc","title":"RFC"}`); w.Code != http.StatusOK {
		t.Fatalf("PUT resource: %d %s", w.Code, w.Body.String())
	}
	for id, body := range map[string]string{
		"l-open":    `{"from":"` + string(open) + `","to":"resource:rfc","relation":"references"}`,
		"l-finance": `{"from":"` + string(finance) + `","to":"resource:budget","relation":"produced","note":"March bills"}`,
		"l-gone":    `{"from":"` + string(open) + `","to":"` + string(gone) + `","relation":"parent"}`,
	} {
		if w := request(s, http.MethodPut, "/api/v1/entities/links/"+id, body); w.Code != http.StatusOK {
			t.Fatalf("PUT link %s: %d %s", id, w.Code, w.Body.String())
		}
	}
	read := func(w *httptest.ResponseRecorder) (links, resources string) {
		t.Helper()
		if w.Code != http.StatusOK {
			t.Fatalf("GET links: %d %s", w.Code, w.Body.String())
		}
		var v proto.EntityLinksView
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		var ls, rs []string
		for _, l := range v.Links {
			ls = append(ls, string(l.ID))
		}
		for _, res := range v.Resources {
			rs = append(rs, string(res.ID))
		}
		return strings.Join(ls, ","), strings.Join(rs, ",")
	}
	if links, resources := read(request(s, http.MethodGet, "/api/v1/entities/links", "")); links != "l-finance,l-gone,l-open" || resources != "budget,rfc" {
		t.Fatalf("a full device reads links %q and resources %q, want all of them", links, resources)
	}
	links, resources := read(serveExtension(s, "third-party", "/api/v1/entities/links"))
	if links != "l-open" || resources != "rfc" {
		t.Fatalf("an extension reads links %q and resources %q, want only l-open and rfc", links, resources)
	}
	if w := serveExtension(s, "third-party", "/api/v1/entities/links?node="+string(finance)); strings.Contains(w.Body.String(), "March bills") {
		t.Fatalf("an extension asking for a hidden session's links by its id read them: %s", w.Body.String())
	}
	// The resources list follows: one only a hidden session's link names is not listed, one no link names is.
	if w := request(s, http.MethodPut, "/api/v1/entities/resources/loose", `{"kind":"note","title":"Loose note"}`); w.Code != http.StatusOK {
		t.Fatalf("PUT resource: %d %s", w.Code, w.Body.String())
	}
	listed := func(w *httptest.ResponseRecorder) string {
		t.Helper()
		var v proto.EntityResourcesView
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || w.Code != http.StatusOK {
			t.Fatalf("GET resources: %d %s (%v)", w.Code, w.Body.String(), err)
		}
		var ids []string
		for _, res := range v.Resources {
			ids = append(ids, string(res.ID))
		}
		return strings.Join(ids, ",")
	}
	if got := listed(request(s, http.MethodGet, "/api/v1/entities/resources", "")); got != "budget,loose,rfc" {
		t.Fatalf("a full device lists resources %q, want all three", got)
	}
	if got := listed(serveExtension(s, "third-party", "/api/v1/entities/resources")); got != "loose,rfc" {
		t.Fatalf("an extension lists resources %q, want loose and rfc", got)
	}
	if got := listed(serveExtension(s, "third-party", "/api/v1/entities/resources?q=budget")); got != "" {
		t.Fatalf("an extension searching for a hidden session's resource found %q", got)
	}
	// A scoped non-extension device token follows the same category policy (non-sensitive space shown, finance hidden).
	plain := proto.SessionEntityRef("server", "plain-00-0000")
	if w := request(s, http.MethodPut, "/api/v1/entities/links/l-plain", `{"from":"`+string(plain)+`","to":"resource:rfc","relation":"references"}`); w.Code != http.StatusOK {
		t.Fatalf("PUT l-plain: %d %s", w.Code, w.Body.String())
	}
	r := httptest.NewRequest(http.MethodGet, "/api/v1/entities/links", nil)
	r.Header.Set(RoleHeader, "scoped")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if links, _ := read(w); links != "l-open,l-plain" {
		t.Fatalf("scoped device token links = %q, want l-open,l-plain", links)
	}
}

func TestEntityLinksRequireExistingResources(t *testing.T) {
	s, _, _ := modelService(t)
	for _, body := range []string{
		`{"from":"resource:missing","to":"session:box/work"}`,
		`{"from":"ext:board/card","to":"resource:missing"}`,
	} {
		if w := request(s, http.MethodPut, "/api/v1/entities/links/example", body); w.Code != http.StatusNotFound {
			t.Errorf("PUT %s: %d %s", body, w.Code, w.Body)
		}
	}
	created, err := s.attachSessionStartLinks(t.Context(), "session:box/work", []proto.EntityLinkInput{
		{Peer: "ext:board/card", Relation: proto.EntityLinkRelates}, {Peer: "resource:missing", Direction: "from"},
	})
	if !errors.Is(err, errEntityNotFound) || len(created) != 0 {
		t.Errorf("missing resource in batch: links=%v, err=%v", created, err)
	}
	bus := &BusHub{svc: s, helloed: make(chan struct{})}
	close(bus.helloed)
	_, err = bus.request(t.Context(), assistantwire.MethodEntitySessionLinks, json.RawMessage(`{"session":"session:box/work","links":[{"peer":"resource:missing"}]}`))
	var refusal *rpc.Error
	if !errors.As(err, &refusal) || refusal.Code != proto.CodeNotFound {
		t.Errorf("missing resource over the bus: %v", err)
	}
	var v proto.EntityLinksView
	if w := request(s, http.MethodGet, "/api/v1/entities/links", ""); w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &v) != nil || v.Revision != 0 || len(v.Links) != 0 {
		t.Errorf("refused writes changed graph: %d %s", w.Code, w.Body)
	}
}

// The root's side of the graph's Host hides a session row as the session lists do: an assistant conversation by its
// own categories (plain-02 is tagged finance in a plain space), another session by the space its directory is in, a
// subfolder of a space's counting as the space.
func TestEntityLinksHostHidesSessionRowsAsTheListsDo(t *testing.T) {
	s, _ := trackConversationsService(t)
	if err := s.tagConversation(t.Context(), "plain-02-0000", []string{categoryFinance}, infoTaggedByModel, ""); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/api/v1/entities/links", nil)
	r.Header.Set(RoleHeader, roleExtension)
	r.Header.Set(ExtensionHeader, "third-party")
	h := entityLinksHost{s, s, s}
	ctx := h.ExtensionReader(r).Context()
	for _, c := range []struct {
		row    proto.Session
		hidden bool
	}{
		{proto.Session{MachineID: "server", SessionID: "main-0000-0000", Cwd: "/home/me/.persona/assistant", Assistant: true}, false},
		{proto.Session{MachineID: "server", SessionID: "fin-00-0000", Cwd: "/home/me/.persona/tracks/qa-finance", Assistant: true, Space: "qa-finance"}, true},
		{proto.Session{MachineID: "server", SessionID: "plain-02-0000", Cwd: "/home/me/.persona/tracks/qa-plain", Assistant: true, Space: "qa-plain"}, true},
		{proto.Session{MachineID: "server", SessionID: "w-plain", Cwd: "/home/me/.persona/tracks/qa-plain/repo"}, false},
		{proto.Session{MachineID: "server", SessionID: "w-finance", Cwd: "/home/me/.persona/tracks/qa-finance/repo"}, true},
	} {
		if got := h.HidesSession(ctx, c.row); got != c.hidden {
			t.Errorf("HidesSession(%s) = %v, want %v", c.row.SessionID, got, c.hidden)
		}
	}
}
