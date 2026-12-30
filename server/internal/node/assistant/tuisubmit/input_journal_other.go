//go:build !unix

package tuisubmit

import (
	"context"
	"errors"
	"os"
)

// journalLocks: input journals need file locks this system does not have.
const journalLocks = false

func lockTUIInputs(context.Context, string) (*os.File, error) {
	return nil, errors.New("interactive Claude Code input recovery requires Unix")
}

func tuiPaneProcessGone(InputPane) bool { return false }
