package assistant

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// The memory extension's entries as a source of the assembler (#13586, docs/extensions/extensions.md "Memory
// sources"): the extensions' manager reads every memory_sources contribution that is on (extmgr/memory_sources.go),
// memoryExtensionBatchOf maps each one's pages, and memoryExtensionCache keeps the result for the assemblies of the
// next minute (read again in the background), so a burst of messages, triaged items and started Agents asks each
// extension once. The four paths take
// it here: a main-space conversation's standing context (standingMemorySection, its standing entries only), a
// dispatched Agent's first message (agentStartMemory, and handOffMemory for a planned task), the Inbox's helper
// (inboxMemoryContext) and a recall (recallExtensionMemory, decisions_query's first page).

// memorySourceReader is the extensions' manager as the memory source reads it.
type memorySourceReader interface {
	MemorySourceReads(ctx context.Context, b extmgr.MemoryReadBounds) []extmgr.MemorySourceRead
	MemorySourcesGeneration() uint64
}

var _ memorySourceReader = (*extmgr.Manager)(nil)

const (
	memoryExtensionFresh = memrecall.CacheFresh
	memoryExtensionRetry = memrecall.CacheRetryBase
	// memoryRecallMax is the most bytes of the memory extension's entries one recall returns, the most important
	// first; memoryInboxMax the most the Inbox's helper is given, as much as an extension's Inbox context was.
	memoryRecallMax = 3072
	memoryInboxMax  = 1 << 10
	// memoryProjectRecallBoost is added to the recall score of entries matching the active project scope.
	memoryProjectRecallBoost = 200
)

// memoryExtensionCache is the memoryExtensionSource of the extensions' manager, delegating stale-while-revalidate
// caching and bounded retry backoff (10s -> 20s -> 30s, 15m stale cap) to memrecall.BatchCache.
type memoryExtensionCache struct {
	r    memorySourceReader
	now  func() time.Time
	once sync.Once
	bc   *memrecall.BatchCache[memoryExtensionBatch]
}

// memoryExtensionWait is the longest an assembly waits for a read when it has no batch of the current generation.
const memoryExtensionWait = 3 * time.Second

// errMemorySourcesSlow: the memory sources did not answer within memoryExtensionWait; the read goes on for the next
// assembly.
var errMemorySourcesSlow = errors.New("the memory sources did not answer in time")

// setMemorySources makes the extensions' manager e the memory extension's source when it reads memory sources.
func (s *Service) setMemorySources(e any) {
	if r, ok := e.(memorySourceReader); ok {
		s.memoryExtension = &memoryExtensionCache{r: r}
	}
}

func (c *memoryExtensionCache) cache() *memrecall.BatchCache[memoryExtensionBatch] {
	c.once.Do(func() {
		c.bc = memrecall.NewBatchCache(
			func(ctx context.Context) (memoryExtensionBatch, bool) {
				return memoryExtensionMerge(c.r.MemorySourceReads(ctx, memoryReadBounds()))
			},
			c.r.MemorySourcesGeneration,
			func(b memoryExtensionBatch) bool { return len(b.Entries) > 0 },
			c.now,
		)
	})
	return c.bc
}

// MemoryExtensionEntries is the merged batch for the current generation, waiting at most memoryExtensionWait on cold start.
func (c *memoryExtensionCache) MemoryExtensionEntries(ctx context.Context, _ bool) (memoryExtensionBatch, error) {
	return c.cache().Get(ctx, memoryExtensionWait, errMemorySourcesSlow)
}

// CachedMemoryExtensionEntries returns the current generation's cached batch without waiting (principle 7).
func (c *memoryExtensionCache) CachedMemoryExtensionEntries(ctx context.Context) memoryExtensionBatch {
	return c.cache().Cached(ctx)
}

// memoryReadBounds are the bounds of memory_extension_wire.go, for the extensions' manager.
func memoryReadBounds() extmgr.MemoryReadBounds {
	return extmgr.MemoryReadBounds{PageLimit: memoryExtensionPageLimit, MaxPages: memoryExtensionMaxPages,
		ReadTimeout: memoryExtensionReadTimeout, TotalMost: memoryExtensionTotalMost,
		CallTimeout: memoryExtensionCallTimeout, AnswerMost: memoryExtensionAnswerMost}
}

