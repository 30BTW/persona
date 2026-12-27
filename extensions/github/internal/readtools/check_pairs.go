package readtools

import (
	"cmp"
	"slices"
	"strings"
	"unicode"
)

// Commit statuses come from the combined status endpoint. The context
// is case-insensitive. Check runs have a different namespace and can
// only be paired inside a single publishing application.
type observedCheck struct {
	Source     string `json:"source"`
	Name       string `json:"name"`
	Publisher  int64  `json:"app_id,omitempty,string"`
	ID         int64  `json:"id,string"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion,omitempty"`
	Group      string `json:"group"`
}

func (r observedCheck) group() string {
	if r.Source == "commit_status" {
		switch r.Status {
		case "failure", "error":
			return "failed"
		case "success":
			return "passed"
		case "pending":
			return "pending"
		default:
			return "unknown"
		}
	}
	switch r.Status {
	case "queued", "waiting", "in_progress", "pending", "requested":
		return "pending"
	case "completed":
		switch r.Conclusion {
		case "success":
			return "passed"
		case "failure", "timed_out", "startup_failure":
			return "failed"
		case "action_required", "cancelled", "neutral", "skipped", "stale":
			return r.Conclusion
		}
	}
	return "unknown"
}

type checkTotals struct {
	Runs      int `json:"check_runs"`
	Statuses  int `json:"commit_statuses"`
	Passed    int `json:"passed"`
	Failed    int `json:"failed"`
	Pending   int `json:"pending"`
	Cancelled int `json:"cancelled"`
	Action    int `json:"action_required"`
	Stale     int `json:"stale"`
	Neutral   int `json:"neutral"`
	Skipped   int `json:"skipped"`
	Unknown   int `json:"unknown"`
}

func countChecks(rows []observedCheck) checkTotals {
	var out checkTotals
	for _, r := range rows {
		if r.Source == "check_run" {
			out.Runs++
		} else {
			out.Statuses++
		}
		switch r.group() {
		case "passed":
			out.Passed++
		case "failed":
			out.Failed++
		case "pending":
			out.Pending++
		case "cancelled":
			out.Cancelled++
		case "action_required":
			out.Action++
		case "neutral":
			out.Neutral++
		case "skipped":
			out.Skipped++
		case "stale":
			out.Stale++
		default:
			out.Unknown++
		}
	}
	return out
}

type checkKey struct {
	source, name string
	app          int64
}

func foldedContext(s string) string {
	return strings.Map(func(r rune) rune {
		smallest := r
		for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
			smallest = min(smallest, next)
		}
		return smallest
	}, s)
}

func (c observedCheck) key() checkKey {
	name := c.Name
	if c.Source == "commit_status" {
		name = foldedContext(name)
	}
	return checkKey{c.Source, name, c.Publisher}
}

type pairingSummary struct {
	Paired                 int `json:"paired"`
	Same                   int `json:"same"`
	Different              int `json:"other_changes"`
	BothFailed             int `json:"both_failed"`
	HeadFailedTargetPassed int `json:"head_failed_target_passed"`
	HeadPassedTargetFailed int `json:"head_passed_target_failed"`
	HeadOnly               int `json:"head_only"`
	TargetOnly             int `json:"target_only"`
	Ambiguous              int `json:"ambiguous_entries"`
	Unattributed           int `json:"unattributed_entries"`
}

type checkPair struct {
	Relation string         `json:"relation"`
	Head     *observedCheck `json:"head,omitempty"`
	Target   *observedCheck `json:"target,omitempty"`
}

func (p *pairingSummary) relate(a, b *observedCheck) string {
	p.Paired++
	switch {
	case a.Group == "failed" && b.Group == "passed":
		p.HeadFailedTargetPassed++
		return "head_failed_target_passed"
	case a.Group == "passed" && b.Group == "failed":
		p.HeadPassedTargetFailed++
		return "head_passed_target_failed"
	case a.Group == "failed" && b.Group == "failed":
		p.BothFailed++
		return "both_failed"
	case a.Status == b.Status && a.Conclusion == b.Conclusion:
		p.Same++
		return "same"
	default:
		p.Different++
		return "different"
	}
}

func (p checkPair) priority() int {
	if p.Head == nil {
		return 9
	}
	switch p.Head.Group {
	case "failed":
		return 0
	case "action_required":
		return 1
	case "unknown", "stale":
		return 2
	case "cancelled":
		return 3
	case "pending":
		return 4
	}
	if p.Target == nil {
		return 5
	}
	if p.Relation != "same" {
		return 6
	}
	return 7
}

func (p checkPair) included(section string) bool {
	switch section {
	case "all":
		return true
	case "attention":
		return p.priority() <= 4
	case "failed", "pending", "cancelled":
		return p.Head != nil && p.Head.Group == section
	case "unpaired":
		return p.Head == nil || p.Target == nil
	case "changes":
		return p.Head != nil && p.Target != nil &&
			(p.Head.Status != p.Target.Status || p.Head.Conclusion != p.Target.Conclusion)
	}
	return false
}

func (p checkPair) first() *observedCheck {
	if p.Head != nil {
		return p.Head
	}
	return p.Target
}

func pairChecks(head, target []observedCheck) (pairingSummary, []checkPair) {
	type matches struct{ head, target []*observedCheck }
	groups := map[checkKey]*matches{}
	for side, rows := range [][]observedCheck{head, target} {
		for _, r := range rows {
			r.Group = r.group()
			key := r.key()
			if groups[key] == nil {
				groups[key] = &matches{}
			}
			if side == 0 {
				groups[key].head = append(groups[key].head, &r)
			} else {
				groups[key].target = append(groups[key].target, &r)
			}
		}
	}
	var totals pairingSummary
	var pairs []checkPair
	for key, g := range groups {
		// Two workflows may have identically named jobs. Selecting one
		// by ID, time or severity would invent a relationship.
		var reason string
		n, m := len(g.head), len(g.target)
		switch {
		case key.source == "check_run" && key.app == 0:
			totals.Unattributed += n + m
			reason = "unattributed"
		case n > 1 || m > 1:
			totals.Ambiguous += n + m
			reason = "ambiguous"
		case n == 0:
			totals.TargetOnly++
			reason = "target_only"
		case m == 0:
			totals.HeadOnly++
			reason = "head_only"
		default:
			a, b := g.head[0], g.target[0]
			pairs = append(pairs, checkPair{Head: a, Target: b, Relation: totals.relate(a, b)})
			continue
		}
		for _, r := range g.head {
			pairs = append(pairs, checkPair{Head: r, Relation: reason})
		}
		for _, r := range g.target {
			pairs = append(pairs, checkPair{Target: r, Relation: reason})
		}
	}
	slices.SortFunc(pairs, func(x, y checkPair) int {
		a, b := x.first(), y.first()
		return cmp.Or(cmp.Compare(x.priority(), y.priority()), cmp.Compare(a.Source, b.Source),
			cmp.Compare(a.Name, b.Name), cmp.Compare(a.Publisher, b.Publisher), cmp.Compare(a.ID, b.ID))
	})
	return totals, pairs
}
