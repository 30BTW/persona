package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func transcriptionSettingsRequest(t *testing.T, s *Service, method, role, body string, status int) map[string]any {
	t.Helper()
	r := httptest.NewRequest(method, "/api/v1/assistant", strings.NewReader(body))
	r.Header.Set(RoleHeader, role)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("%s %s: %d, want %d: %s", method, body, w.Code, status, w.Body)
	}
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestMeetingTranscriptionDefaultSetting(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	// GET reports the cached answer; this fixture explicitly runs the background probe before checking it.
	get := func() map[string]any {
		s.transcriptionReadyNow()
		return transcriptionSettingsRequest(t, s, "GET", "", "", 200)
	}
	put := func(body string) map[string]any {
		transcriptionSettingsRequest(t, s, "PUT", "", body, 200)
		return get()
	}
	check := func(out map[string]any, mode, extension string, glossary []any, ready bool) {
		t.Helper()
		if out["meeting_transcription_default"] != mode || out["meeting_transcription_extension"] != extension ||
			!reflect.DeepEqual(out["meeting_glossary"], glossary) || out["meeting_transcription_ready"] != ready {
			t.Fatalf("transcription settings: %v", out)
		}
	}
	check(get(), "device", "", []any{}, false)
	terms := make([]string, 201)
	for i := range terms {
		terms[i] = fmt.Sprintf("Term %d", i)
	}
	tooMany, _ := json.Marshal(terms)
	for key, values := range map[string][]string{
		"meeting_transcription_default":   {`""`, `"Hub"`, `"automatic"`, `" hub "`, `1`, `true`, `[]`, `{}`, `null`},
		"meeting_glossary":                {`"Alice"`, `1`, `true`, `{}`, `null`, `["Alice",1]`, `[null]`, `[true]`, `[` + fmt.Sprintf("%q", strings.Repeat("a", 41)) + `]`, string(tooMany)},
		"meeting_transcription_extension": {`"missing/text"`, `"missing"`, `"/text"`, `"example/"`, `"example/text/other"`, `1`, `true`, `[]`, `{}`, `null`},
	} {
		code := map[string]string{"meeting_transcription_default": "bad_transcription_mode", "meeting_glossary": "bad_glossary", "meeting_transcription_extension": "bad_transcription_extension"}[key]
		for _, value := range values {
			out := transcriptionSettingsRequest(t, s, "PUT", "", `{"`+key+`":`+value+`}`, 400)
			if out["code"] != code {
				t.Fatalf("%s=%s: %v, want %s", key, value, out, code)
			}
		}
	}
	for _, body := range []string{`{"meeting_transcription_default":"hub"}`, `{"meeting_glossary":[]}`, `{"meeting_transcription_extension":""}`} {
		for _, role := range []string{"answer", "extension"} {
			if out := transcriptionSettingsRequest(t, s, "PUT", role, body, 403); out["code"] != "forbidden" {
				t.Fatalf("role %s: %v", role, out)
			}
		}
	}
	// Neither enabling a transcriber nor changing unrelated settings opts the user into sending audio.
	f := newSettingsTranscribers()
	s.trans = f
	startRecording(s)
	s.transcriptionReadinessChanged()
	check(get(), "device", "", []any{}, true)
	check(put(`{"recording_days":30,"meeting_transcription_ready":false}`), "device", "", []any{}, true)
	check(put(`{"meeting_glossary":[" Alice\nBo ","alice bo","","\t ","  A   B  "]}`), "device", "", []any{"Alice Bo", "A B"}, true)
	check(put(`{"meeting_transcription_default":"hub","meeting_transcription_extension":"example/text"}`), "hub", "example/text", []any{"Alice Bo", "A B"}, true)
	check(put(`{"recording_days":40}`), "hub", "example/text", []any{"Alice Bo", "A B"}, true)
	restarted := New(Options{Hub: newFakeHub().withMachine(), Store: s.storeAccessor()})
	restarted.trans = f
	startRecording(restarted)
	restarted.transcriptionReadyAwait()
	check(transcriptionSettingsRequest(t, restarted, "GET", "", "", 200), "hub", "example/text", []any{"Alice Bo", "A B"}, true)
	f.set(extwire.TranscriptionInfo{}, errors.New("disabled"))
	check(put(`{"meeting_transcription_extension":"example/text","meeting_glossary":[]}`), "hub", "example/text", []any{}, false)
	check(put(`{"meeting_transcription_ready":true}`), "hub", "example/text", []any{}, false)
	check(put(`{"meeting_transcription_ready":{"ignored":true},"meeting_transcription_extension":"","meeting_transcription_default":"device"}`), "device", "", []any{}, false)
	var saved Settings
	if _, err := s.store().Setting(context.Background(), settingsKey, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.MeetingTranscriptionDefault == nil || *saved.MeetingTranscriptionDefault != "device" || saved.MeetingGlossary == nil || len(*saved.MeetingGlossary) != 0 || saved.MeetingTranscriptionExtension == nil || *saved.MeetingTranscriptionExtension != "" {
		t.Fatalf("not persisted: %+v", saved)
	}
}

type settingsTranscribers struct {
	ExtensionTools
	mu    sync.Mutex
	info  extwire.TranscriptionInfo
	err   error
	calls []string
	hook  func(context.Context, string)
	moved func()
}

func (f *settingsTranscribers) TranscriptionChoiceChanged() { f.moved() }

// The extension manager, which holds the live jobs, is told of another choice once it is in effect: by the settings,
// by an extension's own switch, and when the installed extensions change.
func TestTheJobsAreToldOfAnotherTranscriptionChoice(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	f := newSettingsTranscribers()
	s.trans = f
	var told []string
	f.moved = func() {
		ref, _, _ := s.transcriptionTarget(t.Context())
		told = append(told, ref)
	}
	transcriptionSettingsRequest(t, s, "PUT", "", `{"meeting_transcription_extension":"example/text"}`, 200)
	if _, err := s.meetingTranscriptionChoice(t.Context(), assistantwire.MeetingTranscriptionChoose{Set: true, Extension: "example/text"}); err != nil {
		t.Fatal(err)
	}
	s.transcriptionReadinessChanged()
	if want := []string{"example/text", "", ""}; !slices.Equal(told, want) {
		t.Fatalf("told with the choice %q, want %q", told, want)
	}
}

// ConnectorTool: none of its tools is a connector's.
func (f *settingsTranscribers) ConnectorTool(string) bool { return false }

func newSettingsTranscribers() *settingsTranscribers {
	return &settingsTranscribers{moved: func() {}, info: extwire.TranscriptionInfo{Protocol: extwire.TranscriptionProtocol, Features: []string{extwire.TranscriptionLive, extwire.TranscriptionReplay}}}
}

func (f *settingsTranscribers) TranscriptionInfo(ctx context.Context, ref string) (extwire.TranscriptionInfo, error) {
	f.mu.Lock()
	f.calls = append(f.calls, ref)
	info, err, hook := f.info, f.err, f.hook
	f.mu.Unlock()
	if hook != nil {
		hook(ctx, ref)
	}
	return info, err
}

func (*settingsTranscribers) TranscriptionDial(context.Context, string) (*websocket.Conn, func(), error) {
	return nil, nil, errors.New("not used by settings")
}

func (*settingsTranscribers) IsTranscriptionContribution(ref string) bool {
	return ref == "example/text"
}

func (*settingsTranscribers) TranscriptionInstall(ref string) string {
	if ref == "example/text" {
		return "example@1"
	}
	return ""
}

func (f *settingsTranscribers) set(info extwire.TranscriptionInfo, err error) {
	f.mu.Lock()
	f.info, f.err = info, err
	f.mu.Unlock()
}

// startRecording has the recording extension's process run and be verified, as the extension manager does (#39639). Meeting
// transcription is looked at only while it is (#38778).
func startRecording(s *Service) {
	runtime := meetingbook.NewRecordingRuntime(true, true, nil)
	runtime.BindCandidateRun("run", 1, nil, func() bool { return true })
	runtime.SetCandidateReady("run", 1, true)
	s.backgroundComponents.recordingRuntime = runtime
}

func TestMeetingTranscriptionReadiness(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	f := newSettingsTranscribers()
	s.SetExtensions(f)
	if s.transcriptionReadyNow() || s.transcriptionReadyAwait() || len(f.calls) != 0 {
		t.Fatal("ready, or asked, while recording is not running")
	}
	s.SetExtensions(nil)
	startRecording(s)
	if s.transcriptionReadyNow() {
		t.Fatal("ready without transcribers")
	}
	s.SetExtensions(f)
	if !s.transcriptionReadyNow() {
		t.Fatal("not ready with a usable transcriber")
	}
	s.SetExtensions(nil)
	if s.transcriptionReadyNow() {
		t.Fatal("ready after removing transcribers")
	}
}

// Dictation takes a contribution that can transcribe; a meeting also a running recording extension. A page left open is
// told when the contribution breaks and when it comes back.
func TestTranscriptionReadinessWithAndWithoutRecording(t *testing.T) {
	for _, recording := range []bool{false, true} {
		for _, own := range []string{"", "example/text"} {
			t.Run(fmt.Sprintf("recording %v, dictation's own %q", recording, own), func(t *testing.T) {
				hub := newFakeHub().withMachine()
				s := newTestService(t, hub)
				f := newSettingsTranscribers()
				good := f.info
				s.trans = f
				if recording {
					startRecording(s)
				}
				transcriptionSettingsRequest(t, s, "PUT", "", `{"dictation_transcription_extension":"`+own+`"}`, 200)
				shows := func(dictation, meeting bool) bool {
					out := transcriptionSettingsRequest(t, s, "GET", "", "", 200)
					return out["dictation_transcription_ready"] == dictation && out["meeting_transcription_ready"] == meeting
				}
				told := func() (n int) {
					hub.mu.Lock()
					defer hub.mu.Unlock()
					for _, event := range hub.events {
						if event == "assistant_settings" {
							n++
						}
					}
					return n
				}
				waitUntil(t, func() bool { return shows(true, recording) })
				for _, err := range []error{errors.New("offline"), nil} {
					before := told()
					f.set(good, err)
					s.transcriptionReadinessChanged()
					waitUntil(t, func() bool { return shows(err == nil, err == nil && recording) && told() > before })
				}
				f.mu.Lock()
				meetings := slices.Contains(f.calls, "")
				f.mu.Unlock()
				if meetings != (recording || own == "") {
					t.Fatalf("asked the meetings' contribution: %v", meetings)
				}
				if recording { // the recording extension stops; nothing else changes
					s.backgroundComponents.recordingRuntime.SetCandidateReady("run", 1, false)
					if !shows(true, false) || s.transcriptionReadyNow() {
						t.Fatal("a meeting is ready without recording, or dictation is not")
					}
				}
			})
		}
	}
}

// The reads an event leads to never join one begun before it.
func TestTranscriptionReadinessEventDetachesReadsInFlight(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	builds, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	read := func() {
		s.prefs.profileFlight.Serve(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/v1/assistant", nil), "", false, "", "", true, true, "en",
			func(http.ResponseWriter, *http.Request) { builds <- struct{}{}; <-release })
	}
	go read()
	<-builds
	s.transcriptionReadyTold()
	go read()
	select {
	case <-builds:
	case <-time.After(5 * time.Second):
		t.Fatal("the read after the event joined the one before")
	}
}

func TestMeetingTranscriptionReadinessDiscardsOldProbe(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	startRecording(s)
	f := newSettingsTranscribers()
	started, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	f.hook = func(ctx context.Context, ref string) {
		if ref == "" {
			once.Do(func() { close(started) })
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
	}
	s.trans = f
	go func() { defer close(finished); s.transcriptionReadyNow() }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("probe did not start")
	}
	f.set(extwire.TranscriptionInfo{}, errors.New("disabled"))
	ref := "example/text"
	setSettings(t, s, func(v *Settings) { v.MeetingTranscriptionExtension = &ref })
	if s.transcriptionReadyNow() {
		t.Fatal("an in-flight old probe made the new choice ready")
	}
	close(release)
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("probe did not finish")
	}
	if s.transcriptionReadyNow() {
		t.Fatal("published an old probe result")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !reflect.DeepEqual(f.calls, []string{"", ref}) {
		t.Fatalf("wrong selection or fallback: %v", f.calls)
	}
}

func TestMeetingTranscriptionDefaultSettingsTool(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s := newTestService(t, newFakeHub().withMachine())
	const key = "assistant.meeting_transcription_default"
	tool := func(action, value string) (string, bool) {
		raw := `{"action":"` + action + `","key":"` + key + `"`
		if value != "" {
			raw += `,"value":` + value
		}
		raw += `}`
		r := s.Tool(ctx, ToolCall{Name: "persona_settings", Arguments: json.RawMessage(raw), MachineID: "server", SessionID: "c1"})
		return r.Content[0].Text, r.IsError
	}
	get := func(mode string, ready bool) {
		t.Helper()
		out, isErr := tool("get", "")
		var got map[string]any
		if isErr || json.Unmarshal([]byte(out), &got) != nil || got["meeting_transcription_default"] != mode || got["meeting_transcription_ready"] != ready {
			t.Fatalf("get: %s, error=%v", out, isErr)
		}
	}
	get("device", false)
	if out, isErr := tool("set", `"device"`); isErr || out != i18n.T(s.lang(ctx), "assistant-settings_tool.meeting_transcription_unchanged") || len(s.pendingQuestions()) != 0 {
		t.Fatalf("unchanged: %s, error=%v", out, isErr)
	}
	if _, isErr := tool("set", `"automatic"`); !isErr || len(s.pendingQuestions()) != 0 {
		t.Fatal("invalid mode was offered")
	}
	change, err := s.setMeetingTranscriptionDefault(ctx, json.RawMessage(`"hub"`))
	if err != nil {
		t.Fatal(err)
	}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		q, ok := awaitCard(s)
		if !ok {
			t.Error("no confirmation card")
			cancel()
			return
		}
		if cardChange(q.Summary) != change.card(s.lang(ctx)) || q.ToolName != "persona_settings" || q.Kind != proto.IxPermission {
			t.Errorf("unexpected card: %+v", q)
		}
		if got := meetingTranscriptionDefaultOf(s.settings(ctx)); got != "device" {
			t.Errorf("changed before approval: %s", got)
		}
		allow := true
		raw, _ := json.Marshal(proto.Resolution{Allow: &allow})
		if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: q.ID, Answer: raw}); err != nil {
			t.Error(err)
		}
	}()
	if out, isErr := tool("set", `"hub"`); isErr || out != i18n.T(s.lang(ctx), "assistant-settings_tool.meeting_transcription_applied", i18n.Args{"mode": i18n.T(s.lang(ctx), "assistant-settings_tool.meeting_transcription_hub")}) {
		t.Fatalf("approved: %s, error=%v", out, isErr)
	}
	<-finished
	get("hub", false)
	s.trans = newSettingsTranscribers()
	startRecording(s)
	s.transcriptionReadinessChanged()
	get("hub", true)
	for _, setting := range s.ownSettings(t.Context()) {
		if setting.Key == "assistant.meeting_glossary" || setting.Key == "assistant.meeting_transcription_extension" {
			t.Fatalf("API-only setting exposed: %s", setting.Key)
		}
	}
}

