package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/i18n"
)

// BoolChangeCard returns the standard localized before→after card formatter for assistant-settings_tool.<cardKey>.
func BoolChangeCard(cardKey string) func(i18n.Lang, string, string) string {
	return func(l i18n.Lang, before, after string) string {
		return i18n.T(l, "assistant-settings_tool."+cardKey, i18n.Args{"before": before, "after": after})
	}
}

// PrepareBoolSetting validates and prepares the standard boolean settings
// used by the assistant profile. The root owns the profile type, persistence
// and settings-change notification.
func PrepareBoolSetting[S any](
	ctx context.Context,
	raw json.RawMessage,
	current func(context.Context) bool,
	unchanged string,
	card func(l i18n.Lang, before, after string) string,
	read func(S) any,
	write func(*S, bool),
	applied string,
	hasStore func() bool,
	save func(context.Context, func(*S) error) error,
	changed func(context.Context),
) (PreparedChange[S], error) {
	var on bool
	if err := json.Unmarshal(raw, &on); err != nil {
		return PreparedChange[S]{}, errors.New("value must be true or false")
	}
	before := current(ctx)
	if on == before {
		return PreparedChange[S]{summary: unchanged}, nil
	}
	if !hasStore() {
		return PreparedChange[S]{}, errors.New("no database on this hub")
	}
	word := map[bool]string{true: "assistant-settings_tool.on", false: "assistant-settings_tool.off"}
	message := fmt.Sprintf(applied, on)
	assign := func(v *S) error { write(v, on); return nil }
	return PreparedChange[S]{
		cardText: func(l i18n.Lang) string {
			return card(l, i18n.T(l, word[before]), i18n.T(l, word[on]))
		},
		apply: func(ctx context.Context) (string, error) {
			if err := save(ctx, assign); err != nil {
				return "", err
			}
			changed(ctx)
			return message, nil
		},
		reversible: &PreparedReversible[S]{
			before:  before,
			after:   on,
			current: read,
			assign:  assign,
			applied: message,
		},
	}, nil
}

// AdoptedFoldInput carries the layout-side fold preparation result into PrepareBackgroundFoldSetting.
type AdoptedFoldInput struct {
	adopted   bool
	unchanged bool
	before    bool
	after     bool
}

// NewAdoptedFoldInput builds an AdoptedFoldInput for PrepareBackgroundFoldSetting.
func NewAdoptedFoldInput(adopted, unchanged, before, after bool) AdoptedFoldInput {
	return AdoptedFoldInput{adopted: adopted, unchanged: unchanged, before: before, after: after}
}

// PrepareBackgroundFoldSetting prepares persona_settings writes to assistant.main_background_folded.
// Every commit path (single write, confirmation card, automatic reversible write, batch, restore, and undo)
// runs through applyFold inside updateProfile so unadopted writes and mid-flight takeovers follow the single
// unified fold rule without a separate direct-write path.
func PrepareBackgroundFoldSetting[S, Stored any](
	ctx context.Context,
	raw json.RawMessage,
	auto bool,
	checkAutoSwitch bool,
	current func(context.Context) bool,
	beforeRaw json.RawMessage,
	readRaw func(S) json.RawMessage,
	autoEnabled func(context.Context, S) bool,
	hasStore func() bool,
	prepareAdopted func(context.Context, func(string) json.RawMessage) (AdoptedFoldInput, error),
	updateProfile func(context.Context, func(*S, ProfileEdit) error, func(S) error) error,
	applyFold func(context.Context, *S, ProfileEdit, *bool) (func(context.Context), error),
	changed func(context.Context),
) (PreparedChange[S], func(context.Context, *S, ProfileEdit) (func(context.Context), error), error) {
	batch := BatchFrom[S, Stored](ctx)
	snap := func(key string) json.RawMessage {
		if ptr, ok := batch.Snapshot(key).(*json.RawMessage); ok && ptr != nil {
			return *ptr
		}
		return nil
	}
	tool, err := prepareAdopted(ctx, snap)
	if err != nil {
		return PreparedChange[S]{}, nil, err
	}
	var next *bool
	if err := json.Unmarshal(raw, &next); err != nil {
		return PreparedChange[S]{}, nil, errors.New("value must be true or false")
	}
	if next == nil && !auto {
		next = new(bool)
	}
	after := true
	if next != nil {
		after = *next
	}
	before := current(ctx)
	unchanged := after == before
	if auto {
		unchanged = bytes.Equal(beforeRaw, SettingJSON(next))
	}
	target := next
	auditBefore, auditAfter := beforeRaw, SettingJSON(next)
	if tool.adopted {
		before, after, unchanged = tool.before, tool.after, tool.unchanged
		val := tool.after
		target = &val
		auditBefore, auditAfter = SettingJSON(before), SettingJSON(after)
	}
	if unchanged {
		return PreparedChange[S]{summary: "assistant.main_background_folded is unchanged"}, nil, nil
	}
	if !hasStore() {
		return PreparedChange[S]{}, nil, errors.New("no database on this hub")
	}
	word := map[bool]string{true: "assistant-settings_tool.on", false: "assistant-settings_tool.off"}
	message := fmt.Sprintf("assistant.main_background_folded is %v; the apps redraw the main conversation with it.", after)
	commit := func(ctx context.Context, check func(S) error) error {
		var publish func(context.Context)
		if err := updateProfile(ctx, func(v *S, w ProfileEdit) error {
			var err error
			publish, err = applyFold(ctx, v, w, target)
			return err
		}, check); err != nil {
			return err
		}
		if publish != nil {
			publish(ctx)
		}
		changed(ctx)
		return nil
	}
	autoSave := func(ctx context.Context) (string, error) {
		if err := commit(ctx, func(v S) error {
			if checkAutoSwitch && !autoEnabled(ctx, v) {
				return fmt.Errorf("%w: automatic reversible settings changes were turned off", approval.ErrStale)
			}
			if !bytes.Equal(readRaw(v), beforeRaw) {
				return fmt.Errorf("%w: assistant.main_background_folded changed concurrently", approval.ErrStale)
			}
			return nil
		}); err != nil {
			return "", err
		}
		return message, nil
	}
	batchEdit := func(ctx context.Context, v *S, w ProfileEdit) (func(context.Context), error) {
		return applyFold(ctx, v, w, target)
	}
	return PreparedChange[S]{
		cardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_main_background_folded", i18n.Args{"before": i18n.T(l, word[before]), "after": i18n.T(l, word[after])})
		},
		apply: func(ctx context.Context) (string, error) {
			if err := commit(ctx, nil); err != nil {
				return "", err
			}
			return message, nil
		},
		reversible: &PreparedReversible[S]{
			rawBefore:  auditBefore,
			rawAfter:   auditAfter,
			rawCurrent: readRaw,
			applied:    message,
			customSave: autoSave,
		},
	}, batchEdit, nil
}
