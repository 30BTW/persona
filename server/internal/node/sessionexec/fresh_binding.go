package sessionexec

import (
	"fmt"

	"github.com/nwverse/persona/server/internal/proto"
)

// FreshBindingError decides whether a fresh start bound the terminal and
// session id a clear or switch expected. A mismatch means another instance may
// already have taken the pane, so the error is marked delivered=unknown and
// the caller must not resend, clear the pane or roll back.
func FreshBindingError(fresh *proto.Session, paneID, id string, sameID bool) error {
	if fresh == nil || fresh.PaneID != paneID || (fresh.SessionID == id) != sameID {
		return Uncertain(fmt.Errorf("the fresh session did not bind to the expected terminal"))
	}
	return nil
}
