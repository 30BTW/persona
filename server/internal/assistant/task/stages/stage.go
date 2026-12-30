package stages

import (
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/todo/mergetrain"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// TodoStage is what is kept of one task's way out: its stage and kind, its PRs with their observed facts, its delivery
// and deployment watch, and the runtime its Agent reported. The zero TodoStage keeps nothing. Readers get copies;
// only the Book's operations change what is kept.
type TodoStage struct {
	Stage string `json:"stage"`
	Kind  string `json:"stage_kind,omitempty"`
	// CreationRun is the attempt that sent the task's creation ID to the node.
	CreationRun *db.TodoRun `json:"creation_run,omitempty"`
	// Readonly: its latest start handed it out read-only; Change: a reply showed a change made without its PR's link (a
	// closeout's commit or branch, a delivery held at a PR or a merge). What Restage keeps reading.
	Readonly bool `json:"readonly,omitempty"`
	// ReadonlyAt is the latest read-only dispatch. Owner approval to widen scope must postdate it.
	ReadonlyAt time.Time `json:"readonly_at,omitzero"`
	// ReadonlyOrigin marks that this to-do ever started read-only. Unlike Readonly, a writable successor does not
	// clear it, so later replanning cannot forget the owner-approval history.
	ReadonlyOrigin bool `json:"readonly_origin,omitempty"`
	// NoReportChannelSessions lists "<machine>/<session>" keys explicitly confirmed at dispatch to lack a verified
	// scoped reporting entry (neither MCP nor a verified CLI executable). Omitted or unmarked sessions stay fail-closed.
	NoReportChannelSessions []string `json:"no_report_channel_sessions,omitempty"`
	// VerifiedReportChannelSessions lists "<machine>/<session>" keys positively verified at dispatch to have a scoped
	// reporting entry (MCP or a verified CLI executable). Omitted or unmarked sessions (pre-upgrade, manually linked,
	// or legacy dispatches) are not verified and stay fail-closed.
	VerifiedReportChannelSessions []string                 `json:"verified_report_channel_sessions,omitempty"`
	Change                        bool                     `json:"change,omitempty"`
	PR                            string                   `json:"pr,omitempty"`
	PRs                           []string                 `json:"prs,omitempty"`      // the PRs named before PR, newest last, at most stagePRsKept (#6507)
	Delivery                      *TodoDelivery            `json:"delivery,omitempty"` // delivery.go
	Deploy                        *DeployWatch             `json:"deploy,omitempty"`   // deploy_check.go: held until the running hub has the work
	Deployments                   map[string]DeployWatch   `json:"deployments,omitempty"`
	Verified                      bool                     `json:"verified,omitempty"`  // explicit acceptance outranks delivery and reply keywords
	Check                         *assistantwire.TaskCheck `json:"check,omitempty"`     // task_check.go
	PRStatus                      *TodoPRStatus            `json:"pr_status,omitempty"` // Observed forge facts, not a task state.
	// EarlierPRStatus: the same facts for the PRs in PRs, by URL (#7935): work that spans several PRs waits for merge
	// while any of them is open, not only the last one named.
	EarlierPRStatus map[string]TodoPRStatus      `json:"prs_status,omitempty"`
	Phase           assistantwire.TaskPhase      `json:"phase,omitempty"`
	WaitState       *assistantwire.TaskWaitState `json:"wait_state,omitempty"`
	RuntimeAt       time.Time                    `json:"runtime_at,omitzero"` // most recent report or observed start
	MergeTrain      map[string]MergeTrainTiming  `json:"merge_train,omitempty"`
	ObservedWait    bool                         `json:"observed_wait,omitempty"` // wait supplied by a provider
	BlockedReport   *TaskRuntimeBlock            `json:"blocked_report,omitempty"`
}

// DeployWatch is a task held short of deployed by the check, looked at again until the deploy lands (kept with the
// task's stage). The reply and the agent are what its "Please verify" will be made of.
type DeployWatch struct {
	PR        string    `json:"pr"`
	MachineID string    `json:"machine_id,omitempty"`
	SessionID string    `json:"session_id,omitempty"`
	Reply     string    `json:"reply,omitempty"`
	Since     time.Time `json:"since"`
	Hub       string    `json:"hub,omitempty"`    // the hub commit last checked against
	State     string    `json:"state,omitempty"`  // what that check said
	Merged    bool      `json:"merged,omitempty"` // last known upstream merge for this PR
	CheckedAt time.Time `json:"checked_at"`
	Gate      string    `json:"gate,omitempty"` // objective deployment hold for a structured task
}

// TaskRuntimeBlock is saved with the task runtime so a restart keeps its deadline.
type TaskRuntimeBlock struct {
	Agent    assistantwire.SessionRef `json:"agent"`
	Reason   string                   `json:"reason"`
	Target   string                   `json:"target,omitempty"`
	Since    time.Time                `json:"since"`
	Rev      int64                    `json:"rev,omitempty"` // transcript revision at Since when reported by the node
	Due      time.Time                `json:"due,omitzero"`
	Closeout bool                     `json:"closeout,omitempty"` // Since identifies the recovered native stop, not a tool report.
	Recheck  bool                     `json:"recheck,omitempty"`  // unsupported target, subject to the default timeout
}

// SameBlock reports whether a and b are the same report of the same wait.
func SameBlock(a, b *TaskRuntimeBlock) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.SameWait(*b) && a.Reason == b.Reason && a.Since.Equal(b.Since) && a.Rev == b.Rev && a.Due.Equal(b.Due) && a.Closeout == b.Closeout
}

