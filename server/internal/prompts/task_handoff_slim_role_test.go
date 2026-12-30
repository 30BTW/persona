package prompts

import (
	"strings"
	"testing"
)

// TestSlimTaskHandoffDeliveryPRRole pins the role split in all three languages: implementation hints
// name the full URL of the task's own delivery PR only; non-implementation roles omit delivery_pr.
func TestSlimTaskHandoffDeliveryPRRole(t *testing.T) {
	langs := []struct {
		id            string
		language      string
		implementWord string
		fullWord      string
		referenceWord string
	}{
		{"zh-Hans-default", "", "本任务自己交付 PR", "完整链接", "参考"},
		{"en", "English", "this task's own delivery PR", "full URL", "reference"},
		{"ja", "日本語", "本タスク自身の交付 PR", "完全な URL", "他 PR"},
	}
	for _, lang := range langs {
		t.Run(lang.id, func(t *testing.T) {
			impl := RenderSlimTaskHandoff(SlimTaskHandoff{
				TaskHandoff:    TaskHandoff{Language: lang.language},
				HasTodo:        true,
				DeliveryPRHint: true,
			})
			if !strings.Contains(impl, "delivery_pr") {
				t.Fatalf("implementation handoff (%q) lost delivery_pr:\n%s", lang.id, impl)
			}
			if !strings.Contains(impl, lang.implementWord) {
				t.Fatalf("implementation handoff (%q) lacks scoped wording %q:\n%s", lang.id, lang.implementWord, impl)
			}
			if !strings.Contains(impl, lang.fullWord) {
				t.Fatalf("implementation handoff (%q) lost the full-URL meaning %q:\n%s", lang.id, lang.fullWord, impl)
			}
			if lang.referenceWord != "" && !strings.Contains(impl, lang.referenceWord) {
				t.Fatalf("implementation handoff (%q) lacks tested/reference exclusion %q", lang.id, lang.referenceWord)
			}

			nonImpl := RenderSlimTaskHandoff(SlimTaskHandoff{
				TaskHandoff:    TaskHandoff{Language: lang.language},
				HasTodo:        true,
				DeliveryPRHint: false,
			})
			if strings.Contains(nonImpl, "delivery_pr") {
				t.Fatalf("non-implementation handoff (%q) must not mention delivery_pr:\n%s", lang.id, nonImpl)
			}
		})
	}
}

// The boolean is the single switch: callers own the role decision, so a direct renderer with the
// hint off must not emit the sentence even though the embedded Readonly is false.
func TestSlimTaskHandoffDeliveryPRHintIsExplicitSwitch(t *testing.T) {
	off := RenderSlimTaskHandoff(SlimTaskHandoff{HasTodo: true, DeliveryPRHint: false})
	on := RenderSlimTaskHandoff(SlimTaskHandoff{HasTodo: true, DeliveryPRHint: true})
	if strings.Contains(off, "delivery_pr") {
		t.Fatal("hint off must render no delivery_pr")
	}
	if !strings.Contains(on, "delivery_pr") {
		t.Fatal("hint on must render delivery_pr")
	}
}

func TestDeliveryPRHintAllowed(t *testing.T) {
	for _, tc := range []struct {
		mode string
		want bool
	}{
		{"", true}, // legacy undeclared brief keeps the old execute behaviour (F1 ruling)
		{"execute", true},
		{"research", false},
		{"coordinate", false},
		{"review", false},
		{"verify", false},
		{"future-mode", false},
	} {
		if got := DeliveryPRHintAllowed(tc.mode); got != tc.want {
			t.Errorf("DeliveryPRHintAllowed(%q) = %v, want %v", tc.mode, got, tc.want)
		}
	}
}

