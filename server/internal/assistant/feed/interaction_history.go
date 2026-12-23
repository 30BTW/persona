package feed

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/wireids"
)

// GET /api/v1/interactions/history (docs/protocol/protocol.md, docs/extensions/extensions.md "Question history"): the
// cards that were raised and how each ended, plus decisions recorded directly as resolved (reversible-setting
// auto-approval), newest first. Without since, before or kind it is the newest ≤500 as before; with any of them it pages
// back by time: a full page carries next_before / next_before_id, the cursor of the next older page (pass them as before
// and before_id).
//
// An extension's token (agents.read) is never shown a private card (a Just me turn's), a card of a space hidden from
// extensions, or one whose space cannot be told; the values filled into a card's fields (a password a permission asked for) are left
// out of its resolution, and the answering device's id and name out of answered_via (#22663).

// historyRecord is a record as the history answers it: Reanswerable says the user may still change the answer (one
// the assistant gave on their behalf: POST /api/v1/interactions/{id}/reanswer).
type historyRecord struct {
	db.InteractionRecord
	Reanswerable bool `json:"reanswerable,omitempty"`
}

// errTodosUnread answers an extension while the to-dos cannot be read, as the to-do routes do.
var errTodosUnread = errors.New("todos service unavailable")

// ServeInteractionHistory is GET /api/v1/interactions/history (above), which the root's fleet_routes.go registers.
func (s *Component) ServeInteractionHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	st, mid := s.host.InteractionStore(q.Get("machine_id"))
	if st == nil {
		apierr.WriteJSON(w, map[string]any{"interactions": []any{}})
		return
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	out := map[string]any{}
	var recs []db.InteractionRecord
	if q.Has("since") || q.Has("before") || q.Has("kind") {
		query := db.InteractionQuery{Machine: mid, Session: q.Get("session_id"), Kind: q.Get("kind"), BeforeID: q.Get("before_id"), Limit: limit}
		var err error
		if query.Since, err = historyTime(q.Get("since")); err != nil {
			apierr.Write(w, http.StatusBadRequest, errors.New("since must be an RFC 3339 time"))
			return
		}
		if query.Before, err = historyTime(q.Get("before")); err != nil {
			apierr.Write(w, http.StatusBadRequest, errors.New("before must be an RFC 3339 time"))
			return
		}
		if query.BeforeID != "" && query.Before.IsZero() {
			apierr.Write(w, http.StatusBadRequest, errors.New("before_id goes with before"))
			return
		}
		pager, ok := st.(interactionPager) // guardedStore: an error from a store that does not page
		if !ok {
			apierr.Write(w, http.StatusInternalServerError, errNoTable)
			return
		}
		page, err := pager.InteractionsPage(r.Context(), query)
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		recs = page.Records
		if page.NextBefore != nil { // from the rows read, before any is left out below: the next page starts after them
			out["next_before"], out["next_before_id"] = page.NextBefore.Format(time.RFC3339Nano), page.NextBeforeID
		}
	} else {
		var err error
		if recs, err = st.Interactions(r.Context(), mid, q.Get("session_id"), limit); err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
	}
	ext := r.Header.Get(assistantwire.RoleHeader) == roleExtension
	elicitation := r.Header.Get(assistantwire.ElicitationHeader) == "1"
	rows := cardSessions{}
	hidden := s.hiddenCards(r.Context(), ext, recs, rows)
	if ext {
		var err error
		if recs, err = s.withoutTodos(r.Context(), recs, rows); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, errTodosUnread)
			return
		}
	}
	list := make([]historyRecord, 0, len(recs))
	for i, rec := range recs {
		if rec.Interaction.Kind == proto.IxElicitation && !elicitation || hidden[i] {
			continue
		}
		if ext && rec.Resolution != nil && rec.Resolution.Values != nil {
			res := *rec.Resolution
			res.Values = nil
			rec.Resolution = &res
		}
		if ext {
			rec.AnsweredVia = cardanswer.ForExtension(rec.AnsweredVia)
		}
		list = append(list, historyRecord{InteractionRecord: rec, Reanswerable: reanswerable(rec)})
	}
	out["interactions"] = list
	apierr.WriteJSON(w, out)
}

// historyTime reads an RFC 3339 time ("" is none).
func historyTime(v string) (time.Time, error) {
	if v == "" {
		return time.Time{}, nil
	}
	return time.Parse(time.RFC3339Nano, v)
}

// reanswerable: the assistant answered rec for the user, who may still give their own answer (reanswer).
func reanswerable(rec db.InteractionRecord) bool {
	return rec.Status == "resolved" && rec.Resolution != nil && rec.Resolution.AnsweredBy == proto.AnsweredByAssistant &&
		len(rec.Interaction.Questions) > 0
}

