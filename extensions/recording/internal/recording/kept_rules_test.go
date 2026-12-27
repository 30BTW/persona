package recordingext

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/sessionport"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/summarywriter"
	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Rules the assistant's tests of the retired in-process module asserted (server/internal/assistant, skipped since #36339)
// and no test of the extension did. All names and texts are placeholders.

// phone makes one request of the apps' API and decodes its answer.
func phone(t *testing.T, app *runtimeApp, method, path string, body any) (int, map[string]any) {
	t.Helper()
	raw, ok := body.(string)
	if !ok && body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		raw = string(b)
	}
	req := httptest.NewRequest(method, recordingAPIPrefix+"/"+path, strings.NewReader(raw))
	req.Header.Set("X-Persona-Lang", "ja")
	rec := httptest.NewRecorder()
	app.api.ServeHTTP(rec, req)
	out := map[string]any{}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("%s %s = %d %q", method, path, rec.Code, rec.Body)
	}
	return rec.Code, out
}

func wantAnswer(t *testing.T, app *runtimeApp, method, path string, body any, status int, code string) {
	t.Helper()
	if got, out := phone(t, app, method, path, body); got != status || code != "" && out["code"] != code {
		t.Errorf("%s %s = %d %v, want %d %s", method, path, got, out, status, code)
	}
}

// attended is a meeting of the phone's, in progress, with Persona in it.
func attended(more map[string]any) map[string]any {
	u := meetingUpload(false)
	u["segments"], u["attendance"], u["title"] = []any{}, "participant", "Design review"
	for k, v := range more {
		u[k] = v
	}
	return u
}

// A rename answers what the recording is called now and why, as an upload does. The phone's next upload keeps the name
// until the phone's own title changes.
func TestARenameSaysTheNameInEffect(t *testing.T) {
	app := newCaptureHost(t).start(t)
	named := func(when, method, path string, body any, name, source string) {
		t.Helper()
		if status, out := phone(t, app, method, path, body); status != http.StatusOK || out["name"] != name || out["name_source"] != source {
			t.Errorf("%s: %d %v, want %q by %s", when, status, out, name, source)
		}
	}
	title := liveMeeting + "/title"
	wantAnswer(t, app, http.MethodPut, title, `{"title":"Export cap"}`, http.StatusNotFound, "recording_not_found")
	u := attended(nil)
	named("the upload", http.MethodPut, liveMeeting, u, "Design review", "title")
	named("the rename", http.MethodPut, title, `{"title":"  Export cap  "}`, "Export cap", "renamed")
	u["revision"] = 2
	named("an upload after it", http.MethodPut, liveMeeting, u, "Export cap", "renamed")
	u["revision"], u["title"] = 3, "Release date"
	named("the phone's new title", http.MethodPut, liveMeeting, u, "Release date", "title")
	phone(t, app, http.MethodPut, title, `{"title":"Export cap"}`)
	named("cleared", http.MethodPut, title, `{"title":""}`, "Release date", "title")

	for _, bad := range []string{`{}`, `{"title":null}`, `{"title":3}`, `{"title":"two\nlines"}`, `{"title":"` + strings.Repeat("x", 201) + `"}`} {
		wantAnswer(t, app, http.MethodPut, title, bad, http.StatusBadRequest, "")
	}
	wantAnswer(t, app, http.MethodPut, title, `{"title":"`+strings.Repeat("x", 5000)+`"}`, http.StatusRequestEntityTooLarge, "too_large")
}

