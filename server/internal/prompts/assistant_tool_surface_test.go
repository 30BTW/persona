package prompts

import (
	"strings"
	"testing"
)

func TestAssistantWriteDelegationLanguages(t *testing.T) {
	for _, locale := range []struct{ name, language, restriction, delegate string }{
		{"zh-Hans", "", "主对话严禁直接修改业务仓库", "委派"},
		{"en", "English", "In main chat, never edit work repositories directly", "Delegate even tiny changes"},
		{"ja", "日本語", "メイン会話で業務リポジトリへの直接編集", "に委任する"},
	} {
		t.Run(locale.name, func(t *testing.T) {
			for _, workGuide := range []bool{false, true} {
				data := AssistantClaudeMD{Language: locale.language, WorkGuide: workGuide}
				original := RenderAssistantClaudeMD(data)
				if strings.Contains(original, locale.restriction) {
					t.Fatal("disabled settings changed the original delegation rule")
				}

				data.SOTAToolSurface = true
				got := RenderAssistantClaudeMD(data)
				_, content, found := strings.Cut(got, locale.restriction)
				line, _, _ := strings.Cut(content, "\n")
				if !found {
					t.Fatalf("missing the main-chat write restriction with guide=%v", workGuide)
				}
				for _, want := range []string{"clone/fetch/checkout/switch/rebase/commit/push/reset", "Plan/Orchestrator", "`agent_send`", "`task_dispatch`", locale.delegate} {
					if !strings.Contains(line, want) {
						t.Errorf("with guide=%v, the write restriction is missing %q", workGuide, want)
					}
				}
				if !strings.Contains(line, "`task_plan`") {
					t.Error("the compact catalog needs guidance for older clients that have only task_plan")
				}
				if len(got) > len(original) {
					t.Errorf("with guide=%v, standing instructions grew by %d bytes", workGuide, len(got)-len(original))
				}
			}
		})
	}
}
