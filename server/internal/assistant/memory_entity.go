package assistant

import (
	"context"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// memoryMainEntityMax caps the non-sensitive local memory attached automatically to a main-chat turn when the
// current user message mentions high-discriminability entities (projects, repos, people, machines, tools/services).
const (
	memoryMainEntityMax        = memoryapp.MainEntityMax
	memoryMainKBStyleMaxCount  = 2
	memoryMainKBStyleTimeLimit = 100 * time.Millisecond
)

// The entity subject stopwords, high-discriminability matching, whole-word boundaries
// and the matched-candidate ranking/selection core live in the pure memrecall package
// (memrecall/entity.go) with their table-driven tests; this root file keeps the Service
// wiring: authorization, sensitivity/scene filtering, the byte budget and rendering.

// nonSensitiveExtensionEntries returns the entries from b that conversation session may use and that carry no
// sensitive category (strictly non-sensitive and known).
func (s *Service) nonSensitiveExtensionEntries(ctx context.Context, session string, b memoryExtensionBatch, f assembleFor) []memoryExtensionEntry {
	return memoryapp.SelectEntities(b.Entries, memoryAssembly(f), s.memoryExtensionUses(ctx, b.Tagged), memoryUsage)
}

func normalizeMemoryLine(text string) string {
	return strings.ToLower(strings.Join(strings.Fields(oneLine(prompts.ContextBody(text))), " "))
}

// standingTurnDedup returns a TurnDedup seeded with the standing entries for session,
// used when entity or leader project sections are invoked outside a Context() pass.
func (s *Service) standingTurnDedup(ctx context.Context, machine, session string, b memoryExtensionBatch) *memrecall.TurnDedup {
	d := memrecall.NewTurnDedup()
	b.Entries = s.live.standing.Open(machine, session, "").Select(b.Entries)
	if len(b.Entries) == 0 {
		return d
	}
	f := s.assembleForConversation(ctx, session, memoryapp.RoleStanding)
	f.renderStanding = true
	a := s.assembleExtension(ctx, f, b)
	_, selected := memoryapp.StandingAll(a.Entries, f.MemoryLang)
	for _, e := range selected {
		d.Add(string(e.ID), normalizeMemoryLine(e.Text))
	}
	return d
}

// memoryEntityNonMainOn reports the owner switch assistant.memory_entity_non_main. An unset or unreadable
// setting is off, so the default keeps the historical main-conversation-only entity section.
func (s *Service) memoryEntityNonMainOn(ctx context.Context) bool {
	v, ok := s.settingsLastGood(ctx)
	return ok && v.MemoryEntityNonMain != nil && *v.MemoryEntityNonMain
}

func (s *Service) entityMemorySection(ctx context.Context, machine, session, query string) string {
	return s.entityMemorySectionWith(ctx, machine, session, query, nil, s.canReadPersonalMemory(ctx, machine, session))
}

func (s *Service) entityMemorySectionWith(ctx context.Context, machine, session, query string, dedup *memrecall.TurnDedup, personal bool) string {
	if !personal || memoryapp.TurnEntityQuery(query) == "" {
		return ""
	}
	f := s.assembleForConversation(ctx, session, memoryapp.RoleRecall)
	f.Scene = f.Scene.WithQuery(memoryapp.TurnEntityQuery(query))
	limit, legacyOpen := memoryMainEntityMax, f.Scene.InSpace() || memrecall.EntityRecallOpen(s.memoryEntityNonMainOn(ctx), s.isMain(ctx, session))
	if f.Scene.InSpace() {
		limit = memoryapp.SpaceEntityMax
	}
	if !legacyOpen && !memrecall.MemoryRecallEnabled(os.Getenv) {
		return ""
	}
	b := s.cachedExtensionMemoryBatch(ctx)
	if dedup == nil {
		dedup = s.standingTurnDedup(ctx, machine, session, b)
	}
	recall := s.unifiedRecallForTurn(ctx, machine, session, query, f, dedup)
	if !legacyOpen && len(recall.Lines()) == 0 {
		return ""
	}
	section, delivered := f.Scene.DynamicWithRecall(recall, nil, f.MemoryLang, limit, dedup, normalizeMemoryLine, func(e memoryExtensionEntry) string {
		if !f.MemoryCheck {
			return ""
		}
		return e.Provenance(f.MemoryPlace, f.MemoryMain, f.MemoryLang)
	}, func() []string {
		if !legacyOpen {
			return nil
		}
		return s.mainKBEntityStyleLines(ctx, machine, session, strings.ToLower(memoryapp.TurnEntityQuery(query)), f.MemoryLang)
	})
	s.journalMemory(ctx, session, "", "entity", delivered)
	return section
}

// mainKBEntityStyleLines returns up to memoryMainKBStyleMaxCount compact communication_style lines
// for non-sensitive, visibility-allowed KB contacts/chats explicitly named in queryLower.
func (s *Service) mainKBEntityStyleLines(ctx context.Context, machine, session, queryLower, lang string) []string {
	if s == nil || ctx.Err() != nil {
		return nil
	}
	if s.meetingHooks().JustMeNow(machine, session) || s.sessionSpacePolicyBlocked(ctx, machine, session) || s.outwardReader(memoryapp.WithTrustedStartContext(ctx), machine, session) {
		return nil
	}
	lookupCtx, cancel := context.WithTimeout(ctx, memoryMainKBStyleTimeLimit)
	defer cancel()

	e, err := s.knowledge.Get(lookupCtx)
	if err != nil || e == nil || e.Store == nil {
		return nil
	}
	cfg, cfgErr := s.inboxConfigFresh(lookupCtx)
	if cfgErr != nil {
		// Authorization boundary: unknown visibility policy must fail closed.
		return nil
	}
	return s.ownerstyle().EntityLines(lookupCtx, e, cfg.Visibility, queryLower, lang, memoryMainKBStyleMaxCount)
}

func appendSnapshotSection(snapshot, section string) string {
	return textfmt.AppendSection(snapshot, section)
}
