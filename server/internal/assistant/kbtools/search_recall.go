package kbtools

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extmgr/memoryhost"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/kbrel"
	"github.com/nwverse/persona/server/internal/kbwire"
)

const semanticSearchTimeout = memoryapp.SearchTimeout

type memoryPersonalKey struct{}

func WithMemoryPersonal(ctx context.Context, allowed bool) context.Context {
	return context.WithValue(ctx, memoryPersonalKey{}, allowed)
}

func memoryPersonal(ctx context.Context) bool {
	allowed, ok := ctx.Value(memoryPersonalKey{}).(bool)
	return !ok || allowed
}

type memorySearchReader interface {
	PrimaryMemoryConfigured() bool
	PrimaryMemorySceneReads(ctx context.Context, bounds extmgr.MemoryReadBounds, scene wire.MemoryEntriesParams, includeAssistantOnly bool) []extmgr.MemorySourceRead
}

type guestMemoryKey struct{}
type memoryProjectKey struct{}

// WithMemoryProject binds an authenticated direction to its knowledge project.
func WithMemoryProject(ctx context.Context, project string) context.Context {
	if project == "" {
		return ctx
	}
	return context.WithValue(ctx, memoryProjectKey{}, project)
}

// WithGuestMemory binds the scope to a host-authenticated guest session,
// never to a model argument. No raw session ID leaves the host.
func WithGuestMemory(ctx context.Context, session string) context.Context {
	if session == "" {
		return ctx
	}
	return context.WithValue(ctx, guestMemoryKey{}, fmt.Sprintf("guest-%.16x", sha256.Sum256([]byte(session))))
}

func guestPartition(ctx context.Context) string {
	caller := kbrel.CallerFromContext(ctx)
	id, _ := ctx.Value(guestMemoryKey{}).(string)
	if caller == nil || !caller.Known || !caller.Guest || id == "" || strings.HasPrefix(caller.Space, "guest-") {
		return ""
	}
	if caller.Space != "" && caller.Space != "main" {
		return caller.Space
	}
	return id
}

// Disabled and denied sources are outside the requested search. A configured
// source that failed cannot be represented as a successful empty response.
type recallStatus struct {
	err              error
	denied, disabled bool
}

var (
	recallFailed   = recallStatus{err: kb.ErrSearchIncomplete}
	recallTimeout  = recallStatus{err: context.DeadlineExceeded}
	recallDenied   = recallStatus{denied: true}
	recallDisabled = recallStatus{disabled: true}
	recallComplete = recallStatus{}
)

func (s recallStatus) failed() bool { return s.err != nil }

// searchSceneReader keeps automatic recall's caller scene and visibility
// checks. Explicit searches must reject a provider budget cut before the
// automatic context window can trim the response to a successful prefix.
type searchSceneReader struct {
	memorySearchReader
	status recallStatus
}

func (r *searchSceneReader) PrimaryMemorySceneReads(ctx context.Context, bounds extmgr.MemoryReadBounds, params wire.MemoryEntriesParams, private bool) []extmgr.MemorySourceRead {
	bounds.TimeoutScope = extwire.MemoryTimeoutScopeSearch
	reads := r.memorySearchReader.PrimaryMemorySceneReads(ctx, bounds, params, private)
	for _, read := range reads {
		if errors.Is(read.Err, memoryhost.ErrReadNotGranted) && len(reads) == 1 {
			r.status = recallDenied
		}
		if errors.Is(read.Err, context.DeadlineExceeded) {
			r.status = recallTimeout
		}
	}
	return reads
}

