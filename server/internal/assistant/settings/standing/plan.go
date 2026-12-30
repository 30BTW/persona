// Package standing owns long-lived authorization records and serialized operations.
//
//persona:layer application
package standing

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/db"
)

// MovePlan performs the non-transactional plan revision check followed by the move.
func (b *Book) MovePlan(ctx context.Context, store platform.Store, rev int64, plans *records.Plans, row *db.TaskPlanRow, from string, previous *time.Time) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	list, err := readStore(ctx, store)
	if err != nil {
		return false, err
	}
	if list.Revision != rev {
		return false, db.ErrSettingRevisionConflict
	}
	return plans.Move(ctx, store, row, from, previous)
}

// EditPlan performs the non-transactional plan revision check followed by the started-edit commit.
func (b *Book) EditPlan(ctx context.Context, store platform.Store, rev int64, edit records.StartedEdit) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	list, err := readStore(ctx, store)
	if err != nil {
		return false, err
	}
	if list.Revision != rev {
		return false, db.ErrSettingRevisionConflict
	}
	return edit.Commit(ctx)
}