// A knowledge base the owner made read-only or switched off is said so on every route: the phone stops sending to it,
// where it would try again after a failure that passes.
// The answers are what the host's writeRecordingKBDocError writes (TestTheBridgeSaysWhatTheOwnerSet there), and what it
// wrote before it had the codes: the same for a read-only knowledge base as for a disk that failed.
func TestTheOwnersKnowledgeSettingIsNotAFailure(t *testing.T) {
	for name, tc := range map[string]struct {
		host   kbAnswer
		old    bool
		status int
		code   string
	}{
		"read-only":                   {kbAnswer{403, `{"error":"kb_read_only","message":"knowledge base is read-only"}`, true, 0}, false, http.StatusForbidden, "kb_read_only"},
		"off":                         {kbAnswer{503, `{"error":"kb_disabled","message":"knowledge base is off"}`, false, 0}, false, http.StatusServiceUnavailable, "kb_disabled"},
		"out of reach":                {kbAnswer{503, `{"error":"kb_unavailable","message":"knowledge base is unavailable"}`, false, 0}, false, http.StatusServiceUnavailable, "kb_unavailable"},
		"an older host, read-only":    {kbAnswer{503, `{"error":"kb_unavailable","message":"knowledge base is read-only or unavailable"}`, true, 0}, true, http.StatusServiceUnavailable, "kb_unavailable"},
		"an older host, out of reach": {kbAnswer{503, `{"error":"kb_unavailable","message":"knowledge base is read-only or unavailable"}`, false, 0}, true, http.StatusServiceUnavailable, "kb_unavailable"},
	} {
		t.Run(name, func(t *testing.T) {
			host := newCaptureHost(t)
			app := host.start(t)
			const day = "a0000000-0000-4000-8000-0000000000da"
			wantAnswer(t, app, http.MethodPut, liveMeeting, attended(nil), http.StatusOK, "")
			dayUpload := meetingUpload(false)
			dayUpload["kind"], dayUpload["day"], dayUpload["segments"] = "day", time.Now().Add(-time.Hour).UTC().Format(time.DateOnly), []any{}
			wantAnswer(t, app, http.MethodPut, day, dayUpload, http.StatusOK, "")
			var raw bytes.Buffer
			if err := jpeg.Encode(&raw, image.NewGray(image.Rect(0, 0, 8, 8)), nil); err != nil {
				t.Fatal(err)
			}
			send(t, app.api, http.MethodPost, recordingAPIPrefix+"/"+liveMeeting+"/photos",
				map[string]any{"id": "a0000000-0000-4000-8000-000000000002", "at": 3, "mime": "image/jpeg", "data": raw.Bytes()})
			host.mu.Lock()
			host.kbAnswer = tc.host
			host.mu.Unlock()
			for _, r := range [][3]string{
				{http.MethodPut, "", `{"revision":2,"started_at":"2026-12-01T10:00:00Z","device":"phone","kind":"meeting"}`},
				{http.MethodPut, "/title", `{"title":"Export cap"}`},
				{http.MethodDelete, "/photos/1", ``},
				{http.MethodPost, "/live", `{"from":0,"segments":[{"start":1,"end":2,"text":"x"}]}`},
				{http.MethodPost, "/ask", `{"id":"a0000000-0000-4000-8000-000000000001","question":"Why?"}`},
				{http.MethodPut, "/private", `{"private":true}`},
			} {
				if tc.old && tc.host.reads && (r[1] == "/live" || r[1] == "/ask") {
					continue // tried again first: TestTheLiveLogTriesAnOlderHostAgain
				}
				wantAnswer(t, app, r[0], liveMeeting+r[1], r[2], tc.status, tc.code)
			}
			wantAnswer(t, app, http.MethodPost, day+"/segments", `{"base":1,"revision":2,"from":0,"segments":[{"start":1,"end":2,"text":"x"}]}`, tc.status, tc.code)
			if !tc.old {
				wantAnswer(t, app, http.MethodPost, day+"/audio/complete", nil, tc.status, tc.code)
			}
			if tc.host.reads {
				wantAnswer(t, app, http.MethodGet, liveMeeting+"/live", nil, http.StatusOK, "")
			}
		})
	}
}

