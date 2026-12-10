package assistantskills

import (
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// PinnedSection reads shared skill descriptions for preparation and for the redacted size report. It never reads
// outside the shared skills root, and does not import the skill body's instructions or frontmatter permissions.
func PinnedSection(selection assistantwire.PinnedSkillSelection) (string, *assistantwire.PinnedSkillSummaries) {
	if len(selection.Names) == 0 {
		return "", nil
	}
	report := &assistantwire.PinnedSkillSummaries{Limit: 8 << 10, ItemLimit: 2 << 10,
		Items: make([]assistantwire.PinnedSkillSummary, 0, len(selection.Names))}
	var skills []prompts.AssistantPinnedSkill
	root, err := os.OpenRoot(UserDir())
	if err == nil {
		defer root.Close()
	}
	overhead := len(prompts.RenderPinnedSharedSkills(selection.Language, nil))
	remaining := report.Limit - overhead
	for _, name := range selection.Names {
		item := assistantwire.PinnedSkillSummary{Name: name, Status: assistantwire.PinnedSkillUnavailable}
		if summary := pinnedDescription(root, name); summary != "" {
			skill := prompts.AssistantPinnedSkill{Name: name}
			label := len(prompts.RenderPinnedSharedSkills(selection.Language, []prompts.AssistantPinnedSkill{skill})) - overhead
			budget := min(remaining, report.ItemLimit) - label
			item.Status = assistantwire.PinnedSkillOverBudget
			if budget > 0 {
				skill.Summary = summary
				item.Status = assistantwire.PinnedSkillIncluded
				if len(summary) > budget {
					skill.Summary = utf8Prefix(summary, budget)
					item.Status = assistantwire.PinnedSkillTruncated
				}
				if skill.Summary != "" {
					item.Bytes = label + len(skill.Summary)
					remaining -= item.Bytes
					skills = append(skills, skill)
				} else {
					item.Status = assistantwire.PinnedSkillOverBudget
				}
			}
		}
		report.Items = append(report.Items, item)
	}
	if len(skills) == 0 {
		return "", report
	}
	section := prompts.RenderPinnedSharedSkills(selection.Language, skills)
	report.Bytes = len(section)
	return section, report
}

var skillSummaryEscapes = strings.NewReplacer("<", "‹", ">", "›", "`", "'")

func pinnedDescription(root *os.Root, name string) string {
	if root == nil || !validPluginSkillName(name) {
		return ""
	}
	path := filepath.Join(name, "SKILL.md")
	if st, err := root.Stat(path); err != nil || !st.Mode().IsRegular() {
		return ""
	}
	f, err := root.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	header, err := readHeader(f)
	if err != nil {
		return ""
	}
	return skillSummaryEscapes.Replace(strings.ToValidUTF8(description(header), "�"))
}

func utf8Prefix(text string, n int) string {
	for n > 0 && !utf8.RuneStart(text[n]) {
		n--
	}
	return strings.TrimSpace(text[:n])
}