func TestMeetingTranscriptionCardsAndNoDatabase(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t, newFakeHub().withMachine())
	for _, ready := range []bool{false, true} {
		if ready {
			s.trans = newSettingsTranscribers()
			startRecording(s)
			s.transcriptionReadinessChanged()
		}
		change, err := s.setMeetingTranscriptionDefault(ctx, json.RawMessage(`"hub"`))
		if err != nil {
			t.Fatal(err)
		}
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			key := "assistant-settings_tool.change_meeting_transcription_default"
			if !ready {
				key = "assistant-settings_tool.meeting_transcription_not_ready"
			}
			want := i18n.T(lang, key, i18n.Args{"before": i18n.T(lang, "assistant-settings_tool.meeting_transcription_device"), "after": i18n.T(lang, "assistant-settings_tool.meeting_transcription_hub")})
			if got := change.card(lang); got != want || strings.Contains(got, "{before}") {
				t.Fatalf("%s, ready=%v: %s, want %s", lang, ready, got, want)
			}
		}
		const privacy = "the meeting’s audio is sent to the Persona server’s transcription service. The Persona server deletes the audio once the minutes are written."
		if card := change.card(i18n.En); !strings.Contains(card, privacy) || strings.Contains(card, "start sheet offers it only once it is ready") == ready {
			t.Fatalf("missing privacy or availability disclosure: %s", card)
		}
	}
	change, err := s.setMeetingTranscriptionDefault(ctx, json.RawMessage(`"hub"`))
	if err != nil {
		t.Fatal(err)
	}
	// Finish the readiness check before replacing the store it reads.
	recWait(t, s)
	s.setStore(func() Store { return nil })
	if _, err := change.apply(ctx); err == nil {
		t.Fatal("applied after database disappeared")
	}
	for _, mode := range []string{`"device"`, `"hub"`} {
		if _, err := s.setMeetingTranscriptionDefault(ctx, json.RawMessage(mode)); err == nil {
			t.Fatal("tool allowed a hub without a database")
		}
	}
	noDB := New(Options{Hub: newFakeHub().withMachine()})
	got := transcriptionSettingsRequest(t, noDB, "GET", "", "", 200)
	if got["meeting_transcription_default"] != "device" || got["meeting_transcription_ready"] != false {
		t.Fatalf("no database defaults: %v", got)
	}
}

