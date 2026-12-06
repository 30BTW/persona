package node

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A start with no first message on T3 Code (docs/integrations/engines.md "T3 Code"). The apps' New Agent starts a
// Claude Code session with no message and sends what was typed as an ordinary message once the session is there, but
// T3 Code starts a thread only with its first message (`t3 thread start` takes one; nothing makes an empty thread).
// So such a start opens a waiting session of the bridge's own: idle, empty, in the project that holds the folder. Its
// first message starts the thread, which then goes on under the waiting session's id, so the page that opened it, the
// messages after it and the list keep one session.

// t3codeWaiting is a session opened with no first message.
type t3codeWaiting struct {
	project t3codeProject
	asked   t3codeAsked // what its start asked the thread to run with (t3codebridge_models.go)
	planned t3codeStart // what the thread would start with when the session opened, shown on its row until then
	since   time.Time
	thread  t3codeThreadListed // the thread its first message started; ThreadID "" until then
	listed  bool               // T3 Code has listed that thread
}

// t3codeWaitingPrefix starts a waiting session's id: "t3code-" as every session of the bridge, then "new-" and a
// UUID, which no T3 thread id takes.
const t3codeWaitingPrefix = "t3code-new-"

// openWaiting opens a waiting session in the T3 project that holds cwd; a folder outside every project is refused as
// a start with a message is, and so are a launcher T3 Code has no usable provider for and a permission mode it would
// run only broader (startFor), which would refuse the first message. Its row shows the agent, model, effort and mode
// the thread would start with now; they are picked again when that message comes, as T3 Code's may change meanwhile.
func (b *t3codeBridge) openWaiting(ctx context.Context, cwd string, asked t3codeAsked) (any, error) {
	p, found := b.projectFor(cwd)
	if !found {
		return nil, errT3CodeOutsideProjects()
	}
	planned, err := b.startFor(ctx, p, asked)
	if err != nil && isT3CodeRefusal(err) {
		return nil, err
	}
	sid := t3codeWaitingPrefix + newUUID()
	w := &t3codeWaiting{project: p, asked: asked, planned: planned, since: time.Now().UTC()}
	b.mu.Lock()
	b.waiting[sid] = w
	row := w.rowLocked(sid)
	b.mu.Unlock()
	row["started_by_persona"] = true
	b.wakeSoon()
	return map[string]any{"session": row}, nil
}

// waitingRequest answers a request to a waiting session whose thread has not started: it has nothing to read or stop,
// its first message (text, pictures or both) starts the thread, and closing it forgets it.
func (b *t3codeBridge) waitingRequest(ctx context.Context, method, sid, text string, pics []t3codePicture, steer bool) (any, error) {
	ok := map[string]any{"ok": true}
	switch method {
	case "session.items":
		return map[string]any{"items": []proto.Item{}, "to_seq": 0, "has_more": false}, nil
	case "session.send":
		if strings.TrimSpace(text) == "" && len(pics) == 0 {
			return ok, nil
		}
		queued, err := b.firstMessage(ctx, sid, text, pics, steer)
		if err != nil {
			return nil, err
		}
		if queued {
			return map[string]any{"ok": true, "queued": true}, nil
		}
		return ok, nil
	case "session.interrupt":
		return ok, nil // nothing runs yet
	case "session.close":
		b.mu.Lock()
		delete(b.waiting, sid)
		b.mu.Unlock()
		b.wakeSoon()
		return ok, nil
	}
	return nil, &rpc.Error{Code: "unsupported", Message: "unsupported: " + method}
}

// firstMessage starts the waiting session sid's thread with text and pics. One at a time: a message sent while the
// first one starts the thread waits for it, then goes to that thread as an ordinary (or steered) message.
func (b *t3codeBridge) firstMessage(ctx context.Context, sid, text string, pics []t3codePicture, steer bool) (bool, error) {
	b.firstMu.Lock()
	defer b.firstMu.Unlock()
	b.mu.Lock()
	w := b.waiting[sid]
	var project t3codeProject
	var asked t3codeAsked
	threadID := ""
	if w != nil {
		project, asked, threadID = w.project, w.asked, w.thread.ThreadID
	}
	b.mu.Unlock()
	switch {
	case w == nil:
		return false, &rpc.Error{Code: "session_gone", Message: "这个会话已经不在 T3 Code 里了"}
	case threadID != "":
		return b.send(ctx, threadID, text, pics, steer)
	}
	th, err := b.launch(ctx, project, text, pics, asked)
	if err != nil {
		return false, err
	}
	b.mu.Lock()
	if cur := b.waiting[sid]; cur == w { // not closed meanwhile; if it was, the thread is listed as any other
		w.thread = th
		b.threadOf[sid] = th.ThreadID
		b.threads[th.ThreadID] = th
	}
	b.rememberEffortLocked(th)
	b.mu.Unlock()
	b.wakeSoon()
	return false, nil
}

// openedLocked is the waiting session each started thread goes on under, by T3 thread id. b.mu held.
func (b *t3codeBridge) openedLocked() map[string]string {
	out := make(map[string]string, len(b.waiting))
	for sid, w := range b.waiting {
		if w.thread.ThreadID != "" {
			out[w.thread.ThreadID] = sid
		}
	}
	return out
}

// waitingRowsLocked are the rows of the waiting sessions T3 Code does not list (yet), in id order, adding the started
// ones to threadOf and byID (refresh's, holding the threads it listed). A started thread that T3 Code listed and no
// longer does (archived, deleted) takes its session with it. b.mu held.
func (b *t3codeBridge) waitingRowsLocked(threadOf map[string]string, byID map[string]t3codeThreadListed) []map[string]any {
	var out []map[string]any
	for _, sid := range slices.Sorted(maps.Keys(b.waiting)) {
		w := b.waiting[sid]
		tid := w.thread.ThreadID
		switch _, listed := byID[tid]; {
		case tid == "":
			out = append(out, w.rowLocked(sid))
		case listed:
			w.listed = true
		case w.listed:
			delete(b.waiting, sid)
		default: // started, not listed yet
			out = append(out, w.rowLocked(sid))
			threadOf[sid] = tid
			byID[tid] = w.thread
		}
	}
	return out
}

// rowLocked is the waiting session's row: its thread's once started, else an idle one in its project with the agent,
// model, effort and mode its thread would start with (planned; the agent of the launcher's kind when that could not be
// told). b.mu held.
func (w *t3codeWaiting) rowLocked(sid string) map[string]any {
	th := w.thread
	if th.ThreadID == "" {
		pl := w.planned
		th = t3codeThreadListed{ThreadID: "waiting", ProjectID: w.project.ID, UpdatedAt: w.since.Format(time.RFC3339Nano),
			ProviderInstanceID: pl.instance, Model: pl.model, RuntimeMode: pl.runtimeMode, InteractionMode: pl.interactionMode,
			effort: pl.effort}
		if th.ProviderInstanceID == "" && (w.asked.kind != "" || w.asked.launcher != "") {
			th.ProviderInstanceID = t3codeDrivers[firstOf(w.asked.kind, launcherAgentType(w.asked.launcher))]
		}
	}
	row, _ := mapT3CodeThread(th, w.project)
	row["session_id"] = sid
	return row
}

// sessionOf is the Persona session id of a T3 thread: the waiting session its first message went to, else its own.
func (b *t3codeBridge) sessionOf(threadID string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	for sid, w := range b.waiting {
		if w.thread.ThreadID == threadID {
			return sid
		}
	}
	return t3codeSessionID(threadID)
}
