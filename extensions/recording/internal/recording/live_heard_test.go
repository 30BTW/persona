package recordingext

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/sdk/go/wire"
)

// botFeed is the connection a meeting bot brings the meeting's audio and Persona's part in it with.
func botFeed(t *testing.T, app *runtimeApp, frames ...string) *websocket.Conn {
	t.Helper()
	c := dialCapture(t, app, "/capture/recordings/"+botMeeting+"/feed")
	tell(t, c, frames...)
	return c
}

func tell(t *testing.T, c *websocket.Conn, frames ...string) {
	t.Helper()
	for _, f := range frames {
		if err := c.Write(t.Context(), websocket.MessageText, []byte(f)); err != nil {
			t.Fatal(err)
		}
	}
}

func wantTimeline(t *testing.T, host *captureHost, want string) {
	t.Helper()
	var got any
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); <-time.After(5 * time.Millisecond) {
		tr, _ := host.doc(t, botMeeting, kbdoc.DocMeeting)["transcription"].(map[string]any)
		if got = tr["timeline"]; got != nil && sameJSON(t, got, want) {
			return
		}
	}
	t.Fatalf("timeline = %v, want %s", got, want)
}

// A bot tells when Persona speaks and what its role is over its own connection only. The meeting keeps it, also when
// the extension starts again, one with what the bot's uploads say, and the final text has Persona's echo marked by it.
func TestABotsMeetingKeepsWhenPersonaSpoke(t *testing.T) {
	host, speech := newCaptureHost(t), newSpeechHost(t)
	app := host.start(t)
	upload(t, app, botMeeting, botUpload(1, "listener", nil))
	events := listen(t, app)
	hear(app, 0)
	speech.job(t).say(0, 1, "we ship on Friday") // before the bot told that Persona was speaking
	events.next(t, "line")
	c := botFeed(t, app, `{"type":"start","timeline":{"roles":[{"at":0,"attendance":"participant"}]}}`,
		`{"type":"speaking","on":true,"at":0.2,"text":"We ship on Friday."}`, `{"type":"speaking","on":false,"at":1.2}`,
		`{"type":"role","at":5,"attendance":"listener"}`)
	const first = `"roles":[{"at":0,"attendance":"participant"},{"at":5,"attendance":"listener"}],"speaking":[{"start":0.2,"end":1.2,"text":"We ship on Friday."}`
	wantTimeline(t, host, `{`+first+`]}`)
	_ = c.CloseNow()

	app = host.start(t)
	botFeed(t, app, `{"type":"start"}`, `{"type":"speaking","on":true,"at":8,"text":"Noted."}`, `{"type":"speaking","on":false,"at":9}`)
	const all = `{` + first + `,{"start":8,"end":9,"text":"Noted."}]}`
	wantTimeline(t, host, all)
	done := botUpload(2, "listener", map[string]any{"complete": true, "timeline": map[string]any{
		"speaking": []any{map[string]any{"start": 0.2, "end": 1.2, "text": "We ship on Friday."}}}})
	upload(t, app, botMeeting, done)
	wantTimeline(t, host, all)

	speech.set(true, "")
	app = host.start(t)
	app.final.retry = finalRetryConfig{} // the service is out of reach: the live text is the final one
	app.final.run(t.Context())
	if err := app.final.drain(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantStored(t, host, "hub_segments.json", "we ship on Friday")
	if got := host.echoes(t); len(got) != 1 || !got[0] {
		t.Errorf("echo marks of the final text = %v, want Persona's words marked", got)
	}
}

// While a bot says Persona is speaking, what may be its echo waits, and the role it tells decides what is shared.
func TestABotsMeetingSharesOnlyWhatOthersSay(t *testing.T) {
	host, speech := newCaptureHost(t), newSpeechHost(t)
	app := host.start(t)
	upload(t, app, botMeeting, botUpload(1, "listener", nil))
	c := botFeed(t, app, `{"type":"start"}`, `{"type":"speaking","on":true,"at":1,"text":"We ship on Friday."}`)
	if err := c.Write(t.Context(), websocket.MessageBinary, make([]byte, maxAudioFrame/2)); err != nil { // its job opens after what was told
		t.Fatal(err)
	}
	events := listen(t, app)
	job := speech.job(t)
	job.say(1, 2, "we ship on Friday")
	job.say(2, 3, "which one")
	tell(t, c, `{"type":"speaking","on":false,"at":2}`)
	if ev := events.next(t, "line"); ev.Text != "which one" {
		t.Fatalf("line %q", ev.Text)
	}
	tell(t, c, `{"type":"role","at":4,"attendance":"off"}`, `{"type":"role","at":6,"attendance":"listener"}`)
	wantTimeline(t, host, `{"roles":[{"at":4,"attendance":"off"},{"at":6,"attendance":"listener"}],"speaking":[{"start":1,"end":2,"text":"We ship on Friday."}]}`)
	job.say(4, 5, "between us")
	job.say(6, 7, "back again")
	if ev := events.next(t, "line"); ev.Text != "back again" {
		t.Fatalf("line %q", ev.Text)
	}
	wantStored(t, host, "live.json", "which one", "back again")
}

// The end of an answer that went with the bot's connection comes with its next upload.
func TestABotsUploadEndsAnAnswerWhoseConnectionIsGone(t *testing.T) {
	host, speech := newCaptureHost(t), newSpeechHost(t)
	app := host.start(t)
	upload(t, app, botMeeting, botUpload(1, "listener", nil))
	events := listen(t, app)
	c := botFeed(t, app, `{"type":"start"}`, `{"type":"speaking","on":true,"at":0.5,"text":"Noted."}`)
	if err := c.Write(t.Context(), websocket.MessageBinary, make([]byte, maxAudioFrame/2)); err != nil {
		t.Fatal(err)
	}
	job := speech.job(t)
	job.say(1, 2, "what else")
	_ = c.CloseNow()
	for deadline := time.Now().Add(5 * time.Second); app.capture.Status().Active != 0; <-time.After(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the bot's connection is still there")
		}
	}
	upload(t, app, botMeeting, botUpload(2, "listener", map[string]any{"timeline": map[string]any{
		"speaking": []any{map[string]any{"start": 0.5, "end": 0.9, "text": "Noted."}}}}))
	if ev := events.next(t, "line"); ev.Text != "what else" {
		t.Fatalf("line %q", ev.Text)
	}
}

