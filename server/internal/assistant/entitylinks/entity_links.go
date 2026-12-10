package entitylinks

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/reqbody"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	entityGraphSettingKey = "entities.graph"
	entityGraphStateKey   = "entities.graph.state"
)

var (
	// ErrNotFound is a write that names a resource or a link the graph does not have: the routes answer it with 404,
	// and the bus's entities.session_links with not_found.
	ErrNotFound    = errors.New("entity not found")
	errEntityCycle = errors.New("parent link would create a cycle")
)

type entityGraphDoc struct {
	Resources []proto.ResourceEntity `json:"resources"`
	Links     []proto.EntityLink     `json:"links"`
}

type entityGraphState struct {
	Revision int64 `json:"revision"`
}

func (c *Component) readEntityGraph(ctx context.Context) (entityGraphDoc, entityGraphState, error) {
	doc := entityGraphDoc{
		Resources: []proto.ResourceEntity{},
		Links:     []proto.EntityLink{},
	}
	var stState entityGraphState
	st := c.host.Store()
	if st == nil {
		return doc, stState, nil
	}
	if _, err := st.Setting(ctx, entityGraphSettingKey, &doc); err != nil {
		return doc, stState, err
	}
	if _, err := st.Setting(ctx, entityGraphStateKey, &stState); err != nil {
		return doc, stState, err
	}
	if doc.Resources == nil {
		doc.Resources = []proto.ResourceEntity{}
	}
	if doc.Links == nil {
		doc.Links = []proto.EntityLink{}
	}
	return doc, stState, nil
}

