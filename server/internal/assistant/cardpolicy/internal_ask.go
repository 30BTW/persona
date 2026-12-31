package cardpolicy

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/proto"
)

// InternalAsk: ix is a question the assistant asked within its own work (ask_user with decision_scope internal), not the user.
func InternalAsk(ix proto.Interaction) bool {
	if ix.ToolName != "ask_user" || len(ix.ToolInput) == 0 {
		return false
	}
	var rights struct {
		DecisionScope string `json:"decision_scope"`
	}
	return json.Unmarshal(ix.ToolInput, &rights) == nil && rights.DecisionScope == "internal"
}

// Reminds reports whether an owner-facing card should receive one follow-up push when left unanswered (#16159).
func Reminds(ix proto.Interaction) bool {
	return ix.Kind == proto.IxPermission || ix.Kind == proto.IxQuestion || ix.Kind == proto.IxPlan
}
