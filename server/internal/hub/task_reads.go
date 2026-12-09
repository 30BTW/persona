package hub

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/i18n"
)

type taskConnectionKey struct{}

type taskConnection struct {
	conn          *busConn
	bodyStream    bool
	inbox         bool
	decisionLater bool
	// search: the manager's Task list takes `q` (offersTaskSearch), read under the bus lock with the rest.
	search bool
}

// taskConnections pins each eligible connection so a replacement must advertise its own support.
func (h *Hub) taskConnections(ids []string, writes bool) ([]taskConnection, int) {
	h.bus.mu.Lock()
	defer h.bus.mu.Unlock()
	strict := writes || len(ids) == 1
	emptyStatus := http.StatusServiceUnavailable
	targets := make([]taskConnection, 0, len(ids))
	for _, id := range ids {
		c := h.bus.current[id]
		if c == nil || c.ident.Role != bus.RoleManager {
			if strict {
				return nil, http.StatusServiceUnavailable
			}
			continue
		}
		if !c.presence.offersTaskContracts() || writes && !c.presence.offersTaskWrites() {
			if strict {
				return nil, http.StatusConflict
			}
			emptyStatus = http.StatusConflict
			continue
		}
		targets = append(targets, taskConnection{
			conn: c, bodyStream: writes && slices.Contains(c.presence.Capabilities, assistantwire.CapabilityHTTPBodyStream),
			inbox: writes && c.presence.offersTaskInbox(), decisionLater: writes && c.presence.offersTaskDecisionLater(),
			search: c.presence.offersTaskSearch(),
		})
	}
	if len(targets) == 0 {
		return nil, emptyStatus
	}
	return targets, http.StatusOK
}

func (h *Hub) taskTargets(w http.ResponseWriter, ids []string, writes bool) []taskConnection {
	targets, status := h.taskConnections(ids, writes)
	switch status {
	case http.StatusConflict:
		writeErrCode(w, status, assistantwire.CodeTaskContractsUnavailable, i18n.Err("assistant-task_reads.contracts_unavailable"))
	case http.StatusServiceUnavailable:
		writeErrCode(w, status, assistantwire.CodeAssistantOffline, errAssistantOffline)
	}
	return targets
}

func withTaskConnection(r *http.Request, target taskConnection) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), taskConnectionKey{}, target))
}

func (h *Hub) taskReadOn(w http.ResponseWriter, r *http.Request, target taskConnection) {
	h.forwardHTTP(w, withTaskConnection(r, target), target.conn.ident.ID)
}

func (h *Hub) forwardTaskRead(w http.ResponseWriter, r *http.Request) {
	id, ok := h.owner(w, r, h.byRequest)
	if !ok {
		return
	}
	if targets := h.taskTargets(w, []string{id}, false); len(targets) == 1 {
		h.taskReadOn(w, r, targets[0])
	}
}

// taskReadAnswers forwards a single requested manager directly, including its validators.
// The Hub owns the validators for an aggregate, even with just one eligible manager.
func (h *Hub) taskReadAnswers(w http.ResponseWriter, r *http.Request) ([]listAnswer, bool) {
	ids, body, ok := h.mergedAsk(w, r)
	if !ok {
		return nil, false
	}
	targets := h.taskTargets(w, ids, false)
	if len(targets) == 0 {
		return nil, false
	}
	// A search goes only where every manager asked searches: one that ignores `q` would put its whole list into a
	// searched page. The roster said so when the client sent it, but a manager may have connected since (#24893).
	if strings.TrimSpace(r.URL.Query().Get("q")) != "" && slices.ContainsFunc(targets, func(t taskConnection) bool { return !t.search }) {
		writeErrCode(w, http.StatusConflict, assistantwire.CodeTaskSearchUnavailable, i18n.Err("assistant-task_reads.search_unavailable"))
		return nil, false
	}
	if len(ids) == 1 {
		h.taskReadOn(w, withBody(r, body), targets[0])
		return nil, false
	}
	answers := make([]listAnswer, len(targets))
	var calls sync.WaitGroup
	for i, target := range targets {
		calls.Go(func() {
			bw := newBufferedWriter()
			asked := withBody(r, body)
			asked.Header.Del("If-None-Match")
			h.taskReadOn(bw, asked, target)
			answers[i] = listAnswer{id: target.conn.ident.ID, status: cmp.Or(bw.status, http.StatusOK), header: bw.header, body: bw.body.Bytes()}
		})
	}
	calls.Wait()
	return answers, true
}