// SameWait reports whether b waits for what other waits for.
func (b TaskRuntimeBlock) SameWait(other TaskRuntimeBlock) bool {
	return b.Agent == other.Agent && b.Target == other.Target && b.Recheck == other.Recheck
}

// MergeTrainTiming is when a PR was first seen queued, and when it left.
type MergeTrainTiming struct {
	QueuedAt time.Time `json:"queued_at"`
	LeftAt   time.Time `json:"left_at,omitzero"`
}

// noteMergeTrainObservation keeps first-observed and terminal times for the legacy read endpoint.
func (st *TodoStage) noteMergeTrainObservation(status TodoPRStatus, previous *TodoPRStatus, now time.Time) {
	_, _, prURL, ok := mergetrain.ParsePRURL(status.URL)
	if !ok {
		return
	}
	timing := st.MergeTrain[prURL]
	switch status.State {
	case "open":
		if !timing.QueuedAt.IsZero() && timing.LeftAt.IsZero() {
			return
		}
		timing = MergeTrainTiming{QueuedAt: now}
		if previous != nil && previous.State == "open" && !previous.CheckedAt.IsZero() {
			timing.QueuedAt = previous.CheckedAt
		}
	case "merged", "closed":
		if timing.QueuedAt.IsZero() && previous != nil && previous.State == "open" {
			timing.QueuedAt = previous.CheckedAt
		}
		if timing.QueuedAt.IsZero() || !timing.LeftAt.IsZero() {
			return
		}
		timing.LeftAt = now
	default:
		return
	}
	st.MergeTrain = maps.Clone(st.MergeTrain)
	if st.MergeTrain == nil {
		st.MergeTrain = make(map[string]MergeTrainTiming)
	}
	st.MergeTrain[prURL] = timing
}

func (st *TodoStage) pruneMergeTrain() {
	if len(st.MergeTrain) == 0 {
		return
	}
	kept := make(map[string]bool, len(st.PRs)+1)
	for _, ref := range append([]string{st.PR}, st.PRs...) {
		if _, _, url, ok := mergetrain.ParsePRURL(ref); ok {
			kept[url] = true
		}
	}
	st.MergeTrain = maps.Clone(st.MergeTrain)
	maps.DeleteFunc(st.MergeTrain, func(url string, _ MergeTrainTiming) bool { return !kept[url] })
}

// OtherPRFacts are st's facts for its earlier PRs, newest first: what Todo.OtherPRs carries.
func (st TodoStage) OtherPRFacts() []TodoPRStatus {
	var out []TodoPRStatus
	for i := len(st.PRs) - 1; i >= 0; i-- {
		if f, ok := st.EarlierPRStatus[st.PRs[i]]; ok && st.PRs[i] != st.PR {
			out = append(out, f)
		}
	}
	return out
}

// empty: st keeps nothing (its row can go).
func (st TodoStage) empty() bool {
	return st.Stage == "" && st.Kind == "" && !st.Readonly && !st.ReadonlyOrigin && len(st.NoReportChannelSessions) == 0 && len(st.VerifiedReportChannelSessions) == 0 && !st.Change && st.PR == "" && len(st.PRs) == 0 && st.Delivery == nil &&
		st.Deploy == nil && len(st.Deployments) == 0 && !st.Verified && st.Check == nil && st.PRStatus == nil && len(st.EarlierPRStatus) == 0 && st.CreationRun == nil && !st.HasRuntime()
}

// stagePRsKept bounds a task's earlier PRs (TodoStage.PRs).
const stagePRsKept = 20

// keptPRs is prs with pr moved to its end (a PR named again is the newest), at most stagePRsKept.
func keptPRs(prs []string, pr string) []string {
	out := append(slices.DeleteFunc(slices.Clone(prs), func(p string) bool { return p == pr }), pr)
	return out[max(0, len(out)-stagePRsKept):]
}

