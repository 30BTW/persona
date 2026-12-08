package assistant

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Memory-extension source (#13586): extmgr reads memory_sources, memoryExtensionBatchOf maps pages, and the cache serves standing, dispatch, Inbox and recall assemblies.

// memorySourceReader is the extensions' manager as the memory source reads it.
type memorySourceReader interface {
	MemorySourceReads(ctx context.Context, b extmgr.MemoryReadBounds) []extmgr.MemorySourceRead
	MemorySourcesGeneration() uint64
}

var _ memorySourceReader = (*extmgr.Manager)(nil)

const (
	memoryExtensionFresh = memrecall.CacheFresh
	memoryExtensionRetry = memrecall.CacheRetryBase
	// memoryRecallMax is the most bytes of the memory extension's entries one recall returns, the most important first; memoryInboxMax the most the Inbox's helper is given, as much as an extension's Inbox context was.
	memoryRecallMax = 3072
	memoryInboxMax  = 1 << 10
	// memoryProjectRecallBoost is added to the recall score of entries matching the active project scope.
	memoryProjectRecallBoost = 200
)

// memoryExtensionCache is the memoryExtensionSource of the extensions' manager, delegating stale-while-revalidate caching and bounded retry backoff (10s -> 20s -> 30s, 15m stale cap) to memrecall.BatchCache.
type memoryExtensionCache struct {
	r    memorySourceReader
	now  func() time.Time
	logf func(string, ...any)
	once sync.Once
	bc   *memrecall.BatchCache[memoryExtensionBatch]
}

// memoryExtensionWait is the longest an assembly waits for a read when it has no batch of the current generation.
const memoryExtensionWait = 3 * time.Second

// errMemorySourcesSlow: the memory sources did not answer within memoryExtensionWait; the read goes on for the next assembly.
var errMemorySourcesSlow = errors.New("the memory sources did not answer in time")

// setMemorySources makes the extensions' manager e the memory extension's source when it reads memory sources.
func (s *Service) setMemorySources(e any) {
	if r, ok := e.(memorySourceReader); ok {
		s.memoryExtension = &memoryExtensionCache{r: r, logf: s.logf}
	}
}

func (c *memoryExtensionCache) cache() *memrecall.BatchCache[memoryExtensionBatch] {
	c.once.Do(func() {
		c.bc = memrecall.NewBatchCache(
			func(ctx context.Context) (memoryExtensionBatch, bool) {
				b, failed, dropped := memoryExtensionMergeReported(c.r.MemorySourceReads(ctx, memoryReadBounds()))
				if len(dropped) > 0 && c.logf != nil {
					c.logf("memory: ignored invalid applicability dimensions (entries kept): %s", memoryapp.FormatDrops(dropped))
				}
				return b, failed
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

// memoryExtensionMerge merges sources' reads, dropping duplicate ids (the first wins). A failed source contributes no entries and marks failed; an untagged source's entries move to entryTrackUnknown.
func memoryExtensionMerge(reads []extmgr.MemorySourceRead) (memoryExtensionBatch, bool) {
	b, failed, _ := memoryExtensionMergeReported(reads)
	return b, failed
}

// memoryExtensionMergeReported also returns source-prefixed semantic drops for the summary log; wire JSON drops were logged by extmgr.
func memoryExtensionMergeReported(reads []extmgr.MemorySourceRead) (memoryExtensionBatch, bool, map[string]int) {
	out := memoryExtensionBatch{Tagged: true}
	var semantic map[string]int
	failed := false
	seen := map[string]bool{}
	for _, r := range reads {
		if r.Err != nil {
			failed = true
			continue
		}
		b, drops := memoryExtensionBatchOfReported(r.Pages)
		out.Drops = memoryapp.MergeDrops(out.Drops, memoryapp.PrefixDrops(r.Extension, r.Drops))
		sourceDrops := memoryapp.PrefixDrops(r.Extension, drops)
		semantic = memoryapp.MergeDrops(semantic, sourceDrops)
		out.Drops = memoryapp.MergeDrops(out.Drops, sourceDrops)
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
			e.Source = r.Extension
			out.Entries = append(out.Entries, e)
			added = true
		}
		if added && r.Name != "" {
			out.Names = append(out.Names, r.Name)
		}
	}
	return out, failed, semantic
}

// standingOnly is b with its standing entries only: only those are meant for a standing channel; the others come in by relevance in a recall, a hand-off or the Inbox.
func (b memoryExtensionBatch) standingOnly() memoryExtensionBatch {
	out := memoryExtensionBatch{Tagged: b.Tagged, Names: b.Names, StandingBytes: b.StandingBytes, Drops: b.Drops}
	for _, e := range b.Entries {
		if e.Standing {
			out.Entries = append(out.Entries, e)
		}
	}
	return out
}

// assembleExtension assembles only b's extension entries under f; the ledger is assembled separately.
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

// extensionMemoryBatch is the memory extension's entries for one of the owner's own assemblies; none without a source. The callers check the receiver may see personal entries before any of them goes anywhere.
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

// cachedExtensionMemoryBatch is extensionMemoryBatch without waiting for a read, for the standing context of an owner's message: what the source keeps for the current generation, or none until its read is done. A source that keeps nothing (a test's) answers at once anyway.
func (s *Service) cachedExtensionMemoryBatch(ctx context.Context) memoryExtensionBatch {
	if c, ok := s.memoryExtension.(memoryExtensionCached); ok {
		return c.CachedMemoryExtensionEntries(ctx)
	}
	return s.extensionMemoryBatch(ctx)
}

// ownersPersonal says whether session on machine is the owner's own non-guest conversation.
func (s *Service) ownersPersonal(ctx context.Context, machine, session string) bool {
	if machine == "" || machine != s.settings(ctx).MachineID {
		return false
	}
	_, guest, err := s.guestOf(ctx, machine, session)
	return err == nil && !guest
}

// standingMemorySection renders session's standing extension entries, or "" when none/owner-personal is not allowed.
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
	s.journalMemory(ctx, session, "", "standing", a.Entries)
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

// agentStartMemory is the context block of the memory extension's entries an Agent started outside a plan carries on machine (an agent the assistant starts, a to-do handed to a new Agent): general entries query (what it is asked) bears on, only on the owner's own computer; never a sensitive one, as no confirmed plan named their categories.
func (s *Service) agentStartMemory(ctx context.Context, machine, query string) string {
	if machine == "" || machine != s.settings(ctx).MachineID {
		return ""
	}
	b := s.extensionMemoryBatch(ctx)
	if len(b.Entries) == 0 {
		return ""
	}
	f := assembleFor{Role: assembleHandOff, Query: query}
	s.checkMemoryApplicability(ctx, &f, "", "worker", "")
	a := s.assembleExtension(ctx, f, b)
	if len(a.Entries) == 0 {
		return ""
	}
	s.journalMemory(ctx, "", "worker", "agent_start", a.Entries)
	return s.renderMemoryEntries(ctx, a)
}

// inboxMemoryContext is the Inbox helper's background block of the memory extension's entries for the item query (scene 5): general entries the item bears on, never a sensitive one, the most important within memoryInboxMax.
func (s *Service) inboxMemoryContext(ctx context.Context, query string) []prompts.ExtensionContext {
	b := s.extensionMemoryBatch(ctx)
	if len(b.Entries) == 0 {
		return nil
	}
	f := assembleFor{Role: assembleInbox, Query: query}
	s.checkMemoryApplicability(ctx, &f, "", "background", "")
	a := s.assembleExtension(ctx, f, b)
	entries := memoryapp.MostImportantWithin(a.Entries, memoryInboxMax)
	if len(entries) == 0 {
		return nil
	}
	s.journalMemory(ctx, "", "background", "inbox", entries)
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
	// Extension is assembly-only provenance for the H2 journal, never rendered.
	Extension string `json:"-"`
}

// resolveRecallProject determines the effective project filter (slug and optional KB display name) for a recall call: explicitProject always wins; when empty, a leader conversation falls back to its bound direction project while main chat and unbound sessions stay empty.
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

// recallExtensionMemoryFor recalls extension memory entries for session (scene 2), applying visibility checks, unified project-scope filtering/boost (memrecall.EntryProjectMatch), existing recall sort keys, unchanged memoryRecallMax byte budget, and atomic per-turn deduplication via TurnRecallLedger.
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
			for _, e := range memoryapp.MostImportantWithin(elig, memoryRecallMax) {
				commit(string(e.ID), normalizeMemoryLine(e.Text))
				out = append(out, recalledMemory{ID: string(e.ID), Text: e.Text, Extension: e.MemoryExtension})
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
			out = append(out, recalledMemory{ID: id, Text: c.entry.Text, Extension: c.entry.MemoryExtension})
			if left == 0 {
				break
			}
		}
	})
	return out
}
