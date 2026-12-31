//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/settings/featurechoice/choicetest"
	"github.com/nwverse/persona/server/internal/assistant/settings/timezone"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// The fake node publishes each new Health conversation in its list as a real node does, under the id it is about to give.
func tellNodeListsStarts(f *fakeHub) {
	f.onAssistantSend = func(f *fakeHub, p map[string]any) {
		sid, _ := p["new_session_id"].(string)
		if sid == "" && p["session_id"] == nil {
			sid = fmt.Sprintf("s%d", f.made+1)
		}
		if sid != "" && !f.known[sid] {
			f.sessions["server"] = append(f.sessions["server"], proto.Session{SessionID: sid, Space: SpaceHealth, Assistant: true, Cwd: p["cwd"].(string), Launcher: "claude"})
		}
	}
}

func putTrainingChat(t *testing.T, s *Service, machine, session string) {
	t.Helper()
	day := time.Now().In(s.location(t.Context())).Format("2006-01-02")
	s.healthTell().KeepTrainingChat(t.Context(), day, SessionRef{MachineID: machine, SessionID: session}, true)
}

func TestHealthTellReachesOnlyHealth(t *testing.T) {
	s, f, _ := healthTellService(t)
	tellNodeListsStarts(f)
	putTrainingChat(t, s, "server", "main-0000-0000")
	got := tellHealth(t, s, "only-health", "private sentence", time.Now())
	if p := f.lastSend(t); p["cwd"] != "/home/me/"+s.healthRel() || p["is_main"] != false || p["session_id"] != nil {
		t.Fatalf("escaped Health: %v", p)
	}
	if !got.Accepted || got.SessionID == "main-0000-0000" || got.MachineID != "server" || len(f.sentOnce) != 0 {
		t.Fatalf("bad destination: %+v", got)
	}
}

func TestHealthTellContinuesTheReceiptDaysChat(t *testing.T) {
	s, f, _ := healthTellService(t)
	tellNodeListsStarts(f)
	setSettings(t, s, func(v *Settings) { v.Zone = timezone.Named("Asia/Tokyo") })
	// Two receipt dates straddle Tokyo's midnight while staying in the same UTC date.
	now := time.Now().UTC()
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 15, 0, 0, 0, time.UTC)
	if midnight.After(now) {
		midnight = midnight.Add(-24 * time.Hour)
	}
	a := tellHealth(t, s, "today-first", "first", midnight.Add(-time.Minute))
	b := tellHealth(t, s, "today-second", "second", midnight.Add(-time.Second))
	if !a.Accepted || b.SessionID != a.SessionID || len(f.sentOnce) != 1 {
		t.Fatalf("did not continue: %+v %+v", a, b)
	}
	if p := f.sentOnce[0]; p["client_msg_id"] != "health-tell:today-second" || p["message_source"] != nil ||
		p["approval_reply_to"] != nil || p["text"] != prompts.ProtectUserMessage("second") {
		t.Fatalf("continuation: %v", p)
	}
	if s.humanSent.has(string(a.SessionID), firstReplySendID, "first", false, "line-start") ||
		s.humanSent.has(string(a.SessionID), "health-tell:today-second", "second", false, "line-next") {
		t.Fatal("a shortcut's words were vouched as the owner's")
	}
	if c := tellHealth(t, s, "tomorrow-third", "third", midnight.Add(time.Second)); !c.Accepted || c.SessionID == a.SessionID || len(f.sends) != 2 {
		t.Fatalf("midnight: %+v, sends %v", c, f.sends)
	}
}

func TestHealthTellReplacesAnUnusableChat(t *testing.T) {
	for name, ref := range map[string]SessionRef{
		"gone":            {MachineID: "server", SessionID: "missing-health"},
		"wrong directory": {MachineID: "server", SessionID: "work-0000-0000"},
		"moved computer":  {MachineID: "old-computer", SessionID: "sleep-000-0000"},
	} {
		t.Run(name, func(t *testing.T) {
			s, f, _ := healthTellService(t)
			tellNodeListsStarts(f)
			putTrainingChat(t, s, ref.MachineID, ref.SessionID)
			first := tellHealth(t, s, "unusable-first", "first", time.Now())
			later := tellHealth(t, s, "unusable-later", "later", time.Now())
			if !first.Accepted || string(first.SessionID) == ref.SessionID || later.SessionID != first.SessionID || len(f.sentOnce) != 1 {
				t.Fatalf("replacement: %+v %+v, once %v", first, later, f.sentOnce)
			}
		})
	}
	t.Run("deleted by the owner", func(t *testing.T) {
		s, f, _ := healthTellService(t)
		tellNodeListsStarts(f)
		first := tellHealth(t, s, "deleted-first", "first", time.Now())
		if w := serve(s, "DELETE", "/api/v1/assistant/conversations/"+string(first.SessionID), `{"machine_id":"server"}`); w.Code != 200 {
			t.Fatalf("delete: %d %s", w.Code, w.Body)
		}
		if got := tellHealth(t, s, "deleted-later", "later", time.Now()); !got.Accepted || got.SessionID == first.SessionID || len(f.sends) != 2 {
			t.Fatalf("deleted chat: %+v starts=%d", got, len(f.sends))
		}
	})
}

