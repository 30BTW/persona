package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Picking a tier's candidate (#14700, docs/assistant/model-profiles.md "Candidates and aliases"). A tier (an Agent
// preset) lists one or more ordered candidates; every start on a tier goes through pickTierCandidate, so the plan
// card's preview, a task's start, agent_start and conversation_new all take the same one:
//
//   - the tier is found by its name, else by an alias (strong still finds core);
//   - one candidate is returned as it is: nothing is read, and the start runs exactly as it did before candidates;
//   - with several, a candidate whose launcher this computer lacks or whose latest health check failed is passed over,
//     and the first usable one in the user's order is taken; with none usable, the first, so the start's own refusal
//     or health detour says why as it always did.
//
// Nothing outside the tier's list is ever chosen. Among the usable candidates the scorer (candidate_score.go, #14701)
// picks by quota headroom and measured efficiency, keeping the user's order on a tie; tierRank, when set, replaces it.
// A continuation or retry keeps the candidate its previous Agent ran on (candidate_keep.go) unless a clear problem
// re-picks it.

const (
	tierReasonOnly        = "only"        // the tier lists one candidate
	tierReasonFirst       = "first"       // the first candidate, usable (or none was)
	tierReasonUnavailable = "unavailable" // an earlier candidate cannot start on this computer now
	dispatchPolicyArg     = "policy"      // dispatch args: the non-default candidate policy
)

// tierFacts are what a pick knows of the start.
type tierFacts struct {
	Machine string        // the computer the start is for ("" unknown: availability is then not judged on a list)
	Profile *ModelProfile // nil: the profile in use; a trial (#14702) passes one that is not
	// Keep is the previous Agent's dispatch of the same task and what the re-pick rule reads (nil: a first start).
	Keep *tierKeep
	// Launcher and Model are the start's explicit fields, applied before candidate validation: a different
	// launcher bypasses the tier, while an explicit model replaces the saved candidate model for the check.
	Launcher           string
	Model              string
	taskDispatch       bool
	scheduledChat      bool
	requireTaskCatalog bool
}

// tierPick is the candidate chosen for a start on a tier, and why.
type tierPick struct {
	Profile      string    // the profile's id
	Active       bool      // the profile is the one in use (a trial's is not)
	Name         string    // the tier's own name (an alias resolved)
	description  string    // the tier's description, used for runbook/ops classification
	Tier         ModelTier // the chosen candidate as a one-candidate tier, with the tier's description
	Policy       string    // pace (the default) or ordered
	Candidate    int       // its position, 0 the first
	Of           int       // how many the tier lists
	Reason       string    // tierReasonOnly, tierReasonFirst, tierReasonUnavailable, or the ranker's
	Checks       []tierCandidateCheck
	quotaNote    string
	quotaBlocked bool
	// Scores is every candidate's score, headroom and efficiency when the scorer chose (several candidates only).
	Scores []candidateScore
	// Args are the reason's arguments beyond the passed-over list: the kept candidate, the rule that switched.
	Args map[string]any
	// Bypass leaves an explicitly named launcher alone: the tier neither validates nor fills this start.
	Bypass bool
	// ResolvedModel is the caller's explicit model as accepted by the launcher's catalog (its resolved spelling).
	ResolvedModel string
}

// tierCandidateCheck is one candidate as the pick judged it (several candidates only).
type tierCandidateCheck struct {
	Index         int    `json:"index"`
	Launcher      string `json:"launcher"`
	Model         string `json:"model,omitempty"`
	Available     bool   `json:"available"`
	ModelRejected bool   `json:"model_rejected,omitempty"`
	Reason        string `json:"reason,omitempty"`
	agent         string
	label         string
	quotaScope    string
	quotaReset    time.Time
}

