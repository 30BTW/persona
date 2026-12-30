package supervisequeue

import (
	"maps"
	"slices"
	"strings"
	"time"
)

const agentSlotMarker = "@agent:"

// SlotDesc carries the normalized fields needed to compute a supervision signal's
// canonical pending/compact/ack slot key.
type SlotDesc struct {
	todo, kind, key, report string
	machine, session, to    string
	prURL, prEventID        string
	deliveryAssociationPR   string
	generationKey           string
	mergeTrainRepo          string
	writeConflictPeer       string
	inboxToAgent            string
	hasTodoDelivery         bool
	hasCards                bool
	inboxForwardFailed      bool
	decisionHandback        bool
	matterEscalated         bool
	leaderDownID            string
	agentSendReplyWakeID    string
	isKeyEventKind          bool
}

// DescribeSlot constructs a SlotDesc from a supervision signal's core identity fields.
func DescribeSlot(todo, kind, key, report, machine, session, to string) SlotDesc {
	return SlotDesc{todo: todo, kind: kind, key: key, report: report, machine: machine, session: session, to: to}
}

// WithPR attaches pull-request and generation dimensions to d.
func (d SlotDesc) WithPR(prURL, prEventID, associationPR, generationKey string) SlotDesc {
	d.prURL, d.prEventID, d.deliveryAssociationPR, d.generationKey = prURL, prEventID, associationPR, generationKey
	return d
}

// WithRoute attaches external/special route keys to d.
func (d SlotDesc) WithRoute(mergeTrainRepo, writeConflictPeer, inboxToAgent, leaderDownID, agentSendReplyWakeID string) SlotDesc {
	d.mergeTrainRepo, d.writeConflictPeer, d.inboxToAgent = mergeTrainRepo, writeConflictPeer, inboxToAgent
	d.leaderDownID, d.agentSendReplyWakeID = leaderDownID, agentSendReplyWakeID
	return d
}

// WithFlags attaches boolean classification flags to d.
func (d SlotDesc) WithFlags(hasTodoDelivery, hasCards, inboxForwardFailed, decisionHandback, matterEscalated, isKeyEventKind bool) SlotDesc {
	d.hasTodoDelivery, d.hasCards, d.inboxForwardFailed = hasTodoDelivery, hasCards, inboxForwardFailed
	d.decisionHandback, d.matterEscalated, d.isKeyEventKind = decisionHandback, matterEscalated, isKeyEventKind
	return d
}

// SignalSlotID computes the canonical pending/compact/ack slot ID for d.
// Signals with an explicit single-agent source (non-empty machine and session)
// of a per-agent kind receive an isolated computer+session slot; task-level and
// unattributed signals retain their task-level slot.
func SignalSlotID(d SlotDesc, normalizePR func(string) string) string {
	switch {
	case d.matterEscalated:
		return d.kind + "@" + d.key
	case d.leaderDownID != "":
		return d.leaderDownID
	case d.kind == "foreground_stalled":
		return d.todo + "|" + d.kind + "@" + d.machine + "/" + d.session
	case d.kind == "report":
		return ReportID(d.todo, d.report, d.key, d.deliveryAssociationPR, d.generationKey, d.machine, d.session, normalizePR)
	case d.mergeTrainRepo != "":
		return d.todo + "|" + d.kind + "@" + d.mergeTrainRepo
	case d.writeConflictPeer != "":
		return d.todo + "|" + d.kind + "@" + d.writeConflictPeer
	case d.kind == "draft_pr", d.kind == "pr_conflict" && d.prURL != "":
		return d.todo + "|" + d.kind + "@" + d.prURL
	case d.isKeyEventKind || d.kind == "recovered" && d.hasTodoDelivery || d.decisionHandback:
		return d.todo + "|" + d.kind + "@" + d.key
	case d.kind == "pr_merged":
		pr := d.prURL
		if normalizePR != nil {
			pr = normalizePR(pr)
		}
		id := d.todo + "|" + d.kind + "@" + pr
		if d.generationKey != "" {
			id += "@" + d.generationKey
		}
		return id
	case d.kind == "pr_event":
		id := d.todo + "|" + d.kind + "@" + d.prURL + ":" + d.report
		if d.prEventID != "" {
			id += ":" + d.prEventID
		}
		return id
	case d.kind == "check":
		return d.todo + "|" + d.kind + ":" + d.report
	case d.agentSendReplyWakeID != "":
		return d.agentSendReplyWakeID
	case d.kind == "ask":
		return d.todo + "|" + d.kind + "@" + d.to
	case d.kind == "escalated" && d.hasCards:
		return d.todo + "|" + d.kind + ":cards"
	case d.kind == "inbox" && d.inboxToAgent == "sent":
		return d.todo + "|" + d.kind + ":agent_copy"
	case d.kind == "inbox" && d.inboxToAgent == "unhandled":
		return d.todo + "|" + d.kind + ":unhandled@" + d.key
	case d.inboxForwardFailed:
		return d.todo + "|" + d.kind + ":forward-failed@" + d.key
	case d.kind == "direction_idle":
		return d.kind + "@" + d.key
	default:
		return AgentScopedSlotID(d.todo, d.kind, d.machine, d.session)
	}
}

