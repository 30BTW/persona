package prompts

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

// The Health space sends two forms of its CLAUDE.md: the full one and the views-guide one a node uses once the
// managed persona-views skill is ready there. Both keep the space's privacy rules and steer charts to native
// persona-view components; only the full one carries the inline example, and it must parse as a View.
func TestHealthClaudeMDViewsVariants(t *testing.T) {
	for _, lang := range []string{"", "English", "日本語"} {
		d := AssistantHealthClaudeMD{Language: lang}
		full, views := RenderAssistantHealthClaudeMDVariants(d)
		if full != RenderAssistantHealthClaudeMD(d) || full != d.Render() {
			t.Fatalf("%q: the full variant is not the plain render", lang)
		}
		if strings.Contains(full, "`persona-views`") || !strings.Contains(views, "`persona-views`") {
			t.Errorf("%q: only the views variant points to persona-views", lang)
		}
		if strings.Count(full, "```persona-view\n") != 1 || strings.Contains(views, "```persona-view\n") {
			t.Errorf("%q: the inline example belongs to the full variant only", lang)
		}
		for name, got := range map[string]string{"full": full, "views": views} {
			for _, rule := range []string{"不用 `kb_update`", "`conversation_send`", "`notify_user`", "不做诊断", "`fallback`",
				"`chart`", "`kind: \"donut\"`", "`progress`", "`stat_grid`", "`matrix_grid`", "`cell_strip`", "`pages`",
				"不放进 `html` 自定义卡片", "不用 `page` 做常驻看板"} {
				if !strings.Contains(got, rule) {
					t.Errorf("%q %v: lost %s", lang, name, rule)
				}
			}
			for _, old := range []string{"persona-card", "`ring`", "`stacked_bar`"} {
				if strings.Contains(got, old) {
					t.Errorf("%q %v: still teaches the legacy card %s", lang, name, old)
				}
			}
			if strings.Contains(got, "\n\n  ") || strings.Contains(got, "\n\n- **按内容选组件**") {
				t.Errorf("%q %v: blank line inside a list", lang, name)
			}
		}
		start := strings.Index(full, "```persona-view\n") + len("```persona-view\n")
		example := full[start : start+strings.Index(full[start:], "\n```")]
		if _, err := wire.ParseAssistantView(json.RawMessage(example)); err != nil {
			t.Fatalf("%q: the inline example is not a valid view: %v", lang, err)
		}
	}
}

func TestGoldenHealthClaudeMDViews(t *testing.T) {
	for lang, file := range map[string]string{"": "zh-Hans", "English": "en", "日本語": "ja"} {
		_, got := RenderAssistantHealthClaudeMDVariants(AssistantHealthClaudeMD{Owner: "Example user", Language: lang})
		path := filepath.Join("testdata", "health_claude_md.views."+file+".golden")
		if os.Getenv("UPDATE_GOLDEN") == "1" {
			if err := os.WriteFile(path, []byte(got), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if got != string(want) {
			t.Errorf("%s views variant differs from golden; UPDATE_GOLDEN=1 and review the diff", file)
		}
	}
}
