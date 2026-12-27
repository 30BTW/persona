package rulebooks

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// mainHost is the fake Host whose main conversation is main-1.
type mainHost struct{ fakeHost }

func (mainHost) MainConversation(context.Context) string { return "main-1" }

func mainSectionRule(book, id string, priority int, text string) proto.AssistantEntry {
	return proto.AssistantEntry{ID: proto.AssistantEntryID(id), Type: "rule", Text: text, Status: "active",
		Rule: &proto.AssistantEntryRule{Rulebook: book, Key: id, Priority: priority}}
}

// mainSection renders the section for session with books and rules behind it, and what was read and logged for it.
func mainSection(t *testing.T, session string, owner bool, books []assistantwire.RulebookConfig, rules map[string][]proto.AssistantEntry,
	fail map[string]error) (string, *memrecall.TurnDedup, *leaderKept) {
	t.Helper()
	got, base := &leaderKept{}, platformtest.NewBase(t)
	base.SetHello(assistantwire.Hello{Locale: "en"})
	base.SetStore(leaderStore{MemStore: &platformtest.MemStore{}, kept: got, rules: rules, fail: fail})
	dedup := memrecall.NewTurnDedup()
	text := New(mainHost{fakeHost{FakeBase: base, installed: true, rulebooks: books}}).MainSection(t.Context(), "own-box", session, dedup,
		func(context.Context, string, string) bool { return owner }, strings.ToLower)
	got.logged = base.Logs()
	return text, dedup, got
}

// The main conversation reads the rulebooks that name main, ask for the snapshot and are for no project, and of those
// only the active general rules: none of a project, another space or computer, and none with a sensitive category.
// Another conversation, and one that is not the owner's alone, reads nothing at all.
func TestMainSectionReadsOnlyGeneralRules(t *testing.T) {
	main := assistantwire.RulebookAudience{Roles: []string{"main", "leader"}, InjectSnapshot: true}
	book := func(slug string, a assistantwire.RulebookAudience) assistantwire.RulebookConfig {
		return assistantwire.RulebookConfig{Slug: slug, Title: slug, Audience: a}
	}
	books := []assistantwire.RulebookConfig{book("general", main), book("broken", main),
		book("leaders", assistantwire.RulebookAudience{Roles: []string{"leader"}, InjectSnapshot: true}),
		book("on-demand", assistantwire.RulebookAudience{Roles: []string{"main"}}),
		book("project", assistantwire.RulebookAudience{Roles: []string{"main"}, Project: "alpha", InjectSnapshot: true})}
	kept := mainSectionRule("general", "kept", 95, "Run only the named tests.")
	here := mainSectionRule("general", "here", 1, "A rule for this computer.")
	here.Scope.Machine = []string{"own-box"}
	hide := func(id string, change func(*proto.AssistantEntry)) proto.AssistantEntry {
		e := mainSectionRule("general", id, 100, "HIDDEN "+id)
		change(&e)
		return e
	}
	rules := map[string][]proto.AssistantEntry{"general": {kept, here,
		hide("sensitive", func(e *proto.AssistantEntry) { e.Category = []string{"Health"} }),
		hide("space", func(e *proto.AssistantEntry) { e.OriginSpace = "life" }),
		hide("scoped", func(e *proto.AssistantEntry) { e.Scope.Project = []string{"alpha"} }),
		hide("elsewhere", func(e *proto.AssistantEntry) { e.Scope.Machine = []string{"work-box"} }),
		hide("withdrawn", func(e *proto.AssistantEntry) { e.Status = "superseded" }),
		hide("expired", func(e *proto.AssistantEntry) { e.ExpiresAt = time.Now().Add(-time.Hour) })}}
	for _, slug := range []string{"leaders", "on-demand", "project"} {
		rules[slug] = []proto.AssistantEntry{mainSectionRule(slug, slug, 100, "HIDDEN "+slug)}
	}
	text, dedup, got := mainSection(t, "main-1", true, books, rules, map[string]error{"broken": errors.New("ledger unreadable")})
	if !strings.Contains(text, "Run only the named tests.") || !strings.Contains(text, "A rule for this computer.") ||
		strings.Contains(text, "HIDDEN") || strings.Contains(text, "this direction") || strings.Contains(text, "left out") {
		t.Fatalf("section:\n%s", text)
	}
	if !dedup.Has("kept", "") || !dedup.Has("", strings.ToLower(kept.Text)) || dedup.Has("sensitive", "") {
		t.Fatalf("dedup %+v", dedup)
	}
	if len(got.lists) != 2 || !slices.Equal(got.logged, []string{"rulebooks: broken left out of the main conversation's context: ledger unreadable"}) {
		t.Fatalf("read %+v", got)
	}
	for _, c := range []struct {
		session string
		owner   bool
	}{{"side-1", true}, {"", true}, {"main-1", false}} {
		if text, _, got := mainSection(t, c.session, c.owner, books, rules, nil); text != "" || len(got.lists) != 0 {
			t.Errorf("%+v read %d rulebooks:\n%s", c, len(got.lists), text)
		}
	}
}