func (c *Component) writeEntityGraph(ctx context.Context, doc entityGraphDoc, rev int64) error {
	st := c.host.Store()
	if st == nil {
		return errors.New("settings store is unavailable")
	}
	slices.SortFunc(doc.Resources, func(a, b proto.ResourceEntity) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(doc.Links, func(a, b proto.EntityLink) int { return cmp.Compare(a.ID, b.ID) })
	values := map[string]any{
		entityGraphSettingKey: doc,
		entityGraphStateKey:   entityGraphState{Revision: rev},
	}
	if batch, ok := st.(interface {
		PutSettings(context.Context, map[string]any) error
	}); ok {
		return batch.PutSettings(ctx, values)
	}
	for k, v := range values {
		if err := st.PutSetting(ctx, k, v); err != nil {
			return err
		}
	}
	return nil
}

func parseResourceEntityKind(raw proto.ResourceEntityKind) (proto.ResourceEntityKind, error) {
	k := proto.ResourceEntityKind(strings.TrimSpace(string(raw)))
	if k == "" {
		return proto.ResourceEntityLink, nil
	}
	switch k {
	case proto.ResourceEntityPR, proto.ResourceEntityIssue, proto.ResourceEntityDoc,
		proto.ResourceEntityBranch, proto.ResourceEntityCommit, proto.ResourceEntityLink, proto.ResourceEntityNote:
		return k, nil
	default:
		return "", fmt.Errorf("unsupported resource kind %q", raw)
	}
}

func parseEntityLinkRelation(raw proto.EntityLinkRelation) (proto.EntityLinkRelation, error) {
	r := proto.EntityLinkRelation(strings.TrimSpace(string(raw)))
	if r == "" {
		return proto.EntityLinkParent, nil
	}
	switch r {
	case proto.EntityLinkParent, proto.EntityLinkProduced, proto.EntityLinkReferences,
		proto.EntityLinkFixes, proto.EntityLinkContinues, proto.EntityLinkRelates:
		return r, nil
	default:
		return "", fmt.Errorf("unsupported link relation %q", raw)
	}
}

func (c *Component) listEntityResources(ctx context.Context, kind, uri, query string) (proto.EntityResourcesView, error) {
	c.host.Models().LockModels()
	defer c.host.Models().UnlockModels()
	doc, st, err := c.readEntityGraph(ctx)
	if err != nil {
		return proto.EntityResourcesView{}, err
	}
	kind = strings.ToLower(strings.TrimSpace(kind))
	uri = strings.TrimSpace(uri)
	q := strings.ToLower(strings.TrimSpace(query))
	out := make([]proto.ResourceEntity, 0, len(doc.Resources))
	for _, r := range doc.Resources {
		if kind != "" && string(r.Kind) != kind {
			continue
		}
		if uri != "" && r.URI != uri {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(r.Title), q) &&
			!strings.Contains(strings.ToLower(r.URI), q) &&
			!strings.Contains(strings.ToLower(string(r.ID)), q) {
			continue
		}
		out = append(out, r)
	}
	return proto.EntityResourcesView{Revision: st.Revision, Resources: out}, nil
}

func (c *Component) upsertEntityResource(ctx context.Context, in proto.ResourceEntity) (proto.ResourceEntity, int64, error) {
	c.host.Models().LockModels()
	defer c.host.Models().UnlockModels()
	id, err := proto.ValidateEntitySlug(string(in.ID))
	if err != nil {
		return proto.ResourceEntity{}, 0, err
	}
	kind, err := parseResourceEntityKind(in.Kind)
	if err != nil {
		return proto.ResourceEntity{}, 0, err
	}
	title := strings.TrimSpace(in.Title)
	if title == "" {
		return proto.ResourceEntity{}, 0, errors.New("resource title is required")
	}
	in.ID = proto.ResourceEntityID(id)
	in.Kind = kind
	in.URI = strings.TrimSpace(in.URI)
	in.Title = title
	in.Status = proto.ResourceEntityStatus(strings.TrimSpace(string(in.Status)))
	if !in.Status.Valid() {
		return proto.ResourceEntity{}, 0, fmt.Errorf("unsupported resource status %q: use open, draft, merged, closed or done", in.Status)
	}
	in.Summary = strings.TrimSpace(in.Summary)
	in.Updated = time.Now().UTC()

	doc, st, err := c.readEntityGraph(ctx)
	if err != nil {
		return proto.ResourceEntity{}, 0, err
	}
	replaced := false
	for i := range doc.Resources {
		if doc.Resources[i].ID == in.ID {
			doc.Resources[i] = in
			replaced = true
			break
		}
	}
	if !replaced {
		doc.Resources = append(doc.Resources, in)
	}
	rev := st.Revision + 1
	if err := c.writeEntityGraph(ctx, doc, rev); err != nil {
		return proto.ResourceEntity{}, 0, err
	}
	return in, rev, nil
}

func (c *Component) deleteEntityResource(ctx context.Context, rawID string) (int64, error) {
	c.host.Models().LockModels()
	defer c.host.Models().UnlockModels()
	id, err := proto.ValidateEntitySlug(rawID)
	if err != nil {
		return 0, err
	}
	resID := proto.ResourceEntityID(id)
	resRef := proto.ResourceEntityRef(resID)

	doc, st, err := c.readEntityGraph(ctx)
	if err != nil {
		return 0, err
	}
	found := false
	nextRes := make([]proto.ResourceEntity, 0, len(doc.Resources))
	for _, r := range doc.Resources {
		if r.ID == resID {
			found = true
			continue
		}
		nextRes = append(nextRes, r)
	}
	if !found {
		return 0, ErrNotFound
	}
	nextLinks := make([]proto.EntityLink, 0, len(doc.Links))
	for _, l := range doc.Links {
		if l.From == resRef || l.To == resRef {
			continue
		}
		nextLinks = append(nextLinks, l)
	}
	doc.Resources = nextRes
	doc.Links = nextLinks
	rev := st.Revision + 1
	if err := c.writeEntityGraph(ctx, doc, rev); err != nil {
		return 0, err
	}
	return rev, nil
}

func parentLinkCreatesCycle(links []proto.EntityLink, cand proto.EntityLink) bool {
	if cand.Relation != proto.EntityLinkParent {
		return false
	}
	// Edge From -> To means From is parent of To. Cycle exists if From is reachable as a descendant of To.
	children := map[proto.EntityRef][]proto.EntityRef{}
	for _, l := range links {
		if l.ID == cand.ID || l.Relation != proto.EntityLinkParent {
			continue
		}
		children[l.From] = append(children[l.From], l.To)
	}
	children[cand.From] = append(children[cand.From], cand.To)

	seen := map[proto.EntityRef]bool{}
	queue := []proto.EntityRef{cand.To}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur == cand.From {
			return true
		}
		if seen[cur] {
			continue
		}
		seen[cur] = true
		queue = append(queue, children[cur]...)
	}
	return false
}