// A failure of an older host that passes is tried again where it stops the live log and a question, not taken for a
// read-only knowledge base.
func TestTheLiveLogTriesAnOlderHostAgain(t *testing.T) {
	for path, body := range map[string]string{
		"/live": `{"from":0,"segments":[{"start":1,"end":2,"text":"x"}]}`,
		"/ask":  `{"id":"a0000000-0000-4000-8000-000000000001","question":"Why?"}`,
	} {
		t.Run(path, func(t *testing.T) {
			host := newCaptureHost(t)
			app := host.start(t)
			wantAnswer(t, app, http.MethodPut, liveMeeting, attended(nil), http.StatusOK, "")
			host.mu.Lock()
			host.kbAnswer = kbAnswer{503, `{"error":"kb_unavailable","message":"knowledge base is read-only or unavailable"}`, true, 1}
			host.mu.Unlock()
			if status, out := phone(t, app, http.MethodPost, liveMeeting+path, body); status >= 300 {
				t.Errorf("%d %v", status, out)
			}
			host.mu.Lock()
			defer host.mu.Unlock()
			if host.kbAnswer != (kbAnswer{}) {
				t.Error("the host was not asked while it failed")
			}
		})
	}
}

// The recorder's socket is told of a read-only knowledge base, after which a phone stops, only by the host's code. After
// hub_failed an iPhone connects again.
func TestTheAudioSocketTellsReadOnlyFromAFailure(t *testing.T) {
	for want, answer := range map[string]kbAnswer{
		"kb_read_only": {403, `{"error":"kb_read_only","message":"knowledge base is read-only"}`, false, 0},
		"hub_failed":   {503, `{"error":"kb_unavailable","message":"knowledge base is read-only or unavailable"}`, false, 0},
	} {
		t.Run(want, func(t *testing.T) {
			host := newCaptureHost(t)
			app := host.start(t)
			wantAnswer(t, app, http.MethodPut, liveMeeting, attended(nil), http.StatusOK, "")
			host.mu.Lock()
			host.kbAnswer = answer
			host.mu.Unlock()
			frames, _ := dialAudioWS(t, startAudioServer(t, app), liveMeeting).collectUntilClose()
			if len(frames) != 1 || frames[0] != `{"code":"`+want+`","fatal":true,"type":"error"}` {
				t.Errorf("the recorder was told %v", frames)
			}
		})
	}
}

func TestDeletingAPhotoThatNeverWasSaysSo(t *testing.T) {
	app := newCaptureHost(t).start(t)
	phone(t, app, http.MethodPut, liveMeeting, attended(nil))
	wantAnswer(t, app, http.MethodDelete, liveMeeting+"/photos/9", nil, http.StatusNotFound, "photo_not_found")
}

// The latest caption shows only while Persona attends: nothing said after the owner turned it off.
func TestNoCaptionWhilePersonaIsTurnedOff(t *testing.T) {
	host, speech := newCaptureHost(t), newSpeechHost(t)
	app := host.start(t)
	upload(t, app, botMeeting, phoneSays(1))
	events := listen(t, app)
	hear(app, 0)
	job := speech.job(t)
	caption := func(at float64) any {
		t.Helper()
		text := fmt.Sprintf("a caption at %v", at)
		job.frame(wire.TranscriptionFrame{Type: wire.TFInterim, Start: &at, Text: &text})
		events.next(t, "interim")
		_, live := phone(t, app, http.MethodGet, botMeeting+"/live", nil)
		return live["interim"]
	}
	if caption(1) == nil {
		t.Fatal("no caption while Persona attends")
	}
	docs := app.docs.(audioTranscriptionWriter)
	if err := docs.MergeTranscriptionTimeline(t.Context(), botMeeting, &docwriter.MeetingTimeline{
		Roles: []docwriter.TimelineRole{{At: 0, Attendance: "listener"}, {At: 5, Attendance: "off"}, {At: 9, Attendance: "listener"}}}); err != nil {
		t.Fatal(err)
	}
	if got := caption(6); got != nil {
		t.Errorf("a caption while Persona is off: %v", got)
	}
	if caption(9.5) == nil {
		t.Error("no caption once Persona is back")
	}
}