func (h *Hub) mergeTaskList(w http.ResponseWriter, r *http.Request) {
	page, err := assistantwire.ReadTaskPage(r.URL.Query())
	if err != nil {
		writeErrCode(w, http.StatusBadRequest, assistantwire.TaskPageErrorCode(err), err)
		return
	}
	// Forward the original query for Manager-side paging and full visible totals.
	answers, merged := h.taskReadAnswers(w, r)
	if !merged {
		return
	}
	result := assistantwire.TaskList{Tasks: []assistantwire.TaskSummary{}}
	more := false
	for _, answer := range answers {
		if !answer.ok() && answer.status != http.StatusNotModified {
			// An incomplete page could advance its cursor past rows from a missing manager.
			copyHeader(w.Header(), answer.header)
			w.WriteHeader(answer.status)
			_, _ = w.Write(answer.body)
			return
		}
		var list assistantwire.TaskList
		if err := json.Unmarshal(answer.body, &list); err != nil || list.Tasks == nil {
			writeErr(w, http.StatusBadGateway, errors.New("the manager returned an invalid task page"))
			return
		}
		for i := range list.Tasks {
			list.Tasks[i].Manager = assistantwire.TaskManagerID(answer.id)
		}
		result.Tasks = append(result.Tasks, list.Tasks...)
		result.Counts.Open += list.Counts.Open
		result.Counts.Closed += list.Counts.Closed
		result.Counts.NeedsYou += list.Counts.NeedsYou
		more = more || list.NextCursor != ""
	}
	result.Tasks, result.NextCursor = page.SliceFiltered(result.Tasks, more)
	raw, err := json.Marshal(result)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeMergedTaskRead(w, r, raw, assistantwire.TaskListETag(raw), mergedTaskRevision(answers))
}

// mergedTaskRevision identifies the same complete participant set for both reads.
func mergedTaskRevision(answers []listAnswer) string {
	digest := sha256.New()
	for _, a := range answers {
		tag := a.header.Get(assistantwire.TaskRevisionHeader)
		if !a.ok() || tag == "" {
			return ""
		}
		digest.Write([]byte(a.id))
		digest.Write([]byte{0})
		digest.Write([]byte(tag))
		digest.Write([]byte{0})
	}
	return `W/"tr-task-v1-hub-` + hex.EncodeToString(digest.Sum(nil)[:16]) + `"`
}

func (h *Hub) mergeTaskRevision(w http.ResponseWriter, r *http.Request) {
	answers, merged := h.taskReadAnswers(w, r)
	if !merged {
		return
	}
	tag := mergedTaskRevision(answers)
	if tag == "" {
		writeErrCode(w, http.StatusConflict, assistantwire.CodeTaskRevisionUnavailable, i18n.Err("assistant-task_reads.revision_unavailable"))
		return
	}
	raw, _ := json.Marshal(assistantwire.TaskRevision{Revision: tag})
	writeMergedTaskRead(w, r, raw, tag, tag)
}

func writeMergedTaskRead(w http.ResponseWriter, r *http.Request, raw []byte, tag, revision string) {
	h := w.Header()
	h.Set("Cache-Control", "private, no-cache")
	h.Set("Content-Type", "application/json")
	h.Set("ETag", tag)
	if revision != "" {
		h.Set(assistantwire.TaskRevisionHeader, revision)
	}
	if tagMatches(r.Header.Values("If-None-Match"), tag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write(raw)
}
