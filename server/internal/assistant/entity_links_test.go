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

func TestPeerEntityResourcesAndArbitraryLinks(t *testing.T) {
	s := newTestService(t, newFakeHub())

	// 1. Create peer ResourceEntity nodes (PR, Doc, Issue)
	for id, body := range map[string]string{
		"pr-17648":    `{"kind":"pr","uri":"https://github.com/nwverse/persona/pull/17648","title":"Execution Pools","status":"open"}`,
		"rfc-pools":   `{"kind":"doc","uri":"https://github.com/nwverse/persona/blob/main/docs/assistant/execution-pools.md","title":"Pools Design"}`,
		"issue-17648": `{"kind":"issue","uri":"https://github.com/nwverse/persona/issues/17648","title":"Execution Pools Tracking","status":"open"}`,
	} {
		w := request(s, http.MethodPut, "/api/v1/entities/resources/"+id, body)
		if w.Code != http.StatusOK {
			t.Fatalf("PUT resource %s: %d %s", id, w.Code, w.Body.String())
		}
	}

	// 2. Link arbitrary peers:
	//   - Session -> Session (parent across machines!)
	//   - Session -> Resource (produced PR)
	//   - Resource -> Resource (PR fixes Issue, PR references RFC Doc)
	//   - Extension node -> Session (relates)
	for id, body := range map[string]string{
		"lnk-sess-parent": `{"from":"session:devbox/s1","to":"session:mac/s2","relation":"parent"}`,
		"lnk-sess-pr":     `{"from":"session:devbox/s1","to":"resource:pr-17648","relation":"produced"}`,
		"lnk-pr-issue":    `{"from":"resource:pr-17648","to":"resource:issue-17648","relation":"fixes"}`,
		"lnk-pr-rfc":      `{"from":"resource:pr-17648","to":"resource:rfc-pools","relation":"references"}`,
		"lnk-ext-sess":    `{"from":"ext:workboard/card-1","to":"session:devbox/s1","relation":"relates"}`,
	} {
		w := request(s, http.MethodPut, "/api/v1/entities/links/"+id, body)
		if w.Code != http.StatusOK {
			t.Fatalf("PUT link %s: %d %s", id, w.Code, w.Body.String())
		}
	}

	// 3. Cycle prevention on parent relation: mac/s2 -> devbox/s1 must return 409 Conflict
	w := request(s, http.MethodPut, "/api/v1/entities/links/lnk-cycle", `{"from":"session:mac/s2","to":"session:devbox/s1","relation":"parent"}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("expected 409 on parent cycle, got %d %s", w.Code, w.Body.String())
	}

	// 4. Query 1-hop links by node=resource:pr-17648 returns all 3 connected edges + inline resources
	w = request(s, http.MethodGet, "/api/v1/entities/links?node=resource:pr-17648", "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET links: %d %s", w.Code, w.Body.String())
	}
	var view proto.EntityLinksView
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if len(view.Links) != 3 {
		t.Fatalf("expected 3 links touching pr-17648, got %d: %+v", len(view.Links), view.Links)
	}
	if len(view.Resources) != 3 {
		t.Fatalf("expected 3 inline referenced resources, got %d: %+v", len(view.Resources), view.Resources)
	}

	// 5. attachSessionStartLinks attaches initial links when starting a session (both directions)
	created, err := s.attachSessionStartLinks(t.Context(), proto.SessionEntityRef("mac", "s3"), []proto.EntityLinkInput{
		{Peer: proto.SessionEntityRef("devbox", "s1"), Direction: "from", Relation: proto.EntityLinkParent},
		{Peer: proto.ResourceEntityRef("rfc-pools"), Direction: "to", Relation: proto.EntityLinkReferences},
	})
	if err != nil {
		t.Fatalf("attachSessionStartLinks: %v", err)
	}
	if len(created) != 2 {
		t.Fatalf("expected 2 created links, got %d", len(created))
	}
	if created[0].From != "session:devbox/s1" || created[0].To != "session:mac/s3" || created[0].Relation != proto.EntityLinkParent {
		t.Fatalf("unexpected parent link: %+v", created[0])
	}
	if created[1].From != "session:mac/s3" || created[1].To != "resource:rfc-pools" {
		t.Fatalf("unexpected ref link: %+v", created[1])
	}

	// 6. Deleting a resource cleans up its dangling links while preserving unrelated links
	w = request(s, http.MethodDelete, "/api/v1/entities/resources/pr-17648", "")
	if w.Code != http.StatusOK {
		t.Fatalf("DELETE resource: %d %s", w.Code, w.Body.String())
	}
	w = request(s, http.MethodGet, "/api/v1/entities/links?node=resource:pr-17648", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"links":[]`) {
		t.Fatalf("expected dangling links cleaned up, got %d %s", w.Code, w.Body.String())
	}
}

func TestAttachSessionStartLinksAutoIDsDoNotCollide(t *testing.T) {
	s := newTestService(t, newFakeHub())
	parent := proto.SessionEntityRef("devbox", "root")
	const n = 40
	seen := make(map[proto.EntityLinkID]bool, n)
	for i := range n {
		child := proto.SessionEntityRef("mac", "s-"+string(rune('a'+i/26))+string(rune('a'+i%26)))
		created, err := s.attachSessionStartLinks(t.Context(), child, []proto.EntityLinkInput{
			{Peer: parent, Direction: "from", Relation: proto.EntityLinkParent},
		})
		if err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
		if len(created) != 1 {
			t.Fatalf("call %d: expected 1 link, got %d", i, len(created))
		}
		if seen[created[0].ID] {
			t.Fatalf("call %d: duplicate auto-generated link ID %q", i, created[0].ID)
		}
		seen[created[0].ID] = true
	}
	view, err := s.listEntityLinks(t.Context(), string(parent), "", "", string(proto.EntityLinkParent))
	if err != nil {
		t.Fatalf("listEntityLinks: %v", err)
	}
	if len(view.Links) != n {
		t.Fatalf("expected %d persisted parent links without overwrites, got %d", n, len(view.Links))
	}
}

