package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestBuildModelLedBundlePreviewDefaultsAndAlreadyMet(t *testing.T) {
	devs := []ModelLedDeviceInfo{
		NewModelLedDeviceInfo("m-online", "Alpha", "alpha.local", NewTrustHome("/home/alice", "/var/home/alice"), true),
		NewModelLedDeviceInfo("m-offline", "Beta", "beta.local", NewTrustHome("/home/bob", ""), false),
		NewModelLedDeviceInfo("m-offline-nohome", "Gamma", "", TrustHome{}, false),
	}
	haveTrust := map[string]bool{
		"m-online|/home/alice/trusted-root|edit": true,
		"m-online|/home/alice/read-only|read":    true, // read does NOT cover edit
	}
	bound := []ModelLedBoundDirectory{
		NewModelLedBoundDirectory("", "m-online:~/projects/persona", "Persona"),
		NewModelLedBoundDirectory("", "m-online:/var/home/alice/projects/persona", "Duplicate via real home"),
		NewModelLedBoundDirectory("", "m-online:/home/alice/trusted-root/subapp", "Covered by ancestor"),
		NewModelLedBoundDirectory("", "m-online:/home/alice/read-only", "Read-only trusted so edit still candidate"),
		NewModelLedBoundDirectory("", "m-online:/home/alice", "Home dir rejected"),
		NewModelLedBoundDirectory("", "m-online:/", "Root rejected"),
		NewModelLedBoundDirectory("", "m-offline:/srv/worker", "Offline abs dir"),
		NewModelLedBoundDirectory("", "m-offline-nohome:~/unexpandable", "Offline without home"),
		NewModelLedBoundDirectory("", "removed-box:/srv/gone", "Unknown removed machine"),
	}
	snap := NewModelLedBundleSnapshot(
		"assistant",
		NewModelLedBundleValues("guided", "main_only", false, "all", false, 0, false),
		haveTrust,
		devs,
		bound,
	)

	preview := BuildModelLedBundlePreview(snap)
	if preview.Manager != "assistant" || preview.CurrentPolicy != "guided" || preview.TargetPolicy != "model_led" || preview.PolicyAlreadyMet {
		t.Fatalf("unexpected header: %+v", preview)
	}
	if len(preview.Settings) != 5 {
		t.Fatalf("expected 5 settings, got %d", len(preview.Settings))
	}

	byKey := map[assistantwire.ModelLedBundleSettingKey]assistantwire.ModelLedBundleSettingItem{}
	for _, s := range preview.Settings {
		byKey[s.Key] = s
	}
	// auto_supervision_mode is already "all" -> already_met & default_checked=false.
	if !byKey[assistantwire.BundleAutoSupervisionMode].AlreadyMet || byKey[assistantwire.BundleAutoSupervisionMode].DefaultCheck {
		t.Fatalf("expected auto_supervision_mode already met: %+v", byKey[assistantwire.BundleAutoSupervisionMode])
	}
	for _, key := range []assistantwire.ModelLedBundleSettingKey{
		assistantwire.BundleAgentCardSupervision,
		assistantwire.BundleTaskLessons,
		assistantwire.BundleAutopullIdleDirections,
		assistantwire.BundleSupervisionBatchMinutes,
	} {
		if byKey[key].AlreadyMet || !byKey[key].DefaultCheck {
			t.Fatalf("expected %s pending and default-checked: %+v", key, byKey[key])
		}
	}

	if preview.AlreadyTrustedCount != 1 {
		t.Fatalf("AlreadyTrustedCount = %d, want 1", preview.AlreadyTrustedCount)
	}
	if preview.SkippedOfflineCount != 2 {
		t.Fatalf("SkippedOfflineCount = %d, want 2 (offline no-home ~/ + unknown machine)", preview.SkippedOfflineCount)
	}
	if len(preview.Directories) != 3 {
		t.Fatalf("expected 3 candidate directories, got %d: %+v", len(preview.Directories), preview.Directories)
	}
	// Online directories sort ahead of offline directory, and online ones default_checked=true while offline default_checked=false.
	if preview.Directories[0].Key != "m-online|/home/alice/projects/persona|edit" || !preview.Directories[0].Online || !preview.Directories[0].DefaultCheck || preview.Directories[0].Project != "Persona" {
		t.Fatalf("unexpected dir[0]: %+v", preview.Directories[0])
	}
	if preview.Directories[1].Key != "m-online|/home/alice/read-only|edit" || !preview.Directories[1].Online || !preview.Directories[1].DefaultCheck {
		t.Fatalf("unexpected dir[1]: %+v", preview.Directories[1])
	}
	if preview.Directories[2].Key != "m-offline|/srv/worker|edit" || preview.Directories[2].Online || preview.Directories[2].DefaultCheck {
		t.Fatalf("unexpected dir[2]: %+v", preview.Directories[2])
	}
}

