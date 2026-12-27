package recordingext

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/capturelive"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/meetingroom"
)

// The meeting_live event (docs/assistant/meeting-minutes.md "The meeting_live event"): it reaches every client, so it
// says only which parts of a recording changed and their revisions, at most once a second per recording. What was said
// goes to the recorder's own socket (http_audio.go), and the clients read the newer parts themselves.

// liveEventEvery is the least time between two events of one recording.
const liveEventEvery = time.Second

// liveAPIEvent is the event's payload.
type liveAPIEvent struct {
	RecordingID string           `json:"recording_id"`
	Changed     []string         `json:"changed,omitempty"`
	Revs        map[string]int64 `json:"revs,omitempty"`
}

// liveEventQueue gathers what changed of each recording until its next event may go out. A recording is in due from its
// first change until a second passed without another.
type liveEventQueue struct {
	mu  sync.Mutex
	due map[string]*liveChange
}

// liveChange is what one event will say. A part without a revision in revs has its current one looked up then.
type liveChange struct {
	parts []string
	revs  map[string]int64
}

// publishLiveEvent announces that recording id's live-view parts changed, with the revisions the caller knows. It
// runs after the durable write it describes and never waits for the event to go out.
func (a *runtimeApp) publishLiveEvent(id string, changed []string, revs map[string]int64) {
	if a == nil || a.apiBroadcast == nil || len(changed) == 0 {
		return
	}
	e := &a.live
	e.mu.Lock()
	defer e.mu.Unlock()
	next := e.due[id]
	if next == nil {
		next = &liveChange{revs: map[string]int64{}}
		if e.due == nil {
			e.due = map[string]*liveChange{}
		}
		e.due[id] = next
		time.AfterFunc(0, func() { a.sendLiveEvent(id) })
	}
	for _, p := range changed {
		if !slices.Contains(next.parts, p) {
			next.parts = append(next.parts, p)
		}
		if rev, ok := revs[p]; ok {
			next.revs[p] = max(next.revs[p], rev)
		} else {
			delete(next.revs, p) // changed again to a revision the caller did not say
		}
	}
}

// sendLiveEvent sends what changed of recording id since its last event, and looks again a second later.
func (a *runtimeApp) sendLiveEvent(id string) {
	e := &a.live
	e.mu.Lock()
	ev := e.due[id]
	if len(ev.parts) == 0 {
		delete(e.due, id)
		e.mu.Unlock()
		return
	}
	e.due[id] = &liveChange{revs: map[string]int64{}}
	e.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), hostEventWait)
	defer cancel()
	a.currentRevs(ctx, id, ev)
	if len(ev.parts) > 0 {
		_ = a.apiBroadcast(ctx, "meeting_live", liveAPIEvent{RecordingID: id, Changed: ev.parts, Revs: ev.revs})
	}
	time.AfterFunc(liveEventEvery, func() { a.sendLiveEvent(id) })
}

// currentRevs fills in the revisions ev is without, as GET …/live gives them. A caption is no change while Persona is
// out of the meeting: the live view shows none then.
func (a *runtimeApp) currentRevs(ctx context.Context, id string, ev *liveChange) {
	known := func(p string) bool { _, ok := ev.revs[p]; return ok }
	if !slices.ContainsFunc(ev.parts, func(p string) bool { return !known(p) }) {
		return
	}
	if a.capture != nil && slices.Contains(ev.parts, "interim") {
		if in := a.capture.Interim(id); in != nil {
			ev.revs["interim"] = in.Rev
		}
	}
	docs, ok := a.docs.(liveDocumentStore)
	if !ok {
		return
	}
	lc, err := docs.ReadLiveContext(ctx, id)
	if err != nil {
		return // the clients read the parts again without a revision to compare
	}
	info := lc.ViewInfo()
	for _, p := range ev.parts {
		if rev, ok := info.Revs[p]; ok && !known(p) {
			ev.revs[p] = rev
		}
	}
	if info.Attendance == "off" {
		ev.parts = slices.DeleteFunc(ev.parts, func(p string) bool { return p == "interim" })
		delete(ev.revs, "interim")
	}
}

// captureEvent announces what a live transcription's event changed. The event itself, with what was said, is the
// recorder's alone.
func (a *runtimeApp) captureEvent(id string, ev capturelive.FeedEvent) {
	switch ev.Type {
	case "interim":
		a.publishLiveEvent(id, []string{"interim"}, nil)
	case "line":
		a.publishLiveEvent(id, []string{"lines"}, nil)
	case "problem":
		a.publishLiveEvent(id, []string{"transcription"}, nil)
	}
}

func (a *runtimeApp) meetingEvent(ev meetingroom.MeetingEvent) {
	a.publishLiveEvent(ev.RecordingID, ev.Changed, ev.Revs)
}
