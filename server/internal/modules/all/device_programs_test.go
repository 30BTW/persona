package all

import (
	"context"
	"encoding/json"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// devicePrograms are the built-in programs that operate a device, with the module each belongs to.
var devicePrograms = map[string]string{"cua": "computer-use", "ego": "computer-use", "iphone": "phone-extra"}

// deviceRows is a manager's store with the rows an earlier release saved.
type deviceRows struct {
	mu   sync.Mutex
	rows map[string]extension.Record
}

func (s *deviceRows) Setting(context.Context, string, any) (bool, error) { return false, nil }
func (s *deviceRows) PutSetting(context.Context, string, any) error      { return nil }
func (s *deviceRows) Extensions(context.Context) ([]extension.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Collect(maps.Values(s.rows)), nil
}
func (s *deviceRows) PutExtension(_ context.Context, r extension.Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows[r.ID] = r
	return nil
}
func (s *deviceRows) DeleteExtension(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.rows, id)
	return nil
}
func (s *deviceRows) ExtensionSecrets(context.Context, string) (map[string]string, error) {
	return nil, nil
}
func (s *deviceRows) PutExtensionSecret(context.Context, string, string, string) error { return nil }
func (s *deviceRows) DeleteExtensionSecret(context.Context, string, string) error      { return nil }
func (s *deviceRows) AddExtensionAudit(context.Context, string, string, string, json.RawMessage) error {
	return nil
}

// Each device program is registered by its module alone: a build that has the module lists it under its old id with what
// was saved, and a build without the module has no such extension. Neither writes the saved row.
func TestDeviceProgramsAreRegisteredByTheirModules(t *testing.T) {
	const saved = `{"confirm": true, "machines": ["mac"]}`
	store := &deviceRows{rows: map[string]extension.Record{}}
	for id := range devicePrograms {
		store.rows[id] = extension.Record{ID: id, Source: extension.SourceBuiltin, Version: "0.0.1", Enabled: true, Config: json.RawMessage(saved)}
	}
	var off []string
	for _, program := range builtinext.StandardExtensions(moduleswitch.Set{}) { // each would run this test binary again
		off = append(off, program.Module)
	}
	manager := extmgr.New(extmgr.Options{Dir: t.TempDir(), Config: &extmgr.Config{}, Store: store, Modules: moduleswitch.Off(off...), Logf: func(string, ...any) {}})
	ctx, cancel := context.WithCancel(t.Context())
	ran := make(chan struct{})
	go func() { defer close(ran); _ = manager.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-ran })
	<-manager.Started()

	for id, module := range devicePrograms {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/extensions/"+id+"/-/", nil)
		r.Header.Set(extwire.HeaderDevice, "dev_phone")
		r.Header.Set(extwire.HeaderRole, "full")
		w := httptest.NewRecorder()
		manager.ServeHTTP(w, r)
		if !slices.Contains(wantModules, module) {
			if w.Code != http.StatusNotFound {
				t.Errorf("%s is listed without the module %s: %d %s", id, module, w.Code, w.Body)
			}
		} else {
			var got struct {
				ID      string `json:"id"`
				Source  string `json:"source"`
				Enabled bool   `json:"enabled"`
				Config  struct {
					Confirm  bool     `json:"confirm"`
					Machines []string `json:"machines"`
				} `json:"config"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK || got.ID != id || got.Source != extension.SourceBuiltin ||
				!got.Enabled || !got.Config.Confirm || !slices.Equal(got.Config.Machines, []string{"mac"}) {
				t.Errorf("%s: %d %s (%v)", id, w.Code, w.Body, err)
			}
		}
		store.mu.Lock()
		row := store.rows[id]
		store.mu.Unlock()
		if string(row.Config) != saved || !row.Enabled || row.Version != "0.0.1" {
			t.Errorf("%s: its saved row was written: %+v", id, row)
		}
	}
}

// deviceForms are each program's settings in the order its form draws them, a computer list with the systems it offers and
// "asks" where turning a computer on asks first. A setting is stored under its name, so none may be renamed or dropped.
var deviceForms = map[string]string{
	"cua":    "machines[darwin] backend confirm app_approval no_auto_lock[darwin]asks screen_x264[darwin]asks keep_awake click_sound show_cursor",
	"ego":    "machines[darwin linux] confirm",
	"iphone": "machines[darwin linux] phones confirm self_apps self_names",
}

// What the modules of this build define: every program they own and no other, each setting with its text in every
// language.
func TestDeviceProgramDefinitions(t *testing.T) {
	for module := range moduleSet(devicePrograms) {
		programs, present := builtinext.BuiltinProgramModulePresent(module)
		if present != slices.Contains(wantModules, module) {
			t.Errorf("%s present = %v", module, present)
		}
		if !present {
			continue
		}
		dirs, err := fs.ReadDir(programs, ".")
		if err != nil {
			t.Fatal(err)
		}
		for _, dir := range dirs {
			if devicePrograms[dir.Name()] != module {
				t.Errorf("%s defines %s, which it does not own", module, dir.Name())
			}
		}
		for id, owner := range devicePrograms {
			if owner != module {
				continue
			}
			raw, err := fs.ReadFile(programs, id+"/manifest.json")
			if err != nil {
				t.Error(err)
				continue
			}
			var m extension.Manifest
			if err := json.Unmarshal(raw, &m); err != nil || m.ID != id || m.Version != "" || !m.Node.Builtin() || m.Name == "" || m.Description == "" {
				t.Fatalf("%s: %+v, %v", id, m, err)
			}
			schema, err := extension.ParseSchema(m.Configuration)
			if err != nil || len(schema.Fields) == 0 {
				t.Fatalf("%s: %v", id, err)
			}
			var form []string
			for _, f := range schema.Fields {
				name := f.Name
				if f.Items != nil && f.Items.Format == "machine" {
					name += "[" + strings.Join(f.Items.OS, " ") + "]"
				}
				if f.Confirm != "" {
					name += "asks"
				}
				form = append(form, name)
			}
			if got := strings.Join(form, " "); got != deviceForms[id] {
				t.Errorf("%s's form is %q, want %q", id, got, deviceForms[id])
			}
			for _, lang := range []string{"zh-Hans", "ja"} {
				raw, err := fs.ReadFile(programs, id+"/l10n/"+lang+".json")
				if err != nil {
					t.Error(err)
					continue
				}
				text, err := extension.ParseTranslation(raw)
				if err != nil || text.Name == "" || text.Description == "" || len(text.Configuration) != len(schema.Fields) {
					t.Fatalf("%s %s: %+v, %v", id, lang, text, err)
				}
				for _, f := range schema.Fields {
					got := text.Configuration[f.Name]
					if got == nil || strings.TrimSpace(got.Title) == "" || (got.Description == "") != (f.Description == "") ||
						(got.Confirm == "") != (f.Confirm == "") || len(got.Choices) != len(f.Enum) {
						t.Errorf("%s %s: %s is not translated: %+v", id, lang, f.Name, got)
					}
				}
			}
		}
	}
}

func moduleSet(owners map[string]string) map[string]bool {
	set := map[string]bool{}
	for _, module := range owners {
		set[module] = true
	}
	return set
}