func TestBuildModelLedBundlePreviewNoDirsAndAllMetAndPinned(t *testing.T) {
	// Single machine resolves unqualified KB dir; all settings already met except pinned supervision_batch_minutes.
	devs := []ModelLedDeviceInfo{
		NewModelLedDeviceInfo("solo", "SoloBox", "", NewTrustHome("/home/solo", ""), true),
	}
	snap := NewModelLedBundleSnapshot(
		"assistant",
		NewModelLedBundleValues("model_led", "supervised", true, "all", true, 30, true),
		nil,
		devs,
		nil,
	)
	preview := BuildModelLedBundlePreview(snap)
	if !preview.PolicyAlreadyMet {
		t.Fatalf("expected PolicyAlreadyMet=true")
	}
	if len(preview.Directories) != 0 {
		t.Fatalf("expected 0 directories, got %+v", preview.Directories)
	}
	var batchItem assistantwire.ModelLedBundleSettingItem
	for _, s := range preview.Settings {
		if s.Key == assistantwire.BundleSupervisionBatchMinutes {
			batchItem = s
		} else if !s.AlreadyMet || s.DefaultCheck {
			t.Fatalf("expected %s already met: %+v", s.Key, s)
		}
	}
	if !batchItem.Pinned || batchItem.AlreadyMet || batchItem.DefaultCheck {
		t.Fatalf("expected pinned supervision_batch_minutes with default_checked=false: %+v", batchItem)
	}

	toolJSON, err := FormatModelLedBundleToolPreview(preview)
	if err != nil {
		t.Fatal(err)
	}
	var parsed modelLedToolPreviewWire
	if err := json.Unmarshal([]byte(toolJSON), &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed.RecommendedChanges) != 0 {
		t.Fatalf("expected 0 recommended changes when everything is met or pinned, got %+v", parsed.RecommendedChanges)
	}
	if !slices.Equal(parsed.PinnedSettings, []string{"assistant.supervision_batch_minutes"}) {
		t.Fatalf("expected pinned setting reported, got %+v", parsed.PinnedSettings)
	}
	if !parsed.ApprovalCardRequired {
		t.Fatalf("expected ApprovalCardRequired=true")
	}
}

func TestBuildModelLedBundlePreviewUnqualifiedDirSingleVsMultiMachine(t *testing.T) {
	dir := NewModelLedBoundDirectory("", "/srv/repo", "Repo")
	solo := NewModelLedBundleSnapshot(
		"assistant",
		NewModelLedBundleValues("guided", "main_only", false, "all", false, 0, false),
		nil,
		[]ModelLedDeviceInfo{NewModelLedDeviceInfo("m1", "Solo", "", NewTrustHome("/home/u", ""), true)},
		[]ModelLedBoundDirectory{dir},
	)
	if got := BuildModelLedBundlePreview(solo).Directories; len(got) != 1 || got[0].Machine != wireids.MachineID("m1") {
		t.Fatalf("single machine should bind unqualified dir, got %+v", got)
	}

	multi := NewModelLedBundleSnapshot(
		"assistant",
		NewModelLedBundleValues("guided", "main_only", false, "all", false, 0, false),
		nil,
		[]ModelLedDeviceInfo{
			NewModelLedDeviceInfo("m1", "One", "", NewTrustHome("/home/u", ""), true),
			NewModelLedDeviceInfo("m2", "Two", "", NewTrustHome("/home/u", ""), true),
		},
		[]ModelLedBoundDirectory{dir},
	)
	if got := BuildModelLedBundlePreview(multi).Directories; len(got) != 0 {
		t.Fatalf("multi machine must not guess unqualified dir, got %+v", got)
	}
}

