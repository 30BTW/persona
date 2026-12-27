package agentexec

import (
	"context"

	"github.com/nwverse/persona/server/internal/wireids"
)

// CloseRequest is one session.close to the connection that owns the session. A zero field is not sent; a pointer that
// points at zero is sent, because an expected revision of 0 is a version the owner must check. The session is the
// Binding's. Source and Reason are already resolved and cleaned by the caller.
type CloseRequest struct {
	// Force asks the owner to close a session that waits for the user.
	Force bool
	// Idle is a guarded idle-recycle close. The caller has already decided the recycle is allowed; the manager cannot
	// set it by writing idle_retire itself.
	Idle bool
	// ExpectedRev is the revision the caller saw. A non-nil pointer is sent even when it is 0.
	ExpectedRev *int64
	// ExpectedUpdatedAt is the UTC RFC3339 timestamp the caller saw, sent only for an idle recycle.
	ExpectedUpdatedAt string
	// InteractionID and InteractionIDs name the questions the user saw; they go only with a forced close.
	InteractionID  wireids.InteractionID
	InteractionIDs []wireids.InteractionID
	// Source and Reason name the initiator. The caller resolves defaults and cleans them; an empty one is not sent.
	Source, Reason string
}

// CloseAnswer is what the owner said of a close. The only thing the node reads is the optional retirement token the
// owner hands back; an accepted close with ok:false is still an answer without a token.
type CloseAnswer struct {
	RetirementToken string
}

// Closer closes a session through the connection that owns it. The error is the connection's own value, unchanged:
// not wrapped, not classified. The caller decides what a failure means and what still happens.
type Closer interface {
	Close(context.Context, Binding, CloseRequest) (CloseAnswer, error)
}
