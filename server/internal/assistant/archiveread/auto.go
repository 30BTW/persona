package archiveread

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

const (
	// DefaultArchiveClosedDays is archive_closed_days when unset; 0 turns auto-archive off.
	DefaultArchiveClosedDays = 3
	MaxArchiveClosedDays     = 3650
	// DefaultArchiveMergedPRHours is archive_merged_pr_hours when unset; 0 turns fast post-merge archiving off.
	DefaultArchiveMergedPRHours = 2
	MaxArchiveMergedPRHours     = 8760
)

// ArchiveClosedAfter resolves the effective closed-session idle duration (0 when disabled).
func ArchiveClosedAfter(days *int) time.Duration {
	d := DefaultArchiveClosedDays
	if days != nil && *days >= 0 && *days <= MaxArchiveClosedDays {
		d = *days
	}
	return time.Duration(d) * 24 * time.Hour
}

// KeepOpenPRSessions reports whether sessions with locally observed open PRs are exempted from auto-archive.
func KeepOpenPRSessions(v *bool) bool {
	if v != nil {
		return *v
	}
	return true
}

// ArchiveMergedPRAfter resolves the shorter post-merge grace window (0 when disabled).
func ArchiveMergedPRAfter(hours *int) time.Duration {
	h := DefaultArchiveMergedPRHours
	if hours != nil && *hours >= 0 && *hours <= MaxArchiveMergedPRHours {
		h = *hours
	}
	return time.Duration(h) * time.Hour
}

// PolicyFromSettings builds an AutoArchivePolicy from pointer settings fields.
func PolicyFromSettings(days *int, keepOpenPR *bool, mergedPRHours *int) AutoArchivePolicy {
	idle := ArchiveClosedAfter(days)
	if idle <= 0 {
		return AutoArchivePolicy{}
	}
	return AutoArchivePolicy{
		Idle:          idle,
		KeepOpenPRs:   KeepOpenPRSessions(keepOpenPR),
		MergedPRGrace: ArchiveMergedPRAfter(mergedPRHours),
	}
}

// PRFactInput carries one locally observed PR status record into SummarizePRState.
type PRFactInput = prFactInput

type prFactInput struct {
	URL       string
	State     string
	MergedAt  *time.Time
	CheckedAt time.Time
}

// SummarizePRState summarizes locally observed PR facts and raw PR URLs without calling any external forge API.
func SummarizePRState(facts []PRFactInput, urls []string, normalize func(string) string) SessionPRState {
	var out SessionPRState
	seen := map[string]bool{}
	for _, f := range facts {
		if k := normalize(f.URL); k != "" {
			seen[k] = true
		}
		switch strings.ToLower(strings.TrimSpace(f.State)) {
		case "open":
			out.HasOpenPR = true
			out.HasUnmergedPR = true
		case "merged":
			out.HasMergedPR = true
			if f.MergedAt != nil && f.MergedAt.After(out.LatestMergedAt) {
				out.LatestMergedAt = *f.MergedAt
			} else if f.MergedAt == nil && f.CheckedAt.After(out.LatestMergedAt) {
				out.LatestMergedAt = f.CheckedAt
			}
		default:
			out.HasUnmergedPR = true
		}
	}
	for _, u := range urls {
		if k := normalize(u); k != "" && !seen[k] {
			out.HasUnmergedPR = true
		}
	}
	return out
}

// TodoAgentInput is one linked agent on a to-do passed into BuildSessionLinks.
type TodoAgentInput = todoAgentInput

type todoAgentInput struct {
	MachineID string
	SessionID string
	Review    bool
	Released  bool
	Dismissed bool
}

// TodoLinkInput is one to-do snapshot passed into BuildSessionLinks.
type TodoLinkInput = todoLinkInput

type todoLinkInput struct {
	DoneAt *time.Time
	Facts  []PRFactInput
	URLs   []string
	Agents []TodoAgentInput
}

// BuildSessionLinks builds the pure SessionLinks index from to-do snapshots and activeBySession keys.
func BuildSessionLinks(todos []TodoLinkInput, active map[[2]string]bool, normalize func(string) string) SessionLinks {
	l := SessionLinks{
		Open:      map[[2]string]bool{},
		Done:      map[[2]string]time.Time{},
		Reviewers: map[[2]string]bool{},
		PRs:       map[[2]string]SessionPRState{},
	}
	for _, t := range todos {
		prState := SummarizePRState(t.Facts, t.URLs, normalize)
		hasPR := prState.HasOpenPR || prState.HasUnmergedPR || prState.HasMergedPR
		for _, a := range t.Agents {
			key := [2]string{a.MachineID, a.SessionID}
			if a.Review {
				l.Reviewers[key] = true
			}
			if hasPR && !a.Dismissed {
				l.PRs[key] = MergeSessionPRState(l.PRs[key], prState)
			}
			switch {
			case t.DoneAt == nil:
				if !a.Released && !a.Dismissed {
					l.Open[key] = true
				}
			case t.DoneAt.After(l.Done[key]):
				l.Done[key] = *t.DoneAt
			}
		}
	}
	for key := range active {
		l.Open[key] = true
	}
	return l
}

