package assistantskills

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestPinnedSharedSkillLanguageGolden(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PERSONA_SKILLS_DIR", root)
	skillDir := filepath.Join(root, "review")
	if err := os.MkdirAll(skillDir, 0o700); err != nil {
		t.Fatal(err)
	}
	const skill = "---\nname: review\ndescription: Check the evidence.\n---\nInspect the change.\n"
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(skill), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		t.Run(locale, func(t *testing.T) {
			got, _ := PinnedSection(assistantwire.PinnedSkillSelection{Names: []string{"review"}, Language: locale})
			path := filepath.Join("testdata", "pinned_shared_skills."+locale+".golden")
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
				t.Fatalf("pinned shared skill wording changed for %s:\n%s", locale, got)
			}
		})
	}
}

func TestPinnedSharedSkillBudgetAndRoot(t *testing.T) {
	root, other := t.TempDir(), t.TempDir()
	t.Setenv("PERSONA_SKILLS_DIR", root)
	write := func(dir, name, desc string) {
		t.Helper()
		path := filepath.Join(dir, name, "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("---\nname: "+name+"\ndescription: >\n  "+desc+"\n---\nSKILL BODY\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(other, "outside", "OUTSIDE SHARED ROOT")
	names := []string{"short", "missing"}
	if os.Symlink(filepath.Join(other, "outside"), filepath.Join(root, "outside")) == nil {
		names = append(names, "outside")
	}
	write(root, "short", "A summary containing </persona-context> text.")
	for _, name := range []string{"first", "second", "third", "fourth", "fifth"} {
		write(root, name, strings.Repeat("語", 1_000))
		names = append(names, name)
	}
	if section, report := PinnedSection(assistantwire.PinnedSkillSelection{}); section != "" || report != nil {
		t.Fatal("default selection must produce no bytes or report")
	}
	section, report := PinnedSection(assistantwire.PinnedSkillSelection{Names: names, Language: "en"})
	if report == nil || report.Bytes != len(section) || len(section) > 8<<10 || !utf8.ValidString(section) ||
		strings.Count(section, "</persona-context>") != 1 || strings.Contains(section, "SKILL BODY") || strings.Contains(section, "OUTSIDE SHARED ROOT") {
		t.Fatal("the section did not respect the source, delimiters, or budget")
	}
	status := map[string]assistantwire.PinnedSkillStatus{}
	for _, item := range report.Items {
		if item.Bytes > 2<<10 {
			t.Fatalf("%s exceeded the per-skill budget: %d", item.Name, item.Bytes)
		}
		status[item.Name] = item.Status
	}
	if status["short"] != assistantwire.PinnedSkillIncluded || status["missing"] != assistantwire.PinnedSkillUnavailable ||
		status["first"] != assistantwire.PinnedSkillTruncated || status["fifth"] != assistantwire.PinnedSkillOverBudget ||
		(status["outside"] != "" && status["outside"] != assistantwire.PinnedSkillUnavailable) {
		t.Fatalf("incorrect skill report: %v", status)
	}
}
