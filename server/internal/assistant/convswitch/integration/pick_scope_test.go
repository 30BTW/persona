package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/larkhost"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

func chatPort(t *testing.T, s *assistant.Service) larkhost.Host {
	t.Helper()
	var chat larkhost.Host
	s.FeishuView(context.WithValue(t.Context(), aliasChatKey{}, &chat))
	if chat == nil {
		t.Fatal("missing chat switch port")
	}
	return chat
}

func TestChatSwitchReplayAfterMachineMerge(t *testing.T) {
	for _, pair := range [][2]string{{"former", "server"}, {"server", "former"}} {
		old, current := pair[0], pair[1]
		t.Run(old+"-to-"+current, func(t *testing.T) {
			ctx := t.Context()
			st := newHandoffTestStore()
			st.putConv(aliasRoot(old))
			must(t, st.PutSetting(ctx, models.LaunchersManagedKey, []models.StoredLauncher{
				{ManagedLauncher: proto.ManagedLauncher{Name: "gateway", Agent: "codex", BaseURL: "https://gateway.example", Model: "gpt"}},
			}))
			q := assistantwire.ChatModelSwitchReq{
				Target:    assistantwire.ChatTarget{Kind: assistantwire.ChatPersona, MachineID: old, SessionID: "chat"},
				MessageID: "change", Patch: assistantwire.ChatModelPatch{Runtime: "codex", Channel: "gateway", Model: "gpt"},
			}
			want, err := chatPort(t, switchServiceOn(st, "", "claude")).SwitchSessionModel(ctx, q)
			must(t, err)
			if want.Outcome != assistantwire.ChatSwitching {
				t.Fatalf("first switch: %+v", want)
			}
			chat := chatPort(t, switchServiceOn(st, current, "claude"))
			for _, target := range [][2]string{{current, "chat"}, {old, "chat"}, {"other", "chat"}, {current, "different"}} {
				q.Target.MachineID, q.Target.SessionID = target[0], target[1]
				got, err := chat.SwitchSessionModel(ctx, q)
				must(t, err)
				if target[0] == "other" || target[1] != "chat" {
					if got.Outcome != assistantwire.ChatRefused {
						t.Errorf("unrelated replay %v: %+v", target, got)
					}
				} else if !reflect.DeepEqual(got, want) {
					t.Errorf("replay %v: got %+v, want %+v", target, got, want)
				}
			}
			var state convswitch.ConversationSwitchState
			_, err = st.Setting(ctx, convswitch.SwitchesKey, &state)
			must(t, err)
			if len(state.Batches) != 1 || len(state.Batches[0].Items) != 1 || state.Batches[0].Items[0].Machine != old || len(st.startedSwitches()) != 1 {
				t.Fatalf("journal after replay: %+v, starts=%d", state, len(st.startedSwitches()))
			}
		})
	}
}

func TestOriginalModelResetMachineScope(t *testing.T) {
	for _, tc := range []struct {
		name, owner, query string
		root, keep         bool
		status             int
	}{
		{"routed elsewhere", "laptop", "", true, true, http.StatusConflict},
		{"routed without a root", "laptop", "", false, true, http.StatusConflict},
		{"routed to owner", "server", "", true, false, http.StatusOK},
		{"same computer alias", "former", "", true, false, http.StatusOK},
		{"explicit owner", "laptop", "?machine_id=laptop", true, false, http.StatusOK},
		{"explicit other", "laptop", "?machine_id=server", true, true, http.StatusOK},
		{"nothing saved", "", "", true, false, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st := newHandoffTestStore()
			st.putConv(aliasRoot("laptop"))
			if tc.root {
				st.putConv(aliasRoot("server"))
			}
			pick := models.ModelPick{MachineID: tc.owner, Launcher: "claude", Model: "chosen"}
			if tc.owner != "" {
				must(t, st.PutSetting(ctx, models.ModelPicksKey, map[string]models.ModelPick{"chat": pick}))
			}
			if tc.status == http.StatusConflict {
				st.onPutSetting = func(key string) {
					if key == models.ModelPicksKey {
						t.Error("conflicting reset wrote the pick book")
					}
				}
			}
			svc := switchServiceOn(st, "server", "claude")
			w := aliasRequest(svc, http.MethodDelete, "conversations/chat/model"+tc.query, "")
			if w.Code != tc.status {
				t.Errorf("reset returned %d, want %d: %s", w.Code, tc.status, w.Body)
			}
			var book map[string]models.ModelPick
			_, err := st.Setting(ctx, models.ModelPicksKey, &book)
			must(t, err)
			if got, ok := book["chat"]; ok != tc.keep || ok && !reflect.DeepEqual(got, pick) {
				t.Errorf("after reset: book=%+v, want original pick retained=%v", book, tc.keep)
			}
		})
	}
	// A merged computer can have a pick and pin predating any logical conversation.
	for _, tc := range []struct {
		name, owner, query string
		keep               bool
	}{
		{"routed alias without roots", "former", "", false},
		{"explicit alias without roots", "former", "?machine_id=server", false},
		{"legacy empty machine", "", "", false},
		{"explicit other pinned", "laptop", "?machine_id=server", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st, _, _ := pooltest.OpenObserved(t, pooltest.Migrated(t, db.ManagerSet, true))
			pick := models.ModelPick{MachineID: tc.owner, Launcher: "claude", Model: "chosen"}
			must(t, st.PutSetting(ctx, models.ModelPicksKey, map[string]models.ModelPick{"chat": pick}))
			must(t, st.PutSetting(ctx, models.ModelPickPinsKey, map[string]map[string]string{"chat": {"machine_id": tc.owner}}))
			w := aliasRequest(switchAliasService(st), http.MethodDelete, "conversations/chat/model"+tc.query, "")
			if w.Code != http.StatusOK {
				t.Errorf("reset returned %d, want 200: %s", w.Code, w.Body)
			}
			var book map[string]models.ModelPick
			_, err := st.Setting(ctx, models.ModelPicksKey, &book)
			must(t, err)
			if got, ok := book["chat"]; ok != tc.keep || ok && !reflect.DeepEqual(got, pick) {
				t.Errorf("pick present=%v, want retained=%v: %+v", ok, tc.keep, got)
			}
			var pins map[string]map[string]string
			_, err = st.Setting(ctx, models.ModelPickPinsKey, &pins)
			must(t, err)
			if got, ok := pins["chat"]; ok != tc.keep || ok && got["machine_id"] != tc.owner {
				t.Errorf("pin present=%v, want retained=%v: %+v", ok, tc.keep, got)
			}
			v, err := st.ConversationPickVersion(ctx, "server", "chat")
			must(t, err)
			if v.Revision != 1 {
				t.Errorf("reset revision on server = %d, want 1", v.Revision)
			}
		})
	}
}

