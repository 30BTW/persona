package prompts

import (
	"strings"
	"testing"
)

func TestAssistantWriteBoundaryDelegationLanguages(t *testing.T) {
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

				data.WriteBoundary = true
				got := RenderAssistantClaudeMD(data)
				_, content, found := strings.Cut(got, locale.restriction)
				line, _, _ := strings.Cut(content, "\n")
				if !found {
					t.Fatalf("missing the main-chat write restriction with guide=%v", workGuide)
				}
				for _, want := range []string{"clone/fetch/checkout/switch/rebase/commit/push/reset", "Plan/Orchestrator", "`agent_send`", "`task_plan`", locale.delegate} {
					if !strings.Contains(line, want) {
						t.Errorf("with guide=%v, the write restriction is missing %q", workGuide, want)
					}
				}
				if len(got) > len(original) {
					t.Errorf("with guide=%v, standing instructions grew by %d bytes", workGuide, len(got)-len(original))
				}

				data.SOTAToolSurface = true
				combined := RenderAssistantClaudeMD(data)
				data.WriteBoundary = false
				if combined != RenderAssistantClaudeMD(data) {
					t.Errorf("with guide=%v, write boundary changed the compact tool guidance", workGuide)
				}
			}
		})
	}
}