// The errors here are the Service's own: which of them prove that nothing was typed decides whether words may go again.
func TestHealthTellSendsAgainOnlyOnProof(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want assistantwire.HealthTellDeliverResult
	}{
		"in doubt": {errors.New("send in doubt"), assistantwire.HealthTellDeliverResult{Unknown: true}},
		"offline":  {apierr.ErrOffline, assistantwire.HealthTellDeliverResult{Disabled: true}},
	} {
		t.Run(name, func(t *testing.T) {
			s, f, _ := healthTellService(t)
			tellNodeListsStarts(f)
			chat := tellHealth(t, s, "proof-first", "first", time.Now()).SessionID
			f.failSendOnce = map[string]error{"server/" + string(chat): tc.err}
			got := tellHealth(t, s, "proof-next", "second", time.Now())
			if got.Unknown != tc.want.Unknown || got.Disabled != tc.want.Disabled || got.Accepted {
				t.Fatalf("first try: %+v", got)
			}
			f.failSendOnce = nil
			before := len(f.sentOnce)
			got = tellHealth(t, s, "proof-next", "second", time.Now())
			if got.Accepted == tc.want.Unknown || len(f.sentOnce)-before != map[bool]int{true: 0, false: 1}[tc.want.Unknown] || len(f.sends) != 1 {
				t.Fatalf("second try: %+v sends %v", got, f.sentOnce)
			}
		})
	}
}

func TestHealthTellRepliesPushFixedText(t *testing.T) {
	ft := newFleetTestNoStore(t)
	fastDone(ft)
	ft.s.fleet.done.NoteReportTurn("health-reply", time.Now()) // what a delivered sentence does (healthtell.delivered)
	work := proto.Session{SessionID: "health-reply", Title: "private title", Cwd: "/home/me/.persona/health", Space: SpaceHealth, Assistant: true, Agent: "claude", Status: proto.StatusWorking, PaneID: "p-health", UpdatedAt: time.Now()}
	ft.sessions("mac", work)
	done := work
	done.Status, done.LastText, done.UpdatedAt = proto.StatusDone, "private reply", time.Now()
	ft.sessions("mac", done)
	got := ft.pushesOf(assistantwire.NotifyDone, 1, 2*time.Second)
	if len(got) != 1 {
		t.Fatalf("no finished push: %+v", got)
	}
	n := got[0]
	l := ft.s.lang(t.Context())
	if n.LongMS != 0 || n.Title != i18n.T(l, "push.health_title") || n.Body != i18n.T(l, "push.health_body") || strings.Contains(n.Body, "private") {
		t.Fatalf("finished notice: %+v", n)
	}
}

func startManualHealthChat(t *testing.T, s *Service) string {
	t.Helper()
	w := serve(s, "POST", "/api/v1/assistant/conversations", `{"space":"health","prompt":"How did I sleep?"}`)
	if w.Code != 200 {
		t.Fatalf("start returned %d: %s", w.Code, w.Body)
	}
	var got appConversationStarted
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Session.SessionID == "" {
		t.Fatalf("start returned no session: %s (%v)", w.Body, err)
	}
	return got.Session.SessionID
}

func TestHealthMainChatFromAppStart(t *testing.T) {
	s, f, _ := healthTellService(t)
	tellNodeListsStarts(f)
	setSettings(t, s, func(v *Settings) {
		v.Features = choicetest.Labs(assistantwire.UILabs{HealthMainChat: assistantwire.LabOn})
	})
	main, temp := startManualHealthChat(t, s), startManualHealthChat(t, s)
	if main == temp {
		t.Fatal("new Health chat reused the main session")
	}
	for _, path := range []string{"/api/v1/assistant?space=health", "/api/v1/assistant"} {
		w := serve(s, "GET", path, "")
		var got assistantView
		if err := json.Unmarshal(w.Body.Bytes(), &got); w.Code != 200 || err != nil {
			t.Fatalf("read returned %d: %s (%v)", w.Code, w.Body, err)
		}
		want := ""
		if strings.HasSuffix(path, "space=health") {
			want = main
		}
		if got.MainSessionID != want {
			t.Fatalf("main_session_id on %s = %q, want %q", path, got.MainSessionID, want)
		}
	}
	if got := tellHealth(t, s, "ongoing-health", "Keep tracking this", time.Now()); string(got.SessionID) != main {
		t.Fatalf("Tell Health went to %q, want %q", got.SessionID, main)
	}
	for _, op := range []struct{ method, suffix, body string }{
		{"POST", "/archive", ""},
		{"DELETE", "", `{"machine_id":"server"}`},
	} {
		w := serve(s, op.method, "/api/v1/assistant/conversations/"+main+op.suffix, op.body)
		if w.Code != 200 {
			t.Fatalf("%s %s returned %d: %s", op.method, op.suffix, w.Code, w.Body)
		}
		if got := s.healthTell().MainChat(t.Context()); got.SessionID != "" {
			t.Fatalf("unavailable chat %q still selected", got.SessionID)
		}
		replacement := tellHealth(t, s, "after-unavailable-"+op.method, "Another note", time.Now())
		if id := string(replacement.SessionID); id == main || id == temp || id == "" || !replacement.Accepted {
			t.Fatalf("did not start a replacement for %q: %+v", main, replacement)
		}
		main = string(replacement.SessionID)
	}
}