type fakeModelLedBundleHost struct {
	manager       assistantwire.ManagerID
	values        ModelLedBundleValues
	haveTrust     map[string]bool
	devices       []ModelLedDeviceInfo
	boundDirs     []ModelLedBoundDirectory
	readErr       error
	trustErr      error
	settingsErr   error
	trustCalls    int
	settingsCalls int
	appliedKeys   []assistantwire.ModelLedBundleSettingKey
}

func (f *fakeModelLedBundleHost) ModelLedBundleManager() assistantwire.ManagerID { return f.manager }
func (f *fakeModelLedBundleHost) ReadModelLedBundleSnapshot(context.Context) (ModelLedBundleSnapshot, error) {
	if f.readErr != nil {
		return ModelLedBundleSnapshot{}, f.readErr
	}
	return NewModelLedBundleSnapshot(f.manager, f.values, f.haveTrust, f.devices, f.boundDirs), nil
}
func (f *fakeModelLedBundleHost) ApplyModelLedBundleSettings(_ context.Context, keys []assistantwire.ModelLedBundleSettingKey) (ModelLedBundleValues, error) {
	f.settingsCalls++
	if f.settingsErr != nil {
		return ModelLedBundleValues{}, f.settingsErr
	}
	f.appliedKeys = slices.Clone(keys)
	policy := f.values.orchestrationPolicy
	agentCards := f.values.agentCardSupervision
	var toOwner *bool
	taskLessons := f.values.taskLessons
	tlPtr := &taskLessons
	mode := f.values.autoSupervisionMode
	var supMsg *bool
	autopull := f.values.autopullIdleDirections
	apPtr := &autopull
	mins := f.values.supervisionBatchMinutes
	mPtr := &mins
	ApplyModelLedSettingKeys(keys, &policy, &agentCards, &toOwner, &tlPtr, &mode, &supMsg, &apPtr, &mPtr)
	f.values = NewModelLedBundleValues(policy, agentCards, *tlPtr, mode, *apPtr, *mPtr, f.values.supervisionBatchPinned)
	return f.values, nil
}
func (f *fakeModelLedBundleHost) ApplyModelLedBundleTrust(_ context.Context, initial, working map[string]bool) error {
	f.trustCalls++
	if f.trustErr != nil {
		return f.trustErr
	}
	if !maps.Equal(f.haveTrust, initial) {
		return approval.ErrStale
	}
	f.haveTrust = maps.Clone(working)
	return nil
}

func newFakeBundleHost() *fakeModelLedBundleHost {
	return &fakeModelLedBundleHost{
		manager: "assistant",
		values:  NewModelLedBundleValues("guided", "main_only", false, "outcomes", false, 0, false),
		haveTrust: map[string]bool{
			"m1|/srv/already|edit": true,
		},
		devices: []ModelLedDeviceInfo{
			NewModelLedDeviceInfo("m1", "Alpha", "", NewTrustHome("/home/a", ""), true),
			NewModelLedDeviceInfo("m2", "Beta", "", NewTrustHome("/home/b", ""), false),
		},
		boundDirs: []ModelLedBoundDirectory{
			NewModelLedBoundDirectory("m1", "/srv/already", "Already"),
			NewModelLedBoundDirectory("m1", "/srv/app", "App"),
			NewModelLedBoundDirectory("m2", "/srv/offline-app", "OfflineApp"),
		},
	}
}

