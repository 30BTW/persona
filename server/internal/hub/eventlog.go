package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/hub/extterminal/socketflow"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The event log (docs/operations/hub-restart.md "Event resume"): every message broadcastTo sends every app carries event_seq, one
// more than the last, and the hub keeps the latest ones. An app that reconnects says which stream and seq it had
// (?event_stream=&event_seq= on /api/v1/ws) and gets what it missed instead of starting over; its hello says whether
// that worked (resumed). A stopping hub hands the log to the next one through Postgres (settings "hub.event_log",
// taken once), so a deploy keeps the stream and its numbers; after a crash a new stream starts and apps refresh.
//
// What an app gets per connection (snapshots on connect, sessions_delta, a session's items and delta, terminal frames)
// is not in it: the snapshots are complete state, items resume by since_seq, terminals by epoch and after_seq.
//
// The stream, sequence and deletion tombstones live in socketflow.Replay; Hub.mu remains the only lock and the hub
// keeps the replay registration and broadcast observation points here.

// replaySource adapts the hub to the startup input socketflow.TakeStream needs:
// the random stream id, the saved-update projection in the hub's language, and the process log.
type replaySource struct{ h *Hub }

func (src replaySource) NewStreamID() string { return randomHex(8) }

func (src replaySource) Logf(format string, args ...any) { src.h.logf(format, args...) }

func (src replaySource) ProjectSavedUpdate(raw []byte) ([]byte, bool, error) {
	// The typed event's name was an unescaped JSON string even in earlier builds. Other events can stay byte for
	// byte, including those whose payload happens to name this event.
	if !bytes.Contains(raw, []byte(`"hub_update"`)) {
		return raw, false, nil
	}
	var envelope updateBroadcastEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, false, err
	}
	if envelope.Type != string(proto.HubUpdateEventType) {
		return raw, false, nil
	}
	redacted, err := redactUpdateEnvelope(envelope, src.h.userLang())
	if err != nil {
		return nil, false, err
	}
	return redacted, true, nil
}

// saveEventLog hands the log to the next hub process (a stopping hub, beginStop).
func (h *Hub) saveEventLog(ctx context.Context) error {
	if h.store == nil {
		return nil
	}
	h.mu.Lock()
	handover := h.replay.Handover(time.Now())
	h.mu.Unlock()
	return handover.Save(ctx, h.store)
}

// loadEventLog continues the stream the last hub handed over, if it did so lately; otherwise a new stream starts.
func (h *Hub) loadEventLog(ctx context.Context) {
	next := socketflow.TakeStream(ctx, h.store, replaySource{h})
	h.mu.Lock()
	h.replay.Rotate(next)
	h.mu.Unlock()
}

// resumeOf is the stream and last event a reconnecting client had (?event_stream=&event_seq=); resuming is false for
// a client that has none (a first connection, an older app).
func resumeOf(r *http.Request) (stream string, after int64, resuming bool) {
	q := r.URL.Query()
	stream = q.Get("event_stream")
	after, err := strconv.ParseInt(q.Get("event_seq"), 10, 64)
	return stream, after, stream != "" && err == nil
}

func (h *Hub) registerAndReplay(r *http.Request, c *client, hello wsHello) bool {
	stream, after, resuming := resumeOf(r)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.socketUnavailableLocked(c) {
		return false
	}
	audience := h.audienceLocked()
	h.clients[c] = struct{}{}
	c.told.Update(hello.Features, hello.UIPlacementsOwner)
	h.featuresChanged() // since the hello was written
	audience.add(c)
	if c.role == roleScoped || c.role == roleExtension {
		c.sendJSON(hello)
	} else {
		h.helloLocked(c, hello, stream, after, resuming)
	}
	c.bootstrap.Publish(c.out, false)
	return true
}

// helloLocked queues the hello, which says where the client's stream stands (event_stream, event_seq) and whether it
// resumes (resumed: what it missed follows at once, it need not refetch), then those events; h.mu is held.
func (h *Hub) helloLocked(c *client, hello wsHello, stream string, after int64, resuming bool) {
	current, seq, resumed, missed := h.replay.Resume(stream, after, resuming, randomHex)
	b, err := json.Marshal(wsStreamHello{
		wsHello:     hello,
		EventStream: current,
		EventSeq:    seq,
		Resumed:     resumed,
	})
	if err != nil {
		return
	}
	c.queue(b)
	for _, e := range missed {
		if e.Elicitation { // only for apps that said they answer forms: it has not said so yet; pending ones follow
			continue
		}
		if e.ApprovalMirror && !c.wants(featureApprovalMirrors) {
			continue
		}
		c.queue(i18n.ExtensionEvent(c.lang(), localizedMachineEvent(c.lang(), e.Body)))
	}
}