// What the hub holds back or refuses goes out in no other way, and is not told again.
func TestARecapTheHubKeepsGoesNowhereElse(t *testing.T) {
	pending := []string{"app", "feishu", "channels"}
	for state, want := range map[string]struct {
		done  bool
		tries int
	}{"held": {true, 1}, "refused": {true, 1}, "unknown": {false, 2}} {
		t.Run(state, func(t *testing.T) {
			host := newCaptureHost(t)
			host.phone = state
			app := host.start(t)
			host.day(morningPart, "2026-12-01", `{"day":"2026-12-01","version":1,"timeline":[],"actions":[]}`)
			took := []string{}
			for range 2 {
				left := slices.DeleteFunc(slices.Clone(pending), func(c string) bool { return slices.Contains(took, c) })
				if len(left) == 0 {
					break
				}
				now, err := (summaryNotifier{app: app}).OnDayRecapWritten(t.Context(), summarywriter.DayRecapWrittenEvent{ID: morningPart, PendingChannels: left})
				if (err == nil) != want.done {
					t.Errorf("took %q, %v", now, err)
				}
				if !want.done { // the host sends the copies itself once the phone's is out
					now = slices.DeleteFunc(now, func(c string) bool { return c != "app" })
				}
				took = append(took, now...)
			}
			if got := host.notices(); len(got) != want.tries {
				t.Errorf("told %d times, want %d: %+v", len(got), want.tries, got)
			}
		})
	}
}

// The notes of a to-do made of an action say where it comes from in the owner's language. Confirmed again, as after an
// answer that was lost, the action names the to-do it already has.
func TestAConfirmedActionInTheOwnersLanguage(t *testing.T) {
	for language, want := range map[string][3]string{
		"en":      {"From the minutes of “Release review” (", "Deadline as said: Friday", "From the day recap of 2026-12-01, said at "},
		"zh-Hans": {"来自会议纪要「Release review」（", "原话里的期限：Friday", "来自 2026-12-01 的全天回顾，原话在 "},
		"ja":      {"議事録「Release review」（", "発言にあった期限：Friday", "2026-12-01 の 1 日のまとめ、"},
	} {
		t.Run(language, func(t *testing.T) {
			host := newCaptureHost(t)
			host.language = language
			host.answers = func(string) string {
				return `{"title":"Release review","decisions":[{"text":"Keep the limit","line":1}],
					"actions":[{"who":"Bo","what":"Write the test","by":"Friday","due_date":"2027-01-08","line":1},{"what":"Send the notes","line":2}]}`
			}
			app := host.start(t)
			u := meetingUpload(true)
			u["calendar"] = map[string]any{"title": "Release review", "attendees": []string{"Bo"}}
			upload(t, app, doneMeeting, u)
			app.background.run(t.Context())
			confirm := func(id string) map[string]any {
				t.Helper()
				status, out := phone(t, app, http.MethodPost, id+"/minutes/todos", `{"version":1,"actions":["a1","a1"]}`)
				if status != http.StatusOK || len(out["todos"].([]any)) != 1 {
					t.Fatalf("confirming: %d %v", status, out)
				}
				return out["todos"].([]any)[0].(map[string]any)
			}
			todo := confirm(doneMeeting)
			notes, _ := todo["notes"].(string)
			if todo["title"] != "Bo: Write the test" || todo["due_date"] != "2027-01-08" || !strings.HasPrefix(notes, want[0]) || !strings.HasSuffix(notes, "\n"+want[1]) {
				t.Errorf("the to-do %v", todo)
			}
			if again := confirm(doneMeeting); again["id"] != todo["id"] || host.todos[1].PriorTodoID != todo["id"] {
				t.Errorf("confirmed again: %v, asked for %+v", again, host.todos[1])
			}

			host.day(morningPart, "2026-12-01", `{"day":"2026-12-01","version":1,"timeline":[],"actions":[{"id":"a1","what":"Call","at":60}]}`)
			if notes, _ := confirm(morningPart)["notes"].(string); !strings.HasPrefix(notes, want[2]) {
				t.Errorf("a recap's to-do says %q", notes)
			}
		})
	}
}