// tierRankInput is what a ranker is given: the tier, the computer, and every candidate as judged, the usable ones
// (Available) in the user's order.
type tierRankInput struct {
	Profile     string
	Active      bool
	Tier        string
	Description string
	Machine     string
	Policy      string
	Exclude     int
	List        []TierCandidate
	Checks      []tierCandidateCheck
}

// tierRanker picks among the usable candidates: the index of one of them with its reason, or false to keep the
// user's order. An index that is not a usable candidate is ignored.
type tierRanker func(ctx context.Context, in tierRankInput) (index int, reason string, ok bool)

// pickTierCandidate is the candidate a start on tier runs on, in the profile in use (or facts.Profile).
func (s *Service) pickTierCandidate(ctx context.Context, tier string, facts tierFacts) (tierPick, error) {
	p, active := facts.Profile, false
	if p == nil {
		var id string
		var err error
		p, id, err = s.activeModelProfile(ctx)
		if err != nil {
			return tierPick{}, err
		}
		if p == nil && id != "" {
			return tierPick{}, i18n.ErrEnglish("assistant-model_profiles.err_active_profile_missing", i18n.Args{"profile": i18n.Verbatim(id)})
		}
		if p == nil {
			return tierPick{}, i18n.ErrEnglish("assistant-model_profiles.err_no_active_profile")
		}
		active = true
	}
	return s.pickTierCandidateKeeping(ctx, p, active, tier, facts)
}

// pickTierCandidateIn is pickTierCandidate in profile p, which is the one in use when active.
func (s *Service) pickTierCandidateIn(ctx context.Context, p *ModelProfile, active bool, tier, machine string) (tierPick, error) {
	return s.pickTierCandidateKeeping(ctx, p, active, tier, tierFacts{Machine: machine})
}

// pickTierCandidateKeeping is pickTierCandidateIn for a start that may keep its previous Agent's candidate (keep).
func (s *Service) pickTierCandidateKeeping(ctx context.Context, p *ModelProfile, active bool, tier string, facts tierFacts) (tierPick, error) {
	name, ok := p.LookupTier(tier)
	if !ok {
		return tierPick{}, i18n.ErrEnglish("assistant-model_profiles.err_tier_not_found", i18n.Args{
			"profile": i18n.Verbatim(cmp.Or(p.Name, p.ID)), "tier": i18n.Verbatim(strings.TrimSpace(tier)),
			"tiers": i18n.Verbatim(strings.Join(slices.Sorted(maps.Keys(p.Tiers)), ", ")),
		})
	}
	t := p.Tiers[name]
	configured := slices.Clone(s.reprojectCandidates(ctx, t.List()))
	if facts.scheduledChat {
		var err error
		configured, err = s.taskTierCandidates(ctx, name, facts.Machine, configured, facts.requireTaskCatalog)
		if err != nil {
			return tierPick{}, err
		}
	}
	list := slices.Clone(configured)
	pick := tierPick{Profile: p.ID, Active: active, Name: name, description: t.Description, Policy: t.Policy(), Of: len(list), Reason: tierReasonOnly}
	if facts.Launcher != "" && facts.Launcher != list[0].Launcher {
		pick.Candidate, pick.Bypass = -1, true
		return pick, nil
	}
	if facts.Model != "" {
		for i := range list {
			list[i].Model = facts.Model
		}
	}
	if !s.keepTierCandidate(ctx, p, facts.Machine, facts.Keep, &pick, list) && len(t.List()) > 1 {
		usable := s.chooseTierCandidate(ctx, facts.Machine, &pick, list, -1)
		if !usable && allTierModelsRejected(pick.Checks) {
			return tierPick{}, s.tierCandidatesRejected(ctx, name, pick.Checks)
		}
	}
	if pick.Candidate < 0 || pick.Candidate >= len(list) {
		return tierPick{}, s.tierCandidatesRejected(ctx, name, pick.Checks)
	}
	if facts.taskDispatch && facts.Machine != "" && len(list) == 1 {
		candidate := list[0]
		status := s.availabilityOn(facts.Machine).checkQuota(ctx, candidate.Launcher, candidate.Model)
		if !status.reset.IsZero() {
			pick.Checks = []tierCandidateCheck{{Launcher: candidate.Launcher, Available: status.available, Reason: status.reason,
				label: status.label, quotaScope: status.scope, quotaReset: status.reset}}
		}
	}
	pick.quotaNote, pick.quotaBlocked = pick.quotaExplanation(s.lang(ctx), time.Now())
	c := list[pick.Candidate]
	if proto.IsExternalLauncher(c.Launcher) {
		return tierPick{}, i18n.Err("external-adapter.purpose_unsupported")
	}
	if facts.Model != "" {
		pick.ResolvedModel = c.Model
		c = configured[pick.Candidate]
	}
	pick.Tier = t.On(c)
	return pick, nil
}