func (c *Component) listEntityLinks(ctx context.Context, node, from, to, relation string) (proto.EntityLinksView, error) {
	c.host.Models().LockModels()
	defer c.host.Models().UnlockModels()
	doc, st, err := c.readEntityGraph(ctx)
	if err != nil {
		return proto.EntityLinksView{}, err
	}
	node = strings.TrimSpace(node)
	from = strings.TrimSpace(from)
	to = strings.TrimSpace(to)
	relation = strings.ToLower(strings.TrimSpace(relation))

	links := make([]proto.EntityLink, 0, len(doc.Links))
	wantedRes := map[proto.ResourceEntityID]bool{}
	noteRef := func(ref proto.EntityRef) {
		if rest, ok := strings.CutPrefix(string(ref), "resource:"); ok {
			wantedRes[proto.ResourceEntityID(rest)] = true
		}
	}
	for _, l := range doc.Links {
		if node != "" && string(l.From) != node && string(l.To) != node {
			continue
		}
		if from != "" && string(l.From) != from {
			continue
		}
		if to != "" && string(l.To) != to {
			continue
		}
		if relation != "" && string(l.Relation) != relation {
			continue
		}
		links = append(links, l)
		noteRef(l.From)
		noteRef(l.To)
	}
	res := make([]proto.ResourceEntity, 0, len(wantedRes))
	for _, r := range doc.Resources {
		if wantedRes[r.ID] {
			res = append(res, r)
		}
	}
	return proto.EntityLinksView{
		Revision:  st.Revision,
		Links:     links,
		Resources: res,
	}, nil
}

// checkEntityLink is in as the graph keeps it (its id, ends and relation in their canonical form), or why it cannot
// be a link. It reads nothing: whether it closes a parent cycle is the graph's to say.
func checkEntityLink(in proto.EntityLink) (proto.EntityLink, error) {
	id, err := proto.ValidateEntitySlug(string(in.ID))
	if err != nil {
		return proto.EntityLink{}, err
	}
	from, err := proto.ValidateEntityRef(in.From)
	if err != nil {
		return proto.EntityLink{}, err
	}
	to, err := proto.ValidateEntityRef(in.To)
	if err != nil {
		return proto.EntityLink{}, err
	}
	if from == to {
		return proto.EntityLink{}, errors.New("cannot link an entity to itself")
	}
	rel, err := parseEntityLinkRelation(in.Relation)
	if err != nil {
		return proto.EntityLink{}, err
	}
	in.ID = proto.EntityLinkID(id)
	in.From = from
	in.To = to
	in.Relation = rel
	in.Note = strings.TrimSpace(in.Note)
	return in, nil
}

// checkLink checks a canonical link against the graph that will receive it.
func (doc entityGraphDoc) checkLink(link proto.EntityLink) error {
	for _, ref := range []proto.EntityRef{link.From, link.To} {
		if id, ok := strings.CutPrefix(string(ref), "resource:"); ok && !slices.ContainsFunc(doc.Resources, func(r proto.ResourceEntity) bool {
			return r.ID == proto.ResourceEntityID(id)
		}) {
			return ErrNotFound
		}
	}
	if parentLinkCreatesCycle(doc.Links, link) {
		return errEntityCycle
	}
	return nil
}

func (c *Component) upsertEntityLink(ctx context.Context, in proto.EntityLink) (proto.EntityLink, int64, error) {
	c.host.Models().LockModels()
	defer c.host.Models().UnlockModels()
	in, err := checkEntityLink(in)
	if err != nil {
		return proto.EntityLink{}, 0, err
	}
	now := time.Now().UTC()
	in.Updated = now

	doc, st, err := c.readEntityGraph(ctx)
	if err != nil {
		return proto.EntityLink{}, 0, err
	}
	if err := doc.checkLink(in); err != nil {
		return proto.EntityLink{}, 0, err
	}
	replaced := false
	for i := range doc.Links {
		if doc.Links[i].ID == in.ID {
			if doc.Links[i].Created.IsZero() {
				in.Created = now
			} else {
				in.Created = doc.Links[i].Created
			}
			doc.Links[i] = in
			replaced = true
			break
		}
	}
	if !replaced {
		in.Created = now
		doc.Links = append(doc.Links, in)
	}
	rev := st.Revision + 1
	if err := c.writeEntityGraph(ctx, doc, rev); err != nil {
		return proto.EntityLink{}, 0, err
	}
	return in, rev, nil
}

func (c *Component) deleteEntityLink(ctx context.Context, rawID string) (int64, error) {
	c.host.Models().LockModels()
	defer c.host.Models().UnlockModels()
	id, err := proto.ValidateEntitySlug(rawID)
	if err != nil {
		return 0, err
	}
	linkID := proto.EntityLinkID(id)
	doc, st, err := c.readEntityGraph(ctx)
	if err != nil {
		return 0, err
	}
	found := false
	next := make([]proto.EntityLink, 0, len(doc.Links))
	for _, l := range doc.Links {
		if l.ID == linkID {
			found = true
			continue
		}
		next = append(next, l)
	}
	if !found {
		return 0, ErrNotFound
	}
	doc.Links = next
	rev := st.Revision + 1
	if err := c.writeEntityGraph(ctx, doc, rev); err != nil {
		return 0, err
	}
	return rev, nil
}