// At most two questions of a meeting are answered at once and a hundred are kept, whoever asks; one already asked is
// answered from what is stored before either limit.
func TestTheQuestionsAMeetingTakes(t *testing.T) {
	host := newCaptureHost(t)
	gate := make(chan struct{})
	host.answers = func(string) string {
		<-gate
		return `{"question":"","answer":"We kept the cap.","sources":[]}`
	}
	app := host.start(t)
	app.askHold = 20 * time.Millisecond
	phone(t, app, http.MethodPut, liveMeeting, attended(map[string]any{"attendance": "listener", "language": ""}))
	ask := liveMeeting + "/ask"
	id := func(n int) string { return fmt.Sprintf("a0000000-0000-4000-8000-%012d", n) }
	q := func(n int) string { return `{"id":"` + id(n) + `","question":"Who owns the test?"}` }
	for n := range 2 {
		status, out := phone(t, app, http.MethodPost, ask, q(n))
		a, _ := out["ask"].(map[string]any)
		if status != http.StatusAccepted || a["state"] != "pending" || a["answer"] != "" || a["speak"] != false || a["lang"] != "ja" {
			t.Fatalf("question %d: %d %v", n, status, out)
		}
	}
	wantAnswer(t, app, http.MethodPost, ask, q(2), http.StatusTooManyRequests, "ask_busy")
	wantAnswer(t, app, http.MethodPost, ask, q(0), http.StatusAccepted, "")
	close(gate)
	docs := app.docs.(*docwriter.Service)
	within(t, "both answers", func() bool {
		l, err := docs.ReadLiveDoc(t.Context(), liveMeeting)
		return err == nil && !slices.ContainsFunc(l.Asks, func(a docwriter.LiveAsk) bool { return a.State != "answered" })
	})
	if n := len(host.asked); n != 2 {
		t.Errorf("%d model calls, want 2", n)
	}

	l, err := docs.ReadLiveDoc(t.Context(), liveMeeting)
	if err != nil {
		t.Fatal(err)
	}
	for n := len(l.Asks); n < 100; n++ {
		l.Asks = append(l.Asks, docwriter.LiveAsk{ID: id(n + 10), QuestionSent: "x", QuestionSource: "typed", State: "answered", Answer: "y"})
	}
	if _, err := docs.SetAsks(t.Context(), liveMeeting, l.Asks); err != nil {
		t.Fatal(err)
	}
	wantAnswer(t, app, http.MethodPost, ask, q(2), http.StatusConflict, "asks_full")
	wantAnswer(t, app, http.MethodPost, ask, q(0), http.StatusOK, "")

	for name, body := range map[string]string{
		"no id":          `{"question":"q"}`,
		"not a uuid":     `{"id":"q-1","question":"q"}`,
		"neither":        `{"id":"` + id(3) + `"}`,
		"blank question": `{"id":"` + id(3) + `","question":"  "}`,
		"long question":  `{"id":"` + id(3) + `","question":"` + strings.Repeat("問", maxAskQuestionRunes+1) + `"}`,
		"at a string":    `{"id":"` + id(3) + `","at":"12"}`,
		"bad live_next":  `{"id":"` + id(3) + `","at":12,"live_next":-1}`,
	} {
		if status, out := phone(t, app, http.MethodPost, ask, body); status != http.StatusBadRequest {
			t.Errorf("%s: %d %v", name, status, out)
		}
	}
	wantAnswer(t, app, http.MethodPost, ask, `{"id":"`+id(3)+`","question":"`+strings.Repeat("x", maxAskBody)+`"}`, http.StatusRequestEntityTooLarge, "too_large")
}

// Why a question failed: an answer of nothing, and none in time.
func TestAQuestionTheModelDoesNotAnswer(t *testing.T) {
	over := make(chan struct{}) // until then the late answer is on its way
	defer close(over)
	for want, answers := range map[string]func(string) string{
		"model_error":   func(string) string { return `{"answer":"  "}` },
		"model_timeout": func(string) string { <-over; return `{"answer":"late"}` },
	} {
		t.Run(want, func(t *testing.T) {
			host := newCaptureHost(t)
			host.answers = answers
			app := host.start(t)
			app.askTimeout = 100 * time.Millisecond
			if want == "model_error" {
				app.askTimeout = 10 * time.Second
			}
			phone(t, app, http.MethodPut, liveMeeting, attended(nil))
			_, out := phone(t, app, http.MethodPost, liveMeeting+"/ask", `{"id":"a0000000-0000-4000-8000-000000000001","question":"Who owns the test?"}`)
			a, _ := out["ask"].(map[string]any)
			if a["state"] != "failed" || a["error"] != want || a["answer"] != "" || a["answered_at"] != nil || len(a["sources"].([]any)) != 0 {
				t.Errorf("%v", a)
			}
		})
	}
}

