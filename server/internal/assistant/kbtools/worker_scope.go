package kbtools

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/kb"
)

// workerScope is what one task may see: shared facts of its own project, or of
// every shared project with all.
type workerScope struct {
	project string
	all     bool
}

type workerFact struct {
	memoryapp.Entry
	projects []string
}

// WithWorkerCrossProjectSearch installs the live, default-off permission for active searches only.
func WithWorkerCrossProjectSearch(enabled func(context.Context) bool) Option {
	return func(c *Component) { c.workerCrossProject = enabled }
}

func (c *Component) crossProjectSearch(ctx context.Context) bool {
	return c.workerCrossProject != nil && c.workerCrossProject(ctx)
}

// visible keeps the facts the worker may see, in order. Sources are resolved
// from live host state: provider subjects and locations never grant a project.
func (scope workerScope) visible(ctx context.Context, lookup sessionPlaceLookup, e *kb.Engine, entries []memoryapp.Entry, counts *workerRecallCounts) []workerFact {
	counts.merged = len(entries)
	places := lookup.conversationPlaces(ctx, entries)
	withdrawn := map[string]func(string, time.Time) bool{}
	var out []workerFact
	for _, entry := range entries {
		var projects []string
		if !entry.AllSources(func(ref string) bool {
			conversation := strings.HasPrefix(ref, "conversation:")
			if conversation {
				ref = "project:" + places[conversationSource{entry.Assistant("").MemoryExtension, ref}].Project
			}
			from, ok := scope.source(e, ref)
			if !ok {
				return false
			}
			for _, slug := range from {
				if !conversation && withdrawn[slug] == nil {
					withdrawn[slug] = e.Store.RetiredDecisions(slug)
				}
				if !conversation && withdrawn[slug](entry.Assistant("").Text, entry.SourceTime()) {
					counts.projectDenied++
					return false
				}
				if !slices.Contains(projects, slug) {
					projects = append(projects, slug)
				}
			}
			return true
		}) || !scope.applies(entry, projects) {
			continue
		}
		if !scope.all {
			projects = nil // every result is the task's own project or general
		}
		out = append(out, workerFact{entry, projects})
	}
	counts.verified = len(out)
	return out
}

// source returns the projects behind one reference, and whether all of them,
// and the reference itself, are open to this worker now.
func (scope workerScope) source(e *kb.Engine, ref string) ([]string, bool) {
	open := func(slug string) bool {
		return (scope.all || slug == scope.project) && workerProject(e, slug) && !e.ArchiveHidden(kb.KindProject, slug)
	}
	if kind, id, ok := kb.SummarySourceEntity(ref); ok {
		return []string{id}, kind == kb.KindProject && open(id) && e.Store.HasProjectEvidence(id)
	}
	// Imported Markdown has no host document. The provider ledger enforces its
	// live visibility and purge state, but nothing names its project.
	if name, ok := strings.CutPrefix(ref, "external:"); ok {
		return nil, !scope.all && safeOpaqueSegment(name) && strings.HasSuffix(name, ".md") && !strings.Contains(name, ":") && !e.ArchiveHidden(kb.KindDoc, name)
	}
	doc := workerDocument(e, ref)
	if doc == nil {
		return nil, false
	}
	return doc.Projects, !slices.ContainsFunc(doc.Projects, func(slug string) bool { return !open(slug) })
}

func (scope workerScope) applies(entry memoryapp.Entry, projects []string) bool {
	if scope.all {
		return entry.SharedWorkerFact(projects)
	}
	var own []string
	if scope.project != "" {
		own = []string{scope.project}
	}
	return memoryapp.NewScene("", "", own, "").ForTask().Includes(entry) && entry.WorkerFact(scope.project)
}

func memoryEntries(facts []workerFact) []memoryapp.Entry {
	out := make([]memoryapp.Entry, 0, len(facts))
	for _, fact := range facts {
		out = append(out, fact.Entry)
	}
	return out
}
