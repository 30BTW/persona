package recordingext

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/capturelive"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/meetingroom"
	"github.com/nwverse/persona/sdk/go/wire"
)

// sentEvents keeps the events an app broadcasts, as every client receives them.
type sentEvents struct {
	mu   sync.Mutex
	at   []time.Time
	sent []map[string]any
}

func (s *sentEvents) broadcast(_ context.Context, _ string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	var ev map[string]any
	if err := json.Unmarshal(raw, &ev); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.at, s.sent = append(s.at, time.Now()), append(s.sent, ev)
	return nil
}

func (s *sentEvents) take() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.sent
	s.sent = nil
	return out
}

// wantEvent checks that ev names recording id, exactly the changed parts and their revisions, and nothing else.
func wantEvent(t *testing.T, ev map[string]any, id string, revs map[string]float64) {
	t.Helper()
	keys := slices.Sorted(maps.Keys(ev))
	if !slices.Equal(keys, []string{"changed", "recording_id", "revs"}) {
		t.Fatalf("event carries %v: %v", keys, ev)
	}
	var changed []string
	for _, p := range ev["changed"].([]any) {
		changed = append(changed, p.(string))
	}
	slices.Sort(changed)
	got := map[string]float64{}
	for p, rev := range ev["revs"].(map[string]any) {
		got[p] = rev.(float64)
	}
	if ev["recording_id"] != id || !slices.Equal(changed, slices.Sorted(maps.Keys(revs))) || !maps.Equal(got, revs) {
		t.Fatalf("event = %v, want %s with %v", ev, id, revs)
	}
}

func liveEventsApp() (*runtimeApp, *fakeMediaDocs, *sentEvents) {
	docs := &fakeMediaDocs{state: mediaTestState(), lc: mediaTestContext()}
	docs.lc.Transcription = &docwriter.TranscriptionInfo{Mode: "hub", State: "live"}
	docs.lc.Revs["transcription"], docs.lc.Revs["room"] = 7, 5
	sent := &sentEvents{}
	return &runtimeApp{docs: docs, apiBroadcast: sent.broadcast}, docs, sent
}

// pass lets d go by on the test's own clock, and what is due then happen.
func pass(d time.Duration) {
	<-time.After(d)
	synctest.Wait()
}

const eventsID = "11111111-1111-4111-8111-111111111111"

// What the hub hears of a meeting goes to the recorder's own socket. Every other client is told only which parts
// changed, with their revisions, at most once a second, and no change is lost on the way.
func TestMeetingLiveEventCarriesNoContent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		app, docs, sent := liveEventsApp()
		app.captureEvent(eventsID, capturelive.FeedEvent{Type: "line", N: 1, Start: 1, End: 2, Text: "second"})
		synctest.Wait()
		first := sent.take()
		if len(first) != 1 {
			t.Fatalf("events after the first sentence = %v", first)
		}
		wantEvent(t, first[0], eventsID, map[string]float64{"lines": 2})

		// Within the second: another sentence, a problem and what a feed connection is answered, which changes nothing.
		docs.lc.Live.Segments = append(docs.lc.Live.Segments, docwriter.LiveSegment{Start: 2, End: 3, Text: "third"})
		app.captureEvent(eventsID, capturelive.FeedEvent{Type: "line", N: 2, Start: 2, End: 3, Text: "third"})
		docs.lc.Revs["transcription"] = 8
		app.captureEvent(eventsID, capturelive.FeedEvent{Type: "problem", Code: "upstream_busy"})
		app.captureEvent(eventsID, capturelive.FeedEvent{Type: "ack", At: 3})
		pass(liveEventEvery - time.Millisecond)
		if early := sent.take(); len(early) != 0 {
			t.Fatalf("events within the second = %v", early)
		}
		pass(time.Millisecond)
		second := sent.take()
		if len(second) != 1 {
			t.Fatalf("events after the second = %v", second)
		}
		wantEvent(t, second[0], eventsID, map[string]float64{"lines": 3, "transcription": 8})

		pass(time.Minute)
		if more := sent.take(); len(more) != 0 || len(app.live.due) != 0 {
			t.Fatalf("a quiet meeting still sends %v, or is still kept (%d)", more, len(app.live.due))
		}
	})
}