func TestSlimTaskHandoffConditionalSpawnAndRepoLinks(t *testing.T) {
	langs := []struct {
		id       string
		language string
	}{
		{"zh-Hans-default", ""},
		{"en", "English"},
		{"ja", "日本語"},
	}
	for _, lang := range langs {
		t.Run(lang.id, func(t *testing.T) {
			// Routine writable MCP leaf worker: neither task_spawn nor the 4-tool repository link clause renders.
			leaf := RenderSlimTaskHandoff(SlimTaskHandoff{
				TaskHandoff:    TaskHandoff{Language: lang.language, MCP: true},
				HasTodo:        true,
				DeliveryPRHint: true,
			})
			full := RenderSlimTaskHandoff(SlimTaskHandoff{
				TaskHandoff:    TaskHandoff{Language: lang.language, MCP: true},
				HasTodo:        true,
				DeliveryPRHint: true,
				AllowSpawnHint: true,
				HasRepoLinks:   true,
			})
			t.Logf("task_handoff_slim (%s): leaf=%d B, with_spawn_and_repos=%d B (saved %d B)", lang.id, len(leaf), len(full), len(full)-len(leaf))
			if len(leaf) >= len(full) {
				t.Fatalf("routine leaf handoff (%s) did not shrink: leaf=%d full=%d", lang.id, len(leaf), len(full))
			}
			for _, omitted := range []string{"task_spawn", "todo_repositories_get", "todo_repository_links_add"} {
				if strings.Contains(leaf, omitted) {
					t.Errorf("routine leaf handoff (%s) must omit %q:\n%s", lang.id, omitted, leaf)
				}
			}
			for _, kept := range []string{"report_to_supervisor", "todo_decisions", "todo_decision_add", "delivery_pr"} {
				if !strings.Contains(leaf, kept) {
					t.Errorf("routine leaf handoff (%s) lost %q:\n%s", lang.id, kept, leaf)
				}
			}

			// AllowSpawnHint renders task_spawn when writable and not under a leader; Readonly/UnderLeader suppress it.
			spawnMCP := RenderSlimTaskHandoff(SlimTaskHandoff{
				TaskHandoff:    TaskHandoff{Language: lang.language, MCP: true},
				HasTodo:        true,
				AllowSpawnHint: true,
			})
			if !strings.Contains(spawnMCP, "`task_spawn`") {
				t.Errorf("AllowSpawnHint MCP handoff (%s) missing task_spawn:\n%s", lang.id, spawnMCP)
			}
			spawnTerm := RenderSlimTaskHandoff(SlimTaskHandoff{
				TaskHandoff:    TaskHandoff{Language: lang.language, Executable: `"/opt/tools/persona-node"`},
				HasTodo:        true,
				AllowSpawnHint: true,
			})
			if !strings.Contains(spawnTerm, "`tool task_spawn`") {
				t.Errorf("AllowSpawnHint terminal handoff (%s) missing tool task_spawn:\n%s", lang.id, spawnTerm)
			}
			for _, suppressed := range []SlimTaskHandoff{
				{TaskHandoff: TaskHandoff{Language: lang.language, MCP: true, Readonly: true}, HasTodo: true, AllowSpawnHint: true},
				{TaskHandoff: TaskHandoff{Language: lang.language, MCP: true}, HasTodo: true, UnderLeader: true, AllowSpawnHint: true},
			} {
				if got := RenderSlimTaskHandoff(suppressed); strings.Contains(got, "task_spawn") {
					t.Errorf("suppressed AllowSpawnHint (%s, %+v) still rendered task_spawn:\n%s", lang.id, suppressed, got)
				}
			}

			// HasRepoLinks renders the 4-tool revision-checked clause only for writable MCP handoffs.
			withRepos := RenderSlimTaskHandoff(SlimTaskHandoff{
				TaskHandoff:  TaskHandoff{Language: lang.language, MCP: true},
				HasTodo:      true,
				HasRepoLinks: true,
			})
			for _, want := range []string{"todo_repositories_get", "todo_repository_links_add"} {
				if !strings.Contains(withRepos, want) {
					t.Errorf("HasRepoLinks MCP handoff (%s) missing %q:\n%s", lang.id, want, withRepos)
				}
			}
			for _, suppressed := range []SlimTaskHandoff{
				{TaskHandoff: TaskHandoff{Language: lang.language, MCP: true, Readonly: true}, HasTodo: true, HasRepoLinks: true},
				{TaskHandoff: TaskHandoff{Language: lang.language, Executable: `"/opt/tools/persona-node"`}, HasTodo: true, HasRepoLinks: true},
			} {
				if got := RenderSlimTaskHandoff(suppressed); strings.Contains(got, "todo_repositories_get") || strings.Contains(got, "todo_repository_links_add") {
					t.Errorf("suppressed HasRepoLinks (%s, %+v) still rendered repo tools:\n%s", lang.id, suppressed, got)
				}
			}
		})
	}
}
