package book

import dc "github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchcontrol"

// ReworkReviews projects the review ledger onto the dispatch rework ladder's
// review view, so the root package only passes the cycle boundary.
func (v Supervision) ReworkReviews() func(int) dc.ReworkReview {
	return func(i int) dc.ReworkReview {
		r := v.Reviews[i]
		return dc.NewReworkReview(r.Verdict, r.ReworkKind, r.QualityDefect, r.Round, r.At, r.Checks)
	}
}
