package kbtools

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/kb"
)

type workerScope struct {
	project string
	all     bool
}

// WithWorkerCrossProjectSearch installs the live, default-off permission for active searches only.
func WithWorkerCrossProjectSearch(enabled func(context.Context) bool) Option {
	return func(c *Component) { c.workerCrossProject = enabled }
}

func (c *Component) crossProjectSearch(ctx context.Context) bool {
	return c.workerCrossProject != nil && c.workerCrossProject(ctx)
}

// Resolve every source from live host state on both passes. Neither provider
// subjects nor a location grant can introduce another project.
func (scope workerScope) check(checks projectChecks, e *kb.Engine, entry memoryapp.Entry, counts *workerRecallCounts) (memoryapp.Entry, []string, bool) {
	if !scope.all {
		checked, ok := checks.worker(e, entry, scope.project, counts)
		return checked, nil, ok
	}
	var projects []string
	add := func(slug string) bool {
		if slices.Contains(projects, slug) {
			return true
		}
		if !workerProject(e, slug) || e.ArchiveHidden(kb.KindProject, slug) || !e.Store.HasProjectEvidence(slug) {
			return false
		}
		projects = append(projects, slug)
		return true
	}
	text := entry.Assistant("").Text
	ok := entry.AllSources(func(ref string) bool {
		if kind, id, ok := kb.SummarySourceEntity(ref); ok {
			if kind != kb.KindProject || !add(id) {
				return false
			}
			stamp, valid := checks.verify(e, ref, text)
			entry = entry.AtObservation(stamp)
			if !valid && counts != nil {
				counts.projectDenied++
			}
			return valid
		}
		doc := workerDocument(e, ref)
		if doc == nil {
			return false
		}
		for _, slug := range doc.Projects {
			if !add(slug) {
				return false
			}
		}
		return true
	})
	return entry, projects, ok && entry.SharedWorkerFact(projects)
}
