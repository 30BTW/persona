package prompts

import (
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestGoldenCollaborationRoleDispatch(t *testing.T) {
	for _, locale := range []struct{ id, language string }{
		{"en", "English"}, {"zh-Hans", ""}, {"ja", "日本語"},
	} {
		t.Run(locale.id, func(t *testing.T) {
			dispatchLine := func(text, cue string) string {
				t.Helper()
				for line := range strings.SplitSeq(text, "\n") {
					if strings.Contains(line, cue) && strings.Contains(line, "`tier`") {
						return line
					}
				}
				t.Fatalf("dispatch instructions missing for %s", cue)
				return ""
			}
			full := AssistantClaudeMD{Language: locale.language, CollaborationRoles: true, FullViewGuide: true}
			main := dispatchLine(RenderAssistantClaudeMD(full), "`<persona-context>`")
			for _, slim := range []bool{false, true} {
				for _, nonClaude := range []bool{false, true} {
					for _, guide := range []struct{ full, work bool }{{true, false}, {true, true}, {false, true}} {
						variant := full
						variant.PromptRuntimeSlim, variant.NonClaude = slim, nonClaude
						variant.FullViewGuide, variant.WorkGuide = guide.full, guide.work
						if got := dispatchLine(RenderAssistantClaudeMD(variant), "`<persona-context>`"); got != main {
							t.Fatalf("dispatch instructions changed across variants: %s", got)
						}
					}
				}
			}
			space := dispatchLine(RenderAssistantSpaceClaudeMD(AssistantSpaceClaudeMD{
				Title: "Example project", Language: locale.language, CollaborationRoles: true,
			}), "`a2a_sessions`")
			snap := Snapshot{Language: locale.language, DefaultCodingAgent: "Legacy coding launcher"}
			snap.SetRoleCatalog(assistantwire.ModelProfile{Tiers: map[string]assistantwire.ModelTier{
				"dev":    {DisplayName: "Engineering", Description: "Implement and verify changes.", Launcher: "claude"},
				"review": {DisplayName: "Deep review", Description: "Review evidence and trade-offs.", Launcher: "codex"},
			}}, "dev")
			rendered := RenderSnapshot(snap)
			_, roleSection, _ := strings.Cut(rendered, "\n")
			roleSection, _, _ = strings.Cut(roleSection, "\n- 在线的电脑")
			if !strings.Contains(roleSection, "@dev") || strings.Contains(rendered, snap.DefaultCodingAgent) {
				t.Fatalf("missing role catalog or still showing Coding default: %s", rendered)
			}
			got := main + "\n\n" + space + "\n\n" + strings.TrimRight(roleSection, "\n") + "\n"
			path := "testdata/collaboration_role_dispatch." + locale.id + ".golden"
			if os.Getenv("UPDATE_GOLDEN") == "1" {
				if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Fatalf("role dispatch prompt changed; rerun with UPDATE_GOLDEN=1 and read the diff:\n%s", got)
			}
		})
	}
}