// Hard lines go in before every other rule, whichever rulebook they are in, and the whole section stays within its
// size even when they alone would go past it. What is left out is counted, and a rule that did not go in is not marked
// as sent.
func TestMainSectionPutsHardLinesFirstWithinItsSize(t *testing.T) {
	audience := assistantwire.RulebookAudience{Roles: []string{"main"}, InjectSnapshot: true}
	books := []assistantwire.RulebookConfig{{Slug: "soft", Title: "Soft", Audience: audience}, {Slug: "hard", Title: "Hard", Audience: audience},
		{Slug: "tiny", Title: "Tiny", Audience: audience, SnapshotMaxBytes: 1}}
	rules := map[string][]proto.AssistantEntry{"tiny": {mainSectionRule("tiny", "tiny", 100, "Too big for its rulebook.")}}
	for i := range 40 {
		rules["soft"] = append(rules["soft"], mainSectionRule("soft", fmt.Sprintf("soft-%02d", i), 10, fmt.Sprintf("Soft %02d %s", i, strings.Repeat("s", 300))))
		if i < 5 {
			rules["hard"] = append(rules["hard"], mainSectionRule("hard", fmt.Sprintf("hard-%02d", i), 90+i, fmt.Sprintf("Hard %02d %s", i, strings.Repeat("h", 300))))
		}
	}
	text, dedup, got := mainSection(t, "main-1", true, books, rules, nil)
	softs := strings.Count(text, "- Soft ")
	if len(text) > mainRulebooksMaxBytes || strings.Count(text, "- Hard ") != 5 || softs == 0 || softs == 40 ||
		!strings.Contains(text, fmt.Sprintf("(%d lower-priority rules left out", 40-softs)) || dedup.Has("soft-39", "") || dedup.Has("tiny", "") {
		t.Fatalf("%d bytes, %d soft rules:\n%s", len(text), softs, text)
	}
	if !slices.Equal(got.logged, []string{"rulebooks: none of the 1 rules of tiny fit the main conversation's context"}) {
		t.Fatalf("logged %q", got.logged)
	}
	for i := range 40 {
		rules["hard"] = append(rules["hard"], mainSectionRule("hard", fmt.Sprintf("more-%02d", i), 95, fmt.Sprintf("Hard more %02d %s", i, strings.Repeat("h", 300))))
	}
	text, _, _ = mainSection(t, "main-1", true, books, rules, nil)
	if len(text) > mainRulebooksMaxBytes || strings.Contains(text, "- Soft 00") && !strings.Contains(text, "left out") || strings.Count(text, "- Hard ") < 20 {
		t.Fatalf("hard lines alone: %d bytes:\n%s", len(text), text)
	}
}

func TestApprovedGlobalRulesExcludePersonalAndScopedEntries(t *testing.T) {
	base := platformtest.NewBase(t)
	base.SetHello(assistantwire.Hello{Locale: "en"})
	rule := mainSectionRule("general", "policy", 90, "Check deployment receipts.")
	rule.By, rule.Trust, rule.Scope.Executor = "user", "user_verbatim", "system"
	rules := map[string][]proto.AssistantEntry{"general": {rule}}
	base.SetStore(leaderStore{MemStore: &platformtest.MemStore{}, kept: &leaderKept{}, rules: rules})
	book := assistantwire.RulebookConfig{Slug: "general", Title: "General", Audience: assistantwire.RulebookAudience{Roles: []string{"main"}, InjectSnapshot: true}}
	c := New(mainHost{fakeHost{FakeBase: base, installed: true, rulebooks: []assistantwire.RulebookConfig{book}}})
	owner := func(context.Context, string, string) bool { return true }
	if !c.ApprovedGlobalRule(t.Context(), rule.Text) || c.ApprovedGlobalRule(t.Context(), rule.Text+" extra") || c.MainWorkingText(t.Context(), "own-box", "main-1", owner) != rule.Text || c.MainWorkingText(t.Context(), "own-box", "side", owner) != "" {
		t.Fatal("approved scope or text mismatch")
	}
	for _, change := range []func(*proto.AssistantEntry){
		func(e *proto.AssistantEntry) { e.Scope.Personal = true }, func(e *proto.AssistantEntry) { e.Scope.Project = []string{"alpha"} }, func(e *proto.AssistantEntry) { e.Scope.Executor = "assistant" }, func(e *proto.AssistantEntry) { e.Category = []string{"health"} }, func(e *proto.AssistantEntry) { e.Status = "superseded" }, func(e *proto.AssistantEntry) { e.Trust = "agent" },
	} {
		row := rule
		change(&row)
		rules["general"][0] = row
		if c.ApprovedGlobalRule(t.Context(), rule.Text) {
			t.Fatal("ineligible rule approved")
		}
	}
}