// The model that answers in a meeting reads its material alone: not the phone's transcript of it, nor what the
// knowledge base keeps about it.
func TestAnAnswerReadsOnlyTheMeetingsMaterial(t *testing.T) {
	host := newCaptureHost(t)
	host.answers = func(string) string { return `{"question":"","answer":"Still open.","sources":["export"]}` }
	app := host.start(t)
	phone(t, app, http.MethodPut, liveMeeting, attended(map[string]any{
		"calendar":          map[string]any{"title": "Design review sync", "attendees": []string{"Ada", "Bo"}, "location": "Room 3"},
		"segments":          []any{seg(0, 3, "SECRET-TRANSCRIPT")},
		"attending_session": map[string]any{"machine_id": "server", "session_id": "SECRET-SESSION"}}))
	host.mu.Lock()
	rec := host.recs[kbdoc.DomainID(liveMeeting)]
	rec.parts[kbdoc.DocSummary] = []byte("SECRET-SUMMARY")
	meta := map[string]any{}
	_ = json.Unmarshal(rec.parts[kbdoc.DocMeta], &meta)
	meta["pinned"], meta["importance"] = "SECRET-PINNED", "P0"
	rec.parts[kbdoc.DocMeta], _ = json.Marshal(meta)
	host.mu.Unlock()
	phone(t, app, http.MethodPost, liveMeeting+"/live", `{"from":0,"segments":[{"start":5,"end":8,"text":"Did Bo add the test?"}]}`)
	_, out := phone(t, app, http.MethodPost, liveMeeting+"/ask", `{"id":"a0000000-0000-4000-8000-000000000001","question":"Is the export test done?"}`)
	if a, _ := out["ask"].(map[string]any); a["state"] != "answered" || len(a["sources"].([]any)) != 0 {
		t.Fatalf("%v", out)
	}
	if len(host.asked) != 1 {
		t.Fatalf("%d model calls", len(host.asked))
	}
	if strings.Contains(host.asked[0], "SECRET") {
		t.Errorf("the model read\n%s", host.asked[0])
	}
	for _, want := range []string{"Design review sync", "Ada, Bo", "Room 3", "Did Bo add the test?", "Is the export test done?"} {
		if !strings.Contains(host.asked[0], want) {
			t.Errorf("the model did not read %q:\n%s", want, host.asked[0])
		}
	}
}

// A recording past its days has only its minutes: they are not made again and no upload brings its text back, while
// its action items still become to-dos.
func TestARecordingWhoseTextIsGone(t *testing.T) {
	host := newCaptureHost(t)
	host.answers = func(string) string { return noticedMinutes }
	app := host.start(t)
	upload(t, app, doneMeeting, meetingUpload(true))
	app.background.run(t.Context())
	host.mu.Lock()
	rec := host.recs[kbdoc.DomainID(doneMeeting)]
	meta := map[string]any{}
	_ = json.Unmarshal(rec.parts[kbdoc.DocMeta], &meta)
	meta["trimmed_at"] = time.Now().UTC().Format(time.RFC3339)
	rec.parts[kbdoc.DocMeta], _ = json.Marshal(meta)
	delete(rec.parts, kbdoc.DocTranscript)
	host.mu.Unlock()

	wantAnswer(t, app, http.MethodPost, doneMeeting+"/minutes", nil, http.StatusConflict, "transcript_expired")
	again := meetingUpload(true)
	again["revision"] = 2
	if status, out := phone(t, app, http.MethodPut, doneMeeting, again); status != http.StatusOK || out["status"] != "expired" {
		t.Errorf("an upload: %d %v", status, out)
	}
	if status, out := phone(t, app, http.MethodPost, doneMeeting+"/minutes/todos", `{"version":1,"actions":["a1"]}`); status != http.StatusOK || len(out["todos"].([]any)) != 1 {
		t.Errorf("confirming: %d %v", status, out)
	}
	wantAnswer(t, app, http.MethodPost, doneMeeting+"/minutes/todos", `{"version":7,"actions":["a1"]}`, http.StatusConflict, "minutes_stale")
	wantAnswer(t, app, http.MethodPost, doneMeeting+"/minutes/todos", `{"version":1,"actions":["a9"]}`, http.StatusNotFound, "")
	wantAnswer(t, app, http.MethodPost, doneMeeting+"/minutes/todos", `{"version":1,"actions":[]}`, http.StatusBadRequest, "")
	if n := len(host.asked); n != 1 {
		t.Errorf("%d model calls, want the first minutes' one", n)
	}
}