// Captions, sentences, the owner's own requests and the room share the one event a second of their recording; another
// recording has its own.
func TestMeetingLiveEventsShareTheSecond(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		app, _, sent := liveEventsApp()
		const other = "22222222-2222-4222-8222-222222222222"
		for range 50 { // five seconds of captions
			app.captureEvent(eventsID, capturelive.FeedEvent{Type: "interim", Start: 1, Text: "a caption"})
			app.publishLiveEvent(eventsID, []string{"asks"}, map[string]int64{"asks": 4})
			app.meetingEvent(meetingroom.MeetingEvent{RecordingID: eventsID, Changed: []string{"room"}})
			pass(100 * time.Millisecond)
		}
		app.publishLiveEvent(other, []string{"photos"}, map[string]int64{"photos": 9})
		pass(2 * liveEventEvery)
		var last time.Time
		own, others := 0, 0
		for i, ev := range sent.sent {
			if ev["recording_id"] == other {
				others++
				wantEvent(t, ev, other, map[string]float64{"photos": 9})
				continue
			}
			own++
			if own > 1 && sent.at[i].Sub(last) < liveEventEvery {
				t.Fatalf("two events %s apart", sent.at[i].Sub(last))
			}
			last = sent.at[i]
			revs := ev["revs"].(map[string]any)
			if revs["asks"] != 4.0 || revs["room"] != 5.0 || !slices.Contains(ev["changed"].([]any), any("interim")) {
				t.Fatalf("event = %v", ev)
			}
		}
		if own < 5 || own > 7 || others != 1 {
			t.Fatalf("%d events of the meeting in seven seconds, %d of the other", own, others)
		}
	})
}

// No caption is announced while the owner has Persona out of the meeting: the live view shows none then.
func TestMeetingLiveEventLeavesOutCaptionsWhileOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		app, docs, sent := liveEventsApp()
		docs.lc.Room.Attendance, docs.lc.Meta.Attendance = "off", "off"
		app.captureEvent(eventsID, capturelive.FeedEvent{Type: "interim", Start: 1, Text: "a caption"})
		pass(2 * liveEventEvery)
		if got := sent.take(); len(got) != 0 {
			t.Fatalf("events = %v", got)
		}
	})
}

// The extension as it runs: the recorder still gets every caption and sentence word for word, and the clients' events
// say only what changed.
func TestMeetingLiveEventOfARunningMeeting(t *testing.T) {
	host, speech := newCaptureHost(t), newSpeechHost(t)
	app := host.start(t)
	told, sent := make(chan struct{}, 64), &sentEvents{}
	app.apiBroadcast = func(ctx context.Context, event string, payload any) error {
		defer func() { told <- struct{}{} }()
		return sent.broadcast(ctx, event, payload)
	}
	upload(t, app, botMeeting, phoneSays(1))
	recorder := listen(t, app)
	hear(app, 0)
	job := speech.job(t)
	start, caption := 0.0, "said dur"
	job.frame(wire.TranscriptionFrame{Type: wire.TFInterim, Start: &start, Text: &caption})
	if ev := recorder.next(t, "interim"); ev.Text != caption {
		t.Errorf("the recorder's caption = %+v", ev)
	}
	job.say(0, 1, "said during the meeting")
	if ev := recorder.next(t, "line"); ev.N != 0 || ev.Text != "said during the meeting" {
		t.Errorf("the recorder's line = %+v", ev)
	}
	revs := map[string]any{}
	for deadline := time.After(10 * time.Second); revs["lines"] == nil || revs["interim"] == nil; {
		select {
		case <-told:
		case <-deadline:
			t.Fatalf("the clients were told only of %v", revs)
		}
		for _, ev := range sent.take() {
			if keys := slices.Sorted(maps.Keys(ev)); !slices.Equal(keys, []string{"changed", "recording_id", "revs"}) {
				t.Fatalf("the clients are told %v", ev)
			}
			maps.Copy(revs, ev["revs"].(map[string]any))
		}
	}
	if revs["lines"] != 1.0 || revs["interim"] != float64(app.capture.Interim(botMeeting).Rev) {
		t.Errorf("revisions = %v", revs)
	}
}
