package settings

import (
	"context"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
)

const maxLabsSeen = 64

var (
	labsID = lazyre.New(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	// ErrLabsSeenLimit reports an oversized receipt list.
	ErrLabsSeenLimit = i18n.Err("assistant-profile.too_many_labs_seen")
)

// NormalizeLabsSeen validates and deduplicates the IDs from a settings patch.
func NormalizeLabsSeen(ids []string) ([]string, error) {
	if len(ids) > maxLabsSeen {
		return nil, ErrLabsSeenLimit
	}
	clean := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if !labsID.MatchString(id) {
			return nil, i18n.Err("assistant-profile.bad_labs_seen_id")
		}
		if !slices.Contains(clean, id) {
			clean = append(clean, id)
		}
	}
	return clean, nil
}

// MergeLabsSeen returns a sorted union when the patch adds IDs. An unchanged patch returns the original list.
func MergeLabsSeen(seen, ids []string) ([]string, error) {
	var added []string
	for _, id := range ids {
		if !slices.Contains(seen, id) {
			added = append(added, id)
		}
	}
	if len(added) == 0 {
		return seen, nil
	}
	if len(seen)+len(added) > maxLabsSeen {
		return nil, ErrLabsSeenLimit
	}
	merged := append(slices.Clone(seen), added...)
	slices.Sort(merged)
	return merged, nil
}

// PutLabsSeen saves a receipt-only patch and reports a change without running behavior-change hooks.
func PutLabsSeen(ctx context.Context, h labsHost, ids []string) error {
	if len(ids) == 0 {
		return h.EnsureSettingsReadable(ctx)
	}
	var changed bool
	seen, err := h.UpdateLabsSeen(ctx, func(current []string) ([]string, error) {
		next, err := MergeLabsSeen(current, ids)
		changed = len(next) > len(current)
		return next, err
	})
	if err == nil && changed {
		PublishLabsSeen(ctx, h, seen)
	}
	return err
}

// PublishLabsSeen reports the committed receipt set to connected clients.
func PublishLabsSeen(ctx context.Context, h labsHost, ids []string) {
	h.BroadcastLabsSeen(context.WithoutCancel(ctx), assistantwire.LabsSeenEvent{
		Type: assistantwire.LabsSeenEventType, LabsSeen: ids,
	})
}