// bindPR changes the current delivery reference and keeps its earlier facts
// with their own references.
func (st *TodoStage) bindPR(pr string) bool {
	if pr == "" || pr == st.PR {
		return false
	}
	if st.PR != "" {
		st.PRs = keptPRs(st.PRs, st.PR)
	}
	st.PRs = slices.DeleteFunc(slices.Clone(st.PRs), func(u string) bool { return u == pr })
	facts := maps.Clone(st.EarlierPRStatus)
	if facts == nil {
		facts = map[string]TodoPRStatus{}
	}
	if st.PRStatus != nil && st.PRStatus.URL == st.PR && st.PR != "" {
		facts[st.PR] = *st.PRStatus
	}
	st.PRStatus = nil
	if f, ok := facts[pr]; ok {
		st.PRStatus = &f
	}
	st.EarlierPRStatus = nil
	for _, u := range st.PRs {
		if f, ok := facts[u]; ok {
			if st.EarlierPRStatus == nil {
				st.EarlierPRStatus = map[string]TodoPRStatus{}
			}
			st.EarlierPRStatus[u] = f
		}
	}
	st.PR, st.Kind = pr, "code"
	st.pruneMergeTrain()
	st.pruneDeployments()
	return true
}

// HasRuntime reports whether the task's Agents report its phase themselves.
func (st TodoStage) HasRuntime() bool { return st.Phase != "" || st.WaitState != nil }

// HasVerifiedReportChannel reports whether (machine, session) has positive dispatch-time
// verification of a scoped reporting channel and is not negatively marked.
func (st TodoStage) HasVerifiedReportChannel(machine, session string) bool {
	return taskapp.HasVerifiedReportChannel(st.VerifiedReportChannelSessions, st.NoReportChannelSessions, machine, session)
}

// Clone returns a copy that shares nothing with st.
func (st TodoStage) Clone() TodoStage {
	st.NoReportChannelSessions, st.VerifiedReportChannelSessions, st.PRs = slices.Clone(st.NoReportChannelSessions), slices.Clone(st.VerifiedReportChannelSessions), slices.Clone(st.PRs)
	st.Deployments, st.EarlierPRStatus, st.MergeTrain = maps.Clone(st.Deployments), maps.Clone(st.EarlierPRStatus), maps.Clone(st.MergeTrain)
	for url, status := range st.EarlierPRStatus {
		st.EarlierPRStatus[url] = *status.Clone()
	}
	st.CreationRun, st.Delivery, st.Deploy, st.Check = copied(st.CreationRun), copied(st.Delivery), copied(st.Deploy), CloneCheck(st.Check)
	st.PRStatus, st.WaitState, st.BlockedReport = st.PRStatus.Clone(), copied(st.WaitState), copied(st.BlockedReport)
	return st
}

// Clone returns a copy that shares nothing with p; nil for nil.
func (p *TodoPRStatus) Clone() *TodoPRStatus {
	out := copied(p)
	if out != nil {
		out.ChangesRequestedAt, out.MergedAt = copied(p.ChangesRequestedAt), copied(p.MergedAt)
		out.MergeProof, out.CurrentHeadReviewed = copied(p.MergeProof), copied(p.CurrentHeadReviewed)
	}
	return out
}

// CloneCheck returns a copy that shares nothing with c; nil for nil.
func CloneCheck(c *assistantwire.TaskCheck) *assistantwire.TaskCheck {
	out := copied(c)
	if out != nil {
		out.DeliveryVerification = CloneDeliveryVerification(c.DeliveryVerification)
	}
	return out
}

// CloneDeliveryVerification returns a copy that shares nothing with v; nil for nil.
func CloneDeliveryVerification(v *assistantwire.DeliveryVerification) *assistantwire.DeliveryVerification {
	out := copied(v)
	if out != nil {
		out.Checks = slices.Clone(v.Checks)
	}
	return out
}

func copied[T any](p *T) *T {
	if p == nil {
		return nil
	}
	cp := *p
	return &cp
}

func (st *TodoStage) pruneDeployments() {
	st.Deployments = maps.Clone(st.Deployments)
	maps.DeleteFunc(st.Deployments, func(url string, _ DeployWatch) bool { return url != st.PR && !slices.Contains(st.PRs, url) })
}

// DeployFor is the last look at whether the PR at url is deployed, the zero one for none.
func (st TodoStage) DeployFor(url string) DeployWatch {
	if st.Deploy != nil && st.Deploy.PR == url {
		return *st.Deploy
	}
	return st.Deployments[url]
}

// observed is what is kept of the PR at url, matched as written first and then by the PR it names.
func (st TodoStage) observed(url string) TodoPRStatus {
	others := st.OtherPRFacts()
	if url == st.PR {
		if st.PRStatus != nil && st.PRStatus.URL == url {
			return *st.PRStatus
		}
	} else {
		for _, f := range others {
			if f.URL == url {
				return f
			}
		}
	}
	want := taskapp.NormalizePRURL(url)
	if want == "" {
		return TodoPRStatus{}
	}
	if st.PRStatus != nil && taskapp.NormalizePRURL(st.PRStatus.URL) == want {
		return *st.PRStatus
	}
	for _, f := range others {
		if taskapp.NormalizePRURL(f.URL) == want {
			return f
		}
	}
	return TodoPRStatus{}
}

func (st *TodoStage) advanceRuntimeStage() {
	if stage := taskapp.RuntimeStageForPhase(st.Phase); projection.StageIndex(stage) > projection.StageIndex(st.Stage) {
		st.Stage = stage
	}
}