// The links a start asks for are kept together or not at all, and each is new: a start never replaces a link.
func TestAttachSessionStartLinksAreAllOrNothing(t *testing.T) {
	s := newTestService(t, newFakeHub())
	if _, _, err := s.upsertEntityResource(t.Context(), proto.ResourceEntity{ID: "rfc-pools", Title: "Pools design"}); err != nil {
		t.Fatal(err)
	}
	root, child := proto.SessionEntityRef("devbox", "root"), proto.SessionEntityRef("mac", "child")
	if _, err := s.attachSessionStartLinks(t.Context(), child, []proto.EntityLinkInput{
		{Peer: root, Direction: "from", Relation: proto.EntityLinkParent},
	}); err != nil {
		t.Fatal(err)
	}
	before, err := s.listEntityLinks(t.Context(), "", "", "", "")
	if err != nil || len(before.Links) != 1 {
		t.Fatalf("links before = %+v err=%v", before.Links, err)
	}

	// The second link would make the child its own ancestor: the first, valid one is not kept either.
	created, err := s.attachSessionStartLinks(t.Context(), root, []proto.EntityLinkInput{
		{Peer: proto.ResourceEntityRef("rfc-pools"), Relation: proto.EntityLinkReferences},
		{Peer: child, Direction: "from", Relation: proto.EntityLinkParent},
	})
	if !errors.Is(err, errEntityCycle) || len(created) != 0 {
		t.Fatalf("a batch that closes a cycle = %+v err=%v, want errEntityCycle and nothing kept", created, err)
	}
	after, err := s.listEntityLinks(t.Context(), "", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if after.Revision != before.Revision || len(after.Links) != 1 || after.Links[0] != before.Links[0] {
		t.Fatalf("a refused batch changed the graph: revision %d -> %d, links %+v", before.Revision, after.Revision, after.Links)
	}

	// Two links of one batch that close a cycle between them are refused as well.
	a, b := proto.SessionEntityRef("mac", "a"), proto.SessionEntityRef("mac", "b")
	if _, err := s.attachSessionStartLinks(t.Context(), a, []proto.EntityLinkInput{
		{Peer: b, Direction: "from", Relation: proto.EntityLinkParent},
		{Peer: b, Direction: "to", Relation: proto.EntityLinkParent},
	}); !errors.Is(err, errEntityCycle) {
		t.Fatalf("a batch that is a cycle in itself: err=%v, want errEntityCycle", err)
	}
	if again, err := s.listEntityLinks(t.Context(), "", "", "", ""); err != nil || len(again.Links) != 1 {
		t.Fatalf("links = %+v err=%v, want the one kept before", again.Links, err)
	}
}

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
	// G23: a scoped non-extension device token follows the same category policy (non-sensitive space shown, finance hidden).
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

// A resource's status is one of a closed set: another value is refused, and nothing is written.
func TestEntityResourceStatusIsAClosedSet(t *testing.T) {
	s := newTestService(t, newFakeHub())
	for body, want := range map[string]int{
		`{"kind":"pr","title":"A PR","status":"merged"}`:  http.StatusOK,
		`{"kind":"pr","title":"A PR","status":" open "}`:  http.StatusOK,
		`{"kind":"doc","title":"A doc"}`:                  http.StatusOK,
		`{"kind":"pr","title":"A PR","status":"shipped"}`: http.StatusBadRequest,
	} {
		if w := request(s, http.MethodPut, "/api/v1/entities/resources/res-1", body); w.Code != want {
			t.Errorf("PUT %s = %d %s, want %d", body, w.Code, w.Body.String(), want)
		}
	}
	w := request(s, http.MethodGet, "/api/v1/entities/resources", "")
	if strings.Contains(w.Body.String(), "shipped") {
		t.Fatalf("a refused status was kept: %s", w.Body.String())
	}
}

func TestAttachSessionStartLinksDirection(t *testing.T) {
	s, _, _ := modelService(t)
	const sess = "session:box/work"
	links, err := s.attachSessionStartLinks(t.Context(), sess, []proto.EntityLinkInput{
		{Peer: "ext:test/one"}, {Peer: "ext:test/two", Direction: " To "}, {Peer: "ext:test/three", Direction: " FROM "},
	})
	if err != nil || len(links) != 3 || links[0].From != sess || links[1].From != sess || links[2].To != sess {
		t.Fatalf("normalized directions: %+v, %v", links, err)
	}
	_, err = s.attachSessionStartLinks(t.Context(), sess, []proto.EntityLinkInput{
		{Peer: "ext:test/four"}, {Peer: "ext:test/five", Direction: "both"},
	})
	view, readErr := s.listEntityLinks(t.Context(), "", "", "", "")
	if err == nil || readErr != nil || view.Revision != 1 || len(view.Links) != 3 {
		t.Fatalf("invalid direction: err=%v, revision=%d, links=%d, read=%v", err, view.Revision, len(view.Links), readErr)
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
	if v, err := s.listEntityLinks(t.Context(), "", "", "", ""); err != nil || v.Revision != 0 || len(v.Links) != 0 {
		t.Errorf("refused writes changed graph: %+v, %v", v, err)
	}
}