func TestMeetingTranscriptionReadinessWakesOnChange(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	startRecording(s)
	f := newSettingsTranscribers()
	s.trans = f
	calls := make(chan struct{}, 8)
	f.hook = func(context.Context, string) { calls <- struct{}{} }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); s.transcriptionReady.Loop(ctx, s.transcriptionSource()) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("readiness loop did not stop")
		}
	})
	for i := 0; i < 2; i++ {
		select {
		case <-calls:
		case <-time.After(5 * time.Second):
			t.Fatal("readiness did not refresh without a GET or timer tick")
		}
		if i == 0 {
			f.set(extwire.TranscriptionInfo{}, errors.New("disabled"))
			s.transcriptionReadinessChanged()
		}
	}
}

func TestMeetingTranscriptionDefaultSettingsToolDeclined(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s := newTestService(t, newFakeHub().withMachine())
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		q, ok := awaitCard(s)
		if !ok {
			t.Error("no confirmation card")
			cancel()
			return
		}
		allow := false
		raw, _ := json.Marshal(proto.Resolution{Allow: &allow})
		if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: q.ID, Answer: raw}); err != nil {
			t.Error(err)
		}
	}()
	r := s.Tool(ctx, ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "c1",
		Arguments: json.RawMessage(`{"action":"set","key":"assistant.meeting_transcription_default","value":"hub"}`)})
	<-finished
	if r.IsError || meetingTranscriptionDefaultOf(s.settings(ctx)) != "device" {
		t.Fatalf("declined change applied: %+v", r)
	}
}

