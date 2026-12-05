package taskapp

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/task/links"
	"github.com/nwverse/persona/server/internal/assistant/task/links/linksadapt"
	wire "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
)

// BuildGovernedInboxLinkRow constructs a canonical task_links row stamped with core-governed lifecycle fields.
func BuildGovernedInboxLinkRow(
	taskID wire.TaskID,
	inboxItemID wire.ExternalInboxItemID,
	source, title, rawURL string,
	provider wire.ExternalProvider,
	sourceKind links.SourceKind,
	confidence links.Confidence,
	now time.Time,
) (db.TaskLinkRow, error) {
	rec := linksadapt.GovernedRecord(sourceKind, confidence)
	kind, sourceURL := inboxLink(rawURL, provider)
	linkedBy := rec.SourceKind
	if linkedBy == "" {
		linkedBy = db.TaskLinkSourceManual
	}
	meta, err := json.Marshal(struct {
		InboxItemID wire.ExternalInboxItemID `json:"inbox_item_id"`
		Source      string                   `json:"source,omitempty"`
		LinkedBy    string                   `json:"linked_by"`
	}{inboxItemID, source, linkedBy})
	if err != nil {
		return db.TaskLinkRow{}, err
	}
	return db.TaskLinkRow{
		ID:          InboxLinkID(taskID, inboxItemID),
		TaskID:      string(taskID),
		Kind:        kind,
		ExternalRef: db.TaskLinkInboxRefPrefix + string(inboxItemID),
		TaskLinkAttributes: db.TaskLinkAttributes{
			Role:     db.TaskLinkContext(),
			Label:    title,
			URL:      sourceURL,
			MetaJSON: meta,
		},
		State:      rec.State,
		SourceKind: rec.SourceKind,
		Confidence: rec.Confidence,
		RejectedAt: rec.RejectedAt,
		CreatedAt:  now,
		UpdatedAt:  now,
	}, nil
}

// PersistGovernedInboxLink writes an Inbox-to-Task link to task_links under RFC #23350 governance rules.
// When the store has no PostgreSQL TaskLinkStore (e.g. in-memory unit fixtures), it evaluates the core state
// machine without DB I/O and returns applied=true.
func PersistGovernedInboxLink(
	ctx context.Context,
	store platform.Store,
	taskID, inboxItemID, source, title, rawURL string,
	provider wire.ExternalProvider,
	sourceKind links.SourceKind,
	authority links.Authority,
	confidence links.Confidence,
	now time.Time,
) (applied, blockedByTombstone, preservedConfirmed bool, err error) {
	taskID, inboxItemID = strings.TrimSpace(taskID), strings.TrimSpace(inboxItemID)
	if taskID == "" || inboxItemID == "" {
		return false, false, false, nil
	}
	st, ok := TaskLinkStore(store)
	if !ok {
		tr := links.DecideUpsert(opt.None[links.State](), sourceKind, authority, confidence)
		return tr.ShouldWrite(), tr.BlockedByTombstone(), tr.PreservedConfirmed(), nil
	}
	row, err := BuildGovernedInboxLinkRow(
		wire.TaskID(taskID), wire.ExternalInboxItemID(inboxItemID),
		source, title, rawURL, provider, sourceKind, confidence, now.UTC(),
	)
	if err != nil {
		return false, false, false, err
	}
	out, err := st.UpsertGovernedInboxTaskLink(ctx, row, authority.IsExplicit())
	if err != nil {
		return false, false, false, err
	}
	return out.Applied, out.BlockedByTombstone, out.PreservedConfirmed, nil
}

// InboxLinkAllowsAutomation enforces the hard gate on forwarding, supervision wakes, and task-done auto-filing.
// When task_links storage is available, the persisted row is authoritative (failing closed on DB error or unknown state).
// When no task_links row exists yet (legacy items or in-memory fixtures), mirroredState decides via links.State.AllowsAutomation.
func InboxLinkAllowsAutomation(ctx context.Context, store platform.Store, taskID, inboxItemID, mirroredState string) bool {
	taskID, inboxItemID = strings.TrimSpace(taskID), strings.TrimSpace(inboxItemID)
	if taskID == "" || inboxItemID == "" {
		return false
	}
	if st, ok := TaskLinkStore(store); ok {
		row, found, err := st.GetInboxTaskLinkState(ctx, taskID, InboxLinkID(wire.TaskID(taskID), wire.ExternalInboxItemID(inboxItemID)), inboxItemID)
		if err != nil {
			return false
		}
		if found {
			return opt.Fold(linksadapt.StateFromRaw(row.State), links.State.AllowsAutomation, func() bool { return false })
		}
	}
	if strings.TrimSpace(mirroredState) == "" {
		return true
	}
	return opt.Fold(linksadapt.StateFromRaw(mirroredState), links.State.AllowsAutomation, func() bool { return false })
}

// InboxLinkBlockedByTombstone reports whether (taskID, inboxItemID) carries a rejected tombstone in task_links.
// Fails closed (returns true) on storage read error so automatic passes never resurrect a rejected association.
func InboxLinkBlockedByTombstone(ctx context.Context, store platform.Store, taskID, inboxItemID string) bool {
	taskID, inboxItemID = strings.TrimSpace(taskID), strings.TrimSpace(inboxItemID)
	if taskID == "" || inboxItemID == "" {
		return false
	}
	st, ok := TaskLinkStore(store)
	if !ok {
		return false
	}
	row, found, err := st.GetInboxTaskLinkState(ctx, taskID, InboxLinkID(wire.TaskID(taskID), wire.ExternalInboxItemID(inboxItemID)), inboxItemID)
	if err != nil {
		return true
	}
	if !found {
		return false
	}
	return opt.Fold(linksadapt.StateFromRaw(row.State), links.State.BlocksAutomaticWrite, func() bool { return true })
}

// TaskLinkAllowsAutomation reports whether a single fetched task_links row permits automation.
func TaskLinkAllowsAutomation(row db.TaskLinkRow) bool {
	return opt.Fold(linksadapt.StateFromRaw(row.State), links.State.AllowsAutomation, func() bool { return false })
}

// MirroredLinkAllowsAutomation checks an in-memory mirrored state without DB I/O (under lock).
// Empty mirrored state corresponds to legacy pre-governance confirmed links.
func MirroredLinkAllowsAutomation(mirroredState string) bool {
	if strings.TrimSpace(mirroredState) == "" {
		return true
	}
	return opt.Fold(linksadapt.StateFromRaw(mirroredState), links.State.AllowsAutomation, func() bool { return false })
}
