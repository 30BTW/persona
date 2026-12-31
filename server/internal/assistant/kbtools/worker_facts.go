package kbtools

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

// WorkerSearch receives the task and project only from the authenticated fleet
// session. It checks who may see each result once, after the engine answers,
// and keeps the engine's order.
func (c *Component) WorkerSearch(authorize func(context.Context) (string, string), logf func(string, ...any)) knowledge.MemorySearch {
	return func(ctx context.Context, query string) ([]assistantwire.KBAgentMatch, string, bool) {
		if !memoryQueryAllowed(query) || c.host.OutwardReader(ctx) {
			return nil, "", false
		}
		start := time.Now()
		scope := workerScope{all: c.crossProjectSearch(ctx)}
		timeout := semanticSearchTimeout
		if scope.all {
			timeout = memoryapp.SharedSearchTimeout
		}
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		task, project := authorize(ctx)
		if task == "" || ctx.Err() != nil {
			return nil, "", false
		}
		scope.project = project
		e, err := c.host.Knowledge(ctx)
		if err != nil || e == nil || e.Store == nil || project != "" && !workerProject(e, project) {
			return nil, "", false
		}
		var ids []proto.AssistantEntryID
		var counts workerRecallCounts
		defer func() {
			logf("worker memory at=%s task=%q ids=%q elapsed=%s merged=%d project_denied=%d verified=%d",
				start.UTC().Format(time.RFC3339Nano), task, ids, time.Since(start),
				counts.merged, counts.projectDenied, counts.verified)
		}()
		entries, ok := c.readSharedFacts(ctx, strings.TrimSpace(query), scope)
		if !ok {
			return nil, "unavailable", false
		}
		id, p := authorize(ctx)
		allowed := id == task && p == project && !c.host.OutwardReader(ctx) && (!scope.all || c.crossProjectSearch(ctx))
		if ctx.Err() != nil {
			return nil, "unavailable", false
		}
		if !allowed || project != "" && !workerProject(e, project) {
			return nil, "", false
		}
		facts := scope.visible(e, entries, &counts)
		if len(facts) == 0 {
			return nil, "empty", false
		}
		note := i18n.T(c.host.Lang(ctx), "assistant-settings_tool.agent_memory_notice")
		rows := make([]assistantwire.KBAgentMatch, 0, len(facts))
		for _, fact := range facts {
			text := memoryapp.FactLine(fact.Assistant("").Text)
			if len(fact.projects) > 0 {
				text = "[project:" + strings.Join(fact.projects, ", project:") + "] " + text
			} else if scope.all {
				// Say so, or the worker could take a general note for its own project's.
				text = "[no project] " + text
			}
			row := assistantwire.KBAgentMatch{Kind: "memory", ID: proto.AssistantEntryID(fact.ID()), Text: text, Note: note}
			if at := fact.SourceTime(); !at.IsZero() {
				row.UpdatedAt = &at
			}
			ids = append(ids, row.ID)
			rows = append(rows, row)
		}
		return rows, "ok", false
	}
}

func workerProject(e *kb.Engine, slug string) bool {
	if slug == "" || kb.SafeID(slug) != slug {
		return false
	}
	p, ok, err := e.Store.ProjectStrict(slug)
	return err == nil && ok && p.Slug == slug && !p.LocalOnly && p.Mode != "reference-only" && p.Live() && p.Status != "ignored" && len(p.SensitiveCategories) == 0
}

// WorkerProjectAllowed reports whether slug is a live, non-sensitive project
// that worker memory may use. It is the same gate the handoff and worker
// search paths apply.
func WorkerProjectAllowed(e *kb.Engine, slug string) bool { return workerProject(e, slug) }

func workerDocument(e *kb.Engine, ref string) *kb.Item {
	kind, id, ok := retainedSourceEntity(ref)
	if !ok || kind != kb.KindDoc || !strings.HasPrefix(ref, "shared:") || kb.SafeID(id) != id || e.ArchiveHidden(kind, id) {
		return nil
	}
	doc, found, err := e.Store.ItemStrict(kind, id)
	if err != nil || !found || doc.ID != id || !kb.MatchesRememberSource(doc, ref) {
		return nil
	}
	return doc
}

// A batch may contain many results for one project.
type projectChecks map[string]func(string) (time.Time, bool)

func (checks projectChecks) verify(e *kb.Engine, ref, text string) (time.Time, bool) {
	kind, id, ok := kb.SummarySourceEntity(ref)
	if !ok || kind != kb.KindProject {
		return time.Time{}, true
	}
	if checks[id] == nil {
		checks[id] = e.Store.ProjectFactCheck(id)
	}
	return checks[id](text)
}