// ExtensionHidesInteraction reports whether an extension token is barred from seeing or acting on rec:
// anything extensionHiddenCards hides (private, health directory, listed health session, or empty-cwd
// unlisted session), plus a conversation noted in a hidden space even when its computer no longer lists it (#12216).
func (s *Component) ExtensionHidesInteraction(ctx context.Context, rec db.InteractionRecord) bool {
	if s.extensionHiddenCards(ctx, true, []db.InteractionRecord{rec})[0] {
		return true
	}
	if sid := rec.Interaction.SessionID; sid != "" {
		if space, ok := s.host.NotedSpaces(ctx, []string{sid})[sid]; ok && s.host.ExtensionHides(ctx, space) {
			return true
		}
	}
	return false
}

// extensionHiddenCards says which of recs an extension's token is not shown (none for anyone else): a private card, a
// card of a space hidden from extensions by its directory or its conversation's space, and a card without a directory
// whose conversation cannot be found (its machine's list unreadable, or the conversation not in it).
func (s *Component) extensionHiddenCards(ctx context.Context, ext bool, recs []db.InteractionRecord) []bool {
	return s.hiddenCards(ctx, ext, recs, cardSessions{})
}

// cardSessions are the sessions the computers list that cards were judged by, by computer: each is read once a request.
type cardSessions map[string]*cardSessionList

type cardSessionList struct {
	hide  map[string]bool   // session id → in a space hidden from extensions
	title map[string]string // session id → its own title
	ok    bool
}

// withoutTodos are recs without what names a to-do an extension's token is not shown. A card's session without a title was given its
// to-do's: that goes with the to-do. One nobody noted the source of (of a card kept before that was) stays when it is the
// session's own now. Of a to-do that is kept, the rest is left to what finishes the answer (the manager's serveTold): it finds the
// to-do by the id and takes its name out of the card's words as well. It does not know one that is gone, so that leaves the card here.
// An error when the to-dos cannot be read: what is only untold then would read as gone.
func (s *Component) withoutTodos(ctx context.Context, recs []db.InteractionRecord, rows cardSessions) ([]db.InteractionRecord, error) {
	recs = slices.Clone(recs)
	taskOf := func(ix proto.Interaction) wireids.TodoID { return cmp.Or(ix.Titles.TaskTodo, ix.TodoID) }
	var todos []string
	for _, rec := range recs {
		ix := rec.Interaction
		for _, id := range append(ix.InputTodos(), ix.TodoID, ix.Titles.SessionTodo, taskOf(ix)) {
			todos = append(todos, id.String())
		}
	}
	slices.Sort(todos)
	todos = slices.DeleteFunc(slices.Compact(todos), func(id string) bool { return id == "" })
	var hidden map[string]bool
	if len(todos) > 0 {
		if err := s.host.EnsureTodosLoaded(ctx); err != nil {
			return nil, err
		}
		hidden = s.host.TodosHidden(ctx, todos)
	}
	shown := func(id wireids.TodoID) bool {
		hide, judged := hidden[id.String()]
		return judged && !hide
	}
	stays := func(id wireids.TodoID) bool {
		kept, _ := s.host.Todo(id.String())
		return kept || shown(id)
	}
	for i := range recs {
		ix := &recs[i].Interaction
		own := ix.Titles.Own
		if l := rows[ix.MachineID]; l != nil && !own && ix.Titles.SessionTodo == "" {
			own = ix.SessionTitle == l.title[ix.SessionID]
		}
		if !own && !shown(ix.Titles.SessionTodo) {
			ix.SessionTitle = ""
		}
		if task := taskOf(*ix); !shown(task) && (task != ix.TodoID || !stays(task)) {
			ix.TaskTitle = ""
		}
		if !stays(ix.TodoID) {
			ix.TodoID = ""
		}
		*ix, _ = ix.WithInputTodos(stays)
	}
	return recs, nil
}

func (s *Component) hiddenCards(ctx context.Context, ext bool, recs []db.InteractionRecord, machines cardSessions) []bool {
	hidden := make([]bool, len(recs))
	if !ext {
		return hidden
	}
	for i, rec := range recs {
		ix := rec.Interaction
		if ix.Private || s.host.ExtensionHides(ctx, identity.SpaceAt(ix.Cwd)) {
			hidden[i] = true
			continue
		}
		l := machines[ix.MachineID]
		if l == nil {
			l = &cardSessionList{hide: map[string]bool{}, title: map[string]string{}}
			if list, err := s.host.Sessions(ctx, ix.MachineID); err == nil {
				l.ok = true
				for _, c := range list {
					l.title[c.SessionID] = transcript.Title(c.Title) // as a card has it
					l.hide[c.SessionID] = s.host.ExtensionHides(ctx, spaceOf(c)) ||
						s.host.ExtensionHides(ctx, identity.SpaceAt(c.Cwd))
				}
			}
			machines[ix.MachineID] = l
		}
		hide, known := l.hide[ix.SessionID]
		hidden[i] = hide || ix.Cwd == "" && (!l.ok || !known)
	}
	return hidden
}
