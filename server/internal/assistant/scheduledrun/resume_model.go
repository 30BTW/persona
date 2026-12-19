package scheduledrun

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// ConversationPick is a kept conversation model pick as the apps get it (models.ModelPick).
type ConversationPick interface{ ProtoPick() *proto.ModelPick }

// PickSource reads conversation sid's pick on machine; false when it has none there (models.Component.ModelPickOf).
type PickSource[P ConversationPick] interface {
	ModelPickOf(ctx context.Context, machine, sid string) (P, bool)
}

// ResumeBinding is the binding a scheduled run that goes on in its own conversation sid sends. The task's own model
// and effort (override: its record, its tier, or a launcher fallback's) win; what it leaves unset follows the model
// picked for that conversation (the chat's menu, Switch) before run, the defaults the execution resolved on launcher.
// Without the pick, a task that names no model resumed a conversation pinned to one on the launcher's default.
func ResumeBinding[P ConversationPick](ctx context.Context, picks PickSource[P], machine, sid, launcher string, run, override assistantwire.ModelBinding) assistantwire.ModelBinding {
	pick, picked := picks.ModelPickOf(ctx, machine, sid)
	if !picked {
		return run
	}
	return resumeBinding(launcher, run, override, pick.ProtoPick())
}

// resumeBinding is ResumeBinding's choice: task over conversation pick over resolved defaults. A pick for another
// launcher is left alone, since the conversation goes on with the launcher the execution resolved. The pick's effort
// only comes with its model, or when it names the model the run uses anyway or none.
func resumeBinding(launcher string, run, override assistantwire.ModelBinding, pick *proto.ModelPick) assistantwire.ModelBinding {
	if pick == nil || (pick.Launcher != "" && pick.Launcher != launcher) {
		return run
	}
	fromPick := false
	if override.Model == "" && pick.Model != "" {
		run.Model, fromPick = pick.Model, true
	}
	if override.Effort == "" && pick.Effort != "" && (fromPick || pick.Model == "" || pick.Model == run.Model) {
		run.Effort = pick.Effort
	}
	return run
}