// ScopeAgentSlot appends a collision-free, canonical computer+session suffix to base
// when both machine and session are non-empty after trimming. Task-level signals
// (missing either machine or session) keep base unchanged.
func ScopeAgentSlot(base, machine, session string) string {
	m := strings.TrimSpace(machine)
	s := strings.TrimSpace(session)
	if m == "" || s == "" {
		return base
	}
	return base + agentSlotMarker + encodeSlotToken(m) + "/" + encodeSlotToken(s)
}

// AgentScopedKind reports whether kind represents a per-agent turn-end stop signal
// that should occupy an independent slot per (machine, session) when attributed.
// Reports use ReportID; task-level and watch-polling signals (such as all_stopped,
// outage_recovery, stalled, no_progress, orphaned, recovered, decision_reply, failed,
// started, check, inbox, ask) return false.
func AgentScopedKind(kind string) bool {
	switch kind {
	case "idle", "interrupted", "unjudged", "review":
		return true
	}
	return false
}

// AgentScopedSlotID builds the pending/compact/ack slot ID for todo and kind,
// incorporating normalized (machine, session) for per-agent signal kinds and
// preserving the task-level key when unattributed or task-scoped.
func AgentScopedSlotID(todo, kind, machine, session string) string {
	base := todo + "|" + kind
	if !AgentScopedKind(kind) {
		return base
	}
	return ScopeAgentSlot(base, machine, session)
}

// StripAgentSlot removes the @agent:<m>/<s> scope segment from id (whether
// terminal or followed by a suffix such as @after:<gen>), returning the
// corresponding pre-upgrade task-level slot key.
func StripAgentSlot(id string) (string, bool) {
	idx := strings.LastIndex(id, agentSlotMarker)
	if idx <= 0 {
		return "", false
	}
	prefix := id[:idx]
	rest := id[idx+len(agentSlotMarker):]
	scope, after, hasAfter := strings.Cut(rest, "@")
	m, s, hasSlash := strings.Cut(scope, "/")
	if !hasSlash || m == "" || s == "" || strings.Contains(s, "/") {
		return "", false
	}
	if hasAfter {
		if after == "" {
			return "", false
		}
		return prefix + "@" + after, true
	}
	return prefix, true
}

// LegacyPendingSlot returns the pre-upgrade task-level pending slot corresponding to id
// (including report generation and suffix variants), or "" when id is already task-level.
func LegacyPendingSlot(id string) string {
	base, ok := StripAgentSlot(id)
	if !ok {
		return ""
	}
	return base
}

// AgentSlotScope extracts the canonical encoded "<machine>/<session>" scope from id
// (including report generation slots with @after:... and foreground_stalled@m/s slots),
// or "" when id is task-level.
func AgentSlotScope(id string) string {
	if idx := strings.LastIndex(id, agentSlotMarker); idx > 0 {
		rest := id[idx+len(agentSlotMarker):]
		if scope, _, hasAfter := strings.Cut(rest, "@"); hasAfter {
			rest = scope
		}
		m, s, hasSlash := strings.Cut(rest, "/")
		if hasSlash && m != "" && s != "" && !strings.Contains(s, "/") {
			return rest
		}
	}
	if _, rest, ok := strings.Cut(id, "|foreground_stalled@"); ok && rest != "" {
		if m, s, hasSlash := strings.Cut(rest, "/"); hasSlash {
			m, s = strings.TrimSpace(m), strings.TrimSpace(s)
			if m != "" && s != "" {
				return encodeSlotToken(m) + "/" + encodeSlotToken(s)
			}
		}
	}
	return ""
}

// splitEmbeddedMachineSlot splits "<prefix>@<machine>/<session>" for kinds that
// embed machine directly in the slot key without the @agent: marker.
func splitEmbeddedMachineSlot(id string) (prefix, machine, session string, ok bool) {
	var rest string
	if p, r, found := strings.Cut(id, "|foreground_stalled@"); found && p != "" && r != "" {
		prefix, rest = p+"|foreground_stalled@", r
	} else if r, found := strings.CutPrefix(id, "leader_down@"); found && r != "" {
		prefix, rest = "leader_down@", r
	} else {
		return "", "", "", false
	}
	m, s, hasSlash := strings.Cut(rest, "/")
	if !hasSlash || m == "" || s == "" {
		return "", "", "", false
	}
	return prefix, m, s, true
}

// IsLegacySlotFor reports whether oldID is a pre-upgrade task-level slot or an
// uncanonical machine-alias variant of newID (including @after:<gen> and suffix
// variants, plus embedded-machine slots such as foreground_stalled and leader_down).
func IsLegacySlotFor(oldID, newID string) bool {
	if oldID == "" || newID == "" || oldID == newID {
		return false
	}
	if newBase := LegacyPendingSlot(newID); newBase != "" {
		if oldID == newBase {
			return true
		}
		if oldBase := LegacyPendingSlot(oldID); oldBase != "" && oldBase == newBase {
			return true
		}
	}
	oldPrefix, _, oldSess, oldOK := splitEmbeddedMachineSlot(oldID)
	newPrefix, _, newSess, newOK := splitEmbeddedMachineSlot(newID)
	return oldOK && newOK && oldPrefix == newPrefix && oldSess == newSess
}