// Only aggregate counts reach the journal. Never log queries or rejected text.
type workerRecallCounts struct {
	merged, projectDenied, verified int
}

// readSharedFacts returns the engine's shared candidates in its own order.
// Search and handoff then apply the same workerScope to them.
func (c *Component) readSharedFacts(ctx context.Context, query string, scope workerScope) ([]memoryapp.Entry, bool) {
	reader, ok := c.memorySource.(memorySearchReader)
	if !ok || !reader.PrimaryMemoryConfigured() {
		return nil, false
	}
	params := wire.MemoryEntriesParams{Query: query, Layers: []string{"fact"}, AllSharedProjects: scope.all}
	if !scope.all && scope.project != "" {
		params.Projects = []string{scope.project}
	}
	// The handoff opening read owns a deadline without a named scope:
	// its caller deadline is exempt from both shared and scope failure counts.
	merged, ok := mergePrimaryRecall(ctx, primaryFactReads(ctx, reader, params, false, extwire.MemoryTimeoutScopeUnspecified, scope.project), true)
	return merged.Entries(), ok && ctx.Err() == nil
}

// HandoffFacts runs before a worker session exists. The dispatch host owns
// the task grant and rechecks it after the bounded read.
func (c *Component) HandoffFacts(ctx context.Context, query, project, lang string, authorize func(context.Context) bool) []proto.AssistantEntry {
	rows, _ := c.PrepareHandoff(ctx, query, project, lang, authorize)
	return rows
}

// PrepareHandoff keeps the live grant separate from the bounded provider read.
// Every launch attempt validates the selected sources without querying the
// provider again or relying on the already expired read context.
func (c *Component) PrepareHandoff(ctx context.Context, query, project, lang string, authorize func(context.Context) bool) ([]proto.AssistantEntry, func(context.Context) bool) {
	return c.prepareHandoff(ctx, query, project, lang, authorize, BeginWorkerHandoff())
}

func (c *Component) prepareHandoff(ctx context.Context, query, project, lang string, authorize func(context.Context) bool, trace *handoffTrace) ([]proto.AssistantEntry, func(context.Context) bool) {
	trace.outcome = "todo_denied"
	ctx, cancel := context.WithTimeout(ctx, memoryapp.HandoffReadTimeout)
	defer cancel()
	if !memoryQueryAllowed(query) || c.host.OutwardReader(ctx) || !authorize(ctx) {
		if !memoryQueryAllowed(query) {
			trace.outcome = "query_denied"
		} else if c.host.OutwardReader(ctx) {
			trace.outcome = "outward_reader"
		}
		return nil, nil
	}
	query = stripQuotedReply(query)
	e, err := c.host.Knowledge(ctx)
	if err != nil || e == nil || e.Store == nil {
		trace.outcome = "knowledge_unavailable"
		return nil, nil
	}
	if project != "" && !workerProject(e, project) {
		trace.outcome = "project_denied"
		return nil, nil
	}
	source, versioned := c.memorySource.(interface{ MemorySourcesGeneration() uint64 })
	var generation uint64
	if versioned {
		generation = source.MemorySourcesGeneration()
	}
	scope := workerScope{project: project}
	entries, ok := c.readSharedFacts(ctx, query, scope)
	if !ok || !authorize(ctx) || project != "" && !workerProject(e, project) || ctx.Err() != nil {
		switch {
		case ctx.Err() == context.DeadlineExceeded:
			trace.outcome = "timeout"
		case ctx.Err() != nil:
			trace.outcome = "cancelled"
		case !ok:
			trace.outcome = "read_unavailable"
		default:
			trace.outcome = "grant_changed"
		}
		return nil, nil
	}
	trace.outcome = "prepared"
	facts := memoryEntries(scope.visible(e, entries, &trace.counts))
	rows := memoryapp.SharedOpening(facts, lang)
	trace.selected = len(rows)
	if len(rows) == 0 {
		trace.outcome = trace.emptyReason()
		return nil, nil
	}
	selected := make(map[proto.AssistantEntryID]bool, len(rows))
	for _, row := range rows {
		selected[row.ID] = true
	}
	var selectedFacts []memoryapp.Entry
	for _, fact := range facts {
		if selected[fact.Assistant(lang).ID] {
			selectedFacts = append(selectedFacts, fact)
		}
	}
	return rows, func(send context.Context) bool {
		if send.Err() != nil || c.host.OutwardReader(send) || !authorize(send) || project != "" && !workerProject(e, project) {
			return false
		}
		visible := scope.visible(e, selectedFacts, &workerRecallCounts{})
		return send.Err() == nil && len(visible) == len(selectedFacts) && (!versioned || source.MemorySourcesGeneration() == generation)
	}
}
