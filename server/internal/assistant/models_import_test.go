//go:build !assistant_shard || assistant_models

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func importRequest(mux http.Handler, method, body string) *httptest.ResponseRecorder {
	r := httptest.NewRecorder()
	mux.ServeHTTP(r, httptest.NewRequest(method, "/api/v1/launchers/import?machine=m1", strings.NewReader(body)))
	return r
}

// previewProviders is the preview's providers.
func previewProviders(t *testing.T, mux http.Handler) []models.ImportedProvider {
	t.Helper()
	r := importRequest(mux, "GET", "")
	if r.Code != 200 {
		t.Fatalf("%d %s", r.Code, r.Body.String())
	}
	var out struct {
		Providers []models.ImportedProvider `json:"providers"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &out); err != nil || len(out.Providers) == 0 {
		t.Fatalf("%s: %v", r.Body.String(), err)
	}
	return out.Providers
}

// previewSources is the preview's sources of its first provider.
func previewSources(t *testing.T, mux http.Handler) []models.ImportSource {
	t.Helper()
	return previewProviders(t, mux)[0].Sources
}

func importAnswer(t *testing.T, mux http.Handler, body string) models.LauncherImportResult {
	t.Helper()
	r := importRequest(mux, "POST", body)
	if r.Code != 200 {
		t.Fatalf("%d %s", r.Code, r.Body.String())
	}
	var res models.LauncherImportResult
	if err := json.Unmarshal(r.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	return res
}

// One question decides whether an imported alias is hidden: the preview's hide and the import's agree, and an alias
// stays when something uses it or a computer would not get the provider in its place.
func TestImportHideCheck(t *testing.T) {
	laptop := []proto.Launcher{{Name: "acc", BaseURL: "https://a.example.com", Model: "a1"}}
	lang := func(s *Service) i18n.Lang { return s.models().RequestCtxLang(context.Background()) }
	cases := []struct {
		name   string
		rc     map[string][]proto.Launcher
		remote map[string]hideRemote
		setup  func(t *testing.T, s *Service)
		want   func(s *Service) models.ImportSource
		asked  []string // the other computers asked for their aliases (nil: none)
	}{
		{
			name: "a scheduled task runs on it",
			rc:   map[string][]proto.Launcher{"m1": laptop},
			setup: func(t *testing.T, s *Service) {
				addScheduledTask(t, s, schedule.Task{ID: "t1", Title: "Nightly check", Prompt: "x", Repeat: schedule.RepeatDaily, Time: "09:00", Enabled: true})
				if err := s.models().SaveModelRecord(context.Background(), "task.t1", 0, ModelBinding{Provider: "launcher.acc"}); err != nil {
					t.Fatal(err)
				}
			},
			want: func(s *Service) models.ImportSource {
				return models.ImportSource{Alias: "acc", Hide: "in_use", Uses: []string{i18n.T(lang(s), "assistant-models_import.use_task", i18n.Args{"name": "Nightly check"})}}
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, mux, asked := hideTestHubOn(t, &downStore{memStore: &memStore{}}, []models.ZshrcAlias{hideAlias}, c.rc, c.remote)
			if c.setup != nil {
				c.setup(t, s)
			}
			defer func() {
				if !slices.Equal(*asked, c.asked) {
					t.Errorf("asked %v, want %v", *asked, c.asked)
				}
			}()
			want := c.want(s)
			preview := want
			preview.File = "~/.bashrc"
			if got := previewSources(t, mux); !reflect.DeepEqual(got, []models.ImportSource{preview}) {
				t.Fatalf("preview %+v, want %+v", got, preview)
			}
			ctx := context.Background()
			before, hiddenBefore := importWatched(t, s), s.models().HiddenLaunchers(ctx)
			res := importAnswer(t, mux, `{"machine":"m1","providers":["acc"],"hide_aliases":true}`)
			wantHidden, wantKept := []string{}, []models.ImportSource{}
			switch want.Hide {
			case "ok":
				wantHidden = []string{"acc"}
			case "in_use", "elsewhere":
				wantKept = []models.ImportSource{want}
			}
			if !slices.Equal(res.Hidden, wantHidden) || !reflect.DeepEqual(res.Kept, wantKept) {
				t.Fatalf("hidden %v kept %+v, want %v %+v", res.Hidden, res.Kept, wantHidden, wantKept)
			}
			if hidden := s.models().HiddenLaunchers(ctx); !slices.Equal(hidden, append(hiddenBefore, wantHidden...)) {
				t.Fatalf("launchers.hidden %v", hidden)
			}
			if after := importWatched(t, s); after != before {
				t.Fatalf("the import changed what uses launchers:\n%s\n%s", before, after)
			}
		})
	}
}

func addScheduledTask(t *testing.T, s *Service, task schedule.Task) {
	t.Helper()
	sc := s.schedule().LoadSchedule(context.Background())
	sc.Mu.Lock()
	defer sc.Mu.Unlock()
	if err := s.schedule().SaveLocked(sc, append(sc.Tasks, task)); err != nil {
		t.Fatal(err)
	}
}

func putMachineKeys(t *testing.T, s *Service, keys ...models.MachineKey) {
	t.Helper()
	if err := s.models().PutSetting(context.Background(), models.LaunchersMachineKeysKey, keys); err != nil {
		t.Fatal(err)
	}
}

// importWatched is what an import must not change, as text: the purposes' records, the tasks' and the profiles.
func importWatched(t *testing.T, s *Service) string {
	t.Helper()
	ctx := context.Background()
	var b strings.Builder
	for _, id := range append(slices.Clone(models.ModelConfigIDs), "task.t1") {
		r, err := s.models().ModelRecord(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(r)
		b.WriteString(id + " " + string(raw) + "\n")
	}
	ps, _, err := s.models().ReadModelProfiles(ctx)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(ps)
	b.Write(raw)
	return b.String()
}