func (c *Component) searchRecall(ctx context.Context, e *kb.Engine, query, kind string, messages bool) ([]assistantwire.KBSemanticMatch, recallStatus) {
	caller := kbrel.CallerFromContext(ctx)
	guest := guestPartition(ctx)
	if guest == "" && (c.host.OutwardReader(ctx) || !memoryPersonal(ctx) || caller != nil && (!caller.Known || caller.Guest || strings.HasPrefix(caller.Space, "guest-"))) {
		return nil, recallDenied
	}
	reader, ok := c.memorySource.(memorySearchReader)
	if !ok || !reader.PrimaryMemoryConfigured() {
		return nil, recallDisabled
	}
	query = memoryapp.TurnEntityQuery(query)
	query = strings.TrimSpace(query)
	if !memoryQueryAllowed(query) {
		return nil, recallDenied
	}
	// Search only the user's own words; an all-quote message keeps the original.
	query = stripQuotedReply(query)
	space := ""
	if guest != "" {
		space = guest
	} else if caller != nil {
		space = caller.Space
	}
	// The private read requires an explicit personal-memory grant and a known caller.
	personal, _ := ctx.Value(memoryPersonalKey{}).(bool)
	includeAssistantOnly := guest == "" && personal && caller != nil && (space == "" || space == "main")
	readCtx, cancel := context.WithTimeout(ctx, semanticSearchTimeout)
	defer cancel()
	params := wire.MemoryEntriesParams{Query: query, Space: space}
	if project, _ := ctx.Value(memoryProjectKey{}).(string); guest == "" && project != "" {
		params.Projects = []string{project}
	}
	if readCtx.Err() != nil {
		return nil, recallTimeout
	}
	versioned, hasGeneration := reader.(interface{ MemorySourcesGeneration() uint64 })
	var generation uint64
	if hasGeneration {
		generation = versioned.MemorySourcesGeneration()
	}
	eligible := kind == "" && messages && CanReadProjectWorkspaces(ctx)
	reuse := eligible && len(params.Projects) == 1
	if eligible && !reuse && c.callerAuthority != nil {
		if facts, err := c.callerAuthority.RetireCallerFacts(readCtx); err == nil && facts.isMain {
			readCtx = WithOwnerMain(readCtx, nil)
			reuse = true
		}
	}
	// Both paths use the search budget and the same provider generation fence.
	source := &searchSceneReader{memorySearchReader: reader}
	var entries []memoryapp.Entry
	var completed bool
	if reuse {
		facts := semanticMainFacts(readCtx, c.sessionPlaces, e, source, query, personal)
		entries, completed = facts.entries, facts.completed
	} else {
		bounds := extmgr.DefaultMemoryReadBounds()
		bounds.MaxPages = 0
		reads := source.PrimaryMemorySceneReads(readCtx, bounds, params, includeAssistantOnly)
		merged, ok := mergePrimaryRecall(readCtx, reads, false)
		entries, completed = merged.Entries(), ok
	}
	if readCtx.Err() != nil {
		return nil, recallTimeout
	}
	if source.status != recallComplete {
		return nil, source.status
	}
	if !completed {
		return nil, recallFailed
	}
	if space == "main" {
		space = ""
	}
	var chatSources map[kbwire.SourceID]string
	var todoCache map[string]int
	var todoState func(string) int
	if c.todoCheck && c.todoState != nil {
		todoState = func(ref string) int {
			if readCtx.Err() != nil {
				return memoryapp.TodoStateUnknown
			}
			if todoCache == nil {
				todoCache = make(map[string]int)
			}
			if state, ok := todoCache[ref]; ok {
				return state
			}
			state := c.todoState(readCtx, ref)
			todoCache[ref] = state
			return state
		}
	}
	var out []assistantwire.KBSemanticMatch
	for _, entry := range entries {
		picked := entry.Assistant("")
		if !entry.Searchable() || (c.todoCheck && !memoryapp.TodoWhenAllows(picked.When, todoState)) || picked.OriginSpace != space && !(space == "" && picked.OriginSpace == "main") {
			continue
		}
		if !reuse && !entry.AllSources(func(src string) bool {
			if guest != "" {
				if scope, scoped := ScopeOf(ctx); scoped && scope.SkipPath(e)(src) {
					return false
				}
				if !kb.SearchPathMatches(src, kind, messages) {
					return false
				}
			}
			return searchSourceMatches(src, kind, space, messages) && visibleRecallEntry(readCtx, e, src, picked.Text, &chatSources)
		}) {
			continue
		}
		match := assistantwire.KBSemanticMatch{Engine: picked.MemoryExtension, ID: picked.ID, Text: picked.Text}
		out = append(out, match)
	}
	if readCtx.Err() != nil {
		return nil, recallTimeout
	}
	if hasGeneration && versioned.MemorySourcesGeneration() != generation {
		return nil, recallFailed
	}
	return out, recallComplete
}

func searchSourceMatches(ref, kind, space string, messages bool) bool {
	if sourceKind, _, ok := kb.SummarySourceEntity(ref); ok {
		return space == "" && (kind == "" || kind == sourceKind)
	}
	if note, ok := strings.CutPrefix(ref, "external:"); ok {
		return kind == "" && space == "" && messages && safeOpaqueSegment(note)
	}
	if isHexDigest(ref) {
		return space == "" && messages && (kind == "" || kind == kb.KindChat)
	}
	if kb.SearchPathMatches(ref, kind, messages) {
		return true
	}
	sourceKind, _, ok := retainedSourceEntity(ref)
	return ok && (kind == "" || sourceKind == kind) && (messages || sourceKind != kb.KindChat)
}

