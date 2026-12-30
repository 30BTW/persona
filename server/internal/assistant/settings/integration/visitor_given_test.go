package integration_test

import (
	"cmp"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type noGivenIDDevices struct{ busDevices }

func (noGivenIDDevices) NodeAnnounced(_, capability string) bool {
	return capability != nodeproto.VisitorGivenID
}

type noVisitorCodexDevices struct{ busDevices }

func (noVisitorCodexDevices) NodeAnnounced(_, capability string) bool {
	return capability != nodeproto.VisitorCodex
}

type noOpencodeDevices struct{ busDevices }

func (noOpencodeDevices) NodeAnnounced(_, capability string) bool {
	return capability != nodeproto.VisitorOpencode
}

// A visitor's conversation on OpenCode runs under the id it is given, theirs before the computer is asked, and has none of
// the owner's tools. OpenCode's Agents are refused. What the computer refuses, at the start or later, and a computer that is
// too old, are told in the visitor's language, with nothing of the owner's.
func TestAVisitorsConversationOnOpenCode(t *testing.T) {
	w, devices, on := refusalWorld(t)
	on("launcher.opencode")
	w.hub.fleetTestHub.mu.Lock()
	for i := range w.hub.launchers["server"] {
		l := &w.hub.launchers["server"][i]
		l.Assistant, l.PromptOptional = l.Assistant || l.Name == "opencode", true
	}
	w.hub.fleetTestHub.mu.Unlock()
	peer := overBusWithDevices(w, piVisitorDevices{devices})
	turn := func(sender, request string) error {
		return peer.Call(t.Context(), assistantwire.MethodLarkxDMGuest, assistantwire.LarkxDMGuestTurn{RequestID: assistantwire.LarkxDMRequestID(request), MessageID: "om_1",
			ChatID: assistantwire.LarkxDMRequestChatID("oc_" + sender), SenderID: assistantwire.LarkxDMSenderID(sender), Question: "项目怎么样了？", Mode: "auto", Review: "rules", // i18n-ignore: a visitor's question
			FullSession: true, MaxAnswer: 500, IdleHours: 24, ExpiresAt: time.Now().Add(time.Hour)}, nil)
	}
	var full string
	w.hub.on(func(method, id string) {
		if full = id; method != assistant.DeviceAssistantSend || w.keptStart(id) == "" {
			t.Errorf("%s of %s reached the computer before it was kept as the visitor's", method, id)
		}
	}, nil)
	must(t, turn("ou_open", "req_open"))
	w.hub.settle()
	if c := w.on("visitor", full, true); !strings.HasPrefix(full, "opencode-") || slices.Contains(c.Tools(), "mail_list") || !refusedMail(w, c) {
		t.Fatalf("%q has the owner's tools", full)
	}
	w.hub.on(nil, nil)
	before := len(w.hub.agentStarts())
	if text, denied := w.on("visitor", full, true).Call("agent_start", `{"machine":"server","cwd":"/home/u/work/a","launcher":"opencode","prompt":"check"}`); !denied || len(w.hub.agentStarts()) != before {
		t.Errorf("started an Agent on OpenCode: %s", text)
	}
	if out, denied := w.on("visitor", full, true).Call("larkx_guest_reply", `{"request_id":"req_open","text":"On track."}`); denied {
		t.Fatalf("no answer from it: %s", out)
	}
	told := func(when, key string, err error) {
		t.Helper()
		var re *rpc.Error
		if want := i18n.T(i18n.ZhHans, "assistant-feishu.larkx_dm_start_refused"+key); !errors.As(err, &re) || re.Code != "guest_start_refused" || re.Message != want {
			t.Errorf("%s: told %v, want %q", when, err, want)
		}
	}
	refuses := func(code string) error {
		return &rpc.Error{Code: code, Message: "/home/u/bin/persona on server did not start for " + full}
	}
	w.hub.list("server", proto.Session{MachineID: "server", SessionID: full, Status: proto.StatusOffline, Cwd: "/home/u/.persona/assistant"})
	w.hub.node(assistantwire.DeviceSessionSendOnce, func(map[string]any) (any, error) { return nil, refuses("visitor_unsupported") })
	told("a later message its computer refuses", "_launcher", turn("ou_open", "req_later"))
	for code, key := range map[string]string{"visitor_unsupported": "_launcher", "visitor_system_unsupported": "_system", "visitor_session_mismatch": ""} {
		w.hub.on(nil, func(method, _ string) error {
			return map[bool]error{true: refuses(code)}[method == assistant.DeviceAssistantSend]
		})
		told("a start its computer refuses", key, turn("ou_"+code, "req_"+code))
	}
	w.hub.on(func(method, id string) { t.Errorf("%s of %s reached a computer that is too old", method, id) }, nil)
	peer = overBusWithDevices(w, noOpencodeDevices{devices})
	told("a computer that is too old", "_outdated", turn("ou_old", "req_old"))

	// The user's own OpenCode server: a runtime of its own, which no update of the computer lets a visitor on.
	w.hub.fleetTestHub.mu.Lock()
	for i := range w.hub.launchers["server"] {
		if l := &w.hub.launchers["server"][i]; l.Name == "opencode" {
			l.Source, l.Agent = "opencode-4242", "opencode"
		}
	}
	w.hub.fleetTestHub.mu.Unlock()
	for name, d := range map[string]assistant.Devices{"new": piVisitorDevices{devices}, "old": noOpencodeDevices{devices}} {
		peer = overBusWithDevices(w, d)
		told("the user's own OpenCode server on a computer that is "+name, "_launcher", turn("ou_own_"+name, "req_own_"+name))
	}
}

// A visitor's conversation on Kiro, and the Agents it starts on Hermes and Kiro, run under the ids they are
// given: the visitor's before the computer is asked, with none of the owner's tools, also after a restart.
func TestVisitorsOnRuntimesThatTakeAnID(t *testing.T) {
	w := newVisitorWorld(t)
	on := func(name, source, agent string, conversations bool) proto.Launcher {
		return proto.Launcher{Name: name, Source: source, Agent: agent, Assistant: conversations, PromptOptional: true}
	}
	launchers := []proto.Launcher{on("kiro", "kiro", "kiro", true), on("hermes", "hermes", "hermes", false)}
	w.hub.fleetTestHub.mu.Lock()
	w.hub.launchers["server"] = append(w.hub.launchers["server"], launchers...)
	w.hub.fleetTestHub.mu.Unlock()
	var allowed []proto.DiscoveredOptInEntry
	for _, l := range launchers {
		allowed = append(allowed, proto.DiscoveredOptInEntry{Machine: "server", Launcher: l.Name, Enabled: true})
	}
	must(t, w.db.PutSetting(t.Context(), "execution.discovered_opt_in", map[string]any{"initialized": true, "version": 1, "enabled": allowed}))
	must(t, w.db.PutSetting(t.Context(), models.ModelRecordKey(models.PurposeLarkxGuest), models.ModelRecord{Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher.kiro"}}))
	devices := busDevices{stale410Devices{menuDevices{&fleetTestDevices{hub: w.hub.fleetTestHub}}}, w.hub}
	peer := overBusWithDevices(w, piVisitorDevices{devices})
	var full string
	w.hub.on(func(method, id string) {
		if method == assistant.DeviceAssistantSend {
			full = id
		}
		if w.keptStart(id) == "" {
			t.Errorf("%s of %s reached the computer before it was kept as the visitor's", method, id)
		}
	}, nil)
	var out map[string]any
	must(t, peer.Call(t.Context(), assistantwire.MethodLarkxDMGuest, assistantwire.LarkxDMGuestTurn{
		RequestID: "req_given", MessageID: "msg_given", ChatID: "oc_given", SenderID: assistantwire.LarkxDMSenderID("ou_given"),
		Question: "How is the project?", Mode: "auto", Review: "rules", FullSession: true, ExpiresAt: time.Now().Add(time.Hour)}, &out))
	w.hub.settle()
	if !strings.HasPrefix(full, "kiro-") {
		t.Fatalf("no conversation on Kiro: %q", full)
	}
	ids := []string{full}
	for _, l := range launchers {
		text, denied := w.on("visitor", full, true).Call("agent_start", `{"machine":"server","cwd":"/home/u/work/`+l.Name+`","launcher":"`+l.Name+`","prompt":"check the project"}`)
		w.hub.settle()
		starts := w.hub.agentStarts()
		if denied || len(starts) == 0 {
			t.Fatalf("%s: %s", l.Name, text)
		}
		p := starts[len(starts)-1]
		id, _ := p["session_id"].(string)
		if p["launcher"] != l.Name || p["visitor"] != true || p["visitor_runtime"] != l.Source || id == "" || w.keptStart(id) == "" || !strings.Contains(text, id) {
			t.Errorf("%s was sent unbound: %v (%s)", l.Name, p, text)
		}
		ids = append(ids, id)
	}
	check := func(when string) {
		for _, id := range ids {
			c := w.on(when, id, id == full)
			if slices.Contains(c.Tools(), "mail_list") || !refusedMail(w, c) {
				t.Errorf("%s: %s has the owner's tools", when, id)
			}
		}
	}
	check("the visitor")
	w.hub.on(nil, nil)
	w.answersUnder("another-session")
	if text, denied := w.on("visitor", full, true).Call("agent_start", `{"machine":"server","cwd":"/home/u/work/other","launcher":"hermes","prompt":"check the project"}`); !denied || strings.Contains(text, "another-session") ||
		w.keptStart("another-session") != "" || !slices.ContainsFunc(w.stoppedNow(), func(s string) bool { return strings.Contains(s, "another-session") }) {
		t.Errorf("an answer under another id was not stopped and refused: %s; stopped %v", text, w.stoppedNow())
	}
	w.answersUnder("")
	w.hub.settle()
	w.restart(w.db)
	check("after a restart")
	w.devices = func() assistant.Devices { return noGivenIDDevices{devices} }
	w.restart(w.db)
	before := len(w.hub.agentStarts())
	if _, denied := w.on("on an older computer", full, true).Call("agent_start", `{"machine":"server","cwd":"/home/u/work/old","launcher":"hermes","prompt":"check the project"}`); !denied || len(w.hub.agentStarts()) != before {
		t.Error("started on a computer that does not hold the runtime to its id")
	}
}

// The owner hides every launcher from the pickers. A visitor's conversation, and the Agents it starts, still run on the one
// their setting runs on, its own or the one it follows while it is empty, and move on to its fallbacks. Any other is refused,
// whoever names it, and what a launcher is checked for is checked all the same. The owner's own starts are as they were.
func TestVisitorsUseAHiddenLauncherOnlyWhereTheOwnerSetIt(t *testing.T) {
	const conversations, agents, launcher, outdated = models.PurposeLarkxGuest, models.PurposeLarkxGuestAgent, "_launcher", "_outdated"
	on := func(first string, fallbacks ...string) models.ModelRecord {
		r := models.ModelRecord{Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher." + first}}
		if len(fallbacks) > 0 {
			r.Fallbacks = &[]assistantwire.PurposeFallbackBinding{{Provider: "launcher." + fallbacks[0]}}
		}
		return r
	}
	type settings = map[string]models.ModelRecord
	for _, c := range []struct {
		name     string
		settings settings
		opencode string            // the source of the computer's OpenCode ("": built in)
		old      bool              // the computer is too old for a visitor's conversation on OpenCode
		on       string            // where the conversation runs
		refused  string            // or why it does not
		agents   map[string]string // where its Agents run, by the launcher their start names ("" none named; to "" refused)
	}{
		{name: "Kiro for conversations", settings: settings{conversations: on("kiro")}, on: "kiro", agents: map[string]string{"kiro": "", "opencode": "", "codex": "", "hermes": ""}},
		{name: "OpenCode for conversations", settings: settings{conversations: on("opencode")}, on: "opencode", agents: map[string]string{"kiro": "", "codex": ""}},
		{name: "Kiro for the Main chat they follow", settings: settings{"assistant": on("kiro")}, on: "kiro", agents: map[string]string{"kiro": ""}},
		{name: "OpenCode for the Main chat they follow", settings: settings{"assistant": on("opencode")}, on: "opencode"},
		{name: "not the Main chat's once they have their own", settings: settings{"assistant": on("opencode"), conversations: on("kiro")}, on: "kiro"},
		{name: "a fallback", settings: settings{conversations: on("codex", "kiro")}, on: "kiro"},
		{name: "for their Agents", settings: settings{conversations: on("kiro"), agents: on("hermes")}, on: "kiro", agents: map[string]string{"": "hermes", "hermes": "hermes", "kiro": "", "codex": "", "claude": ""}},
		{name: "a fallback of theirs that names none", settings: settings{conversations: on("kiro"), agents: {Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher.hermes"}, Fallbacks: &[]assistantwire.PurposeFallbackBinding{{}}}}, on: "kiro", agents: map[string]string{"": "hermes", "claude": ""}},
		{name: "for the owner's new Agents, which theirs follow", settings: settings{conversations: on("kiro"), "agent.new": on("hermes")}, on: "kiro", agents: map[string]string{"": "hermes", "codex": "", "claude": ""}},
		{name: "OpenCode on a computer that is too old", settings: settings{"assistant": on("opencode")}, old: true, refused: outdated},
		{name: "the user's own OpenCode server", settings: settings{"assistant": on("opencode")}, opencode: "opencode-4242", refused: launcher},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, devices, _ := refusalWorld(t)
			names := []string{"claude", "codex", "kiro", "opencode", "hermes"}
			var allowed []proto.DiscoveredOptInEntry
			w.hub.fleetTestHub.mu.Lock()
			w.hub.launchers["server"] = nil
			for _, name := range names {
				l := proto.Launcher{Name: name, Source: map[string]string{"claude": "path", "codex": "path", "opencode": c.opencode}[name], Agent: name, Assistant: name != "hermes", PromptOptional: true}
				if l.Source == "" {
					l.Source = name
				}
				if name == "codex" && c.name == "a fallback" {
					continue // it is not there
				}
				w.hub.launchers["server"] = append(w.hub.launchers["server"], l)
				allowed = append(allowed, proto.DiscoveredOptInEntry{Machine: "server", Launcher: name, Enabled: true})
			}
			w.hub.fleetTestHub.mu.Unlock()
			must(t, w.db.PutSetting(t.Context(), "execution.discovered_opt_in", map[string]any{"initialized": true, "version": 1, "enabled": allowed}))
			must(t, w.db.PutSetting(t.Context(), models.LaunchersHiddenKey, names))
			for purpose, r := range c.settings {
				must(t, w.db.PutSetting(t.Context(), models.ModelRecordKey(purpose), r))
			}
			w.restart(w.db)
			full := ""
			w.hub.on(func(method, id string) {
				if method == assistant.DeviceAssistantSend {
					full = id
				}
			}, nil)
			var on assistant.Devices = piVisitorDevices{devices}
			if c.old {
				on = noOpencodeDevices{devices}
			}
			err := overBusWithDevices(w, on).Call(t.Context(), assistantwire.MethodLarkxDMGuest, assistantwire.LarkxDMGuestTurn{RequestID: "req_hidden", MessageID: "om_1", ChatID: "oc_hidden",
				SenderID: "ou_hidden", Question: "How is the project?", Mode: "auto", Review: "rules", FullSession: true, MaxAnswer: 500, IdleHours: 24, ExpiresAt: time.Now().Add(time.Hour)}, nil)
			w.hub.settle()
			if c.refused != "" {
				var re *rpc.Error
				if want := i18n.T(i18n.En, "assistant-feishu.larkx_dm_start_refused"+c.refused); full != "" || !errors.As(err, &re) || re.Message != want {
					t.Fatalf("ran as %q, told %v, want %q", full, err, want)
				}
				return
			}
			if err != nil || !strings.HasPrefix(full, c.on+"-") || w.keptStart(full) == "" {
				t.Fatalf("not run on %s: %q, %v", c.on, full, err)
			}
			start := func(who, launcher string) (string, string) {
				before := len(w.hub.agentStarts())
				named := map[bool]string{true: `,"launcher":"` + launcher + `"`}[launcher != ""]
				text, denied := w.on(who, who, true).Call("agent_start", `{"machine":"server","cwd":"/home/u/work/`+launcher+`","prompt":"check"`+named+`}`)
				w.hub.settle()
				starts := w.hub.agentStarts()[before:]
				if denied || len(starts) == 0 {
					return "", text
				}
				ran, _ := starts[0]["launcher"].(string)
				return cmp.Or(ran, "claude"), text
			}
			for launcher, want := range c.agents {
				if ran, text := start(full, launcher); ran != want {
					t.Errorf("a visitor's Agent that names %q runs on %q, want %q: %s", launcher, ran, want, text)
				}
			}
			for _, launcher := range []string{"claude", "kiro"} {
				if ran, text := start("owner-main", launcher); ran != launcher {
					t.Errorf("the owner's Agent on %s runs on %q: %s", launcher, ran, text)
				}
			}
		})
	}
}

// A visitor's follow-up in a conversation of its own runs on the owner's default for scheduled tasks, hidden or not, where it
// names nothing. One that names a hidden launcher is refused, and so is one that names an effort alone, with which the
// default's launcher is saved as if it were named. A computer that cannot hold a visitor's session is refused all the same.
func TestAVisitorsFollowUpRunsOnTheOwnersHiddenDefault(t *testing.T) {
	for _, c := range []struct {
		name, launcher, args string
		old, runs            bool
		scheduleRejected     bool
	}{
		{"claude, nothing named", "claude", `{"title":"t","prompt":"look again"}`, false, true, false},
		{"codex, nothing named", "codex", `{"title":"t","prompt":"look again"}`, false, true, false},
		{"the default by name", "codex", `{"title":"t","prompt":"look again","launcher":"codex"}`, false, false, false},
		{"another by name", "claude", `{"title":"t","prompt":"look again","launcher":"codex"}`, false, false, true},
		{"an effort alone", "codex", `{"title":"t","prompt":"look again","effort":"high"}`, false, false, false},
		{"a computer that is too old, nothing named", "codex", `{"title":"t","prompt":"look again"}`, true, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, devices, _ := refusalWorld(t)
			names := []string{"claude", "codex"}
			w.hub.fleetTestHub.mu.Lock()
			w.hub.launchers["server"] = []proto.Launcher{{Name: "kiro", Source: "kiro", Agent: "kiro", Assistant: true, PromptOptional: true}}
			allowed := []proto.DiscoveredOptInEntry{{Machine: "server", Launcher: "kiro", Enabled: true}}
			for _, name := range names {
				w.hub.launchers["server"] = append(w.hub.launchers["server"], proto.Launcher{Name: name, Source: "path", Agent: name, Assistant: true, PromptOptional: true, PermissionModes: proto.PermissionModeSetOf("default", "bypassPermissions")})
				allowed = append(allowed, proto.DiscoveredOptInEntry{Machine: "server", Launcher: name, Enabled: true})
			}
			w.hub.fleetTestHub.mu.Unlock()
			must(t, w.db.PutSetting(t.Context(), "execution.discovered_opt_in", map[string]any{"initialized": true, "version": 1, "enabled": allowed}))
			must(t, w.db.PutSetting(t.Context(), models.LaunchersHiddenKey, names))
			for purpose, launcher := range map[string]string{models.PurposeScheduleDefault: c.launcher, models.PurposeLarkxGuest: "kiro"} {
				must(t, w.db.PutSetting(t.Context(), models.ModelRecordKey(purpose), models.ModelRecord{Revision: 1, Binding: assistantwire.ModelBinding{Provider: "launcher." + launcher}}))
			}
			var on assistant.Devices = piVisitorDevices{devices}
			if c.old {
				on = noVisitorCodexDevices{devices}
			}
			w.devices = func() assistant.Devices { return on }
			w.restart(w.db)
			if c.scheduleRejected {
				// A hidden launcher can be inherited from the saved default but never newly selected.
				// The check binds the owner too, so both calls fail before a task is stored or sent.
				taskCount := func() int {
					code, body := w.request(http.MethodGet, "/api/v1/assistant/tasks", "")
					if code != http.StatusOK {
						t.Fatalf("list tasks: %d %s", code, body)
					}
					var listed struct {
						Tasks []json.RawMessage `json:"tasks"`
					}
					if err := json.Unmarshal([]byte(body), &listed); err != nil {
						t.Fatalf("list tasks: %v (%s)", err, body)
					}
					return len(listed.Tasks)
				}
				before := taskCount()
				sent := ""
				w.hub.on(func(method, session string) {
					if method == assistant.DeviceAssistantSend {
						sent = session
					}
				}, nil)
				for _, who := range []string{w.full, "owner-main"} {
					id, out, refused := w.followUpResult(who, c.args)
					if !refused || id != "" {
						t.Errorf("%s: %s schedule was not refused before saving (refused=%v, id=%q): %s",
							c.name, who, refused, id, out)
					}
				}
				if after := taskCount(); after != before {
					t.Errorf("%s: task count changed %d -> %d after the refused schedule", c.name, before, after)
				}
				if sent != "" {
					t.Errorf("%s: a send reached the computer after the refused schedule: %s", c.name, sent)
				}
				w.hub.on(nil, nil)
				return
			}
			start := func(who string) (sent, body string) {
				id, out := w.followUp(who, c.args)
				if id == "" {
					t.Fatalf("%s: not scheduled: %s", who, out)
				}
				w.hub.on(func(method, session string) {
					if method == assistant.DeviceAssistantSend {
						sent = session
					}
				}, nil)
				_, body = w.request(http.MethodPost, "/api/v1/assistant/tasks/"+id+"/run", "")
				w.hub.settle()
				return sent, body
			}
			if sent, body := start(w.full); (sent != "") != c.runs || !c.runs && !strings.Contains(body, "visitor") {
				t.Errorf("a visitor's ran as %q, want it run: %v (%s)", sent, c.runs, body)
			} else if c.runs && w.keptStart(sent) == "" {
				t.Errorf("%q is not kept as the visitor's", sent)
			}
			if sent, body := start("owner-main"); sent == "" {
				t.Errorf("the owner's did not run: %s", body)
			}
		})
	}
}

// A visitor's conversation on OpenCode starts where the computer's list says it is Persona's own, hidden or not. Where the
// list cannot be read, or does not say, it is refused before the computer is asked, with the reason that fits.
func TestAVisitorsOpenCodeIsRefusedWhereItCannotBeTold(t *testing.T) {
	const again, launcher, outdated = "", "_launcher", "_outdated"
	for _, c := range []struct {
		name, source string // the source it is listed with ("" the list cannot be read)
		old, runs    bool
		told         string
	}{
		{name: "Persona's own", source: "opencode", runs: true},
		{name: "a list that cannot be read", told: again},
		{name: "a list that cannot be read on an old computer", old: true, told: again},
		{name: "a source that is no runtime", source: "path", told: launcher},
		{name: "a computer that is too old", source: "opencode", old: true, told: outdated},
		{name: "the user's own server", source: "opencode-4242", told: launcher},
	} {
		for _, hidden := range []bool{false, true} {
			t.Run(c.name+map[bool]string{true: ", hidden"}[hidden], func(t *testing.T) {
				w, devices, on := refusalWorld(t)
				on("launcher.opencode")
				w.hub.fleetTestHub.mu.Lock()
				w.hub.launchers["server"] = []proto.Launcher{{Name: "opencode", Source: c.source, Agent: "opencode", Assistant: true, PromptOptional: true}}
				w.hub.fleetTestHub.mu.Unlock()
				if hidden {
					must(t, w.db.PutSetting(t.Context(), models.LaunchersHiddenKey, []string{"opencode"}))
				}
				w.restart(w.db)
				if c.source == "" {
					w.hub.node("launchers.list", func(map[string]any) (any, error) { return nil, errors.New("the launchers cannot be read") })
				}
				full := ""
				w.hub.on(func(method, id string) {
					if method == assistant.DeviceAssistantSend {
						full = id
					}
				}, nil)
				var at assistant.Devices = piVisitorDevices{devices}
				if c.old {
					at = noOpencodeDevices{devices}
				}
				err := overBusWithDevices(w, at).Call(t.Context(), assistantwire.MethodLarkxDMGuest, assistantwire.LarkxDMGuestTurn{RequestID: "req_told", MessageID: "om_1", ChatID: "oc_told",
					SenderID: "ou_told", Question: "How is the project?", Mode: "auto", Review: "rules", FullSession: true, MaxAnswer: 500, IdleHours: 24, ExpiresAt: time.Now().Add(time.Hour)}, nil)
				w.hub.settle()
				var re *rpc.Error
				if want := i18n.T(i18n.En, "assistant-feishu.larkx_dm_start_refused"+c.told); c.runs {
					if err != nil || !strings.HasPrefix(full, "opencode-") {
						t.Errorf("did not run: %q, %v", full, err)
					}
				} else if full != "" || !errors.As(err, &re) || re.Message != want {
					t.Errorf("ran as %q, told %v, want %q", full, err, want)
				}
			})
		}
	}
}