// memoryExtensionMerge is the sources' reads as one batch, and whether one of them failed (that source then gives no
// entries). Each read is mapped by memoryExtensionBatchOf; one that is not tagged has its entries put in no track
// (entryTrackUnknown, which no registry knows), so they are not known and the strictest rule holds for them as for an
// untagged batch, while the others keep theirs. An id another source gave first is dropped.
func memoryExtensionMerge(reads []extmgr.MemorySourceRead) (memoryExtensionBatch, bool) {
	out := memoryExtensionBatch{Tagged: true}
	failed := false
	seen := map[string]bool{}
	for _, r := range reads {
		if r.Err != nil {
			failed = true
			continue
		}
		b := memoryExtensionBatchOf(r.Pages)
		out.StandingBytes = max(out.StandingBytes, b.StandingBytes)
		added := false
		for _, e := range b.Entries {
			if seen[e.ID] {
				continue
			}
			seen[e.ID] = true
			if !b.Tagged {
				e.OriginSpace = entryTrackUnknown
			}
			out.Entries = append(out.Entries, e)
			added = true
		}
		if added && r.Name != "" {
			out.Names = append(out.Names, r.Name)
		}
	}
	return out, failed
}

// standingOnly is b with its standing entries only: only those are meant for a standing channel; the others come in
// by relevance in a recall, a hand-off or the Inbox.
func (b memoryExtensionBatch) standingOnly() memoryExtensionBatch {
	out := memoryExtensionBatch{Tagged: b.Tagged, Names: b.Names, StandingBytes: b.StandingBytes}
	for _, e := range b.Entries {
		if e.Standing {
			out.Entries = append(out.Entries, e)
		}
	}
	return out
}

// about keeps entries matching every whitespace-separated query term (case-insensitive substring matches). A term
// may occur in text, a subject, the facet or a category; different terms may match different fields. Visibility is
// still enforced by assembleExtension after this filter, so naming a sensitive category never grants access to it.
func (b memoryExtensionBatch) about(tag string) memoryExtensionBatch {
	terms := strings.Fields(strings.ToLower(tag))
	if len(terms) == 0 {
		return b
	}
	out := memoryExtensionBatch{Tagged: b.Tagged, Names: b.Names, StandingBytes: b.StandingBytes}
	for _, e := range b.Entries {
		fields := []string{strings.ToLower(e.Text), strings.ToLower(e.Facet)}
		for _, values := range [][]string{e.Tags, e.Categories} {
			for _, v := range values {
				fields = append(fields, strings.ToLower(v))
			}
		}
		matches := true
		for _, term := range terms {
			if !slices.ContainsFunc(fields, func(field string) bool { return strings.Contains(field, term) }) {
				matches = false
				break
			}
		}
		if matches {
			out.Entries = append(out.Entries, e)
		}
	}
	return out
}

// assembleExtension is the memory extension's entries in b as f takes them, the ledger's left out: the standing
// context, an Agent started outside a plan, the Inbox and the recall of the extension's entries read them alone,
// as they read its text before; the ledger reaches them in its own step (docs/assistant/health.md "Memory by scene").
func (s *Service) assembleExtension(ctx context.Context, f assembleFor, b memoryExtensionBatch) assembled {
	if f.Role == assembleStanding {
		b = b.standingOnly()
	}
	all, info := s.memorySources(ctx, nil, b)
	if len(all) == 0 {
		return assembled{}
	}
	f.ExtensionStanding = b.standingBudget(s.memoryExtensionStandingBytes(ctx))
	return assembleEntries(all, f, info)
}

// extensionMemoryBatch is the memory extension's entries for one of the owner's own assemblies; none without a source.
// The callers check the receiver may see personal entries before any of them goes anywhere.
func (s *Service) extensionMemoryBatch(ctx context.Context) memoryExtensionBatch {
	if s.memoryExtension == nil {
		return memoryExtensionBatch{}
	}
	return s.memoryExtensionEntries(ctx, true)
}

// memoryExtensionCached is a source that can hand over what it has without waiting (memoryExtensionCache).
type memoryExtensionCached interface {
	CachedMemoryExtensionEntries(ctx context.Context) memoryExtensionBatch
}

// cachedExtensionMemoryBatch is extensionMemoryBatch without waiting for a read, for the standing context of an
// owner's message: what the source keeps for the current generation, or none until its read is done. A source that
// keeps nothing (a test's) answers at once anyway.
func (s *Service) cachedExtensionMemoryBatch(ctx context.Context) memoryExtensionBatch {
	if c, ok := s.memoryExtension.(memoryExtensionCached); ok {
		return c.CachedMemoryExtensionEntries(ctx)
	}
	return s.extensionMemoryBatch(ctx)
}

// mostImportantWithin are the last of entries (the assembler's order: the most important last) whose texts fit in
// most bytes together, in their order.
func mostImportantWithin(entries []proto.AssistantEntry, most int) []proto.AssistantEntry {
	start := len(entries)
	for i := len(entries) - 1; i >= 0; i-- {
		if most -= len(entries[i].Text); most < 0 {
			break
		}
		start = i
	}
	return entries[start:]
}

