package setuproutes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

var modelPresetFields = [...]struct {
	key    assistantwire.OnboardPresetKey
	field  string
	values []any
}{
	{assistantwire.OnboardPresetKeyReadOnlyMode, "readonly_mode", []any{nil, "sandbox", "prompt"}},
	{assistantwire.OnboardPresetKeyWorkspacePreference, "task_workspace_preference", []any{nil, "prefer-existing", "prefer-new"}},
	{assistantwire.OnboardPresetKeySupervisionMode, "auto_supervision_mode", []any{nil, "all", "outcomes", "off"}},
	{assistantwire.OnboardPresetKeyAutopullIdle, "autopull_idle_directions", []any{nil, false, true}},
}

// The model keeps values independently of the wire and the store's field mapping.
// Index zero is absence; even false occupies a different slot.
type presetProfileModel struct {
	values [len(modelPresetFields)]int
	marker int
}

func (p presetProfileModel) stored() map[string]any {
	stored := map[string]any{"unrelated": p.marker}
	for i, f := range modelPresetFields {
		if v := f.values[p.values[i]]; v != nil {
			stored[f.field] = v
		}
	}
	return stored
}

func (p presetProfileModel) wire(i int) assistantwire.OnboardPresetValue {
	switch v := modelPresetFields[i].values[p.values[i]].(type) {
	case string:
		return assistantwire.OnboardPresetText(v)
	case bool:
		return assistantwire.OnboardPresetBoolean(v)
	default:
		return assistantwire.OnboardPresetUnset()
	}
}

func (p presetProfileModel) movedRevisions(n int) []presetProfileModel {
	moves := make([]presetProfileModel, n)
	for i := range moves {
		moves[i] = p
		moves[i].marker += i + 1
	}
	return moves
}

func modelPresetRequest(fields []int, before, after presetProfileModel, omitNoOps bool) assistantwire.OnboardPresetConditionalRequest {
	changes := make([]assistantwire.OnboardPresetChange, 0, len(fields))
	for _, i := range fields {
		if !omitNoOps || before.values[i] != after.values[i] {
			changes = append(changes, assistantwire.OnboardPresetChange{Key: modelPresetFields[i].key, Before: before.wire(i), After: after.wire(i)})
		}
	}
	return assistantwire.OnboardPresetConditionalRequest{Changes: changes}
}

const modelPresetRetryLimit = 8

type presetModelT interface{ Fatalf(string, ...any) }

type presetModelHarness struct {
	t         *testing.T
	base      *platformtest.FakeBase
	store     *platformtest.MemStore
	refreshed *atomic.Int32
	cas       *presetCASStore
}

func newPresetModelHarness(t *testing.T, model presetProfileModel) presetModelHarness {
	t.Helper()
	base, store, refreshed := conditionalPresetFixture(t)
	putPresetSetting(t, store, assistantwire.OnboardPresetsFeatureKey, true)
	putPresetSetting(t, store, settings.ProfileKey, model.stored())
	cas := &presetCASStore{presetRevisionStore: presetRevisionStore{store}}
	base.SetStore(cas)
	return presetModelHarness{t, base, store, refreshed, cas}
}

type presetModelOutcome struct {
	profile                  presetProfileModel
	status, attempts, writes int
}

func (h presetModelHarness) post(t presetModelT, body []byte, rivals []presetProfileModel, want presetModelOutcome) *httptest.ResponseRecorder {
	h.cas.checks.Store(0)
	h.cas.before = func(ctx context.Context, attempt int32) error {
		if attempt > modelPresetRetryLimit {
			return errors.New("exceeded the model retry limit")
		}
		if int(attempt) <= len(rivals) {
			return h.store.PutSetting(ctx, settings.ProfileKey, rivals[attempt-1].stored())
		}
		return nil
	}
	puts, refreshed := h.store.Puts(), h.refreshed.Load()
	reply := callConditionalPreset(h.t, h.base, http.MethodPost, string(body))
	gotProfile := h.store.RawPrefix(settings.ProfileKey)[settings.ProfileKey]
	wantProfile := modelPresetJSON(t, want.profile.stored())
	if reply.Code != want.status || int(h.cas.checks.Load()) != want.attempts ||
		h.store.Puts()-puts != len(rivals)+want.writes || h.refreshed.Load()-refreshed != int32(want.writes) ||
		!bytes.Equal(gotProfile, wantProfile) {
		t.Fatalf("request=%s response=%d %s profile=%s (want %s) attempts=%d puts=%d refreshes=%d; want status=%d attempts=%d own writes=%d competing writes=%d",
			body, reply.Code, reply.Body, gotProfile, wantProfile, h.cas.checks.Load(), h.store.Puts()-puts, h.refreshed.Load()-refreshed,
			want.status, want.attempts, want.writes, len(rivals))
	}
	return reply
}

func modelPresetJSON(t presetModelT, value any) []byte {
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode model: %v", err)
	}
	return raw
}

func modelPresetUndo(t presetModelT, response *httptest.ResponseRecorder, want assistantwire.OnboardPresetConditionalRequest) json.RawMessage {
	var reply presetResponse
	if err := json.Unmarshal(response.Body.Bytes(), &reply); err != nil {
		t.Fatalf("decode apply: %v", err)
	}
	if reply.Applied != (len(want.Changes) > 0) || !bytes.Equal(reply.Undo, modelPresetJSON(t, want)) {
		t.Fatalf("apply=%s; want undo=%s", response.Body, modelPresetJSON(t, want))
	}
	return reply.Undo
}