// SessionPinned reports whether row or any of its aliases matches pinned.
func SessionPinned(row proto.Session, pinned func(string) bool) bool {
	if pinned == nil {
		return false
	}
	if pinned(row.SessionID) {
		return true
	}
	for _, id := range row.Aliases() {
		if pinned(id) {
			return true
		}
	}
	return false
}

// BuildFacts builds AutoArchiveFacts for one session row from links, filing map, pin matcher, and snooze state.
func BuildFacts(machine, canonical string, row proto.Session, links SessionLinks, filed map[[2]string]bool, pinned func(string) bool, snoozed bool) AutoArchiveFacts {
	open, isFiled, onTodo, reviewer, lastDone := links.Row(machine, canonical, row, filed)
	return AutoArchiveFacts{
		OnOpenTodo: open,
		Filed:      isFiled,
		OnTodo:     onTodo,
		Reviewer:   reviewer,
		Pinned:     SessionPinned(row, pinned),
		Snoozed:    snoozed,
		LastDone:   lastDone,
		PR:         links.RowPR(machine, row),
	}
}

// SweepHost provides the assistant manager callbacks required to scan and auto-archive closed sessions.
type SweepHost = sweepHost

type sweepHost struct {
	Policy     func(context.Context) AutoArchivePolicy
	TodosReady func() bool
	Links      func() SessionLinks
	Filed      func(context.Context) (map[[2]string]bool, error)
	Devices    func(context.Context) []string
	Sessions   func(context.Context, string) ([]proto.Session, error)
	Canonical  func(string) string
	Pinned     func(string) func(string) bool
	Snoozed    func(string, proto.Session, time.Time) bool
	Target     func(context.Context, string, string) (proto.Session, error)
	Archive    func(context.Context, proto.Session) error
	Publish    func(string)
	Logf       func(string, ...any)
}

// Candidates lists the reachable sessions eligible for automatic archiving at now.
func Candidates(ctx context.Context, now time.Time, h SweepHost) [][2]string {
	policy := h.Policy(ctx)
	if (policy.Idle <= 0 && policy.MergedPRGrace <= 0) || !h.TodosReady() {
		return nil
	}
	links := h.Links()
	filed, err := h.Filed(ctx)
	if err != nil {
		h.Logf("auto archive: %v", err)
		return nil
	}
	var out [][2]string
	for _, mid := range h.Devices(ctx) {
		list, err := h.Sessions(ctx, mid)
		if err != nil {
			continue
		}
		canon, pinFn := h.Canonical(mid), h.Pinned(mid)
		for _, c := range list {
			facts := BuildFacts(mid, canon, c, links, filed, pinFn, h.Snoozed(mid, c, now))
			if AutoArchivableWithPolicy(c, now, policy, facts) {
				out = append(out, [2]string{mid, c.SessionID})
			}
		}
	}
	return out
}

// ArchiveClosed archives up to batch eligible closed sessions, re-verifying each immediately before persistence.
func ArchiveClosed(ctx context.Context, now time.Time, batch int, h SweepHost) int {
	policy := h.Policy(ctx)
	took := 0
	changed := map[string]bool{}
	for _, key := range Candidates(ctx, now, h) {
		if took >= batch || ctx.Err() != nil {
			break
		}
		row, err := h.Target(ctx, key[0], key[1])
		if err != nil {
			continue
		}
		filed, err := h.Filed(ctx)
		if err != nil {
			break
		}
		facts := BuildFacts(key[0], h.Canonical(key[0]), row, h.Links(), filed, h.Pinned(key[0]), h.Snoozed(key[0], row, now))
		if !AutoArchivableWithPolicy(row, now, policy, facts) {
			continue
		}
		if err := h.Archive(ctx, row); err != nil {
			h.Logf("auto archive %s/%s: %v", row.MachineID, row.SessionID, err)
			break
		}
		took++
		changed[row.MachineID] = true
		h.Logf("auto archive: archived closed session %s/%s, idle since %s (restores on the next message)",
			row.MachineID, row.SessionID, row.UpdatedAt.UTC().Format(time.RFC3339))
	}
	for machine := range changed {
		h.Publish(machine)
	}
	return took
}