func searchChatSources(ctx context.Context, e *kb.Engine) map[kbwire.SourceID]string {
	bySource := make(map[kbwire.SourceID]string)
	if e == nil || e.Store == nil {
		return bySource
	}
	chats, err := e.Store.ChatsContext(ctx)
	if err != nil {
		return bySource
	}
	for _, chat := range chats {
		if chat.Source != "" && chat.SourceID != "" {
			bySource[kb.ChatRetainSourceID(chat)] = chat.ID
		}
	}
	return bySource
}

func searchChatSourceNotSensitive(e *kb.Engine, id, ref string) bool {
	if e == nil || e.Store == nil || e.ArchiveHidden(kb.KindChat, id) || id == "" || kb.SafeID(id) != id {
		return false
	}
	chat, found, err := e.Store.ChatStrict(id)
	return err == nil && found && (ref == "" || string(kb.ChatRetainSourceID(chat)) == ref) && len(chat.SensitiveCategories) == 0 && !kb.AutomatedFeed(chat)
}

// retainedSourceEntity resolves the coordinate of a retained document or backfill chunk to its local entity.
func retainedSourceEntity(ref string) (kind, id string, ok bool) {
	if id, ok := strings.CutPrefix(ref, "remember-"); ok {
		return kb.KindDoc, id, safeOpaqueSegment(id)
	}
	if id, ok := strings.CutPrefix(ref, "person:"); ok {
		return kb.KindPerson, id, safeOpaqueSegment(id)
	}
	if entity, ok := strings.CutPrefix(ref, "entity:"); ok {
		kind, id, found := strings.Cut(entity, ":")
		return kind, id, found && assistantwire.KBEntityKind(kind).Valid() && safeOpaqueSegment(id) && !strings.Contains(id, ":")
	}
	if rest, shared := strings.CutPrefix(ref, "shared:"); shared {
		digest, id, ok := strings.Cut(rest, ":")
		if !ok {
			id = digest
		}
		return kb.KindDoc, id, safeOpaqueSegment(id) && !strings.Contains(id, ":") && (!ok || len(digest) == 24)
	}
	return "", "", false
}

func safeOpaqueSegment(value string) bool {
	trimmed := strings.TrimSpace(value)
	return trimmed != "" && trimmed == value && !strings.ContainsAny(trimmed, `/\`) && !strings.Contains(trimmed, "..")
}

func isHexDigest(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, r := range value {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F') {
			return false
		}
	}
	return true
}

func searchSourceNotSensitive(e *kb.Engine, ref string) bool {
	if e == nil {
		return false
	}
	if kind, id, ok := kb.SummarySourceEntity(ref); ok {
		return searchEntityVisible(e, kind, id)
	}
	if kind, id, ok := retainedSourceEntity(ref); ok {
		if kind == kb.KindDoc && !strings.HasPrefix(ref, "entity:") {
			doc, found, err := e.Store.ItemStrict(kind, id)
			return err == nil && found && !e.ArchiveHidden(kind, id) && doc.ID == id && kb.MatchesRememberSource(doc, ref) && len(doc.SensitiveCategories) == 0 && !kb.DocSensitive(kb.SensitivityOfItem(doc))
		}
		return searchEntityVisible(e, kind, id)
	}
	sensitive, category, exists := e.EntitySensitivityFromRel(ref)
	if kb.SearchPathMatches(ref, "", true) && !exists {
		return false
	}
	return !kb.DocSensitive(sensitive, category)
}

// searchEntityVisible hides what the owner deleted or marked sensitive after the engine stored it.
func searchEntityVisible(e *kb.Engine, kind, id string) bool {
	if kind == kb.KindProject && !workerProject(e, id) {
		return false
	}
	sensitive, category, exists := e.EntitySensitivity(kind, id)
	return exists && !kb.DocSensitive(sensitive, category)
}

// visibleRecallEntry applies the same chat noise and source checks to search and automatic facts.
func visibleRecallEntry(ctx context.Context, e *kb.Engine, ref, text string, chats *map[kbwire.SourceID]string) bool {
	// Incremental messages use a digest. Older archive imports can name
	// the same chat by entity or by path. Keep curated summaries separate.
	if isHexDigest(ref) {
		if *chats == nil {
			*chats = searchChatSources(ctx, e)
		}
		return searchChatSourceNotSensitive(e, (*chats)[kbwire.SourceID(ref)], ref) && !kb.AutomatedStatus(text)
	}
	if !searchSourceNotSensitive(e, ref) {
		return false
	}
	kind, id, _ := retainedSourceEntity(ref)
	if rel, ok := strings.CutPrefix(ref, kb.KindChat+"/"); ok {
		chat, file, _ := strings.Cut(rel, "/")
		if strings.HasPrefix(file, "messages/") {
			kind, id = kb.KindChat, chat
		}
	}
	return kind != kb.KindChat || searchChatSourceNotSensitive(e, id, "") && !kb.AutomatedStatus(text)
}
