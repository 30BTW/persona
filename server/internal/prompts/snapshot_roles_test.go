package prompts

import (
	"strings"
	"testing"
	"time"
)

func TestSnapshotCollaborationRoles(t *testing.T) {
	for _, lang := range []struct {
		language       string
		heading        string
		missingProfile string
	}{
		{"", "协作角色（用句柄填写 `tier`）", "模型方案已不存在"},
		{"English", "Collaboration roles (use the handle as `tier`)", "Missing model profile"},
		{"日本語", "協力ロール（`tier` にハンドルを指定）", "モデルプロファイルが見つかりません"},
	} {
		t.Run(lang.language, func(t *testing.T) {
			snapshot := Snapshot{
				Now: time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC), Zone: "UTC",
				Language: lang.language,
				Roles: []SnapshotRole{{
					Handle: "review", Name: "Deep review", Launcher: "local", Model: "review-model",
					Effort: "high", Speed: "fast", Description: "Review changes with a clear checklist.",
				}},
			}
			for _, tc := range []struct {
				profile *SnapshotProfile
				suffix  string
			}{
				{nil, ""},
				{&SnapshotProfile{ID: "focus", Name: "Focus"}, " · Focus (focus)"},
				{&SnapshotProfile{ID: "focus", Gone: true}, " · " + lang.missingProfile + " (focus)"},
			} {
				snapshot.ModelProfile = tc.profile
				got := RenderSnapshot(snapshot)
				want := "- " + lang.heading + tc.suffix + "\n  - @review (Deep review) · local · review-model · high · fast — Review changes with a clear checklist.\n"
				if !strings.Contains(got, want) {
					t.Errorf("snapshot missing role section %q:\n%s", want, got)
				}
			}
		})
	}
}