// Minutes are asked for only of a transcript that is complete; made again they are a new version and tell once more.
func TestMinutesOnRequest(t *testing.T) {
	host := newCaptureHost(t)
	host.answers = func(string) string { return noticedMinutes }
	app := host.start(t)
	minutes := doneMeeting + "/minutes"
	wantAnswer(t, app, http.MethodPost, minutes, nil, http.StatusNotFound, "")
	upload(t, app, doneMeeting, meetingUpload(false))
	wantAnswer(t, app, http.MethodPost, minutes, nil, http.StatusConflict, "")
	done := meetingUpload(true)
	done["revision"] = 2
	upload(t, app, doneMeeting, done)
	app.background.run(t.Context())
	if status, out := phone(t, app, http.MethodPost, minutes, nil); status != http.StatusAccepted || out["state"] != "pending" {
		t.Fatalf("asked again: %d %v", status, out)
	}
	app.background.run(t.Context())
	keys := []string{}
	for _, n := range host.notices() {
		if n.RecordingID != doneMeeting || n.Kind != sessionport.DeliverMinutes {
			t.Errorf("notice %+v", n)
		}
		keys = append(keys, n.OccurrenceKey)
	}
	if want := []string{"minutes_" + doneMeeting + "_1", "minutes_" + doneMeeting + "_2"}; !slices.Equal(keys, want) {
		t.Errorf("notices %q, want %q", keys, want)
	}
}

// A socket's start can bring a whole meeting's timeline, some 4 MB; audio before start is refused.
func TestAPhonesFirstFrame(t *testing.T) {
	roles := make([]map[string]any, 0, docwriter.MaxTimelineRoles)
	spans := make([]map[string]any, 0, docwriter.MaxTimelineSpans)
	for i := range docwriter.MaxTimelineRoles {
		roles = append(roles, map[string]any{"at": i * 30, "attendance": []string{"listener", "participant"}[i%2]})
	}
	for i := range docwriter.MaxTimelineSpans {
		spans = append(spans, map[string]any{"start": i * 10, "end": i*10 + 5, "text": strings.Repeat("答", 1333) + "a"}) // i18n-ignore: synthetic speech
	}
	start, err := json.Marshal(map[string]any{"type": "start", "at": 0, "timeline": map[string]any{"roles": roles, "speaking": spans}})
	if err != nil || len(start) < 4_000_000 {
		t.Fatalf("a start of %d bytes, %v", len(start), err)
	}
	docs := audioRecordMeta(audioTestID, docwriter.KindMeeting, 0)
	app, fake := newAudioApp(t, docs)
	srv := startAudioServer(t, app)
	p := dialAudioWS(t, srv, audioTestID)
	p.writeText(string(start))
	if _, raw := p.readRaw(); !strings.Contains(string(raw), `"type":"ready"`) {
		t.Fatalf("the answer to a whole timeline: %.200s", raw)
	}
	p.writeText(`{"type":"end","at":1}`)
	p.collectUntilClose()
	if len(docs.mergedTimelines) != 1 || len(docs.mergedTimelines[0].Roles) != len(roles) || len(docs.mergedTimelines[0].Speaking) != len(spans) {
		t.Errorf("the timeline did not arrive whole: %d", len(docs.mergedTimelines))
	}

	early := dialAudioWS(t, srv, audioTestID)
	early.writeBinary(make([]byte, 320))
	if frames, _ := early.collectUntilClose(); len(frames) != 1 || !strings.Contains(frames[0], `"bad_frame"`) || len(fake.appendCalls) != 0 {
		t.Errorf("audio before start: %q, %d stored", frames, len(fake.appendCalls))
	}
}

