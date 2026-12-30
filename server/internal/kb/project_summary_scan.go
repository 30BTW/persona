package kb

import (
	"context"
	"errors"
	"time"
)

func eligibleProjectSummary(p *Project) bool {
	return p.Live() && p.Status != "ignored" && !p.referenceOnly() && !p.LocalOnly && len(p.SensitiveCategories) == 0
}

// ReconcileProjectSummaries checks file stamps before reading project metadata or summary bytes.
// The maintenance lane holds the disk lock. User edits can proceed between individual projects.
func (e *Engine) ReconcileProjectSummaries(ctx context.Context) {
	s := e.Store
	if s.ReadOnly() || !s.recordEvents() {
		return
	}
	slugs, err := s.entityIDs(KindProject)
	if err != nil {
		e.logf("listing projects for summary receipts: %v", err)
		return
	}
	now := e.now()
	for _, slug := range slugs {
		if ctx.Err() != nil {
			return
		}
		if slug == "" || SafeID(slug) != slug {
			continue
		}
		if err := e.checkProjectSummary(slug, now); err != nil && !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrInvalidProjectSource) {
			e.logf("project %s: checking summary receipt: %v", slug, err)
		}
	}
}

func (e *Engine) checkProjectSummary(slug string, now time.Time) error {
	s := e.Store
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	stamp := statFile(s.path(KindProject, slug, "summary.md"))
	if !stamp.ok || stamp == e.summaryScans[slug] || now.Sub(time.Unix(0, stamp.mod)) < 10*time.Second {
		return nil
	}
	_, status, err := s.republishProjectSummary(slug, stamp)
	if err == nil && (status == SummaryRepublished || status == SummaryRepublishExisting || status == SummaryRepublishEmpty) {
		if e.summaryScans == nil {
			e.summaryScans = make(map[string]fileTime)
		}
		e.summaryScans[slug] = stamp
	}
	return err
}