func TestHealthMainChatMigration(t *testing.T) {
	for _, tc := range []struct {
		name, channel string
		choice        assistantwire.LabChoice
		legacy        bool
		sync          string
		want          bool
	}{
		{"explicit on", "stable", assistantwire.LabOn, true, "", true},
		{"explicit off", "beta", assistantwire.LabOff, false, "", false},
		{"beta", "beta", assistantwire.LabUnset, true, "", true},
		{"dev", "dev", assistantwire.LabUnset, true, "", true},
		{"stable", "stable", assistantwire.LabUnset, false, "", false},
		{"default", "", assistantwire.LabUnset, false, "", false},
		{"extension on", "stable", assistantwire.LabOff, false, `{"ongoing_main_chat":true,"revision":2}`, true},
		{"extension off", "dev", assistantwire.LabOn, true, `{"ongoing_main_chat":false,"revision":2}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, st := healthTellService(t)
			tellNodeListsStarts(f)
			setSettings(t, s, func(v *Settings) {
				v.Features = choicetest.Labs(assistantwire.UILabs{HealthMainChat: tc.choice})
				v.Features.SaveChannel(tc.channel)
			})
			ctx := assistantwire.WithExtensionCaller(t.Context(), healthhost.ProviderID)
			if tc.sync != "" {
				if _, handled, err := s.healthBridge().Request(ctx, assistantwire.HealthPreferencesSyncMethod, json.RawMessage(tc.sync)); err != nil || !handled {
					t.Fatalf("sync: handled=%v error=%v", handled, err)
				}
			}
			state, handled, err := s.healthBridge().Request(ctx, assistantwire.HealthStateMethod, json.RawMessage(`{}`))
			if err != nil || !handled {
				t.Fatalf("state: handled=%v error=%v", handled, err)
			}
			raw, err := json.Marshal(state)
			var imported struct {
				Legacy *bool `json:"legacy_ongoing_chat"`
			}
			if err != nil || json.Unmarshal(raw, &imported) != nil || imported.Legacy == nil || *imported.Legacy != tc.legacy {
				t.Fatalf("legacy value: %s, want %v", raw, tc.legacy)
			}
			sid := startManualHealthChat(t, s)
			var kept SessionRef
			if found, err := st.Setting(ctx, "health.main_chat", &kept); err != nil || found != tc.want || (found && kept.SessionID != sid) {
				t.Fatalf("manual adoption = %+v, found=%v err=%v", kept, found, err)
			}
			// Even when off, exercise the other paths with a usable pointer from an earlier opt-in.
			if !tc.want {
				if err := st.PutSetting(ctx, "health.main_chat", SessionRef{MachineID: "server", SessionID: sid}); err != nil {
					t.Fatal(err)
				}
			}
			want := ""
			if tc.want {
				want = sid
			}
			w := serve(s, "GET", "/api/v1/assistant?space=health", "")
			var view assistantView
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &view) != nil || view.MainSessionID != want {
				t.Fatalf("profile status=%d main=%q, want %q", w.Code, view.MainSessionID, want)
			}
			task, route, err := s.healthTell().RouteWorkout(ctx, schedule.Task{Space: SpaceHealth, WorkoutID: "report"}, "")
			route.Release()
			if err != nil || route.UsesOngoingChat() != tc.want || task.SessionID != want {
				t.Fatalf("workout target=%q want %q err=%v", task.SessionID, want, err)
			}
			got := tellHealth(t, s, "after-import", "Another note", time.Now())
			if !got.Accepted || got.SessionID == "" || (string(got.SessionID) == sid) != tc.want {
				t.Fatalf("tell target=%+v manual=%q ongoing=%v", got, sid, tc.want)
			}
		})
	}
}