// Minutes are written in the owner's language, and in the recording's own where it says one.
func TestMinutesInTheOwnersLanguage(t *testing.T) {
	for _, tc := range []struct{ owner, recording, ask, want string }{
		{"en", "", "English", "## Decisions\n"},
		{"ja", "", "日本語", "## 決定事項\n"},
		{"en", "zh-CN", "中文", "## 结论与决定\n"},
	} {
		t.Run(tc.owner+" "+tc.recording, func(t *testing.T) {
			host := newCaptureHost(t)
			host.language = tc.owner
			host.answers = func(string) string { return `{"title":"Export review","decisions":[{"text":"Keep the cap","line":1}]}` }
			app := host.start(t)
			u := meetingUpload(true)
			u["language"] = tc.recording
			upload(t, app, doneMeeting, u)
			app.background.run(t.Context())
			var minutes struct {
				Markdown string `json:"markdown"`
			}
			host.mu.Lock()
			_ = json.Unmarshal(host.recs[kbdoc.DomainID(doneMeeting)].parts[kbdoc.DocMinutes], &minutes)
			host.mu.Unlock()
			if !strings.Contains(minutes.Markdown, tc.want) {
				t.Errorf("minutes\n%s", minutes.Markdown)
			}
			if len(host.asked) != 1 || !strings.Contains(host.asked[0], tc.ask) {
				t.Errorf("the model is not asked for %s: %.600q", tc.ask, host.asked)
			}
		})
	}
}

// Only the owner's own credentials reach a meeting: one that may only answer questions, and an extension's, read, change
// and start nothing, the audio socket with its live text least of all. An extension may still confirm action items.
func TestOnlyTheOwnersCredentialsReachAMeeting(t *testing.T) {
	host := newCaptureHost(t)
	app := host.start(t)
	phone(t, app, http.MethodPut, liveMeeting, attended(nil))
	host.mu.Lock()
	reads := maps.Clone(host.reads)
	host.mu.Unlock()
	for _, route := range []string{
		"PUT /title", "PUT /private", "PUT /explainer", "PUT /attendance", "PUT /speakers/turns", "PUT /audio?at=0", "GET /live", "GET /audio",
		"POST /audio/complete", "POST /segments", "POST /live", "POST /ask", "POST /just-me", "POST /followup", "POST /handoff", "POST /photos", "POST /speakers",
		"POST /stop", "POST /keep", "DELETE /photos/1", "POST /minutes/todos",
	} {
		method, path, _ := strings.Cut(route, " ")
		for _, role := range [][]string{{"answer"}, {"answer_only"}, {roleExtensionValue}, {""}, {roleFullValue, "answer"}} {
			if path == "/minutes/todos" && role[0] == roleExtensionValue {
				continue
			}
			req := httptest.NewRequest(method, recordingAPIPrefix+"/"+liveMeeting+path, strings.NewReader("{}"))
			req.Header[http.CanonicalHeaderKey(roleFullHeader)] = role
			rec := httptest.NewRecorder()
			if app.api.ServeHTTP(rec, req); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"forbidden"`) {
				t.Errorf("%s as %q = %d %s", route, role, rec.Code, rec.Body)
			}
		}
	}
	host.mu.Lock()
	defer host.mu.Unlock()
	if len(host.asked) != 0 || len(host.delivered) != 0 || !maps.Equal(reads, host.reads) {
		t.Errorf("%d model calls, %d notices, reads %v, before %v", len(host.asked), len(host.delivered), host.reads, reads)
	}
}
