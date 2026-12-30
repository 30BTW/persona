package integration_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// A read-only task's card that would let its work run commands says why it cannot: its role's launcher is a shell
// wrapper of Claude Code nothing proves, or its computer went away. The option takes no mode either way, and the same
// card on plain claude is offered as before.
func TestGrantCardSaysWhyItCannotBeChosen(t *testing.T) {
	for _, tc := range []struct {
		name, launcher, defaultMode string
		cause                       assistantwire.OfferUnverifiedCause
		away                        bool
	}{
		{name: "a wrapper", launcher: "cc-wrap", defaultMode: proto.ModeBypass, cause: assistantwire.OfferUnverifiedCauseAgentUnknown},
		{name: "a wrapper nobody gave a permission", launcher: "cc-wrap", cause: assistantwire.OfferUnverifiedCauseAgentUnknown},
		{name: "the computer is away", launcher: "claude", defaultMode: proto.ModeBypass, away: true, cause: assistantwire.OfferUnverifiedCauseComputerOffline},
		{name: "plain claude", launcher: "claude", defaultMode: proto.ModeBypass},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub := newPermTestHub(proto.Launcher{Name: tc.launcher, Source: "zshrc"}) // a computer names no agent for Claude Code
			hub.devices[1].Engine = proto.EngineHerdr
			svc, database := setupPermService(t, hub)
			for key, value := range map[string]any{
				models.ModelProfilesKey: models.ModelProfiles{Profiles: []models.ModelProfile{{
					ID: "work", Name: "Work", DefaultRole: "dev", Tiers: map[string]models.ModelTier{"dev": {Launcher: tc.launcher}},
				}}},
				models.ModelProfileStateKey:        models.ModelProfileState{Active: "work"},
				models.ModelRecordKey("agent.new"): models.ModelRecord{Revision: 1, Binding: w.ModelBinding{Provider: "launcher.claude", PermissionMode: tc.defaultMode}},
			} {
				if err := database.PutSetting(t.Context(), key, value); err != nil {
					t.Fatal(err)
				}
			}
			hub.setSessions("box", proto.Session{SessionID: "ro000001", MachineID: "box", Agent: "claude", Launcher: tc.launcher, Cwd: "/code/app",
				PermissionMode: proto.ModePlan, Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now().UTC()})
			if _, err := runToolOn(t, svc, "server", "conv1", "agent_send", map[string]any{"machine": "box", "session_id": "ro000001", "text": "Count the nodes",
				"task": map[string]any{"title": "Count the nodes", "readonly": true, "done_when": []string{"numbers posted"}}}); err != nil {
				t.Fatal(err)
			}
			var list struct {
				Todos []struct {
					ID  string `json:"id"`
					Ask *struct {
						Options []struct {
							Offer *w.TodoExecutionPermission `json:"execution_permission"`
						} `json:"options"`
					} `json:"ask"`
				} `json:"todos"`
			}
			todos := func() {
				t.Helper()
				if err := json.Unmarshal(permHTTP(t, svc, http.MethodGet, "/api/v1/todos", nil, "", http.StatusOK), &list); err != nil || len(list.Todos) != 1 {
					t.Fatalf("todos: %v %+v", err, list)
				}
			}
			todos()
			id := list.Todos[0].ID
			if err := database.PutModelRouting(t.Context(), db.ModelRoutingRow{At: time.Now().UTC(), TodoID: id, SessionID: "ro000001", ProfileID: "work",
				Active: true, Tier: "dev", Of: 1, Launcher: tc.launcher}); err != nil {
				t.Fatal(err)
			}
			if res := svc.Tool(t.Context(), assistant.ToolCall{MachineID: "server", SessionID: "conv1", Name: "task_review",
				Arguments: json.RawMessage(`{"todo_id":"` + id + `","verdict":"needs_user","why_owner":"only_owner_knows","prior_decision":"none","new_context":"the session is read-only","headline":"Let it run commands","recommend":"Allow","cost_of_waiting":"Blocked","options":[{"label":"Allow","leads_to":"Run commands","grants_execute":true},{"label":"Stop","leads_to":"Close it"}]}`)}); res.IsError {
				t.Fatalf("task_review: %+v", res)
			}
			hub.setReachable("box", !tc.away)
			if tc.away {
				svc.FleetEvent(t.Context(), w.EventDevicesChanged, nil)
			}
			todos()
			if list.Todos[0].Ask == nil || len(list.Todos[0].Ask.Options) != 2 || list.Todos[0].Ask.Options[0].Offer == nil {
				t.Fatalf("no offer on the card: %+v", list.Todos[0].Ask)
			}
			offer := list.Todos[0].Ask.Options[0].Offer
			if offer.UnverifiedCause != tc.cause || (offer.Reason == "unverified") != (tc.cause != "") || (len(offer.AllowedModes) == 0) != (tc.cause != "") {
				t.Fatalf("offer = %+v, want cause %q and modes only without one", offer, tc.cause)
			}
			if tc.launcher == "cc-wrap" && (offer.Launcher != "cc-wrap" || offer.Agent != "claude" || offer.Host != proto.EngineHerdr || offer.RoleLabel != "dev") {
				t.Fatalf("the wrapper's offer does not name its target: %+v", offer)
			}
		})
	}
}
