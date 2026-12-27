package rulebooks

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/answerlang"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// mainRulebooksMaxBytes bounds the main conversation's whole rulebook section, headings and notes included. Unlike a
// leader's rulebook, no priority goes past it: the section sits in the owner's everyday conversation.
const mainRulebooksMaxBytes = 8192

// mainRule is one rule that may enter the main conversation's section, with the index of its rulebook.
type mainRule struct {
	book  int
	entry proto.AssistantEntry
}

// DirectSection is the rulebook section of a leader's or the main conversation's context: the direction's rulebooks for a
// leader (LeaderSection, ownersPersonal) and, under the direct prompt profile (direct), the general ones for the main
// conversation (MainSection, ownersOnly).
func (c *Component) DirectSection(ctx context.Context, direct bool, machine, session string, dedup *memrecall.TurnDedup,
	ownersPersonal, ownersOnly func(ctx context.Context, machine, session string) bool, normalizeMemoryLine func(string) string) string {
	if text := c.LeaderSection(ctx, machine, session, dedup, ownersPersonal, normalizeMemoryLine); text != "" || !direct {
		return text
	}
	return c.MainSection(ctx, machine, session, dedup, ownersOnly, normalizeMemoryLine)
}

// MainWorkingText selects the same active rules as the snapshot without its prompt markup.
func (c *Component) MainWorkingText(ctx context.Context, machine, session string, owner func(context.Context, string, string) bool) string {
	var lines []string
	c.selectMainRules(ctx, machine, session, owner, func(e proto.AssistantEntry) { lines = append(lines, cmp.Or(e.Rule.CompactText, e.Text)) })
	return strings.Join(lines, "\n")
}

// MainSection renders the active general rules approved for this main conversation.
func (c *Component) MainSection(ctx context.Context, machine, session string, dedup *memrecall.TurnDedup,
	ownersOnly func(ctx context.Context, machine, session string) bool, normalizeMemoryLine func(string) string) string {
	return c.selectMainRules(ctx, machine, session, ownersOnly, func(e proto.AssistantEntry) {
		dedup.Add(string(e.ID), normalizeMemoryLine(e.Text))
		if e.Rule.CompactText != "" {
			dedup.Add("", normalizeMemoryLine(e.Rule.CompactText))
		}
	})
}

func (c *Component) selectMainRules(ctx context.Context, machine, session string, ownersOnly func(context.Context, string, string) bool, keep func(proto.AssistantEntry)) string {
	if session == "" || session != c.host.MainConversation(ctx) || !ownersOnly(ctx, machine, session) {
		return ""
	}
	now := time.Now()
	var books []assistantwire.RulebookConfig
	var rules []mainRule
	for _, cfg := range c.LoadRulebooks(ctx) {
		if !cfg.Audience.InjectSnapshot || cfg.Audience.Project != "" || !slices.Contains(cfg.Audience.Roles, "main") {
			continue
		}
		entries, err := c.Entries(ctx, cfg.Slug, true)
		if err != nil {
			c.host.Logf("rulebooks: %s left out of the main conversation's context: %v", cfg.Slug, err)
			continue
		}
		for _, e := range entries {
			if Active(e, now) && generalRule(e, machine) {
				rules = append(rules, mainRule{len(books), e})
			}
		}
		books = append(books, cfg)
	}
	slices.SortStableFunc(rules, func(a, b mainRule) int {
		return cmp.Or(cmp.Compare(b.entry.Rule.Priority, a.entry.Rule.Priority), cmp.Compare(a.book, b.book),
			cmp.Compare(a.entry.Rule.Key, b.entry.Rule.Key), cmp.Compare(a.entry.ID, b.entry.ID))
	})
	kept, total := make([][]proto.AssistantEntry, len(books)), make([]int, len(books))
	for _, r := range rules {
		total[r.book]++
	}
	section := func() string {
		d := prompts.LeaderRulebooks{Language: answerlang.Of(c.host.Hello(ctx).Locale), Main: true}
		for i, cfg := range books {
			if len(kept[i]) > 0 {
				d.Books = append(d.Books, prompts.LeaderRulebook{Slug: cfg.Slug,
					Markdown: Render(cfg, kept[i], now).ActiveMarkdown, Omitted: total[i] - len(kept[i])})
			}
		}
		return prompts.RenderLeaderRulebooks(d)
	}
	text := ""
	for _, r := range rules {
		cfg, before := books[r.book], kept[r.book]
		kept[r.book] = append(slices.Clip(before), r.entry)
		if Render(cfg, kept[r.book], now).ActiveBytes <= cmp.Or(cfg.SnapshotMaxBytes, rulebookSnapshotMaxBytes) {
			if try := section(); len(try) <= mainRulebooksMaxBytes {
				text = try
				keep(r.entry)
				continue
			}
		}
		kept[r.book] = before
	}
	for i, cfg := range books {
		if total[i] > 0 && len(kept[i]) == 0 {
			c.host.Logf("rulebooks: none of the %d rules of %s fit the main conversation's context", total[i], cfg.Slug)
		}
	}
	return text
}

// generalRule says whether e may be shown in the main conversation on machine as a general rule: not one of another
// space, a project or another computer, and carrying no sensitive category.
func generalRule(e proto.AssistantEntry, machine string) bool {
	return e.OriginSpace == "" && len(e.Scope.Project) == 0 &&
		(len(e.Scope.Machine) == 0 || slices.Contains(e.Scope.Machine, machine)) &&
		!slices.ContainsFunc(e.Category, kbwire.IsSensitiveCategory)
}

// ApprovedGlobalRule checks exact owner-approved wording. A personal book,
// a machine constraint or a conversation-only executor never confers sharing.
func (c *Component) ApprovedGlobalRule(ctx context.Context, text string) bool {
	for _, cfg := range c.LoadRulebooks(ctx) {
		if cfg.Scope.Personal || len(cfg.Scope.Project)+len(cfg.Scope.Machine) != 0 || cfg.Audience.Project != "" || !slices.Contains(cfg.Audience.Roles, "main") {
			continue
		}
		entries, err := c.Entries(ctx, cfg.Slug, false)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.Text == text && e.By == "user" && e.Trust == "user_verbatim" && e.Scope.Executor == "system" && !e.Scope.Personal && len(e.Scope.Machine) == 0 && len(e.Category) == 0 && generalRule(e, "") && Active(e, time.Now()) && e.ExpiresAt.IsZero() {
				return true
			}
		}
	}
	return false
}
