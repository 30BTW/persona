//go:build !persona_without_health && !persona_core_only

package all

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modules/health"
)

// The Health module's offline exercise library (#31095) as each app gets it. The module draws its sections, and its own
// tests read what it draws; the core fits the page to the app's UI version (FitPage: extension.Fit, as the assistant's
// healthHost does). Every version fits without an error. Below UI 14 the muscle map falls back to text; below 15 the
// frames stay out and the steps wait behind a button; at 15 the two frames are local images and a control shows the steps.
func TestHealthOfflineLibraryFitsOlderApps(t *testing.T) {
	url := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	ctx := i18n.With(t.Context(), i18n.En)
	d, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	if err := d.PutSetting(ctx, "health.items", map[string]any{"items": []string{"strength"}, "revision": 1}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "catalog")
	writeOfflineLibrary(t, dir, "Barbell_Bench_Press_-_Medium_Grip", "barbell_bench_press")
	s := health.New(offlineLibraryHost{t: t, d: d, dir: dir}, func(string) (int64, bool) { return 0, false })
	id := randomUUID()
	if _, _, err := d.HealthStrengthExerciseSave(ctx, assistantwire.StrengthExercise{ID: id, Name: "Bench " + id[24:], Setting: "Seat 4"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.HealthStrengthExerciseLink(ctx, id, "", "barbell_bench_press"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.HealthStrengthSetAdd(ctx, []assistantwire.StrengthSet{{ID: randomUUID(), ExerciseID: id, At: time.Now().Add(-time.Minute), Weight: 40, Reps: 8}}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	s.Routes(func(pattern string, fn http.HandlerFunc) { mux.HandleFunc(pattern, fn) })
	readPage := func(version int, state, action string) string {
		body, err := json.Marshal(wire.UIRequest{State: state, Action: action,
			Context: &wire.UIContext{Locale: "en", UIVersion: version}})
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/health/intake/ui?space=health", bytes.NewReader(body))
		r.Header.Set(assistantwire.RoleHeader, "full")
		r.Header.Set(assistantwire.HealthCatalogHeader, "1")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("v%d %q did not fit: %d %s", version, action, w.Code, w.Body)
		}
		return w.Body.String()
	}
	page := func(version int, action string) string {
		return readPage(version, `{"page":"strength.exercise","exercise":"`+id+`"}`, action)
	}
	for _, version := range []int{5, 13, 14, 15} {
		got := page(version, "")
		frames := strings.Count(got, assistantwire.HealthCatalogMediaPrefix)
		if !strings.Contains(got, "Seat 4") || !strings.Contains(got, "40 kg × 8") || strings.Contains(got, `"type":"diagram"`) != (version >= 14) {
			t.Fatalf("v%d lost the personal settings, the set history or the muscle map's fallback: %s", version, got)
		}
		if version < 15 {
			if frames != 0 || strings.Contains(got, "1. Grip the bar") || !strings.Contains(page(version, "offline_steps_show"), "1. Grip the bar") {
				t.Fatalf("v%d has %d frames, or its steps are not behind their button: %s", version, frames, got)
			}
			continue
		}
		if frames != 2 || !strings.Contains(got, "1. Grip the bar") || !strings.Contains(got, `"offline_steps":false`) {
			t.Fatalf("v15 has %d frames, want the two local images and the steps behind their control: %s", frames, got)
		}
	}
	t.Run("strength home navigation", func(t *testing.T) {
		const home = `{"page":"strength.home"}`
		const dashboard = `{"page":"strength.home","home_layout":"dashboard"}`
		legacy := readPage(1, home, "")
		if got := readPage(1, dashboard, ""); got != legacy {
			t.Fatalf("old app opted into the dashboard: %s", got)
		}
		oldOverview := readPage(1, home, "overview")
		if !strings.Contains(oldOverview, `"id":"exercise:`+id+`"`) || strings.Contains(oldOverview, `"push"`) {
			t.Fatalf("old app lost the server action for exercise details: %s", oldOverview)
		}
		for _, state := range []string{home, `{"page":"strength.overview"}`} {
			if got := readPage(1, state, "exercise:"+id); !strings.Contains(got, "40 kg × 8") {
				t.Fatalf("old app could not open exercise history: %s", got)
			}
		}
		for _, version := range []int{7, 13, 14, extension.UIVersion} {
			got := readPage(version, dashboard, "")
			if !strings.Contains(got, `"key":"recent_session"`) || !strings.Contains(got, `"type":"stat_grid"`) ||
				!strings.Contains(got, `"id":"exercise:`+id+`","push"`) || strings.Contains(got, `"type":"diagram"`) {
				t.Fatalf("v%d lost the dashboard contract: %s", version, got)
			}
		}
	})
}

// writeOfflineLibrary lays out an installed library the way the module keeps one: active.json naming the version, and
// in the version's directory the index, the frames' digests, the matches and the two frames of one exercise (id),
// matched to the built-in key.
func writeOfflineLibrary(t *testing.T, dir, id, key string) {
	t.Helper()
	version := strings.Repeat("0", 40)
	var frame bytes.Buffer
	if err := jpeg.Encode(&frame, image.NewGray(image.Rect(0, 0, 4, 3)), nil); err != nil {
		t.Fatal(err)
	}
	refs := []string{id + "/0.jpg", id + "/1.jpg"}
	digests := map[string][sha256.Size]byte{}
	files := map[string][]byte{}
	for _, ref := range refs {
		digests[ref] = sha256.Sum256(frame.Bytes())
		files[filepath.Join(version, "images", filepath.FromSlash(ref))] = frame.Bytes()
	}
	for name, v := range map[string]any{
		"active.json": version,
		filepath.Join(version, "exercises.json"): []map[string]any{{"id": id, "equipment": "barbell", "primaryMuscles": []string{"chest"},
			"secondaryMuscles": []string{"triceps"}, "instructions": []string{"Grip the bar."}, "images": refs}},
		filepath.Join(version, "images.json"):  digests,
		filepath.Join(version, "matches.json"): map[string]string{key: id},
	} {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		files[name] = raw
	}
	for name, data := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func randomUUID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return "00000000-0000-4000-8000-" + hex.EncodeToString(b)
}

// offlineLibraryHost is the core's side of the Health module for these page requests: the manager's database as its
// stores, the library directory, and the core's own page fitting.
type offlineLibraryHost struct {
	t   *testing.T
	d   *db.DB
	dir string
}

func (h offlineLibraryHost) Logf(format string, args ...any) { h.t.Logf(format, args...) }
func (h offlineLibraryHost) Settings() healthhost.Settings {
	st, _ := any(h.d).(healthhost.Settings)
	return st
}
func (h offlineLibraryHost) IntakeStore() healthhost.IntakeStore {
	st, _ := any(h.d).(healthhost.IntakeStore)
	return st
}
func (h offlineLibraryHost) StrengthStore() healthhost.StrengthStore {
	st, _ := any(h.d).(healthhost.StrengthStore)
	return st
}
func (h offlineLibraryHost) StrengthAtlasEnabled(context.Context) bool               { return true }
func (h offlineLibraryHost) CatalogDirectory() string                                { return h.dir }
func (h offlineLibraryHost) RunCtx() context.Context                                 { return h.t.Context() }
func (h offlineLibraryHost) CardShown(context.Context, assistantwire.StrengthCard)   {}
func (h offlineLibraryHost) CardChanged(context.Context, assistantwire.StrengthCard) {}
func (h offlineLibraryHost) PageLink(context.Context, string, string) string         { return "" }
func (h offlineLibraryHost) ImportStore() healthhost.ImportStore                     { return nil }
func (h offlineLibraryHost) ArchiveStore() healthhost.ArchiveStore                   { return nil }
func (h offlineLibraryHost) WaterExtensions() healthhost.WaterExtensions             { return nil }
func (h offlineLibraryHost) Event(context.Context, map[string]any)                   {}
func (h offlineLibraryHost) Lang(context.Context) i18n.Lang                          { return i18n.En }
func (h offlineLibraryHost) Timezone(context.Context) string                         { return "" }
func (h offlineLibraryHost) Location(context.Context) *time.Location                 { return time.UTC }
func (h offlineLibraryHost) Standby(context.Context) bool                            { return false }
func (h offlineLibraryHost) QuietPush(context.Context) bool                          { return false }
func (h offlineLibraryHost) UIVersion() int                                          { return extension.UIVersion }
func (h offlineLibraryHost) Notify(context.Context, assistantwire.Notification) (assistantwire.NotifyResult, error) {
	return assistantwire.NotifyResult{}, nil
}

// FitPage is the core's: the view fitted to the extension page slot for the app's UI version.
func (h offlineLibraryHost) FitPage(view *wire.View, version int, l i18n.Lang) error {
	slot, _ := extension.Slot("extension_page")
	_, err := extension.Fit(view, slot, version, l)
	return err
}