func newAutoEntityLinkID() proto.EntityLinkID {
	var b [12]byte
	if _, err := rand.Read(b[:]); err == nil {
		return proto.EntityLinkID("lnk-" + hex.EncodeToString(b[:]))
	}
	return proto.EntityLinkID(fmt.Sprintf("lnk-%x", time.Now().UTC().UnixNano()))
}

// AttachStartLinks keeps the links a start asked for (POST /api/v1/sessions parent and links), all of them or
// none: each is checked, and the parent ones against the graph with the earlier ones in it, before one write. Every
// link is new, under an id minted here, so a start never replaces a link that exists.
func (c *Component) AttachStartLinks(ctx context.Context, sessRef proto.EntityRef, inputs []proto.EntityLinkInput) ([]proto.EntityLink, error) {
	if len(inputs) == 0 {
		return nil, nil
	}
	sessRef, err := proto.ValidateEntityRef(sessRef)
	if err != nil {
		return nil, err
	}
	links := make([]proto.EntityLink, 0, len(inputs))
	for _, inp := range inputs {
		from, to := sessRef, inp.Peer
		direction := proto.EntityLinkDirection(strings.ToLower(strings.TrimSpace(string(inp.Direction))))
		if !direction.Valid() {
			return nil, i18n.Err("assistant-execution.err_link_direction", i18n.Args{"direction": string(inp.Direction)})
		}
		if direction == proto.EntityLinkFrom {
			from, to = inp.Peer, sessRef
		}
		link, err := checkEntityLink(proto.EntityLink{ID: newAutoEntityLinkID(), From: from, To: to, Relation: inp.Relation, Note: inp.Note})
		if err != nil {
			return nil, err
		}
		links = append(links, link)
	}

	c.host.Models().LockModels()
	defer c.host.Models().UnlockModels()
	doc, st, err := c.readEntityGraph(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	for i := range links {
		if err := doc.checkLink(links[i]); err != nil {
			return nil, err
		}
		links[i].Created, links[i].Updated = now, now
		doc.Links = append(doc.Links, links[i])
	}
	if err := c.writeEntityGraph(ctx, doc, st.Revision+1); err != nil {
		return nil, err
	}
	return links, nil
}

// hiddenSessionRef says, for the token that sent r (not a full device's), whether an entity is a session it is not
// shown (docs/extensions/extensions.md, "Never shown to extensions"), as the session and conversation lists decide it
// (the Host's HidesSession): a conversation by its own categories, another session by its space, and one its computer
// does not list always (its space cannot be told). The graph names sessions by id and carries notes about them, so it
// follows their rule.
func (c *Component) hiddenSessionRef(r *http.Request) func(proto.EntityRef) bool {
	ctx := r.Context()
	listed := map[string]map[string]proto.Session{} // by computer, read once
	return func(ref proto.EntityRef) bool {
		rest, ok := strings.CutPrefix(string(ref), "session:")
		if !ok {
			return false
		}
		machine, sid, _ := strings.Cut(rest, "/")
		rows, read := listed[machine]
		if !read {
			rows = map[string]proto.Session{}
			if list, err := c.host.Sessions(ctx, machine); err == nil {
				for _, row := range list {
					rows[row.SessionID] = row
				}
			}
			listed[machine] = rows
		}
		row, ok := rows[sid]
		return !ok || c.host.HidesSession(ctx, row)
	}
}

// withoutHiddenSessionLinks is v as the token hidden decides for reads it: without the links that have an end in a
// session it is not shown, and without the resources only those links name.
func withoutHiddenSessionLinks(v proto.EntityLinksView, hidden func(proto.EntityRef) bool) proto.EntityLinksView {
	out := proto.EntityLinksView{Revision: v.Revision, Links: []proto.EntityLink{}, Resources: []proto.ResourceEntity{}}
	named := map[proto.EntityRef]bool{}
	for _, l := range v.Links {
		if hidden(l.From) || hidden(l.To) {
			continue
		}
		out.Links = append(out.Links, l)
		named[l.From], named[l.To] = true, true
	}
	for _, res := range v.Resources {
		if named[proto.ResourceEntityRef(res.ID)] {
			out.Resources = append(out.Resources, res)
		}
	}
	return out
}

// withoutHiddenSessionResources is v without the resources that only links to hidden sessions name: such a resource
// says what a session the token is not shown produced or read. One no link names, or one a shown link names, stays.
func withoutHiddenSessionResources(v proto.EntityResourcesView, links []proto.EntityLink, hidden func(proto.EntityRef) bool) proto.EntityResourcesView {
	shown, kept := map[proto.EntityRef]bool{}, map[proto.EntityRef]bool{}
	for _, l := range links {
		open := !hidden(l.From) && !hidden(l.To)
		for _, ref := range []proto.EntityRef{l.From, l.To} {
			kept[ref] = true
			shown[ref] = shown[ref] || open
		}
	}
	out := proto.EntityResourcesView{Revision: v.Revision, Resources: []proto.ResourceEntity{}}
	for _, res := range v.Resources {
		if ref := proto.ResourceEntityRef(res.ID); !kept[ref] || shown[ref] {
			out.Resources = append(out.Resources, res)
		}
	}
	return out
}

// Routes serves the graph's routes under /api/v1/entities/ (docs/assistant/execution-pools.md, "Routes"): a full
// device and an extension's token write, and a token that is not a full device's reads no session it is not shown.
func (c *Component) Routes() {
	writer := func(fn http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !c.host.TodoWriter(r) {
				apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-execution.err_pool_role"))
				return
			}
			fn(w, r)
		}
	}
	writeEntityErr := func(w http.ResponseWriter, err error) {
		switch {
		case errors.Is(err, ErrNotFound):
			apierr.Write(w, http.StatusNotFound, err)
		case errors.Is(err, errEntityCycle):
			apierr.Write(w, http.StatusConflict, err)
		default:
			apierr.Write(w, http.StatusBadRequest, err)
		}
	}

	c.host.Handle("GET /api/v1/entities/resources", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		v, err := c.listEntityResources(r.Context(), q.Get("kind"), q.Get("uri"), q.Get("q"))
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		if !requestrole.Full(r) {
			all, err := c.listEntityLinks(r.Context(), "", "", "", "")
			if err != nil {
				apierr.Write(w, http.StatusInternalServerError, err)
				return
			}
			v = withoutHiddenSessionResources(v, all.Links, c.hiddenSessionRef(c.host.ExtensionReader(r)))
		}
		apierr.WriteJSON(w, v)
	})

	c.host.Handle("PUT /api/v1/entities/resources/{id}", writer(func(w http.ResponseWriter, r *http.Request) {
		var in proto.ResourceEntity
		if err := reqbody.Decode(w, r, &in, 1<<16); err != nil {
			reqbody.WriteErr(w, err, err)
			return
		}
		in.ID = proto.ResourceEntityID(r.PathValue("id"))
		saved, rev, err := c.upsertEntityResource(r.Context(), in)
		if err != nil {
			writeEntityErr(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"ok": true, "resource": saved, "revision": rev})
	}))

	c.host.Handle("DELETE /api/v1/entities/resources/{id}", writer(func(w http.ResponseWriter, r *http.Request) {
		rev, err := c.deleteEntityResource(r.Context(), r.PathValue("id"))
		if err != nil {
			writeEntityErr(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"ok": true, "revision": rev})
	}))

	c.host.Handle("GET /api/v1/entities/links", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		v, err := c.listEntityLinks(r.Context(), q.Get("node"), q.Get("from"), q.Get("to"), q.Get("relation"))
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		if !requestrole.Full(r) {
			v = withoutHiddenSessionLinks(v, c.hiddenSessionRef(c.host.ExtensionReader(r)))
		}
		apierr.WriteJSON(w, v)
	})

	c.host.Handle("PUT /api/v1/entities/links/{id}", writer(func(w http.ResponseWriter, r *http.Request) {
		var in proto.EntityLink
		if err := reqbody.Decode(w, r, &in, 1<<16); err != nil {
			reqbody.WriteErr(w, err, err)
			return
		}
		in.ID = proto.EntityLinkID(r.PathValue("id"))
		saved, rev, err := c.upsertEntityLink(r.Context(), in)
		if err != nil {
			writeEntityErr(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"ok": true, "link": saved, "revision": rev})
	}))

	c.host.Handle("DELETE /api/v1/entities/links/{id}", writer(func(w http.ResponseWriter, r *http.Request) {
		rev, err := c.deleteEntityLink(r.Context(), r.PathValue("id"))
		if err != nil {
			writeEntityErr(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"ok": true, "revision": rev})
	}))
}