// chooseTierCandidate judges every candidate of a tier with several on machine and takes the first usable one in
// order (the scorer, or tierRank when set, may take another usable one); with none usable, the first one no catalog
// refused, so a health detour can explain it. exclude (-1: none) is a candidate a continuation switched away from,
// judged unusable for this pick.
func (s *Service) chooseTierCandidate(ctx context.Context, machine string, pick *tierPick, list []TierCandidate, exclude int) bool {
	avail := s.availabilityOn(machine)
	usable := -1
	for i, c := range list {
		check := tierCandidateCheck{Index: i, Launcher: c.Launcher, Model: c.Model}
		if proto.IsExternalLauncher(c.Launcher) {
			check.Reason = "no Agent starts on " + c.Launcher
		} else if i == exclude {
			check.Reason = "the previous Agent's candidate, switched away from"
		} else {
			status := avail.checkQuota(ctx, c.Launcher, c.Model)
			check.Available, check.Reason = status.available, status.reason
			check.agent, check.label, check.quotaScope, check.quotaReset = status.agent, status.label, status.scope, status.reset
			if check.Available && strings.TrimSpace(c.Model) != "" {
				resolved, offered := s.resolveCandidateModel(ctx, machine, c.Launcher, c.Model)
				if offered {
					list[i].Model, check.Model = resolved, resolved
				} else {
					check.Available, check.ModelRejected = false, true
					check.Reason = i18n.T(s.lang(ctx), "assistant-model_profiles.err_tier_model_not_listed",
						i18n.Args{"launcher": i18n.Verbatim(c.Launcher), "model": i18n.Verbatim(c.Model)})
				}
			}
		}
		pick.Checks = append(pick.Checks, check)
		if check.Available && usable < 0 {
			usable = i
		}
	}
	switch {
	case usable < 0:
		// Never fall back to a model a non-empty catalog refused. If another candidate is only unhealthy, keep the
		// existing first-candidate path so the start's own health detour says why; when every candidate is refused by
		// a catalog, the caller turns this into the tier diagnostic.
		pick.Candidate, pick.Reason = -1, tierReasonFirst
		for i, check := range pick.Checks {
			if !check.ModelRejected {
				pick.Candidate = i
				break
			}
		}
		if pick.Candidate < 0 {
			pick.Candidate = 0
		}
		return false
	case usable == 0:
		pick.Candidate, pick.Reason = 0, tierReasonFirst
	default:
		pick.Candidate, pick.Reason = usable, tierReasonUnavailable
	}
	in := tierRankInput{Profile: pick.Profile, Active: pick.Active, Tier: pick.Name, Description: pick.description,
		Machine: machine, Policy: pick.Policy, Exclude: exclude, List: list, Checks: pick.Checks}
	if s.tierRank == nil || pick.Policy == candidatePolicyOrdered {
		choice := s.scoreTier(ctx, in)
		pick.Scores = choice.Scores
		if i := choice.Index; i >= 0 && i < len(list) && pick.Checks[i].Available {
			pick.Candidate, pick.Reason = i, choice.Reason
		}
		return true
	}
	if i, reason, ok := s.tierRank(ctx, in); ok && i >= 0 && i < len(list) && pick.Checks[i].Available && reason != "" {
		pick.Candidate, pick.Reason = i, reason
	}
	return true
}

