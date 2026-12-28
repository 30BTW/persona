package assistant

import (
	"context"
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

// An item's parent (#2128, docs/assistant/inbox.md "Relationships: parents and children"): what the item grew out of, so a thing that started in a chat, became
// a todo and went to a few agents reads as one line. The parent is another item, a todo, an Agent session or a personal
// Agent session; it comes from the event it continues, from its connector (InboxThing.Parent) or from the user. Persona
// only keeps it, lists it and links to it: nothing guesses one, and todos keep no tree of their own
// (docs/assistant/todos.md "Design trade-offs").

// The kinds of parent.
const (
	ParentInbox = ledger.ParentInbox

	ParentSession = ledger.ParentSession // id "<machine>/<session>", a coding Agent's conversation
	ParentAgent   = ledger.ParentAgent   // id "<agent source>:<sessionKey>", a personal Agent's session
)

// Who set a parent: a user's is never replaced by one that comes on its own; a connector's replaces continues.
const (
	ParentByContinues = ledger.ParentByContinues
	ParentByConnector = ledger.ParentByConnector
	ParentByUser      = ledger.ParentByUser
)

// thingParent is the parent a connector gave a thing, nil when it gave none or one that does not hold up.
func thingParent(t connector.InboxThing) *InboxParent {
	if t.Parent == nil || ledger.CheckParentRef(t.Parent.Kind, t.Parent.ID) != nil {
		return nil
	}
	return &InboxParent{Kind: t.Parent.Kind, ID: t.Parent.ID, By: ParentByConnector}
}

// setInboxParent is the user's PUT on an item's parent: p, or nil to take it off.
func (s *Service) setInboxParent(ctx context.Context, id string, p *InboxParent) (InboxItem, int, error) {
	it, code, err := s.inbox.SetParent(ctx, id, p)
	if errors.Is(err, errInboxNotPersisted) {
		return InboxItem{}, http.StatusInternalServerError, errInboxNotPersisted
	}
	return it, code, err
}

// InboxTree is a node's line: its ancestors (nearest first; the last may be a todo's or a session's reference with no
// item) and the items right under it, oldest first.
type InboxTree struct {
	Node      InboxParent   `json:"node"`
	Item      *InboxItem    `json:"item,omitempty"` // the node itself when it is an item
	Ancestors []InboxTreeUp `json:"ancestors"`
	Children  []InboxItem   `json:"children"`
}

// InboxTreeUp is one ancestor: an item (Item set) or the todo / session / personal Agent / gone item a chain ends on
// (Item nil).
type InboxTreeUp struct {
	InboxParent
	Item *InboxItem `json:"item,omitempty"`
}

func (s *Service) inboxTree(kind, id string) (InboxTree, error) {
	t, err := s.inbox.Tree(kind, id)
	if err != nil {
		return InboxTree{}, err
	}
	out := InboxTree{Node: InboxParent(t.Node()), Ancestors: []InboxTreeUp{}, Children: []InboxItem{}}
	if t.Item() != nil {
		c := *t.Item()
		out.Item = &c
	}
	for _, up := range t.Ancestors() {
		u := InboxTreeUp{InboxParent: InboxParent(up.Parent())}
		if up.Item() != nil {
			c := *up.Item()
			u.Item = &c
		}
		out.Ancestors = append(out.Ancestors, u)
	}
	out.Children = append(out.Children, t.Children()...)
	return out, nil
}

func (s *Service) inboxParentRoutes() {
	// PUT {kind, id} sets the item's parent; null or {} takes it off. (No DELETE: it would clash with
	// DELETE /api/v1/inbox/mutes/{id}.)
	s.handle("PUT /api/v1/inbox/{id}/parent", func(w http.ResponseWriter, r *http.Request) {
		inboxcontext.ServeSetInboxParent(inboxVisGate(s), w, r,
			func(p *InboxParent) (string, string) { return p.Kind, p.ID },
			func(ctx context.Context, w http.ResponseWriter, id string) bool {
				return s.todosReadable(ctx, w) && s.extensionTodoAllowed(ctx, w, id, nil, nil)
			}, s.setInboxParent)
	})
	s.handle("GET /api/v1/inbox/tree/{kind}/{id...}", func(w http.ResponseWriter, r *http.Request) {
		inboxcontext.ServeInboxTree(inboxVisGate(s), w, r, s.inboxTree,
			func(t InboxTree, visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool) (InboxTree, bool) {
				unshown := false
				if t.Node.Kind == ParentTodo {
					_ = s.ensureTodosLoaded(r.Context()) // when they cannot be read, none is known to be shown
					// One not kept is hidden too: what hangs under it says no more than under one the extension is not shown.
					unshown = s.todosHidden(r.Context(), []string{t.Node.ID}, nil)[t.Node.ID]
				}
				// Filter under the ledger's lock; the root tree types are record aliases.
				ups := make([]ledger.TreeUp, 0, len(t.Ancestors))
				for _, up := range t.Ancestors {
					ups = append(ups, ledger.NewTreeUp(up.InboxParent, up.Item))
				}
				ok, children, ancestors := s.inbox.FilterTree(t.Item, t.Children, ups, visCfg, allowed)
				t.Children = children
				t.Ancestors = make([]InboxTreeUp, 0, len(ancestors))
				for _, up := range ancestors {
					u := InboxTreeUp{InboxParent: InboxParent(up.Parent())}
					if up.Item() != nil {
						c := *up.Item()
						u.Item = &c
					}
					t.Ancestors = append(t.Ancestors, u)
				}
				if unshown {
					t.Children = []InboxItem{}
				}
				return t, ok
			},
			func(w http.ResponseWriter, r *http.Request, t InboxTree) bool {
				var others []*InboxItem
				if t.Item != nil {
					others = append(others, t.Item)
				}
				for _, a := range t.Ancestors {
					if a.Item != nil {
						others = append(others, a.Item)
					}
				}
				return s.projectInboxItems(w, r, t.Children, others...)
			},
			func(err error) bool { return errors.Is(err, ledger.ErrNoItem) })
	})
}