// askJustNow asks about what was said by second at, as a tap on the phone does, and returns the answer and how long it
// took. The phone counts lines the hub does not have.
func askJustNow(t *testing.T, app *runtimeApp, at float64) (docwriter.LiveAsk, time.Duration) {
	t.Helper()
	state, err := app.recordingState(t.Context(), botMeeting)
	if err != nil {
		t.Fatal(err)
	}
	next, began := 50, time.Now()
	ask := (&recordingAPI{app: app}).answerAskFromMaterial(t.Context(), botMeeting,
		docwriter.LiveAsk{ID: "a", QuestionSource: "heard", At: &at, LiveNext: &next, State: "pending"}, state)
	return ask, time.Since(began)
}

const heardWait = 3 * time.Second

func hubMeetingToAsk(t *testing.T) (*captureHost, *speechHost, *runtimeApp) {
	t.Helper()
	host, speech := newCaptureHost(t), newSpeechHost(t)
	host.answers = func(string) string { return `{"question":"What about the cap?","answer":"It stays.","sources":[]}` }
	app := host.start(t)
	app.askLiveWait, app.askLivePoll = heardWait, 5*time.Millisecond
	phoneUploads(t, app, 1, nil)
	hear(app, 0)
	return host, speech, app
}

func answered(t *testing.T, ask docwriter.LiveAsk, took time.Duration) {
	t.Helper()
	if ask.State != "answered" {
		t.Fatalf("ask = %+v, want it answered", ask)
	}
	if took >= heardWait {
		t.Fatalf("the answer waited %v for a sentence that came at once", took)
	}
}

// A question about what was just said waits for the sentence, which the service has not finished yet.
func TestAQuestionWaitsForWhatWasJustSaid(t *testing.T) {
	host, speech, app := hubMeetingToAsk(t)
	speech.job(t)
	speech.mu.Lock()
	speech.asked = "What did we decide about the cap?"
	speech.mu.Unlock()
	ask, took := askJustNow(t, app, 1)
	answered(t, ask, took)
	wantStored(t, host, "live.json", "What did we decide about the cap?")
}