// allTierModelsRejected is true when every candidate was ruled out by a non-empty authoritative model catalog,
// rather than by a missing launcher or health check. That exhaustion is a model-selection refusal with its own
// diagnostic; launcher/health exhaustion keeps the existing first-candidate path.
func allTierModelsRejected(checks []tierCandidateCheck) bool {
	return len(checks) > 0 && slices.ContainsFunc(checks, func(c tierCandidateCheck) bool { return c.ModelRejected }) &&
		!slices.ContainsFunc(checks, func(c tierCandidateCheck) bool { return !c.ModelRejected })
}

// tierCandidatesRejected names the tier and every catalog refusal. The caller never starts a probe conversation for it.
func (s *Service) tierCandidatesRejected(ctx context.Context, tier string, checks []tierCandidateCheck) error {
	reasons := make([]string, 0, len(checks))
	for _, c := range checks {
		reason := c.Reason
		if reason == "" {
			reason = i18n.T(s.lang(ctx), "assistant-model_profiles.err_tier_model_not_listed",
				i18n.Args{"launcher": i18n.Verbatim(c.Launcher), "model": i18n.Verbatim(c.Model)})
		}
		reasons = append(reasons, c.Launcher+"/"+cmp.Or(c.Model, "-")+": "+reason)
	}
	return i18n.Err("assistant-model_profiles.err_tier_models", i18n.Args{
		"tier": i18n.Verbatim(tier), "reasons": i18n.Verbatim(strings.Join(reasons, "; ")),
	})
}

// ---- a start's pick, carried through resolveStart ----

type tierStartKey struct{}

// tierStart carries a start's computer into applyStartTier and its pick back out, so resolveStart's signature stays
// as every caller has it.
type tierStart struct {
	machine      string
	taskDispatch bool
	keep         *tierKeep // the previous Agent's candidate a continuation or retry keeps (candidate_keep.go)
	pick         *tierPick // the tier's pick when the tier gave the start its launcher; nil otherwise
}

func withTierStart(ctx context.Context, machine string) (context.Context, *tierStart) {
	slot := &tierStart{machine: machine}
	return context.WithValue(ctx, tierStartKey{}, slot), slot
}

func tierStartOf(ctx context.Context) *tierStart {
	slot, _ := ctx.Value(tierStartKey{}).(*tierStart)
	return slot
}

// ---- what a dispatch records ----

// TaskDispatch is the hub's record of how a plan task's tier was resolved at its latest start (PlanTask.Dispatch): the
// tier, the candidate taken of how many, what it runs, and the reason code the clients render. Hub-owned: a tool call
// never sets it.
type TaskDispatch struct {
	Tier      string         `json:"tier"`
	Candidate int            `json:"candidate"`
	Of        int            `json:"of"`
	Launcher  string         `json:"launcher"`
	Model     string         `json:"model,omitempty"`
	Reason    string         `json:"reason"`
	Args      map[string]any `json:"args,omitempty"`
	QuotaNote string         `json:"quota_note,omitempty"`
	// Failed counts this candidate's failed starts in a row for the task (a continuation re-picks at three).
	Failed int `json:"failed,omitempty"`
}

