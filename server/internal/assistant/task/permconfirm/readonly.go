package permconfirm

import (
	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// StartReadonlyMode is the assistant.readonly_mode a task's own start follows. A plain task starts in the mode its card
// named, and so does the first stage of a pipeline that is read-only as a whole. No other read-only stage does (#46122).
func StartReadonlyMode(setting string, stage, approved bool, card *assistantwire.TaskPermissionPreview) string {
	if !stage || card != nil && card.Effective == proto.ModePlan {
		return setting
	}
	return FollowupReadonlyMode(setting, func() bool { return approved })
}

// FollowupReadonlyMode is the one for an Agent that goes on with read-only work: a replacement, a resumed session or a
// later pipeline stage. It is setting, unless the owner approved the work. On instructions alone Claude Code runs in
// full access, and Codex in its default mode, which would take the Agent past what the owner's card named.
func FollowupReadonlyMode(setting string, approved func() bool) string {
	if setting != permissions.ReadonlySandbox && approved() {
		return permissions.ReadonlySandbox
	}
	return setting
}
