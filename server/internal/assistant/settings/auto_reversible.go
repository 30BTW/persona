package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/proto"
)

// AutoReversibleSave is the settings-store write a skipped card performs under the owner's lock.
type AutoReversibleSave[S any] struct {
	update  func(ctx context.Context, assign func(*S) error, check func(S) error) (S, error)
	changed func(ctx context.Context)
	enabled func(context.Context, S) bool
}

// NewAutoReversibleSave is the write update makes under the owner's lock, changed told after it unless a custom save ran.
func NewAutoReversibleSave[S any](update func(ctx context.Context, assign func(*S) error, check func(S) error) (S, error),
	changed func(ctx context.Context), enabled func(context.Context, S) bool) AutoReversibleSave[S] {
	return AutoReversibleSave[S]{update: update, changed: changed, enabled: enabled}
}

// AutoReversible runs one audited, cardless reversible setting change through the write-ahead history writer. It
// resolves the audit defaults, and unless a custom save runs it re-checks the before-image under the write lock so a
// concurrent edit is stale rather than overwritten. It writes history first: if that write fails the setting is not
// changed.
func AutoReversible[S any](ctx context.Context, store any, logf func(string, ...any), save AutoReversibleSave[S],
	card proto.Interaction, key, action, switchKey string, class proto.DecisionClass,
	toolName, operation, restoreTool string, restoreArgs, before, after, checkRaw json.RawMessage,
	applied string, customSave func(context.Context) (string, error), afterSave func(context.Context),
	assign func(*S) error, current func(S) json.RawMessage) (string, error) {
	writer, ok := store.(decisionHistory)
	if !ok {
		return "", fmt.Errorf("%w: this store cannot record a reversible-setting decision and outcome", approvalops.ErrNotApplied)
	}
	if toolName == "" {
		toolName = ToolName
	}
	op := operation
	if op == "" {
		op = toolName + "." + action
	}
	if restoreTool == "" {
		restoreTool = toolName
	}
	if len(bytes.TrimSpace(restoreArgs)) == 0 {
		restoreArgs, _ = json.Marshal(struct {
			Action string          `json:"action"`
			Key    string          `json:"key"`
			Value  json.RawMessage `json:"value"`
		}{Action: "set", Key: key, Value: before})
	}
	result := applied
	err := ApplyReversibleWith(ctx, writer, card, NewReversibleAudit(switchKey, toolName, op, key, before, after, restoreTool, restoreArgs, class), logf, func(ctx context.Context) error {
		if customSave != nil {
			out, err := customSave(ctx)
			if err != nil {
				return err
			}
			result = out
			return nil
		}
		wantBefore := before
		if len(checkRaw) > 0 {
			wantBefore = checkRaw
		}
		_, err := save.update(ctx, func(v *S) error { return assign(v) }, func(v S) error {
			if switchKey == AutoApproveReversibleSettingsKey && !save.enabled(ctx, v) {
				return fmt.Errorf("%w: automatic reversible settings changes were turned off", approvalops.ErrStale)
			}
			if !bytes.Equal(current(v), wantBefore) {
				return fmt.Errorf("%w: %s changed concurrently", approvalops.ErrStale, key)
			}
			return nil
		})
		return err
	})
	if err != nil {
		return "", err
	}
	if customSave == nil {
		save.changed(ctx)
	}
	if afterSave != nil {
		afterSave(ctx)
	}
	return result, nil
}
