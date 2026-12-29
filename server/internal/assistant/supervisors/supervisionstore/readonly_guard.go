package supervisionstore

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// LaunchRecords are the stored custody rows, each with the launch its Agent was started with.
type LaunchRecords interface {
	Custody(ctx context.Context, machine, session string) (*db.CustodyRow, error)
	PutCustody(ctx context.Context, r db.CustodyRow) error
}

// KeepReadonlyGuard keeps the launch record of a resumed session true. A session that ran on instructions alone and is
// resumed enforced stays enforced, and a later follow-up reads the record to decide whether readonly_mode may loosen the
// next Agent. The rest of the record stays: a resume knows neither the session's role nor its checkout.
func KeepReadonlyGuard(ctx context.Context, st LaunchRecords, machine, session string, resumed assistantwire.ResolvedLaunchWire, logf func(string, ...any)) {
	if st == nil || !resumed.EnforcesReadonly() {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	row, err := st.Custody(ctx, machine, session)
	var launch assistantwire.ResolvedLaunchWire
	if err == nil && (row == nil || json.Unmarshal(row.ResolvedLaunch, &launch) != nil || !launch.PromptOnlyReadonly()) {
		return
	}
	if err == nil {
		guarded := *row
		if guarded.ResolvedLaunch, err = json.Marshal(launch.WithReadonlyMode(resumed.ReadonlyMode)); err == nil {
			err = st.PutCustody(ctx, guarded)
		}
	}
	if err != nil {
		logf("custody: record that %s/%s is enforced read-only: %v", machine, session, err)
	}
}
