package autonomy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

// The Linear extension keeps every write in confirm_always and leaves the card to the owner's tier. This runs its
// shipped manifest through both real gates: under autonomous a trusted conversation's write needs no card, under guided
// it does, a turn marked as holding third-party content or a private write keeps its card, and a deny rule always
// refuses. It does not show that reading Linear marks a turn: a connector's read tools do not.
func TestLinearManagementFollowsTheTier(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "extensions", "linear", "persona-extension.json"))
	if err != nil {
		t.Fatal(err)
	}
	var shipped struct {
		Contributes struct {
			Connectors []struct {
				ConfirmAlways []string `json:"confirm_always"`
			} `json:"connectors"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(raw, &shipped); err != nil || len(shipped.Contributes.Connectors) != 1 {
		t.Fatalf("manifest: %v", err)
	}
	writes := shipped.Contributes.Connectors[0].ConfirmAlways
	want := []string{"linear_create", "linear_update", "linear_comment", "linear_project_create", "linear_project_update", "linear_milestone_create"}
	if !slices.Equal(writes, want) {
		t.Fatalf("confirm_always = %v, want %v", writes, want)
	}

	main := func(policy string) CallerContext {
		return NewCallerContext(policy, "srv", "main-1").WithRoles(true, false, false, false)
	}
	autonomous := EvaluateCaller(main(permissions.OrchestrationAutonomous))
	guided := EvaluateCaller(main(permissions.OrchestrationGuided))
	unset := EvaluateCaller(main(""))
	external := EvaluateCaller(main(permissions.OrchestrationAutonomous).WithExternalDataTurn(true))
	guest := EvaluateCaller(main(permissions.OrchestrationAutonomous).WithGuest(true))

	m := connector.Manifest{ConfirmAlways: writes}
	args := json.RawMessage(`{"id":"ENG-1"}`)
	rule := func(action, decision string) []connector.Rule {
		return []connector.Rule{{Connector: "linear", Action: action, Decision: decision}}
	}
	for _, name := range writes {
		t.Run(name, func(t *testing.T) {
			// The connector gate: a card unless the owner named this very action in an allow rule; deny always wins.
			for _, tc := range []struct {
				what  string
				rules []connector.Rule
				want  string
			}{
				{"no rule", nil, connector.Confirm},
				{"a broad allow", rule("*", connector.Allow), connector.Confirm},
				{"an exact allow", rule(name, connector.Allow), connector.Allow},
				{"an exact deny", rule(name, connector.Deny), connector.Deny},
				{"a broad deny", rule("linear_*", connector.Deny), connector.Deny},
			} {
				if got := connector.Decide(tc.rules, m, "linear", name, args); got != tc.want {
					t.Errorf("%s: %s, want %s", tc.what, got, tc.want)
				}
			}
			// The autonomous gate: what becomes of that card. callConnector classes these writes outward.
			ix := proto.Interaction{Kind: proto.IxPermission, ToolName: name, ToolInput: args, DecisionClass: proto.DecisionOutward, OutwardWrite: true}
			if dec := EvaluatePreparedCard(autonomous, ix, privacy(false), defaultRoutineCommandRisk); !dec.Allowed() || dec.ActionKind() != assistantwire.AutonomousActionExtensionWrite {
				t.Errorf("autonomous: allowed=%v reason=%q", dec.Allowed(), dec.Reason())
			}
			for who, caller := range map[string]TrustDecision{"guided": guided, "no tier set": unset, "marked third-party content": external, "guest": guest} {
				if dec := EvaluatePreparedCard(caller, ix, privacy(false), defaultRoutineCommandRisk); dec.Allowed() {
					t.Errorf("%s: ran without a card", who)
				}
			}
			ix.Private = true // the outbound privacy review asked
			if EvaluatePreparedCard(autonomous, ix, privacy(false), defaultRoutineCommandRisk).Allowed() {
				t.Error("a write the privacy review holds ran without a card")
			}
		})
	}
}