// The reminders while a meeting records (#22603): on by default (20 minutes quiet, 180 minutes long), the auto-end off;
// 0 turns a reminder off, minutes out of bounds are refused whole, full credentials only; the recording module reads
// them as durations (Host.MeetingPolicy).
func TestMeetingGuardSettings(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	get := func() map[string]any { return transcriptionSettingsRequest(t, s, "GET", "", "", 200) }
	check := func(out map[string]any, quiet, limit float64, autoEnd bool) {
		t.Helper()
		if out["meeting_quiet_minutes"] != quiet || out["meeting_limit_minutes"] != limit || out["meeting_quiet_auto_end"] != autoEnd {
			t.Fatalf("reminders: quiet %v, limit %v, auto-end %v", out["meeting_quiet_minutes"], out["meeting_limit_minutes"], out["meeting_quiet_auto_end"])
		}
	}
	check(get(), 20, 180, false)
	for _, body := range []string{`{"meeting_quiet_minutes":4}`, `{"meeting_quiet_minutes":241}`, `{"meeting_quiet_minutes":-1}`,
		`{"meeting_limit_minutes":29}`, `{"meeting_limit_minutes":721}`, `{"meeting_quiet_minutes":30,"meeting_limit_minutes":10}`} {
		if out := transcriptionSettingsRequest(t, s, "PUT", "", body, 400); out["code"] != codeBadMeetingGuard {
			t.Fatalf("%s: %v", body, out)
		}
	}
	check(get(), 20, 180, false) // refused whole: the quiet minutes of the last one too
	if out := transcriptionSettingsRequest(t, s, "PUT", "answer", `{"meeting_quiet_auto_end":true}`, 403); out["code"] != "forbidden" {
		t.Fatalf("answer-only: %v", out)
	}
	transcriptionSettingsRequest(t, s, "PUT", "", `{"meeting_quiet_minutes":30,"meeting_limit_minutes":0,"meeting_quiet_auto_end":true}`, 200)
	check(get(), 30, 0, true)
	transcriptionSettingsRequest(t, s, "PUT", "", `{"recording_days":30}`, 200) // another setting leaves them as they are
	check(get(), 30, 0, true)
	policy := recordingHost{s: s}.MeetingPolicy(context.Background())
	if policy.GuardQuiet != 30*time.Minute || policy.GuardLimit != 0 || !policy.GuardAutoEnd {
		t.Fatalf("the module reads quiet %v, limit %v, auto-end %v", policy.GuardQuiet, policy.GuardLimit, policy.GuardAutoEnd)
	}
	transcriptionSettingsRequest(t, s, "PUT", "", `{"meeting_quiet_minutes":0,"meeting_quiet_auto_end":false}`, 200)
	check(get(), 0, 0, false)
	if out := get(); out["meeting_room_web_read"] != false || (recordingHost{s: s}).MeetingPolicy(context.Background()).RoomWebRead {
		t.Fatalf("meeting_room_web_read default = %v, want false", out["meeting_room_web_read"])
	}
	if out := transcriptionSettingsRequest(t, s, "PUT", "answer", `{"meeting_room_web_read":true}`, 403); out["code"] != "forbidden" {
		t.Fatalf("answer-only meeting_room_web_read: %v", out)
	}
	transcriptionSettingsRequest(t, s, "PUT", "", `{"meeting_room_web_read":true}`, 200)
	if out := get(); out["meeting_room_web_read"] != true || !(recordingHost{s: s}).MeetingPolicy(context.Background()).RoomWebRead {
		t.Fatalf("meeting_room_web_read after PUT true = %v", out["meeting_room_web_read"])
	}
}
