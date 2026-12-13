package hub

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
)

// The merged GET /api/v1/inbox?since=<cursor> (#4740, docs/protocol/protocol.md "Inbox delta"). The cursor the apps
// hold is each manager's own cursor (assistant/inbox_delta.go), the managers in order: each manager is asked with its
// part, and the answer is a delta only when every manager's is. When one could not follow its cursor (it restarted,
// or the list it named is gone) the others are asked again without one, and the answer is the whole merged list with
// the new cursor: costly once, never wrong. A manager that fails, or knows no cursors (older), gets the request
// answered as without `since`: the whole list, no cursor, so the app asks the same way again. Items and removed ids
// are stamped with their manager, as the merge stamps items (writeMerged); items are localized there too.

const inboxCursorPrefix = "m1."

func inboxOmitsFolded(q url.Values) bool {
	return q.Get("scope") == "" && q.Get("folded") == "omit"
}

func inboxCursorHead(omitFolded bool) string {
	if omitFolded {
		// A dot cannot occur in the old base64 payload. Bind the shape even if a manager ignores folded.
		return inboxCursorPrefix + "folded-omit."
	}
	return inboxCursorPrefix
}

// inboxCursors returns the parts only for the same shape and ordered managers.
// No remaining manager can remove a departed manager's rows or change their order.
func inboxCursors(s string, omitFolded bool, ids []string) map[string]string {
	rest, ok := strings.CutPrefix(s, inboxCursorHead(omitFolded))
	if !ok {
		return nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(rest)
	if err != nil {
		return nil
	}
	var pairs [][]string
	if json.Unmarshal(raw, &pairs) != nil || len(pairs) != len(ids) {
		return nil
	}
	out := make(map[string]string, len(pairs))
	for i, p := range pairs {
		if len(p) != 2 || p[0] != ids[i] || p[1] == "" {
			return nil
		}
		out[p[0]] = p[1]
	}
	return out
}

// inboxCursor is the merged cursor of the managers' cursors, in the managers' order.
func inboxCursor(ids, cursors []string, omitFolded bool) string {
	pairs := make([][2]string, len(ids))
	for i := range ids {
		pairs[i] = [2]string{ids[i], cursors[i]}
	}
	raw, _ := json.Marshal(pairs)
	return inboxCursorHead(omitFolded) + base64.RawURLEncoding.EncodeToString(raw)
}

// inboxSinceHead is what a manager's answer to `since` says besides its items.
type inboxSinceHead struct {
	Cursor  string            `json:"cursor"`
	Delta   bool              `json:"delta"`
	Removed []json.RawMessage `json:"removed"`
}

// sinceAsked says whether r is a merged inbox request with `since`: no manager named, not an extension's, no body.
func sinceAsked(r *http.Request) bool {
	q := r.URL.Query()
	if r.Method != http.MethodGet || r.ContentLength != 0 || !q.Has("since") || q.Get("source") != "" || q.Get("source_label") != "" {
		return false
	}
	named, err := impliedManager(r)
	return err == nil && named == "" && principalOf(r.Context()).Role != roleExtension
}

func (h *Hub) mergedInboxSince(w http.ResponseWriter, r *http.Request, key string, ask func(w http.ResponseWriter, r *http.Request, id string)) {
	if ids := h.listManagers(r.Context()); len(ids) > 0 && answerSince(w, r, key, ids, ask) {
		return
	}
	h.mergeList(w, sinceSet(r, nil), key, ask)
}

// sinceSet is r without a body, asking with since (none when nil).
func sinceSet(r *http.Request, since *string) *http.Request {
	q := r.URL.Query()
	if since == nil {
		q.Del("since")
	} else {
		q.Set("since", *since)
	}
	r2 := withBody(r, nil)
	r2.URL.RawQuery = q.Encode()
	return r2
}

// answerSince writes the merged answer of ids to r; false, having written nothing, when it is to be answered as
// without `since` (a manager was unavailable, or knows no cursors). A malformed bus gzip reply answers 502.
func answerSince(w http.ResponseWriter, r *http.Request, key string, ids []string, ask func(w http.ResponseWriter, r *http.Request, id string)) bool {
	q := r.URL.Query()
	omitFolded := inboxOmitsFolded(q)
	held := inboxCursors(q.Get("since"), omitFolded, ids)
	askOne := func(id, since string) (listAnswer, inboxSinceHead, *bufferedWriter) {
		bw := newBufferedWriter()
		ask(bw, sinceSet(r, &since), id)
		a := listAnswer{id: id, status: cmp.Or(bw.status, http.StatusOK), header: bw.header, body: bw.body.Bytes(), localize: bw.localize}
		var head inboxSinceHead
		if !a.ok() || json.Unmarshal(a.body, &head) != nil || head.Cursor == "" {
			return listAnswer{}, inboxSinceHead{}, bw
		}
		return a, head, nil
	}
	answers := make([]listAnswer, len(ids))
	heads := make([]inboxSinceHead, len(ids))
	delta := true
	for i, id := range ids {
		a, head, failed := askOne(id, held[id])
		if failed != nil {
			return failed.writeBusDecodeFailure(w)
		}
		answers[i], heads[i] = a, head
		delta = delta && head.Delta
	}
	if !delta {
		for i, id := range ids {
			if !heads[i].Delta {
				continue
			}
			a, head, failed := askOne(id, "")
			if failed != nil {
				return failed.writeBusDecodeFailure(w)
			}
			answers[i], heads[i] = a, head
		}
	}
	merged := newBufferedWriter()
	writeMerged(merged, key, answers)
	var top map[string]json.RawMessage
	if cmp.Or(merged.status, http.StatusOK) != http.StatusOK || json.Unmarshal(merged.body.Bytes(), &top) != nil {
		return false
	}
	cursors := make([]string, len(ids))
	for i := range heads {
		cursors[i] = heads[i].Cursor
	}
	top["cursor"], _ = json.Marshal(inboxCursor(ids, cursors, omitFolded))
	delete(top, "delta")
	delete(top, "removed")
	if delta {
		top["delta"] = json.RawMessage("true")
		removed := []json.RawMessage{}
		for i, id := range ids {
			for _, rm := range heads[i].Removed {
				var o map[string]json.RawMessage
				if json.Unmarshal(rm, &o) != nil {
					continue
				}
				o["manager"], _ = json.Marshal(id)
				b, _ := json.Marshal(o)
				removed = append(removed, b)
			}
		}
		top["removed"], _ = json.Marshal(removed)
	}
	out, err := json.Marshal(top)
	if err != nil {
		return false
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(append(out, '\n'))
	return true
}