// The store orders same-session roots by machine id. Vary both insertion and
// read order, and exercise writes to both the original and the active segment.
func TestModelPickMachineScopePostgres(t *testing.T) {
	for _, peer := range []string{"alpha", "zulu"} {
		for _, switched := range []string{peer, "former"} {
			t.Run(fmt.Sprintf("peer-%s/switched-%s", peer, switched), func(t *testing.T) {
				ctx := t.Context()
				st, _, _ := pooltest.OpenObserved(t, pooltest.Migrated(t, db.ManagerSet, true))
				order := []string{peer, "former"}
				if peer == "zulu" {
					order[0], order[1] = order[1], order[0]
				}
				for _, m := range order {
					engine := "claude"
					if m == switched {
						engine = "codex"
					}
					must(t, st.AdoptConversation(ctx, m, "chat", "first-"+m, engine, "history-"+m))
				}
				switchPickSegment(t, st, switched)
				version := func(m string) db.PickVersion {
					t.Helper()
					v, err := st.ConversationPickVersion(ctx, m, "chat")
					must(t, err)
					return v
				}
				other, err := st.LogicalConversation(ctx, peer, "chat")
				must(t, err)
				before, start := version(peer), version("former").Revision
				must(t, st.PutSetting(ctx, models.LaunchersManagedKey, []models.StoredLauncher{
					{ManagedLauncher: proto.ManagedLauncher{Name: "gw", Agent: "claude", BaseURL: "https://gw.example", Model: "chosen"}},
				}))
				svc := switchServiceOn(st, "server", "gw")
				check := func(step int, model, effort string) {
					t.Helper()
					c, err := st.LogicalConversation(ctx, peer, "chat")
					must(t, err)
					if !reflect.DeepEqual(c, other) || before != version(peer) {
						t.Fatalf("step %d changed peer: %+v", step, c)
					}
					if v := version("former"); v.Revision != start+int64(step) {
						t.Fatalf("step %d: version %+v", step, v)
					}
					if switched == "former" {
						root, err := st.LogicalConversation(ctx, "former", "chat")
						must(t, err)
						seg, ok := root.Active()
						if !ok || seg.Model != model || seg.Effort != effort {
							t.Fatalf("step %d: active segment %+v", step, seg)
						}
					} else {
						var picks map[string]models.ModelPick
						_, err := st.Setting(ctx, models.ModelPicksKey, &picks)
						must(t, err)
						p, ok := picks["chat"]
						if ok != (model != "") || p.Model != model || p.Effort != effort {
							t.Fatalf("step %d: pick %+v", step, p)
						}
					}
				}
				const path = "conversations/chat/model"
				pick := func(step int) {
					t.Helper()
					if w := aliasRequest(svc, http.MethodPut, path, `{"machine_id":"server","launcher":"gw","model":"chosen","effort":"high"}`); w.Code != http.StatusOK {
						t.Fatalf("pick: %d %s", w.Code, w.Body)
					}
					check(step, "chosen", "high")
				}
				pick(1)
				chat := chatPort(t, svc)
				q := assistantwire.ChatModelSwitchReq{Target: assistantwire.ChatTarget{Kind: assistantwire.ChatPersona, MachineID: "server", SessionID: "chat"}, MessageID: "effort", Patch: assistantwire.ChatModelPatch{Effort: "low"}}
				got, err := chat.SwitchSessionModel(ctx, q)
				must(t, err)
				if got.Outcome != assistantwire.ChatSwitched {
					t.Fatalf("chat pick: %+v", got)
				}
				check(2, "chosen", "low")
				q.MessageID, q.Reset, q.Patch = "reset", true, assistantwire.ChatModelPatch{}
				got, err = chat.SwitchSessionModel(ctx, q)
				must(t, err)
				if got.Outcome != assistantwire.ChatSwitched {
					t.Fatalf("chat reset: %+v", got)
				}
				check(3, "", "")
				for i, query := range []string{"?machine_id=server", ""} {
					pick(4 + 2*i)
					if w := aliasRequest(svc, http.MethodDelete, path+query, ""); w.Code != http.StatusOK {
						t.Fatalf("reset: %d %s", w.Code, w.Body)
					}
					check(5+2*i, "", "")
				}
			})
		}
	}
}