func modelPresetConflict(t presetModelT, response *httptest.ResponseRecorder, want assistantwire.OnboardPresetConflict) {
	var reply presetConflict
	if err := json.Unmarshal(response.Body.Bytes(), &reply); err != nil ||
		reply.Code != "settings_conflict" || reply.Error != "Settings changed" || !slices.Equal(reply.Conflicts, []assistantwire.OnboardPresetConflict{want}) {
		t.Fatalf("response=%s; want one conflict %+v (decode error: %v)", response.Body, want, err)
	}
}

func TestConditionalPresetMatchesProfileModel(t *testing.T) {
	rapid.Check(t, func(r *rapid.T) {
		var before, after presetProfileModel
		fields := rapid.SliceOfNDistinct(rapid.IntRange(0, len(modelPresetFields)-1), 1, len(modelPresetFields), func(i int) int { return i }).Draw(r, "fields")
		changed := rapid.SampledFrom(fields).Draw(r, "forced change")
		for i, f := range modelPresetFields {
			before.values[i] = rapid.IntRange(0, len(f.values)-1).Draw(r, f.field+" before")
			after.values[i] = before.values[i]
			if slices.Contains(fields, i) {
				minOffset := 0
				if i == changed {
					minOffset = 1
				}
				after.values[i] = (before.values[i] + rapid.IntRange(minOffset, len(f.values)-1).Draw(r, f.field+" offset")) % len(f.values)
			}
		}
		h := newPresetModelHarness(t, before)
		apply := modelPresetJSON(r, modelPresetRequest(fields, before, after, false))
		inverse := modelPresetRequest(fields, after, before, true)

		noise := before.movedRevisions(rapid.IntRange(1, modelPresetRetryLimit-1).Draw(r, "unrelated revisions"))
		after.marker = noise[len(noise)-1].marker
		before.marker = after.marker
		first := h.post(r, apply, noise, presetModelOutcome{after, http.StatusOK, len(noise) + 1, 1})
		undo := modelPresetUndo(r, first, inverse)

		noopFields := fields[:rapid.IntRange(0, len(fields)).Draw(r, "no-op width")]
		nothing := modelPresetRequest(noopFields, after, after, false)
		modelPresetUndo(r, h.post(r, modelPresetJSON(r, nothing), nil, presetModelOutcome{after, http.StatusOK, 1, 0}),
			modelPresetRequest(nil, after, after, true))
		restored := h.post(r, undo, nil, presetModelOutcome{before, http.StatusOK, 1, 1})
		modelPresetUndo(r, restored, modelPresetRequest(fields, before, after, true))

		drifted := before
		target := rapid.SampledFrom(fields).Draw(r, "drifted target")
		drifted.values[target] = (before.values[target] + 1) % len(modelPresetFields[target].values)
		conflict := h.post(r, apply, []presetProfileModel{drifted}, presetModelOutcome{drifted, http.StatusConflict, 2, 0})
		modelPresetConflict(r, conflict, assistantwire.OnboardPresetConflict{Key: modelPresetFields[target].key, Expected: before.wire(target), Actual: drifted.wire(target)})

		putPresetSetting(t, h.store, settings.ProfileKey, before.stored())
		second := h.post(r, apply, nil, presetModelOutcome{after, http.StatusOK, 1, 1})
		undo = modelPresetUndo(r, second, inverse)
		drifted = after
		drifted.values[changed] = (after.values[changed] + 1) % len(modelPresetFields[changed].values)
		putPresetSetting(t, h.store, settings.ProfileKey, drifted.stored())
		conflict = h.post(r, undo, nil, presetModelOutcome{drifted, http.StatusConflict, 1, 0})
		modelPresetConflict(r, conflict, assistantwire.OnboardPresetConflict{Key: modelPresetFields[changed].key, Expected: after.wire(changed), Actual: drifted.wire(changed)})

		putPresetSetting(t, h.store, settings.ProfileKey, before.stored())
		churn := before.movedRevisions(modelPresetRetryLimit)
		h.post(r, apply, churn, presetModelOutcome{churn[len(churn)-1], http.StatusServiceUnavailable, modelPresetRetryLimit, 0})
	})
}

func TestConditionalPresetRetryBoundaryPreservesUnsetAndFalse(t *testing.T) {
	// Seven moved revisions still allow the last check to commit false over
	// unset. Eight must make no preset write even though every field matches.
	before := presetProfileModel{}
	after := before
	after.values[3] = 1
	apply := modelPresetJSON(t, modelPresetRequest([]int{3}, before, after, false))
	for _, n := range []int{modelPresetRetryLimit - 1, modelPresetRetryLimit} {
		h := newPresetModelHarness(t, before)
		rivals := before.movedRevisions(n)
		want := presetModelOutcome{profile: rivals[n-1], attempts: modelPresetRetryLimit, status: http.StatusServiceUnavailable}
		if n < modelPresetRetryLimit {
			want.profile.values = after.values
			want.status, want.writes = http.StatusOK, 1
		}
		reply := h.post(t, apply, rivals, want)
		if want.writes != 0 {
			undo := modelPresetUndo(t, reply, modelPresetRequest([]int{3}, after, before, true))
			h.post(t, undo, nil, presetModelOutcome{rivals[n-1], http.StatusOK, 1, 1})
		}
	}
}