func newBundleTestMux(h modelLedBundleHost) *http.ServeMux {
	mux := http.NewServeMux()
	ModelLedBundleRoutes(func(pattern string, fn http.HandlerFunc) { mux.HandleFunc(pattern, fn) }, h)
	return mux
}

func TestModelLedBundleHTTPAuthAndValidation(t *testing.T) {
	h := newFakeBundleHost()
	mux := newBundleTestMux(h)

	// Role guard
	req := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/settings/model-led-bundle?manager=assistant", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("missing full role: status=%d, want 403", rec.Code)
	}

	// Explicit manager required
	req = httptest.NewRequest(http.MethodGet, "/api/v1/assistant/settings/model-led-bundle", nil)
	req.Header.Set(assistantwire.RoleHeader, "full")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing manager: status=%d, want 400", rec.Code)
	}

	// Wrong manager rejected
	req = httptest.NewRequest(http.MethodGet, "/api/v1/assistant/settings/model-led-bundle", nil)
	req.Header.Set(assistantwire.RoleHeader, "full")
	req.Header.Set(assistantwire.ManagerHeader, "other")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("other manager: status=%d, want 403", rec.Code)
	}

	// Unknown JSON member rejected
	req = httptest.NewRequest(http.MethodPost, "/api/v1/assistant/settings/model-led-bundle", bytes.NewBufferString(`{"unknown_field":true}`))
	req.Header.Set(assistantwire.RoleHeader, "full")
	req.Header.Set(assistantwire.ManagerHeader, "assistant")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || h.settingsCalls != 0 || h.trustCalls != 0 {
		t.Fatalf("unknown member: status=%d calls=(%d,%d)", rec.Code, h.settingsCalls, h.trustCalls)
	}

	// Unknown setting key rejected with zero writes
	req = httptest.NewRequest(http.MethodPost, "/api/v1/assistant/settings/model-led-bundle", bytes.NewBufferString(`{"setting_keys":["bogus_key"]}`))
	req.Header.Set(assistantwire.RoleHeader, "full")
	req.Header.Set(assistantwire.ManagerHeader, "assistant")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || h.settingsCalls != 0 || h.trustCalls != 0 {
		t.Fatalf("unknown setting key: status=%d calls=(%d,%d)", rec.Code, h.settingsCalls, h.trustCalls)
	}

	// Broad/root/read directory rejected with zero writes
	for _, badDir := range []string{"m1|/|edit", "m1|/home/a|edit", "m1|/srv/app|read", "ghost|/srv/app|edit"} {
		body, _ := json.Marshal(assistantwire.ModelLedBundleApplyRequest{DirectoryKeys: []string{badDir}})
		req = httptest.NewRequest(http.MethodPost, "/api/v1/assistant/settings/model-led-bundle", bytes.NewReader(body))
		req.Header.Set(assistantwire.RoleHeader, "full")
		req.Header.Set(assistantwire.ManagerHeader, "assistant")
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || h.settingsCalls != 0 || h.trustCalls != 0 {
			t.Fatalf("bad directory %q: status=%d calls=(%d,%d)", badDir, rec.Code, h.settingsCalls, h.trustCalls)
		}
	}
}