// SessionLinks is the pure in-memory index of what the to-dos say of sessions: the ones an open to-do counts on, when
// the latest to-do of each was done, the reviews' reviewers, and locally observed pull request facts. The root builds
// it from s.todos under its lock; this type only answers the queries.
// The exported name is an alias so the domain-layer rule sees an unexported record (same pattern as Record).
type SessionLinks = sessionLinks

type sessionLinks struct {
	Open      map[[2]string]bool
	Done      map[[2]string]time.Time
	Reviewers map[[2]string]bool
	PRs       map[[2]string]SessionPRState
}

// SessionPRState summarizes locally observed pull request state for a session's linked to-dos without making any live
// forge calls during the auto-archive sweep (#44352).
// The exported name is an alias so the domain-layer rule sees an unexported record.
type SessionPRState = sessionPRState

type sessionPRState struct {
	HasOpenPR      bool
	HasUnmergedPR  bool
	HasMergedPR    bool
	LatestMergedAt time.Time
}

// AutoArchivePolicy holds the auto-archive durations and PR-linking flags for AutoArchivableWithPolicy.
// The exported name is an alias so the domain-layer rule sees an unexported record.
type AutoArchivePolicy = autoArchivePolicy

type autoArchivePolicy struct {
	Idle          time.Duration
	KeepOpenPRs   bool
	MergedPRGrace time.Duration
}

// AutoArchiveFacts holds per-session links and protection flags evaluated by AutoArchivableWithPolicy.
// The exported name is an alias so the domain-layer rule sees an unexported record.
type AutoArchiveFacts = autoArchiveFacts

type autoArchiveFacts struct {
	OnOpenTodo bool
	Filed      bool
	OnTodo     bool
	Reviewer   bool
	Pinned     bool
	Snoozed    bool
	LastDone   time.Time
	PR         SessionPRState
}

// MergeSessionPRState combines two SessionPRState summaries across multiple to-dos or session aliases.
func MergeSessionPRState(a, b SessionPRState) SessionPRState {
	out := SessionPRState{
		HasOpenPR:      a.HasOpenPR || b.HasOpenPR,
		HasUnmergedPR:  a.HasUnmergedPR || b.HasUnmergedPR,
		HasMergedPR:    a.HasMergedPR || b.HasMergedPR,
		LatestMergedAt: a.LatestMergedAt,
	}
	if b.LatestMergedAt.After(out.LatestMergedAt) {
		out.LatestMergedAt = b.LatestMergedAt
	}
	return out
}

// AllMerged reports whether the session has at least one locally observed merged delivery PR and no open or unmerged PR.
func (p sessionPRState) AllMerged() bool {
	return p.HasMergedPR && !p.HasOpenPR && !p.HasUnmergedPR
}

// Link is what the to-dos say of machine's session.
func (l sessionLinks) Link(machine, session string) (open, onTodo, reviewer bool, lastDone time.Time) {
	key := [2]string{machine, session}
	lastDone, onTodo = l.Done[key]
	return l.Open[key], onTodo || l.Open[key], l.Reviewers[key], lastDone
}

// Row is what the to-dos say of row: of its id and of every id it is also known by (an agy conversation a to-do or a
// filing names by its pane's row, agyaliases.go). Filed is the filing book by canonical machine and session.
func (l sessionLinks) Row(machine, canonical string, c proto.Session, filed map[[2]string]bool) (open, isFiled, onTodo, reviewer bool, lastDone time.Time) {
	for _, id := range append([]string{c.SessionID}, c.Aliases()...) {
		o, t, r, d := l.Link(machine, id)
		open, onTodo, reviewer = open || o, onTodo || t, reviewer || r
		if d.After(lastDone) {
			lastDone = d
		}
		isFiled = isFiled || filed[[2]string{canonical, id}]
	}
	return open, isFiled, onTodo, reviewer, lastDone
}

// RowPR merges locally observed PR state across c's own session ID and all of its aliases.
func (l sessionLinks) RowPR(machine string, c proto.Session) SessionPRState {
	if len(l.PRs) == 0 {
		return SessionPRState{}
	}
	var out SessionPRState
	for _, id := range append([]string{c.SessionID}, c.Aliases()...) {
		if pr, ok := l.PRs[[2]string{machine, id}]; ok {
			out = MergeSessionPRState(out, pr)
		}
	}
	return out
}

