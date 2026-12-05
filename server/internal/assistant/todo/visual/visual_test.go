package visual

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

const validV14View = `{"model":{"progress":32},"display_mode":"inline","sections":[{"items":[{"type":"diagram","alt":"Verification progress","view_box":[0,0,120,40],"nodes":[{"kind":"rect","x":4,"y":4,"w":{"$expr":["get","progress"]},"h":12,"fill_color":"blue"},{"kind":"text","x":4,"y":32,"text":"Verified"}]}]}]}`

func TestValidateRequiresCheckedV14AndSummary(t *testing.T) {
	view, _, summary, err := validate(Input{View: assistantwire.UIV14ViewJSON(validV14View), Summary: "  Verified conclusion  "})
	if err != nil || summary != "Verified conclusion" || !wire.HasV14Features(&view) {
		t.Fatalf("valid v14 = %+v, %q, %v", view, summary, err)
	}
	for name, in := range map[string]Input{
		"summary":           {View: assistantwire.UIV14ViewJSON(validV14View)},
		"oversize":          {View: assistantwire.UIV14ViewJSON(`{"sections":[],"padding":"` + strings.Repeat("x", MaxViewBytes) + `"}`), Summary: "x"},
		"unsafe diagram":    {View: assistantwire.UIV14ViewJSON(strings.Replace(validV14View, `"h":12`, `"h":12,"d":"<script>alert(1)</script>"`, 1)), Summary: "x"},
		"unknown component": {View: assistantwire.UIV14ViewJSON(`{"sections":[{"items":[{"type":"not-real"}]}]}`), Summary: "x"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, _, err := validate(in); !errors.Is(err, ErrInvalid) {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestValidateRestrictsInertSingleCanvas(t *testing.T) {
	cases := map[string]struct{ raw, want string }{
		"raw html":     {`{"sections":[{"items":[{"type":"html","html":"<p>legacy</p>","height":200}]}]}`, "raw html"},
		"secret field": {`{"sections":[{"items":[{"type":"field","name":"password","label":"Password","kind":"secret"}]}]}`, "secrets"},
		"image ref":    {`{"sections":[{"items":[{"type":"image","src":{"ref":"ext-pic"},"alt":"Picture"}]}]}`, "not ref"},
		"row control":  {`{"sections":[{"items":[{"type":"row","key":"r","title":"Switch","control":{"kind":"switch","name":"enabled","action":{"id":"toggle"}}}]}]}`, "no controls"},
		"tile control": {`{"sections":[{"items":[{"type":"grid","tiles":[{"key":"t","title":"Switch","control":{"kind":"switch","name":"enabled","action":{"id":"toggle"}}}]}]}]}`, "no controls"},
		"pages":        {`{"sections":[],"pages":{"detail":{"sections":[]}}}`, "pages are not supported"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := wire.DecodeCheckedViewJSON([]byte(tc.raw)); err != nil {
				t.Fatalf("native fixture is invalid: %v", err)
			}
			_, _, _, err := validate(Input{View: assistantwire.UIV14ViewJSON(tc.raw), Summary: "fallback"})
			if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("canvas policy error = %v, want %q", err, tc.want)
			}
		})
	}
	localControls := `{"model":{"choice":1},"sections":[{"items":[{"type":"control_bar","kind":"pills","bind":"choice","label":"Choice","options":[{"label":"One","value":1},{"label":"Two","value":2}]}]}]}`
	if _, _, _, err := validate(Input{View: assistantwire.UIV14ViewJSON(localControls), Summary: "local controls"}); err != nil {
		t.Fatalf("client-local v14 control_bar should remain supported: %v", err)
	}
}

func TestProjectUsesLatestAvailableFreshness(t *testing.T) {
	source := time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC)
	view, _, _, err := validate(Input{View: assistantwire.UIV14ViewJSON(validV14View), Summary: "Verified"})
	if err != nil {
		t.Fatal(err)
	}
	row := db.TodoVisualRow{View: json.RawMessage(validV14View), Summary: "Verified", SourceRev: source, UpdatedAt: source}
	if got := project(row, &view, &source); got.Stale || got.Sensitivity != wire.ViewSensitivitySensitive {
		t.Fatalf("fresh projection = %+v", got)
	}
	later := source.Add(time.Minute)
	if got := project(row, &view, &source, &later); !got.Stale {
		t.Fatalf("stale projection = %+v", got)
	}
	todo := assistantwire.TodoJourneyTodo{ID: "t", UpdatedAt: source, PRStatus: &assistantwire.TodoJourneyPRStatus{CheckedAt: later}}
	got, err := Read(context.Background(), staticReadStore{row: row}, todo, true)
	if err != nil || got == nil || !got.Stale {
		t.Fatalf("latest PR freshness = %+v, %v", got, err)
	}
}

func TestReadAuxiliaryLogsAndOmitsReadOrValidationFailure(t *testing.T) {
	for name, store := range map[string]ReadStore{
		"read failure":        failingReadStore{},
		"invalid stored view": staticReadStore{row: db.TodoVisualRow{View: json.RawMessage(`{"sections":[{"items":[{"type":"not-real"}]}]}`), Summary: "invalid", SourceRev: time.Now(), UpdatedAt: time.Now()}},
	} {
		t.Run(name, func(t *testing.T) {
			logged := ""
			got := ReadAuxiliary(context.Background(), store, assistantwire.TodoJourneyTodo{ID: "facts-survive"}, true,
				func(format string, args ...any) { logged = fmt.Sprintf(format, args...) })
			if got != nil || !strings.Contains(logged, "adaptive visual omitted") || !strings.Contains(logged, "facts-survive") {
				t.Fatalf("auxiliary read = %+v, log %q", got, logged)
			}
		})
	}
}

type failingReadStore struct{}

func (failingReadStore) GetTodoVisual(context.Context, string) (db.TodoVisualRow, bool, error) {
	return db.TodoVisualRow{}, false, errors.New("sidecar read failed")
}

type staticReadStore struct{ row db.TodoVisualRow }

func (s staticReadStore) GetTodoVisual(context.Context, string) (db.TodoVisualRow, bool, error) {
	return s.row, true, nil
}