// ownersPersonal says whether conversation session on machine may be given what is about the owner: the owner's own
// assistant machine, not a guest's conversation.
func (s *Service) ownersPersonal(ctx context.Context, machine, session string) bool {
	if machine == "" || machine != s.settings(ctx).MachineID {
		return false
	}
	_, guest, err := s.guestOf(ctx, machine, session)
	return err == nil && !guest
}

// standingMemorySection is the snapshot section of the memory extension's standing entries that main-space
// conversation session on machine may use (its standing channel): "" when there are none, or it may not see the
// owner's personal entries.
func (s *Service) standingMemorySection(ctx context.Context, machine, session string) string {
	return s.standingMemorySectionWith(ctx, machine, session, nil)
}

func (s *Service) standingMemorySectionWith(ctx context.Context, machine, session string, dedup *memrecall.TurnDedup) string {
	// The cheap checks first: a guest's conversation or a work computer never takes the batch.
	if !s.ownersPersonal(ctx, machine, session) {
		return ""
	}
	b := s.cachedExtensionMemoryBatch(ctx).standingOnly()
	if len(b.Entries) == 0 {
		return ""
	}
	a := s.assembleExtension(ctx, s.assembleForConversation(ctx, session, assembleStanding), b)
	if len(a.Entries) == 0 {
		return ""
	}
	d := prompts.StandingMemory{Language: answerLanguage(s.hello(ctx).Locale)}
	for _, e := range a.Entries {
		dedup.Add(string(e.ID), normalizeMemoryLine(e.Text))
		d.Entries = append(d.Entries, prompts.MemoryEntry{Text: oneLine(prompts.ContextBody(e.Text))})
	}
	return prompts.RenderStandingMemory(d)
}

// withStandingMemory is snapshot with the standing memory section after it (standingMemorySection).
func (s *Service) withStandingMemory(ctx context.Context, machine, session, snapshot string) string {
	return s.withStandingMemoryWith(ctx, machine, session, snapshot, nil)
}

func (s *Service) withStandingMemoryWith(ctx context.Context, machine, session, snapshot string, dedup *memrecall.TurnDedup) string {
	return appendSnapshotSection(snapshot, s.standingMemorySectionWith(ctx, machine, session, dedup))
}

// agentStartMemory is the context block of the memory extension's entries an Agent started outside a plan carries
// on machine (an agent the assistant starts, a to-do handed to a new Agent): general entries query (what it is asked)
// bears on, only on the owner's own computer; never a sensitive one, as no confirmed plan named their categories.
func (s *Service) agentStartMemory(ctx context.Context, machine, query string) string {
	if machine == "" || machine != s.settings(ctx).MachineID {
		return ""
	}
	b := s.extensionMemoryBatch(ctx)
	if len(b.Entries) == 0 {
		return ""
	}
	a := s.assembleExtension(ctx, assembleFor{Role: assembleHandOff, Query: query}, b)
	if len(a.Entries) == 0 {
		return ""
	}
	return s.renderMemoryEntries(ctx, a)
}

// inboxMemoryContext is the Inbox helper's background block of the memory extension's entries for the item query
// (scene 5): general entries the item bears on, never a sensitive one, the most important within memoryInboxMax.
func (s *Service) inboxMemoryContext(ctx context.Context, query string) []prompts.ExtensionContext {
	b := s.extensionMemoryBatch(ctx)
	if len(b.Entries) == 0 {
		return nil
	}
	a := s.assembleExtension(ctx, assembleFor{Role: assembleInbox, Query: query}, b)
	entries := mostImportantWithin(a.Entries, memoryInboxMax)
	if len(entries) == 0 {
		return nil
	}
	lines := make([]string, 0, len(entries))
	for _, e := range entries {
		lines = append(lines, "- "+oneLine(prompts.ContextBody(e.Text)))
	}
	return []prompts.ExtensionContext{{Name: oneLine(strings.Join(b.Names, ", ")), Text: strings.Join(lines, "\n")}}
}

// recalledMemory is one of the memory extension's entries as a recall returns it.
type recalledMemory struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// resolveRecallProject determines the effective project filter (slug and optional KB display name) for a recall call:
// explicitProject always wins; when empty, a leader conversation falls back to its bound direction project while main
// chat and unbound sessions stay empty.
func (s *Service) resolveRecallProject(ctx context.Context, session, explicitProject string) (string, string) {
	var boundSlug, boundName string
	isLeader := s.isLeader(ctx, session)
	if isLeader {
		boundSlug, boundName = s.leaderBoundProject(ctx, session)
	}
	return memrecall.ResolveProject(explicitProject, isLeader, boundSlug, boundName)
}