func TestModelLedBundleHTTPApplyModesAndRollback(t *testing.T) {
	t.Run("mode only", func(t *testing.T) {
		h := newFakeBundleHost()
		mux := newBundleTestMux(h)

		req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/settings/model-led-bundle", bytes.NewBufferString(`{"setting_keys":[],"directory_keys":[]}`))
		req.Header.Set(assistantwire.RoleHeader, "full")
		req.Header.Set(assistantwire.ManagerHeader, "assistant")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var out assistantwire.ModelLedBundleApplyResult
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.OrchestrationPolicy != "model_led" || out.AgentCardSupervision != "main_only" || out.TaskLessons || out.AutoSupervisionMode != "outcomes" || out.AutopullIdleDirections || out.SupervisionBatchMinutes != 0 {
			t.Fatalf("mode-only mutated companion settings: %+v", out)
		}
		if h.trustCalls != 0 || len(out.AddedTrustKeys) != 0 {
			t.Fatalf("mode-only touched trust: calls=%d added=%+v", h.trustCalls, out.AddedTrustKeys)
		}
	})

	t.Run("partial selection plus already trusted skipped", func(t *testing.T) {
		h := newFakeBundleHost()
		mux := newBundleTestMux(h)

		body, _ := json.Marshal(assistantwire.ModelLedBundleApplyRequest{
			SettingKeys: []assistantwire.ModelLedBundleSettingKey{
				assistantwire.BundleAgentCardSupervision,
				assistantwire.BundleSupervisionBatchMinutes,
			},
			DirectoryKeys: []string{
				"m1|/srv/already|edit",
				"m1|/srv/app|edit",
				"m2|/srv/offline-app|edit",
			},
		})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/settings/model-led-bundle", bytes.NewReader(body))
		req.Header.Set(assistantwire.RoleHeader, "full")
		req.Header.Set(assistantwire.ManagerHeader, "assistant")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var out assistantwire.ModelLedBundleApplyResult
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.OrchestrationPolicy != "model_led" || out.AgentCardSupervision != "supervised" || out.SupervisionBatchMinutes != 15 {
			t.Fatalf("selected settings not applied: %+v", out)
		}
		if out.TaskLessons || out.AutoSupervisionMode != "outcomes" || out.AutopullIdleDirections {
			t.Fatalf("unselected settings mutated: %+v", out)
		}
		if !slices.Equal(out.SkippedTrustKeys, []string{"m1|/srv/already|edit"}) {
			t.Fatalf("expected already trusted skipped, got %+v", out.SkippedTrustKeys)
		}
		if !slices.Equal(out.AddedTrustKeys, []string{"m1|/srv/app|edit", "m2|/srv/offline-app|edit"}) {
			t.Fatalf("unexpected AddedTrustKeys: %+v", out.AddedTrustKeys)
		}
	})

	t.Run("settings write failure rolls back tasks.trust", func(t *testing.T) {
		h := newFakeBundleHost()
		h.settingsErr = errors.New("db write failed")
		mux := newBundleTestMux(h)

		body, _ := json.Marshal(assistantwire.ModelLedBundleApplyRequest{
			SettingKeys:   []assistantwire.ModelLedBundleSettingKey{assistantwire.BundleTaskLessons},
			DirectoryKeys: []string{"m1|/srv/app|edit"},
		})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/settings/model-led-bundle", bytes.NewReader(body))
		req.Header.Set(assistantwire.RoleHeader, "full")
		req.Header.Set(assistantwire.ManagerHeader, "assistant")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status=%d, want 503", rec.Code)
		}
		if h.trustCalls != 2 {
			t.Fatalf("expected trust write + rollback (2 calls), got %d", h.trustCalls)
		}
		if h.haveTrust["m1|/srv/app|edit"] || !h.haveTrust["m1|/srv/already|edit"] {
			t.Fatalf("tasks.trust was not rolled back: %+v", h.haveTrust)
		}
	})

	t.Run("stale trust returns 409", func(t *testing.T) {
		h := newFakeBundleHost()
		h.trustErr = approval.ErrStale
		mux := newBundleTestMux(h)

		body, _ := json.Marshal(assistantwire.ModelLedBundleApplyRequest{
			DirectoryKeys: []string{"m1|/srv/app|edit"},
		})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/settings/model-led-bundle", bytes.NewReader(body))
		req.Header.Set(assistantwire.RoleHeader, "full")
		req.Header.Set(assistantwire.ManagerHeader, "assistant")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusConflict || h.settingsCalls != 0 {
			t.Fatalf("stale trust: status=%d settingsCalls=%d", rec.Code, h.settingsCalls)
		}
	})
}
