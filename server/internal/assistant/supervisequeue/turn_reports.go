package supervisequeue

import (
	"cmp"
	"context"
	"slices"
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
)

type queuedNoticeBatchKey struct{}

// WithQueuedNoticeBatch records the signals being rebuilt into this delivery, not signals already sent.
func WithQueuedNoticeBatch[S any](ctx context.Context, signals []S) context.Context {
	return context.WithValue(ctx, queuedNoticeBatchKey{}, signals)
}

// NoticeSuppressed distinguishes a sibling handled in an earlier delivery from an exact sibling that was only
// admitted with this notice. Directives still take precedence, and the ledger and its acknowledgements stay intact.
func NoticeSuppressed[S any](ctx context.Context, signal TurnScoped, mark TurnHandledMark, queued bool, scope func(S) TurnScoped) bool {
	if signal.dealt() {
		return true
	}
	if !mark.Suppresses(signal) {
		return false
	}
	if !queued || mark.agent != signal.agent {
		return true
	}
	batch, _ := ctx.Value(queuedNoticeBatchKey{}).([]S)
	for _, raw := range batch {
		peer := scope(raw)
		if peer.todo != signal.todo || peer.agent != signal.agent || peer.dealt() {
			continue
		}
		if signal.idle && peer.report && peer.key == mark.reportKey || signal.report && peer.idle && peer.key == mark.idleKey {
			return false
		}
	}
	return true
}

type noticeTurnKey struct {
	todo, machine, session string
	round                  int
	work                   time.Time
}

func noticeKey(e prompts.SuperviseEntry) (noticeTurnKey, bool) {
	return noticeTurnKey{e.ID, e.TurnMachine, e.AgentID, e.Round, e.TurnWork.UTC()},
		e.ID != "" && e.TurnMachine != "" && e.AgentID != "" && !e.TurnWork.IsZero()
}

// JoinTurnReports attaches each report to the single stop with the same verified Agent and turn.
// The returned slice is safe to sort; each signal keeps its own delivery and deduplication.
func JoinTurnReports(list []prompts.SuperviseEntry) []prompts.SuperviseEntry {
	stops := map[noticeTurnKey]int{}
	for i, e := range list {
		switch e.Kind {
		case "review", "idle", "unjudged", "interrupted":
			if key, ok := noticeKey(e); ok {
				if _, seen := stops[key]; seen {
					stops[key] = -1 // two stops could claim the report; leave both separate
				} else {
					stops[key] = i
				}
			}
		}
	}
	if len(stops) == 0 {
		return slices.Clone(list)
	}
	out := make([]prompts.SuperviseEntry, 0, len(list))
	matched := map[int][]prompts.SuperviseEntry{}
	taken := map[int]bool{}
	for i, e := range list {
		if e.Kind != "report" {
			continue
		}
		key, known := noticeKey(e)
		j, ok := stops[key]
		if !known || !ok || j < 0 {
			continue
		}
		matched[j] = append(matched[j], e)
		taken[i] = true
	}
	joined := make(map[int]prompts.SuperviseEntry, len(matched))
	for j, reports := range matched {
		slices.SortStableFunc(reports, func(a, b prompts.SuperviseEntry) int {
			return cmp.Or(
				cmp.Compare(ReportRank(a.Report), ReportRank(b.Report)),
				cmp.Compare(a.Report, b.Report),
				cmp.Compare(a.Step, b.Step),
				cmp.Compare(a.Steps, b.Steps),
				cmp.Compare(a.Said, b.Said),
				cmp.Compare(a.DriftCheck, b.DriftCheck),
				slices.Compare(a.Evidence, b.Evidence),
			)
		})
		stop := list[j]
		stop.Evidence = slices.Clone(stop.Evidence)
		for _, e := range reports {
			if stop.Reported == "" || ReportRank(e.Report) < ReportRank(stop.Reported) {
				stop.Reported = e.Report
			}
			if stop.Said != "" && e.Said != "" && stop.Said != e.Said {
				stop.Said += "\n—\n" + e.Said
			} else if e.Said != "" {
				stop.Said = e.Said
			}
			for _, x := range e.Evidence {
				if !slices.Contains(stop.Evidence, x) {
					stop.Evidence = append(stop.Evidence, x)
				}
			}
			if e.Step > 0 {
				stop.Step, stop.Steps = e.Step, e.Steps
			}
			if stop.DriftCheck == "" && e.DriftCheck != "" {
				stop.DriftCheck = e.DriftCheck
			}
		}
		joined[j] = stop
	}
	for i, e := range list {
		if taken[i] {
			continue
		}
		if stop, ok := joined[i]; ok {
			e = stop
		}
		out = append(out, e)
	}
	return out
}

// ReportRank orders a report's kinds by what waits on the supervisor most: a question, then blocked, then done.
func ReportRank(kind string) int {
	switch kind {
	case "question":
		return 0
	case "blocked":
		return 1
	case "done":
		return 2
	}
	return 3
}