// The question may come before the audio it is about.
func TestAQuestionWaitsForItsAudio(t *testing.T) {
	_, speech, app := hubMeetingToAsk(t)
	speech.job(t)
	speech.mu.Lock()
	speech.asked = "What did we decide about the cap?"
	speech.mu.Unlock()
	go func() {
		<-time.After(100 * time.Millisecond)
		hear(app, 1)
	}()
	ask, took := askJustNow(t, app, 1.5)
	answered(t, ask, took)
	if l, err := app.readLiveDoc(t.Context(), botMeeting); err != nil || len(l.Segments) != 1 || l.Segments[0].End != 2 {
		t.Fatalf("live log = %+v, %v; want the sentence finished once its audio was there, at second 2", l.Segments, err)
	}
}

// A sentence that waits because Persona speaks is waited for too.
func TestAQuestionWaitsForTheEndOfAnAnswer(t *testing.T) {
	_, speech, app := hubMeetingToAsk(t)
	job := speech.job(t)
	app.capture.Speaking(t.Context(), botMeeting, app, true, 0.2, "Noted.")
	job.say(0, 1, "And the cap?")
	go func() {
		<-time.After(100 * time.Millisecond)
		app.capture.Speaking(t.Context(), botMeeting, app, false, 0.4, "")
	}()
	ask, took := askJustNow(t, app, 1)
	answered(t, ask, took)
}

// The service chosen before still has the sentence the question is about.
func TestAQuestionWaitsForTheServiceBefore(t *testing.T) {
	_, speech, app := hubMeetingToAsk(t)
	old := speech.job(t)
	old.frame(wire.TranscriptionFrame{Type: wire.TFEnd})
	for at, next := 1, (*speechJob)(nil); next == nil; at++ {
		hear(app, at)
		select {
		case next = <-speech.jobs:
		case <-time.After(5 * time.Millisecond):
		}
	}
	go func() {
		<-time.After(100 * time.Millisecond)
		old.say(0, 1, "And the cap?")
		old.frame(wire.TranscriptionFrame{Type: wire.TFDone})
	}()
	ask, took := askJustNow(t, app, 1)
	answered(t, ask, took)
}

// While the phone's text stands in, its next upload brings the sentence.
func TestAQuestionWaitsForThePhonesUploadInTheFallback(t *testing.T) {
	host, speech, app := hubMeetingToAsk(t)
	speech.job(t).frame(wire.TranscriptionFrame{Type: wire.TFError, Code: wire.TEUpstreamForbidden, Fatal: true})
	for deadline := time.Now().Add(5 * time.Second); ; <-time.After(5 * time.Millisecond) {
		if tr, _ := host.doc(t, botMeeting, kbdoc.DocMeeting)["transcription"].(map[string]any); tr["fallback"] == true {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the fallback did not start")
		}
	}
	put := make(chan string, 1)
	go func() {
		<-time.After(100 * time.Millisecond)
		u := botUpload(2, "listener", map[string]any{"segments": []any{seg(0, 1, "And the cap?")}})
		delete(u, "capture")
		raw, _ := json.Marshal(u)
		req := httptest.NewRequest(http.MethodPut, recordingAPIPrefix+"/"+botMeeting, bytes.NewReader(raw))
		rec := httptest.NewRecorder()
		app.api.ServeHTTP(rec, req)
		put <- rec.Body.String()
	}()
	ask, took := askJustNow(t, app, 1)
	if out := <-put; !strings.Contains(out, `"stored"`) {
		t.Fatalf("upload = %s", out)
	}
	answered(t, ask, took)
}

// A service that says nothing holds the question up for the wait at most.
func TestAQuestionDoesNotWaitForEver(t *testing.T) {
	_, speech, app := hubMeetingToAsk(t)
	speech.job(t)
	app.askLiveWait = 200 * time.Millisecond
	ask, took := askJustNow(t, app, 30) // no audio reaches it
	if ask.State != "failed" || ask.Error != "nothing_heard" || took < 200*time.Millisecond || took > 5*time.Second {
		t.Fatalf("ask = %+v after %v", ask, took)
	}
}
