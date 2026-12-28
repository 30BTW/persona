package recordingext

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// Rules of a meeting's room that the retired in-process module kept and no test of the extension did.

// Ended from the hub, a meeting still gives its room what was said last, and its room ends after that turn.
func TestAMeetingTheHubEndsStillTellsItsRoom(t *testing.T) {
	x := newRoomTest(t, "listener")
	x.say(1)
	x.ready()
	x.looks()
	x.host.turnEnds()
	x.say(1)
	if rec := x.post("/stop", `{}`); rec.Code != http.StatusOK {
		t.Fatalf("stop = %d %s", rec.Code, rec.Body)
	}
	for range 15 {
		x.wait(20 * time.Second)
		x.host.turnEnds()
	}
	got := x.told("feed-")
	if len(got) != 2 || !strings.HasSuffix(got[1].id, "-end") || !slices.Equal(linesIn(got[1].text), []int{1}) {
		t.Errorf("batches %+v, want the last line in the end batch", got)
	}
	if room := x.room(); room.State != "ended" {
		t.Errorf("room = %+v", room)
	}
}

// botFeed is the meeting bot's connection to the program; the returned function reads its next frame.
func (x *roomTest) botFeed() (*websocket.Conn, func() map[string]any) {
	x.t.Helper()
	srv := httptest.NewServer(x.app.capture.Handler())
	x.t.Cleanup(srv.Close)
	feed, _, err := websocket.Dial(x.t.Context(), "ws"+strings.TrimPrefix(srv.URL, "http")+"/capture/recordings/"+botMeeting+"/feed",
		&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer token"}}})
	if err != nil {
		x.t.Fatal(err)
	}
	x.t.Cleanup(func() { _ = feed.CloseNow() })
	ctx, cancel := context.WithTimeout(x.t.Context(), 5*time.Second)
	x.t.Cleanup(cancel)
	next := func() map[string]any {
		x.t.Helper()
		_, raw, err := feed.Read(ctx)
		if err != nil {
			x.t.Fatal(err)
		}
		ev := map[string]any{}
		_ = json.Unmarshal(raw, &ev)
		return ev
	}
	if ev := next(); ev["type"] != "ready" {
		x.t.Fatalf("first %v", ev)
	}
	return feed, next
}

// A role chosen in an app reaches the meeting's bot, whose next upload says it rather than the old one.
func TestTheBotIsToldTheRoleChosenInAnApp(t *testing.T) {
	x := newRoomTest(t, "listener")
	x.ready()
	_, next := x.botFeed()
	wantAnswer(t, x.app, http.MethodPut, botMeeting+"/attendance", `{"attendance":"participant"}`, http.StatusOK, "")
	if ev := next(); ev["type"] != "attendance" || ev["attendance"] != "participant" {
		t.Errorf("the bot got %v", ev)
	}
}

// The meeting page says whether the bot can speak and why it cannot, while the bot is there, and hears of a change.
func TestWhetherTheBotCanSpeak(t *testing.T) {
	x := newRoomTest(t, "participant")
	news := make(chan string, 8)
	x.app.apiBroadcast = func(_ context.Context, _ string, payload any) error {
		if ev, ok := payload.(liveAPIEvent); ok {
			news <- strings.Join(ev.Changed, ",")
		}
		return nil
	}
	feed, _ := x.botFeed()
	says := func(frame string) {
		t.Helper()
		if err := feed.Write(t.Context(), websocket.MessageText, []byte(frame)); err != nil {
			t.Fatal(err)
		}
	}
	shows := func(when string, can, why any) {
		t.Helper()
		select {
		case part := <-news:
			if part != "room" {
				t.Errorf("%s: the apps hear of %s", when, part)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: the apps hear nothing", when)
		}
		for _, query := range []string{"", "?parts=room"} {
			if _, live := phone(t, x.app, http.MethodGet, botMeeting+"/live"+query, nil); live["can_speak"] != can || live["speak_unavailable"] != why {
				t.Errorf("%s, live%s: can_speak %v, speak_unavailable %v", when, query, live["can_speak"], live["speak_unavailable"])
			}
		}
	}
	says(`{"type":"start"}`)
	says(`{"type":"speak_unavailable","reason":"voice_outdated"}`)
	shows("an outdated voice extension", nil, "voice_outdated")
	if _, out := phone(t, x.app, http.MethodPut, botMeeting+"/attendance", `{"attendance":"participant"}`); out["can_speak"] != false || out["speak_unavailable"] != "voice_outdated" {
		t.Errorf("a role chosen meanwhile: %v", out)
	}
	<-news // the role's own
	says(`{"type":"can_speak","on":true}`)
	shows("it can", true, nil)
	_ = feed.Close(websocket.StatusNormalClosure, "")
	shows("the bot left", nil, nil)
}

// The apps hear of the topics and highlights the room writes, and of nothing when they stay as they were.
func TestTheAppsHearWhatTheRoomWrites(t *testing.T) {
	for part, args := range map[string]string{
		"topics":     `{"topics":[{"title":"Export cap","state":"current"}]}`,
		"highlights": `{"highlights":[{"text":"The cap stays","said_at":"CLOCK"}]}`,
	} {
		t.Run(part, func(t *testing.T) {
			x := newRoomTest(t, "listener")
			x.say(3)
			heard := make(chan liveAPIEvent, 10)
			x.app.live.mu.Lock()
			x.app.apiBroadcast = func(_ context.Context, _ string, payload any) error {
				heard <- payload.(liveAPIEvent)
				return nil
			}
			x.app.live.mu.Unlock()
			clock := x.app.c5dStartedAt(t.Context(), botMeeting).Add(5 * time.Second).In(x.app.zoneOr()).Format("15:04")
			set := func() {
				t.Helper()
				raw := json.RawMessage(strings.ReplaceAll(args, "CLOCK", clock))
				if out := x.app.runC5dRoomTool(t.Context(), botMeeting, "meeting_"+part+"_set", raw); out.Failed {
					t.Fatal(out.Text)
				}
			}
			set()
			select {
			case ev := <-heard:
				if !slices.Equal(ev.Changed, []string{part}) || ev.Revs[part] != 1 {
					t.Errorf("the apps heard %+v", ev)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the apps heard nothing")
			}
			set() // the same again: nothing to tell
			x.app.live.mu.Lock()
			defer x.app.live.mu.Unlock()
			if next := x.app.live.due[botMeeting]; next != nil && len(next.parts) > 0 {
				t.Errorf("unchanged, and the apps are to hear %v", next.parts)
			}
		})
	}
}

// addPhoto uploads a photo of the meeting, taken three seconds in.
func (x *roomTest) addPhoto(id string) {
	x.t.Helper()
	var raw bytes.Buffer
	if err := jpeg.Encode(&raw, image.NewGray(image.Rect(0, 0, 4, 4)), nil); err != nil {
		x.t.Fatal(err)
	}
	if rec := x.post("/photos", `{"id":"`+id+`","at":3,"text":"SECRET-BOARD","mime":"image/jpeg","data":"`+base64.StdEncoding.EncodeToString(raw.Bytes())+`"}`); rec.Code != http.StatusOK {
		x.t.Fatalf("photo = %d %s", rec.Code, rec.Body)
	}
}

const roomPhotoID = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"

// While nobody can say that the room was told of a deleted photo, a question is answered from the meeting's material,
// which has no deleted photo, and not in the room. Told, the room answers again.
func TestNoQuestionToARoomThatMayStillHaveADeletedPhoto(t *testing.T) {
	for name, tc := range map[string]struct{ fails, works func(x *roomTest) }{
		"the list cannot be read": {
			func(x *roomTest) {
				x.host.captureHost.mu.Lock()
				defer x.host.captureHost.mu.Unlock()
				x.host.broken = "/read-book"
			},
			func(x *roomTest) {
				x.host.captureHost.mu.Lock()
				defer x.host.captureHost.mu.Unlock()
				x.host.broken = ""
			},
		},
		"the withdrawal does not go": {
			func(x *roomTest) { x.host.set(func() { x.host.blocked = "photo-withdrawn-" }) },
			func(x *roomTest) { x.host.set(func() { x.host.blocked = "" }) },
		},
	} {
		t.Run(name, func(t *testing.T) {
			x := newRoomTest(t, "listener")
			x.host.answers = func(string) string { return `{"answer":"From the material."}` }
			x.host.reply = "From the room."
			x.ready()
			x.addPhoto(roomPhotoID)
			x.wait(20 * time.Second)
			x.host.turnEnds()
			if len(x.told("photo-"+roomPhotoID)) != 1 {
				t.Fatal("the room never had the photo")
			}
			x.upload("off", nil)
			wantAnswer(t, x.app, http.MethodDelete, botMeeting+"/photos/1", nil, http.StatusOK, "")
			x.upload("listener", nil)
			tc.fails(x)
			x.ask(`{"id":"` + roomAskID + `","question":"What does the board say?","at":5}`)
			if q := x.answered(true); q.State != "answered" || q.Via != "material" || q.Answer != "From the material." {
				t.Errorf("ask = %+v, want an answer from the material", q)
			}
			if sent := x.told("ask-"); len(sent) != 0 {
				t.Errorf("the room was asked %q", idsOf(sent))
			}
			x.host.captureHost.mu.Lock()
			asked := strings.Join(x.host.captureHost.asked, "\n")
			x.host.captureHost.mu.Unlock()
			if !strings.Contains(asked, "What does the board say?") || strings.Contains(asked, "SECRET-BOARD") {
				t.Errorf("the model was given %q", asked)
			}
			tc.works(x)
			x.looksFor(3)
			const again = "a0000000-0000-4000-8000-000000000009"
			x.ask(`{"id":"` + again + `","question":"And now?","at":5}`)
			for end := time.Now().Add(5 * time.Second); ; <-time.After(2 * time.Millisecond) {
				if q := findLiveAsk(x.host.live(botMeeting).Asks, again); q != nil && q.State != "pending" {
					if q.Via != "room" || len(x.told("photo-withdrawn-")) != 1 {
						t.Errorf("once told: %+v", q)
					}
					break
				}
				if time.Now().After(end) {
					t.Fatal("the second question was never answered")
				}
				x.app.runRoomLooks(t.Context())
				x.host.turnEnds()
			}
			if err := x.app.gate.drain(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// The room is told why a note was not kept: a photo that was withdrawn must not be described again.
func TestWhyThePhotoNoteWasNotKept(t *testing.T) {
	x := newRoomTest(t, "listener")
	x.ready()
	x.addPhoto(roomPhotoID)
	x.wait(20 * time.Second)
	x.host.turnEnds()
	note := func(args, want string, failed bool) {
		t.Helper()
		if out := x.app.runC5dRoomTool(t.Context(), botMeeting, "meeting_photo_note", json.RawMessage(args)); out.Failed != failed || !strings.Contains(out.Text, want) {
			t.Errorf("%.40s: %+v, want %q", args, out, want)
		}
	}
	note(`{"photo":1,"text":"The cap is 4 MB."}`, "Noted", false)
	note(`{"photo":1,"text":"  "}`, "text is empty", true)
	note(`{"photo":1,"text":"`+strings.Repeat("x", 1001)+`"}`, "over the 1000", true)
	note(`{"photo":7,"text":"x"}`, "there is no photo 7", true)
	wantAnswer(t, x.app, http.MethodDelete, botMeeting+"/photos/1", nil, http.StatusOK, "")
	note(`{"photo":1,"text":"x"}`, "it was withdrawn", true)
}

// A photo deleted while Persona was off is withdrawn from the room before the next question is asked there.
func TestADeletedPhotoIsWithdrawnBeforeAQuestion(t *testing.T) {
	x := newRoomTest(t, "listener")
	x.ready()
	x.addPhoto(roomPhotoID)
	x.wait(20 * time.Second)
	x.host.turnEnds()
	x.upload("off", nil)
	wantAnswer(t, x.app, http.MethodDelete, botMeeting+"/photos/1", nil, http.StatusOK, "")
	x.upload("listener", nil)
	x.ask(`{"id":"` + roomAskID + `","question":"What does the board say?","at":5}`)
	if q := x.answered(true); q.State != "answered" {
		t.Fatalf("ask = %+v", q)
	}
	sent := x.host.calls("send")
	at := func(prefix string) int {
		return slices.IndexFunc(sent, func(c roomCall) bool { return strings.HasPrefix(c.id, prefix) })
	}
	if w := at("photo-withdrawn-"); w < 0 || w > at("ask-") || len(x.told("photo-withdrawn-")) != 1 {
		t.Errorf("sent %+v, want the withdrawal, then the question", sent)
	}
	for _, c := range x.host.calls("send") {
		if c.busy {
			t.Errorf("%s went while the room worked", c.id)
		}
	}
}

// A new role nobody can say reached the room is asked about under the id it went with, never sent as another message,
// and does not keep the meeting from the room.
func TestARoleInDoubtIsNotSaidAgain(t *testing.T) {
	x := newRoomTest(t, "listener")
	x.ready()
	x.host.set(func() { x.host.outcome = "unknown" })
	x.say(1)
	x.upload("participant", nil)
	for range 30 {
		x.wait(20 * time.Second)
		x.host.turnEnds()
	}
	if got := x.told("role-"); len(got) != 1 {
		t.Errorf("the room was told its role %d times: %+v", len(got), got)
	}
	if got := x.told("feed-"); len(got) != 1 || !slices.Equal(linesIn(got[0].text), []int{0}) {
		t.Errorf("batches %+v, want the line said meanwhile", got)
	}
}

// share is the bot's word of a document shared in the meeting, or of its text as it is now.
func (x *roomTest) share(id, content string) {
	x.t.Helper()
	send(x.t, x.app.capture.Handler(), http.MethodPut, "/capture/recordings/"+botMeeting+"/artifacts", map[string]any{
		"id": id, "kind": "doc", "source": "chat", "at": 3, "title": "Plan " + id, "url": "https://example.com/" + id, "content": content})
}

// looksFor has n looks made 20 seconds apart, the room's turns ending between them.
func (x *roomTest) looksFor(n int) {
	x.t.Helper()
	for range n {
		x.wait(20 * time.Second)
		x.host.turnEnds()
	}
}

func idsOf(calls []roomCall) (out []string) {
	for _, c := range calls {
		out = append(out, c.id)
	}
	return out
}

// A document shared in the meeting goes into its room once a version, however often it is looked at, shared again as it
// is, or the program restarts. Updates soon after it went are given as one, two minutes after it.
func TestASharedDocumentIsNotGivenTwice(t *testing.T) {
	x := newRoomTest(t, "listener")
	x.ready()
	x.share("d1", "The cap is 4 MB.")
	x.say(1)
	x.looksFor(3)
	x.share("d1", "The cap is 4 MB.")
	x.restart()
	x.looksFor(2)
	first := "artifact-" + botMeeting + "-1-v1"
	got := x.told("artifact-")
	if !slices.Equal(idsOf(got), []string{first}) || got[0].source != "meeting" || !strings.Contains(got[0].text, "The cap is 4 MB.") {
		t.Fatalf("documents %+v, want the first version once", got)
	}
	if feeds := x.told("feed-"); len(feeds) != 1 {
		t.Errorf("%d batches, want the line said meanwhile", len(feeds))
	}

	x = newRoomTest(t, "listener")
	x.ready()
	x.share("d1", "one")
	x.looksFor(1)
	x.share("d1", "two")
	x.share("d1", "three")
	x.looksFor(2)
	if got := x.told("artifact-"); len(got) != 1 {
		t.Fatalf("within the two minutes: %q", idsOf(got))
	}
	x.looksFor(12)
	got = x.told("artifact-")
	if !slices.Equal(idsOf(got), []string{first, "artifact-" + botMeeting + "-1-v3"}) || !strings.Contains(got[1].text, "three") {
		t.Errorf("after them: %q, want the last version only", idsOf(got))
	}
}

// Nobody can say whether a document reached the room: it is asked about under its id and never given again.
func TestASharedDocumentInDoubtIsNotGivenTwice(t *testing.T) {
	x := newRoomTest(t, "listener")
	x.ready()
	x.share("d1", "one")
	x.host.set(func() { x.host.outcome = "unknown" })
	x.looksFor(20)
	if got := x.told("artifact-"); len(got) != 1 {
		t.Errorf("given %d times", len(got))
	}
}

// One that does not go holds the meeting back three times at most, and not the other documents.
func TestADocumentThatCannotGoHoldsNothingUp(t *testing.T) {
	x := newRoomTest(t, "listener")
	x.ready()
	x.host.set(func() { x.host.blocked = "artifact-" + botMeeting + "-1-" })
	x.share("d1", "one")
	x.share("d2", "two")
	x.say(1)
	x.looksFor(20)
	sent := x.host.calls("send")
	before := slices.IndexFunc(sent, func(c roomCall) bool { return c.went })
	if before != roomSendTries {
		t.Errorf("%d tries before anything else went, want %d: %q", before, roomSendTries, idsOf(sent))
	}
	if got := x.told("artifact-"); len(got) != 1 || !strings.Contains(got[0].text, "two") {
		t.Errorf("documents %q, want the second", idsOf(got))
	}
	if got := x.told("feed-"); len(got) != 1 {
		t.Errorf("%d batches, want one", len(got))
	}
}

// Nothing shared goes in while Persona does not attend, nor after the meeting's end.
func TestNoDocumentWhileOffOrAfterTheEnd(t *testing.T) {
	x := newRoomTest(t, "listener")
	x.ready()
	x.upload("off", nil)
	x.share("d1", "one")
	x.looksFor(3)
	if got := x.host.calls("send"); len(got) != 0 {
		t.Fatalf("while off: %q", idsOf(got))
	}
	x.upload("listener", map[string]any{"ended_at": x.now().UTC().Format(time.RFC3339), "complete": true})
	x.looksFor(10)
	if got := x.told("artifact-"); len(got) != 0 {
		t.Errorf("after the end: %q", idsOf(got))
	}
}

// The room is told once why its answers are not said aloud, and once that they are again. A bot that loses its
// connection and comes back, saying nothing yet or the same, tells it nothing new.
func TestTheRoomHearsOnceWhyTheBotCannotSpeak(t *testing.T) {
	x := newRoomTest(t, "participant")
	x.ready()
	speech := func(feed *websocket.Conn, frames ...string) {
		t.Helper()
		for _, frame := range frames {
			if err := feed.Write(t.Context(), websocket.MessageText, []byte(frame)); err != nil {
				t.Fatal(err)
			}
		}
	}
	known := func(why string, said bool) {
		t.Helper()
		within(t, "the bot's word", func() bool {
			_, w, s := x.app.capture.Speech(botMeeting)
			return w == why && s == said
		})
	}
	const refused = `{"type":"speak_unavailable","reason":"realtime_refused"}`
	feed, _ := x.botFeed()
	speech(feed, `{"type":"start"}`, refused)
	known("realtime_refused", true)
	x.looksFor(6)
	got := x.told("role-")
	if len(got) != 1 || !strings.Contains(got[0].text, "did not open the meeting's live audio") {
		t.Fatalf("roles %+v, want the reason once", got)
	}
	for range 3 {
		_ = feed.Close(websocket.StatusNormalClosure, "")
		known("", false)
		x.looksFor(2)
		feed, _ = x.botFeed()
		speech(feed, `{"type":"start"}`)
		x.looksFor(2)
		speech(feed, refused)
		known("realtime_refused", true)
		x.looksFor(2)
	}
	if got := x.told("role-"); len(got) != 1 {
		t.Fatalf("told %d times over three reconnects: %q", len(got), idsOf(got))
	}
	speech(feed, `{"type":"speak_unavailable","reason":""}`, `{"type":"can_speak","on":true}`)
	known("", true)
	x.looksFor(6)
	if got := x.told("role-"); len(got) != 2 || !strings.Contains(got[1].text, "answers may be said aloud") {
		t.Errorf("roles %q, want that it can speak once", idsOf(got))
	}
}

// A role the room does not take holds the meeting back three times at most.
func TestARoleThatCannotGoHoldsNothingUp(t *testing.T) {
	x := newRoomTest(t, "listener")
	x.ready()
	x.host.set(func() { x.host.blocked = "role-" })
	x.say(1)
	x.upload("participant", nil)
	x.looksFor(20)
	sent := x.host.calls("send")
	if n := slices.IndexFunc(sent, func(c roomCall) bool { return c.went }); n != roomSendTries || !strings.HasPrefix(sent[n].id, "feed-") {
		t.Errorf("sent %q, want the batch after %d tries of the role", idsOf(sent), roomSendTries)
	}
}

// A shared image artifact whose asset read fails transiently is retried rather than forwarded without its image,
// and after roomSendTries failed attempts it yields to other documents and transcript batches.
func TestSharedImageArtifactRetriesOnTransientAssetReadError(t *testing.T) {
	x := newRoomTest(t, "listener")
	x.ready()
	var raw bytes.Buffer
	if err := jpeg.Encode(&raw, image.NewGray(image.Rect(0, 0, 4, 4)), nil); err != nil {
		t.Fatal(err)
	}
	send(t, x.app.capture.Handler(), http.MethodPut, "/capture/recordings/"+botMeeting+"/artifacts", map[string]any{
		"id": "img-1", "kind": "image", "source": "chat", "at": 3,
		"title": "Whiteboard", "mime": "image/jpeg", "image_data": raw.Bytes(),
	})
	x.share("d2", "Follow-up doc")
	x.say(1)

	x.host.captureHost.mu.Lock()
	x.host.broken = "/get-asset"
	x.host.captureHost.mu.Unlock()

	for range 12 {
		x.wait(time.Minute)
		x.host.turnEnds()
	}
	imgID := "artifact-" + botMeeting + "-1-v1"
	for _, c := range x.told("artifact-") {
		if c.id == imgID {
			t.Fatalf("image artifact was forwarded during asset read failure (images=%d): %+v", c.images, c)
		}
	}
	if got := x.told("artifact-" + botMeeting + "-2-v1"); len(got) != 1 {
		t.Fatalf("healthy doc blocked by failing image artifact: %q", idsOf(x.told("artifact-")))
	}
	if got := x.told("feed-"); len(got) != 1 {
		t.Fatalf("transcript batch blocked by failing image artifact: %q", idsOf(got))
	}

	x.host.captureHost.mu.Lock()
	x.host.broken = ""
	x.host.captureHost.mu.Unlock()

	for range 4 {
		x.wait(time.Minute)
		x.host.turnEnds()
	}
	got := x.told(imgID)
	if len(got) != 1 || got[0].images != 1 {
		t.Fatalf("after asset recovery: %+v, want single delivery with 1 image", got)
	}
}