// AgentSendReplyCovered reports whether a turn-end entry kind already covers an agent_send_replies entry for the same to-do.
func AgentSendReplyCovered(kind string) bool {
	switch kind {
	case "review", "idle", "unjudged", "interrupted", "handoff_result":
		return true
	}
	return false
}

// CoalesceAgentSendReplyEntries removes agent_send_replies entries already covered by a turn-end entry for the same to-do.
func CoalesceAgentSendReplyEntries(list []prompts.SuperviseEntry) []prompts.SuperviseEntry {
	if !slices.ContainsFunc(list, func(e prompts.SuperviseEntry) bool { return e.Kind == "agent_send_replies" && e.ID != "" }) {
		return list
	}
	covered := map[string]bool{}
	for _, e := range list {
		if e.ID != "" && AgentSendReplyCovered(e.Kind) {
			covered[e.ID] = true
		}
	}
	return slices.DeleteFunc(slices.Clone(list), func(e prompts.SuperviseEntry) bool {
		return e.Kind == "agent_send_replies" && covered[e.ID]
	})
}

// SortEntries puts entries waiting on a decision first, preserving relative order within each priority tier.
func SortEntries(list []prompts.SuperviseEntry) []prompts.SuperviseEntry {
	rank := map[string]int{
		"needs_you": 0, "ask": 0, "escalated": 0, "stuck_escalated": 0, "decide": 0, "owner_cannot_answer": 0,
		"stuck": 1, "admission_wait": 1, "undecidable": 1, "delivery_hold": 1, "recheck": 1, "cardless_wait": 1, "needs_user_external_info": 1,
		"estimate_due": 2, "parked_due": 2, "park_decided": 2, "idle": 2, "unjudged": 2, "all_stopped": 2, "agent_send_replies": 2,
		"failed": 3, "started": 3, "todo_ready": 3, "pr_merged": 3, "parent_closeout": 3, "blockers_unblocked": 3, "write_conflict": 3,
		"interrupted": 4, "outage_recovery": 4, "orphaned": 4, "recovered": 4, "timed_out": 4,
		"review": 5, "review_nudge": 5,
		"stalled": 6, "foreground_stalled": 6, "no_progress": 6, "loop_noop": 6, "leader_stuck": 6, "leader_down": 6, "overdue": 6, "inbox": 6,
		"report": 7,
	}
	at := func(e prompts.SuperviseEntry) int {
		switch {
		case e.Kind == "check" && e.Report == "decided":
			return rank["owner_cannot_answer"]
		case e.Kind == "check":
			return rank["stalled"]
		case e.Kind != "report":
		case e.Report == "question" || e.Report == "blocked":
			return 1
		case e.Report == "done":
			return rank["review"]
		}
		return rank[e.Kind]
	}
	sort.SliceStable(list, func(i, j int) bool { return at(list[i]) < at(list[j]) })
	// Order same-task, same-priority entries canonically in place so signal arrival
	// order never changes how one task's entries render, while keeping cross-task order intact.
	type taskTier struct {
		id   string
		tier int
	}
	slots := map[taskTier][]int{}
	for i, e := range list {
		if e.ID != "" {
			k := taskTier{e.ID, at(e)}
			slots[k] = append(slots[k], i)
		}
	}
	for _, idxs := range slots {
		if len(idxs) < 2 {
			continue
		}
		group := make([]prompts.SuperviseEntry, len(idxs))
		for k, pos := range idxs {
			group[k] = list[pos]
		}
		slices.SortStableFunc(group, func(a, b prompts.SuperviseEntry) int {
			return cmp.Or(
				cmp.Compare(ReportRank(a.Report), ReportRank(b.Report)),
				cmp.Compare(a.Report, b.Report),
				cmp.Compare(a.Kind, b.Kind),
				cmp.Compare(a.TurnMachine, b.TurnMachine),
				cmp.Compare(a.Machine, b.Machine),
				cmp.Compare(a.AgentID, b.AgentID),
				cmp.Compare(a.Session, b.Session),
				cmp.Compare(a.Round, b.Round),
				cmp.Compare(a.TurnWork.UTC().UnixNano(), b.TurnWork.UTC().UnixNano()),
				cmp.Compare(ReportRank(a.Reported), ReportRank(b.Reported)),
				cmp.Compare(a.Reported, b.Reported),
				cmp.Compare(a.Step, b.Step),
				cmp.Compare(a.Steps, b.Steps),
				cmp.Compare(a.Detail, b.Detail),
				cmp.Compare(a.Said, b.Said),
				cmp.Compare(a.DriftCheck, b.DriftCheck),
				slices.Compare(a.Evidence, b.Evidence),
			)
		})
		for k, pos := range idxs {
			list[pos] = group[k]
		}
	}
	return list
}