func switchPickSegment(t *testing.T, st *db.DB, switched string) {
	t.Helper()
	ctx := t.Context()
	must(t, st.BeginConversationSwitch(ctx, switched, "chat", db.ConversationSwitch{OperationID: "adopt", ExpectedEpoch: 1, SourceSegment: "first-" + switched, Request: json.RawMessage(`{}`)}))
	active := logwire.Segment{ID: "second", MachineID: switched, SessionID: "active", Engine: "claude", SourceHistory: "next", Launcher: "gw", Model: "original", Effort: "high"}
	must(t, st.PrepareConversationSegment(ctx, switched, "chat", "adopt", active, db.SegmentRoute{}, 0))
	must(t, st.ActivateConversationSegment(ctx, switched, "chat", "adopt", 1))
	must(t, st.ResolveConversationSwitch(ctx, switched, "chat", "adopt", "accepted", ""))
}

// An omitted machine can use a unique offline root only when routing found no copy.
func TestUnscopedModelResetPostgres(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		listed, secondRoot, explicit bool
		status                       int
		cleared                      bool
	}{
		{"offline", false, false, false, http.StatusOK, true},
		{"ambiguous", false, true, false, http.StatusConflict, false},
		{"listed copy", true, false, false, http.StatusOK, false},
		{"explicit offline", true, true, true, http.StatusOK, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st, _, _ := pooltest.OpenObserved(t, pooltest.Migrated(t, db.ManagerSet, true))
			must(t, st.AdoptConversation(ctx, "laptop", "chat", "first-laptop", "codex", "history"))
			switchPickSegment(t, st, "laptop")
			if tc.secondRoot {
				must(t, st.AdoptConversation(ctx, "other", "chat", "second-root", "claude", "other-history"))
			}
			rows := map[string][]proto.Session{"server": {}}
			if tc.listed {
				rows["server"] = []proto.Session{{MachineID: "server", SessionID: "chat", Cwd: "/home/user/.persona/assistant", Assistant: true, Agent: "claude", Launcher: "gw", Status: proto.StatusIdle}}
			}
			devs := &lookupTestDevices{Devices: devices.New(devices.Options{}), rows: rows}
			svc := assistant.New(assistant.Options{Hub: newHandoffTestHub(), Devices: devs, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}})
			path := "conversations/chat/model"
			if tc.explicit {
				path += "?machine_id=laptop"
			}
			versions := func() map[string]db.PickVersion {
				t.Helper()
				out := make(map[string]db.PickVersion)
				for _, m := range []string{"laptop", "server", "other"} {
					v, err := st.ConversationPickVersion(ctx, m, "chat")
					must(t, err)
					out[m] = v
				}
				return out
			}
			before := versions()
			w := aliasRequest(svc, http.MethodDelete, path, "")
			if w.Code != tc.status {
				t.Errorf("reset returned %d, want %d: %s", w.Code, tc.status, w.Body)
			}
			root, err := st.LogicalConversation(ctx, "laptop", "chat")
			must(t, err)
			seg, ok := root.Active()
			model, effort := "original", "high"
			if tc.cleared {
				model, effort = "", ""
			}
			if !ok || seg.Model != model || seg.Effort != effort {
				t.Errorf("after reset: model=%q effort=%q, want %q %q", seg.Model, seg.Effort, model, effort)
			}
			if after := versions(); tc.status == http.StatusConflict && !reflect.DeepEqual(before, after) {
				t.Errorf("ambiguous reset changed picks: before=%v after=%v", before, after)
			}
		})
	}
}
