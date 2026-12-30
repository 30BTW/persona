// Live resume-mode tracking and the agy companion-mode mirror. These are the
// execution-domain halves of the node's followClaudeResumeMode and
// noteAgyConversationMode. The Node keeps the session-state store and supplies
// the conditional mode write through FollowStoredMode.
// Faithful move; the launch-map scan, arbitration and background report are
// unchanged.

package herdr

import (
	"context"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
)

// FollowDeps extends ResumeDeps with the persisted-mode and state seams the
// mode-follow path needs.
type FollowDeps interface {
	ResumeDeps

	IsDispatchReadonly(id string) bool
	// StateView reads one persisted session state.
	StateView(id string) (BackfillState, bool)
}

// StoredModeRows is the store seam FollowClaudeResumeMode writes through.
type StoredModeRows interface {
	FollowStoredMode(id, storedMode string)
}

// FollowClaudeResumeMode keeps the resume command of a Claude Persona started
// in an explicit mode on the mode it runs in now. pick distinguishes the
// owner's pick (always honored) from a hook-reported mode (only when the
// launch already carried a mode).
func FollowClaudeResumeMode(d FollowDeps, rows StoredModeRows, id, mode string, pick bool) {
	if mode == "" || !ValidID(id) || d.ValidModes(mode, "") != nil {
		return
	}
	readonly := d.IsDispatchReadonly(id)
	mode = record.ClaudeStartMode(mode, readonly)
	storedMode := record.StoredClaudeMode(mode, readonly)
	d.LockNode()
	pane := ""
	var spec Launch
	for p, cur := range d.Launches() {
		if cur.ID == id && (cur.Agent == "" || cur.Agent == "claude") {
			pane, spec = p, cur
			break
		}
	}
	if pane == "" || spec.Mode == mode || (spec.Mode == "" && !pick) {
		d.UnlockNode()
		return
	}
	spec.Mode = mode
	d.Launches()[pane] = spec
	d.UnlockNode()
	rows.FollowStoredMode(id, storedMode)
	h, ok := d.HerdrPaneReporter(pane)
	if !ok {
		return
	}
	d.WaitAdd(1)
	go func() {
		defer d.WaitDone()
		ReportResume(d, context.Background(), h, pane, spec)
	}()
}

// AgyCompanion is the companion row (agy-<conversation>) a Persona-started agy pane in mode still needs, so continuing
// through the companion keeps that mode: its id and what the pane was started with. ok is false when there is none to make.
func AgyCompanion(d FollowDeps, paneSessionID, conversation, mode string) (convID string, st BackfillState, ok bool) {
	if conversation == "" || mode == "" {
		return "", BackfillState{}, false
	}
	st, ok = d.StateView(paneSessionID)
	if !ok || st.Launcher == "" || st.AppMode == "" {
		return "", BackfillState{}, false
	}
	convID = AgyAgent + "-" + conversation
	_, exists := d.StateView(convID)
	return convID, st, !exists
}
