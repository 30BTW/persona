package prompts

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// Prompt goldens for assistant/page_routine_run.md in all three languages (en, zh-Hans, ja).
func TestGoldenPageRoutineRun(t *testing.T) {
	samples := []struct {
		name string
		data PageRoutineRun
	}{
		{
			name: "number",
			data: PageRoutineRun{
				PageID: "pg_0123456789abcdef", Title: "Cloud Spend",
				Question: "Monthly cloud spend", Display: "number", Unit: "USD", ItemTypes: `{"total":"metric"}`,
			},
		},
		{
			name: "status",
			data: PageRoutineRun{
				PageID: "pg_0123456789abcdef", Title: "CI Status",
				Question: "Is main green?", Display: "status",
			},
		},
		{
			name: "table",
			data: PageRoutineRun{
				PageID: "pg_0123456789abcdef", Title: "Open PRs",
				Question: "PRs waiting for review", Display: "table", Columns: []string{"PR", "Author", "Age"},
			},
		},
		{
			name: "view_only",
			data: PageRoutineRun{
				PageID: "pg_0123456789abcdef", Title: "Sprint Board", ItemTypes: `{"streak":"metric"}`,
			},
		},
	}
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		var b strings.Builder
		for i, s := range samples {
			if i > 0 {
				b.WriteString("\n---\n")
			}
			d := s.data
			d.Language = lang
			fmt.Fprintf(&b, "[%s]\n%s", s.name, RenderPageRoutineRun(d))
		}
		assertGoldenFile(t, filepath.Join("..", "assistant", "testdata", "prompts", "page_routine_run."+lang+".golden"), b.String())
	}
}