// recallExtensionMemory recalls extension memory entries for session with an optional explicit project slug.
func (s *Service) recallExtensionMemory(ctx context.Context, session, tag, project string) []recalledMemory {
	return s.recallExtensionMemoryFor(ctx, session, tag, project, "")
}

// recallExtensionMemoryFor recalls extension memory entries for session (scene 2), applying visibility checks, unified
// project-scope filtering/boost (memrecall.EntryProjectMatch), existing recall sort keys, unchanged memoryRecallMax
// byte budget, and atomic per-turn deduplication via TurnRecallLedger.
func (s *Service) recallExtensionMemoryFor(ctx context.Context, session, tag, projectSlug, projectName string) []recalledMemory {
	b := s.extensionMemoryBatch(ctx)
	if len(b.Entries) == 0 {
		return nil
	}
	// Enforce visibility and category checks before scoring so hidden or sensitive entries never leak.
	a := s.assembleExtension(ctx, s.assembleForConversation(ctx, session, assembleRecall), b)
	if len(a.Entries) == 0 {
		return nil
	}
	terms := memrecall.UniqueQueryTerms(tag)
	normSlug := memrecall.NormalizeProject(projectSlug)
	hasActiveProject := normSlug != "" || strings.TrimSpace(projectName) != ""
	if len(terms) == 0 && !hasActiveProject {
		var out []recalledMemory
		s.live.turnRecall.SelectAndCommit(session, func(delivered func(string, string) bool, commit func(string, string)) {
			elig := make([]proto.AssistantEntry, 0, len(a.Entries))
			for _, e := range a.Entries {
				if !delivered(string(e.ID), normalizeMemoryLine(e.Text)) {
					elig = append(elig, e)
				}
			}
			for _, e := range mostImportantWithin(elig, memoryRecallMax) {
				commit(string(e.ID), normalizeMemoryLine(e.Text))
				out = append(out, recalledMemory{ID: string(e.ID), Text: e.Text})
			}
		})
		return out
	}
	byID := make(map[string]memoryExtensionEntry, len(b.Entries))
	for _, orig := range b.Entries {
		byID[memoryExtensionIDPrefix+orig.ID] = orig
	}
	type scored struct {
		entry        proto.AssistantEntry
		fullMatch    bool
		matchedTerms int
		score        int
		rank         int
		order        int
	}
	var candidates []scored
	for idx, e := range a.Entries {
		orig := byID[string(e.ID)]
		matchesProject := false
		if hasActiveProject {
			hasProjectScope, matchedProj := memrecall.EntryProjectMatch(orig.Tags, normSlug, projectName)
			if hasProjectScope && !matchedProj {
				continue
			}
			matchesProject = matchedProj
		}
		projectBoost := 0
		if matchesProject {
			projectBoost = memoryProjectRecallBoost
		}
		if len(terms) == 0 {
			candidates = append(candidates, scored{
				entry:     e,
				fullMatch: true,
				score:     orig.Rank + projectBoost,
				rank:      orig.Rank,
				order:     idx,
			})
			continue
		}
		matched, subjectHits, exactSubjectHits := memrecall.ScoreEntry(orig.Text, orig.Facet, orig.Tags, orig.Categories, terms)
		if matched == 0 {
			continue
		}
		candidates = append(candidates, scored{
			entry:        e,
			fullMatch:    matched == len(terms),
			matchedTerms: matched,
			score:        exactSubjectHits*40 + subjectHits*15 + matched*10 + orig.Rank + projectBoost,
			rank:         orig.Rank,
			order:        idx,
		})
	}
	if len(candidates) == 0 {
		return nil
	}
	slices.SortStableFunc(candidates, func(x, y scored) int {
		if x.fullMatch != y.fullMatch {
			if x.fullMatch {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(y.matchedTerms, x.matchedTerms); c != 0 {
			return c
		}
		if c := cmp.Compare(y.score, x.score); c != 0 {
			return c
		}
		if c := cmp.Compare(y.rank, x.rank); c != 0 {
			return c
		}
		return cmp.Compare(y.order, x.order)
	})
	left := memoryRecallMax
	var out []recalledMemory
	s.live.turnRecall.SelectAndCommit(session, func(delivered func(string, string) bool, commit func(string, string)) {
		for _, c := range candidates {
			id, norm := string(c.entry.ID), normalizeMemoryLine(c.entry.Text)
			if delivered(id, norm) || len(c.entry.Text) > left {
				continue
			}
			left -= len(c.entry.Text)
			commit(id, norm)
			out = append(out, recalledMemory{ID: id, Text: c.entry.Text})
			if left == 0 {
				break
			}
		}
	})
	return out
}