// dispatch is the pick as a plan task records it.
func (p tierPick) dispatch() *TaskDispatch {
	d := &TaskDispatch{Tier: p.Name, Candidate: p.Candidate, Of: p.Of, Launcher: p.Tier.Launcher, Model: p.Tier.Model, Reason: p.Reason, QuotaNote: p.quotaNote}
	if p.Policy == candidatePolicyOrdered {
		d.Args = map[string]any{dispatchPolicyArg: candidatePolicyOrdered}
	}
	if p.Reason == tierReasonUnavailable || p.Reason == dispatchQuota {
		var passed []string
		for _, c := range p.Checks[:p.Candidate] {
			passed = append(passed, c.Launcher)
		}
		if d.Args == nil {
			d.Args = map[string]any{}
		}
		d.Args["passed_over"] = passed
	}
	var reasons []string
	for _, c := range p.Checks {
		if !c.Available && c.Reason != "" {
			reasons = append(reasons, c.Reason)
		}
	}
	if len(reasons) > 0 {
		if d.Args == nil {
			d.Args = map[string]any{}
		}
		d.Args["passed_over_reasons"] = reasons
	}
	if len(p.Args) > 0 || len(p.Scores) > 0 && p.Reason != tierReasonFirst {
		if d.Args == nil {
			d.Args = map[string]any{}
		}
		for k, v := range p.Args {
			d.Args[k] = v
		}
		if len(p.Scores) > 0 {
			d.Args["candidates"] = p.Scores
		}
	}
	return d
}

// modelRoutingDetail is a model_routing row's detail: every candidate as the pick judged it.
type modelRoutingDetail struct {
	Machine    string               `json:"machine,omitempty"`
	Policy     string               `json:"policy,omitempty"`
	Candidates []tierCandidateCheck `json:"candidates,omitempty"`
	// Scores is every candidate's score, headroom and efficiency when the scorer chose (#14701).
	Scores []candidateScore `json:"scores,omitempty"`
	// Args are the dispatch reason's arguments (kept, switched).
	Args map[string]any `json:"args,omitempty"`
}

// modelRoutingOf is one row of model_routing for pick: where the start went (todo, plan task, session) is the caller's.
func modelRoutingOf(pick tierPick, machine string) db.ModelRoutingRow {
	policy := ""
	if pick.Policy == candidatePolicyOrdered {
		policy = candidatePolicyOrdered
	}
	raw, _ := json.Marshal(modelRoutingDetail{Machine: machine, Policy: policy, Candidates: pick.Checks, Scores: pick.Scores, Args: pick.Args})
	return db.ModelRoutingRow{At: time.Now().UTC(), ProfileID: pick.Profile, Active: pick.Active, Tier: pick.Name,
		Candidate: pick.Candidate, Of: pick.Of, Launcher: pick.Tier.Launcher, Model: pick.Tier.Model, Effort: pick.Tier.Effort,
		Reason: pick.Reason, Detail: raw}
}

// recordModelRouting writes one decision to model_routing, on its own time: a dispatch never fails for its record.
// For an active dispatch it then trials every inactive profile on its own goroutine and budget (#14702), so the
// dispatch never waits for the trial.
func (s *Service) recordModelRouting(ctx context.Context, row db.ModelRoutingRow) {
	st := s.store()
	if st == nil {
		return
	}
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := st.PutModelRouting(write, row); err != nil {
		s.logf("model routing %s/%s: %v", row.ProfileID, row.Tier, err)
	}
	if row.Active {
		startTrial(func() {
			trial, done := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer done()
			s.recordTrialRoutings(trial, row)
		})
	}
}

// taskPlanRoutingNotes carries the recorded skip reasons into a synchronous task_plan receipt.
func taskPlanRoutingNotes(tasks []PlanTask) string {
	var b strings.Builder
	for _, task := range tasks {
		if task.Dispatch == nil {
			continue
		}
		if note := task.Dispatch.QuotaNote; note != "" {
			b.WriteString("\n" + task.Title + ": " + note)
		}
		// Plans read back from storage decode argument arrays as []any.
		raw, _ := json.Marshal(task.Dispatch.Args["passed_over_reasons"])
		var reasons []string
		_ = json.Unmarshal(raw, &reasons)
		for _, reason := range reasons {
			b.WriteString("\n" + task.Title + ": " + reason)
		}
	}
	return b.String()
}