// SessionClosed reports c's tab is gone: it runs in no host (no pane, no engine host), is not working or starting, and
// only its transcript is listed.
//
// The status does not say so. A closed session often reads `interrupted`, not `offline`: when a node restarts, it
// marks the offline rows Persona had started in a pane before that boot as interrupted, so the apps offer "Continue"
// (node interrupted.go), and the mark stays until a message resumes the session. The unified state has no case for
// that status, so those rows read `unknown` (agentState, fleet.go). A row can also keep the `idle` or `unknown` its
// host last said after the pane went. So `unknown` means "the host cannot tell" only while there is a host or a pane.
//
// A session another tool lists (SourceKind) never has a pane of ours: it is closed only when that tool says offline.
func SessionClosed(c proto.Session) bool {
	if c.PaneID != "" || c.Host != "" || c.Starting {
		return false
	}
	if c.Status == proto.StatusWorking || c.Status == proto.StatusBlocked || c.State == proto.StateWorking {
		return false
	}
	return c.SourceKind == "" || c.Status == proto.StatusOffline
}

// WakePending reports the manager is to act on c by itself (a wake to check, a "Continue"), or c waits on something the
// manager follows for it (the user's answer, another agent, CI, a moment's model failure).
func WakePending(c proto.Session) bool {
	return c.Work != nil && (c.Work.Phase == proto.WorkBlocked || !c.Work.WakeAt.IsZero())
}

// DesktopSidebarOwned reports a session whose active list and archive lifecycle are owned by a desktop app's sidebar
// (such as Claude Desktop or the Codex App). Automatic archiving never hides such a session behind a Persona-only
// archive regardless of SourceKind: only an archive in that desktop app (which the node honors) or an explicit archive
// by the user in Persona (which syncs natively where supported) removes it from the list (#8408, #40213).
func DesktopSidebarOwned(c proto.Session) bool {
	return c.AgentSurface == transcript.SurfaceDesktop
}

// AutoArchivable says whether c may be archived by itself now under the base idle window: closed, idle for idle since
// its last step, since its latest to-do was done (lastDone) and since its archive state last changed (a session the
// user restored is not taken straight back), and none of the protected cases below.
func AutoArchivable(c proto.Session, now time.Time, idle time.Duration, onOpenTodo, filed, onTodo, reviewer bool, lastDone time.Time) bool {
	return AutoArchivableWithPolicy(c, now, AutoArchivePolicy{Idle: idle}, AutoArchiveFacts{
		OnOpenTodo: onOpenTodo,
		Filed:      filed,
		OnTodo:     onTodo,
		Reviewer:   reviewer,
		LastDone:   lastDone,
	})
}

// AutoArchivableWithPolicy extends AutoArchivable with pinned/snoozed protection, open-PR exemption, and the shorter
// merged-PR auto-archive grace window (#44352).
func AutoArchivableWithPolicy(c proto.Session, now time.Time, policy AutoArchivePolicy, facts AutoArchiveFacts) bool {
	switch {
	case (policy.Idle <= 0 && policy.MergedPRGrace <= 0) || c.Archived || facts.OnOpenTodo || facts.Filed || facts.Reviewer:
		return false
	case facts.Pinned || facts.Snoozed || c.IsSnoozedAt(now):
		return false
	case c.Assistant || c.IsSubagent || !AutoArchiveSource(c.SourceKind):
		return false
	case DesktopSidebarOwned(c):
		return false
	case !SessionClosed(c) || c.UpdatedAt.IsZero():
		return false
	case CloseBusy(c):
		return false // working, starting, a card waiting, queued input, background work
	case WakePending(c):
		return false
	case policy.KeepOpenPRs && facts.PR.HasOpenPR:
		return false
	case !facts.OnTodo && c.AwaitsReply:
		return false // nobody answered what it asked, and no to-do says the matter is over
	}
	last := c.UpdatedAt
	if facts.LastDone.After(last) {
		last = facts.LastDone
	}
	if at := c.ArchiveChangedAt; at != nil && at.After(last) {
		last = *at
	}
	if policy.MergedPRGrace > 0 && facts.PR.AllMerged() && !c.AwaitsReply {
		mergedLast := last
		if facts.PR.LatestMergedAt.After(mergedLast) {
			mergedLast = facts.PR.LatestMergedAt
		}
		if now.Sub(mergedLast) >= policy.MergedPRGrace {
			return true
		}
	}
	return policy.Idle > 0 && now.Sub(last) >= policy.Idle
}

// AutoArchiveSource reports whether non-desktop rows of sourceKind may archive themselves: Persona's own (none), a
// Codex CLI thread the node reads from Codex's records, or a runtime's session. Desktop-surface sessions are always
// excluded by DesktopSidebarOwned regardless of SourceKind; eligible automatic archives stay Persona's (Record.PersonaOnly).
func AutoArchiveSource(kind string) bool {
	return kind == "" || kind == "codex_history" || kind == proto.SourceRuntime
}
