package managercli

import (
	"context"
	"fmt"
	"io"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords"
	"github.com/nwverse/persona/server/internal/db"
)

// ownerUtterances is `assistant owner-utterances backfill …` (ownerwords.Command, docs/assistant/owner-utterances.md)
// on the built-in manager's database, found as the other assistant commands find it, and opened read-only for a dry
// run.
func ownerUtterances(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	return ownerwords.Command(ctx, args, stdout, stderr, func(ctx context.Context, dryRun bool) (ownerwords.BackfillStore, func(), error) {
		url, err := assistant.BuiltinDatabaseURL()
		if err != nil {
			return nil, nil, err
		}
		var d *db.DB
		if dryRun {
			d, err = db.AttachReadOnly(ctx, url, db.ManagerSet)
		} else {
			d, err = db.Attach(ctx, url, db.ManagerSet)
		}
		if err != nil {
			return nil, nil, fmt.Errorf("the built-in manager's database %s: %w", db.DatabaseName(url), err)
		}
		return d, d.Close, nil
	})
}