// ShouldMigratePendingSlot reports whether a persisted entry keyed by oldID should
// be rekeyed to newID during restart recovery.
func ShouldMigratePendingSlot(oldID, newID, kind, key, association string, decisionHandback bool) bool {
	if oldID == newID {
		return false
	}
	return IsLegacySlotFor(oldID, newID) || decisionHandback ||
		kind == "report" && (association != "" || strings.HasPrefix(key, "missing-delivery-pr:"))
}

// MatchesPendingSlot reports whether slot id equals base, is an agent-scoped
// derivative of base (base + "@agent:..."), or strips its @agent: segment to base.
func MatchesPendingSlot(id, base string) bool {
	if id == base || strings.HasPrefix(id, base+agentSlotMarker) {
		return true
	}
	stripped, ok := StripAgentSlot(id)
	return ok && stripped == base
}

// MatchesAnyPendingSlot reports whether id matches any base in bases.
func MatchesAnyPendingSlot(id string, bases []string) bool {
	for _, base := range bases {
		if MatchesPendingSlot(id, base) {
			return true
		}
	}
	return false
}

// DeletePendingSlots removes every entry in m matching any base in bases
// (both exact task-level keys and per-agent @agent: derivatives).
func DeletePendingSlots[V any](m map[string]V, bases ...string) {
	if len(m) == 0 || len(bases) == 0 {
		return
	}
	for id := range m {
		if MatchesAnyPendingSlot(id, bases) {
			delete(m, id)
		}
	}
}

// HasPendingSlot reports whether m contains base or any per-agent derivative of base.
func HasPendingSlot[V any](m map[string]V, base string) bool {
	if _, ok := m[base]; ok {
		return true
	}
	for id := range m {
		if MatchesPendingSlot(id, base) {
			return true
		}
	}
	return false
}

// FindPendingSlot returns the exact entry at base if present, otherwise the
// lexicographically first per-agent derivative of base.
func FindPendingSlot[V any](m map[string]V, base string) (V, bool) {
	if v, ok := m[base]; ok {
		return v, true
	}
	var bestKey string
	var bestVal V
	found := false
	for id, v := range m {
		if MatchesPendingSlot(id, base) && (!found || id < bestKey) {
			bestKey, bestVal, found = id, v, true
		}
	}
	return bestVal, found
}

// MigratePendingSlots normalizes persisted pending entries in place on restart recovery.
// It canonicalizes machine identifiers, rekeys legacy task-level or machine-alias slots
// (including embedded-machine slots whose canonical ID changed after normalization) while
// preserving unattributed task-level entries, and merges colliding entries deterministically
// in sorted key order.
func MigratePendingSlots[S any](
	pending map[string]S,
	normalize func(S) (S, bool),
	idOf func(S) string,
	shouldMigrate func(oldID, newID string, g S) bool,
	merge func(existing, incoming S) S,
) bool {
	if len(pending) == 0 {
		return false
	}
	keys := slices.Sorted(maps.Keys(pending))
	next := make(map[string]S, len(pending))
	type move struct {
		target string
		sig    S
	}
	var moves []move
	changed := false
	for _, oldID := range keys {
		orig := pending[oldID]
		origID := idOf(orig)
		g := orig
		normChanged := false
		if normalize != nil {
			g, normChanged = normalize(g)
			changed = changed || normChanged
		}
		newID := idOf(g)
		if oldID != newID && (normChanged && origID != newID || shouldMigrate(oldID, newID, g)) {
			moves = append(moves, move{target: newID, sig: g})
			changed = true
			continue
		}
		next[oldID] = g
	}
	if !changed {
		return false
	}
	for _, mv := range moves {
		if existing, exists := next[mv.target]; exists && merge != nil {
			next[mv.target] = merge(existing, mv.sig)
		} else {
			next[mv.target] = mv.sig
		}
	}
	clear(pending)
	maps.Copy(pending, next)
	return true
}

// MergeMigratedSlot merges two colliding pending slots during migration so the
// newer timestamp's payload wins while preserving the earliest non-zero timestamp.
func MergeMigratedSlot[S any](
	existing, incoming S,
	timeOf func(S) time.Time,
	setTime func(S, time.Time) S,
	merge func(older, newer S) S,
) S {
	older, newer := existing, incoming
	if timeOf(incoming).Before(timeOf(existing)) {
		older, newer = incoming, existing
	}
	merged := merge(older, newer)
	if t := timeOf(older); !t.IsZero() && (timeOf(merged).IsZero() || t.Before(timeOf(merged))) {
		merged = setTime(merged, t)
	}
	return merged
}

func encodeSlotToken(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	const hexDigits = "0123456789ABCDEF"
	for i := range len(raw) {
		c := raw[i]
		if isSafeSlotByte(c) {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hexDigits[c>>4])
		b.WriteByte(hexDigits[c&0x0f])
	}
	return b.String()
}

func isSafeSlotByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-'
}
