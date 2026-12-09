package startfailure

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const reconcileClockSkew = 5 * time.Second

// DedicatedWorkspaceDir resolves the directory a task's isolated workspace
// actually lives in for late-session reconciliation. When a resolved workspace
// record exists, only its allocated path is ever returned (never the source
// checkout cwd), and an unallocated preview returns ("", false).
func DedicatedWorkspaceDir(cwd string, hasResolved bool, resolvedPath string, prepared, newOrScratch, createdOrReused bool) (string, bool) {
	if hasResolved {
		p := strings.TrimSpace(resolvedPath)
		if p == "" || (!prepared && !createdOrReused) {
			return "", false
		}
		return p, true
	}
	if prepared || newOrScratch || createdOrReused {
		if p := strings.TrimSpace(cwd); p != "" {
			return p, true
		}
	}
	return "", false
}

// PreLaunchWorkspaceFailure reports whether a workspace error stage occurred
// before session.start was ever sent to the node, so heuristic directory
// reconciliation must not adopt unrelated sessions.
func PreLaunchWorkspaceFailure(stage string) bool {
	switch strings.TrimSpace(stage) {
	case "admission", "prepare", "plan", "capability", "source", "acquire", "manager", "validation", "cleanup", "cancel", "release":
		return true
	default:
		return false
	}
}

// LaunchCouldHaveStarted reports whether a start lifecycle reached session.start
// dispatch and could plausibly have created an unlinked late session on the node.
func LaunchCouldHaveStarted(startOpID, handoffID string, startAttemptAt time.Time, hasPreStartSnapshot bool, workspaceErrStage string) bool {
	if PreLaunchWorkspaceFailure(workspaceErrStage) {
		return false
	}
	return strings.TrimSpace(startOpID) != "" ||
		strings.TrimSpace(handoffID) != "" ||
		!startAttemptAt.IsZero() ||
		hasPreStartSnapshot
}

// SessionOwnedByAnyTodo reports whether sess or any of its aliases is already
// associated with any to-do (open, closed, cancelled, released, or dismissed).
func SessionOwnedByAnyTodo(knownTodos map[string]bool, sess proto.Session) bool {
	if sess.SessionID != "" && knownTodos[sess.SessionID] {
		return true
	}
	for _, al := range sess.Aliases() {
		if al != "" && knownTodos[al] {
			return true
		}
	}
	return false
}

// SessionBelongsToOtherTodo reports whether sess cannot be adopted for todoID
// because it is already linked to any to-do (including closed ones) or carries
// another to-do's creation_id.
func SessionBelongsToOtherTodo(sess proto.Session, todoID string, knownTodos map[string]bool) bool {
	if SessionOwnedByAnyTodo(knownTodos, sess) {
		return true
	}
	cid := strings.TrimSpace(sess.CreationID())
	return cid != "" && cid != strings.TrimSpace(todoID)
}

// FreshSince reports whether updatedAt is recent enough to belong to an attempt
// starting at or after since. When since is known, a zero updatedAt fails closed.
func FreshSince(updatedAt, since time.Time) bool {
	if since.IsZero() {
		return true
	}
	if updatedAt.IsZero() {
		return false
	}
	return !updatedAt.Before(since.Add(-reconcileClockSkew))
}

// FreshForDedicatedReconcile reports whether c is fresh enough to adopt in a
// dedicated task workspace during manual retry reconciliation. A non-zero
// UpdatedAt must satisfy FreshSince; a zero UpdatedAt is accepted only while
// the session is actively running (working/blocked/starting), never when idle
// or finished.
func FreshForDedicatedReconcile(c proto.Session, since time.Time) bool {
	if !c.UpdatedAt.IsZero() {
		return FreshSince(c.UpdatedAt, since)
	}
	if since.IsZero() {
		return true
	}
	return c.Status == proto.StatusWorking || c.Status == proto.StatusBlocked || c.Starting
}
