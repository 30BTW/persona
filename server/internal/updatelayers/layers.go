// Package updatelayers merges the hub's own update state, each manager's switch object and each node's deploy state
// into one status (docs/assistant/manager-handover.md §11, "Status layers schema"). It is pure: the hub gathers the
// inputs and forwards the result, so the hub package stays a communication center. Its wire view (RedactedLayers) has
// codes and counts only; titles and refs come from Layers, which only the authorized detail returns.
//
//persona:layer library
package updatelayers

import (
	"reflect"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The layers an item can belong to.
const (
	LayerHub     = "hub"
	LayerManager = "manager"
	LayerNode    = "node"
)

// The item id of the hub's own layer.
const HubID = "hub"

// The state closed set (manager-handover.md §11, "State"). A state outside it is shown as blocked with an "other" blocker.
const (
	StateNotNeeded  = assistantwire.SwitchNotNeeded
	StatePending    = assistantwire.SwitchPending
	StatePreparing  = assistantwire.SwitchPreparing
	StateWaiting    = assistantwire.SwitchWaiting
	StateDraining   = assistantwire.SwitchDraining
	StateSwitching  = assistantwire.SwitchSwitching
	StateConfirming = assistantwire.SwitchConfirming
	StateSwitched   = assistantwire.SwitchSwitched
	StateRolledBack = assistantwire.SwitchRolledBack
	StateFailed     = assistantwire.SwitchFailed
	StateBlocked    = assistantwire.SwitchBlocked
)

// blockerOther is the code of a blocker the hub does not know: clients show an unknown code as "other".
const blockerOther = "other"

// maxRefs caps the refs one blocker carries (manager-handover.md §11: at most 5).
const maxRefs = 5

// overall ranks the states: the overall state is the most severe item's, so a failure is never hidden by a success.
var overallRank = map[string]int{
	StateNotNeeded: 0, StateSwitched: 1, StatePending: 2, StatePreparing: 3, StateWaiting: 4, StateDraining: 5,
	StateConfirming: 6, StateSwitching: 7, StateBlocked: 8, StateRolledBack: 9, StateFailed: 10,
}

// blockerCodes is the closed set of blocker codes (manager-handover.md §11, "Blocker codes").
var blockerCodes = map[string]bool{
	"conversation_turn": true, "conversation_needs_you": true, "conversation_compaction": true,
	"machine_redeploying": true, "machine_unreachable": true, "hub_request": true, "node_request": true,
	"hub_event_backlog": true, "extension_request": true, "extension_live_view": true, "voice_call": true,
	"task_starting": true, "schedule_sending": true, "channel_answer": true, "work_triage": true,
	"handover_drain": true, "schema_incompatible": true, "snapshot_unsupported": true, "hub_epoch_ahead": true,
	"legacy_runners": true, "node_handover": true, blockerOther: true,
}

// degradationCodes is the closed set of §9 degradations (manager-handover.md §11, "Degradation codes").
var degradationCodes = map[string]bool{
	"voice_deferred": true, "voice_cut": true, "takeback_hold_exceeded": true, "crash_extensions_restarted": true,
	"child_extensions_restarted": true, "stage_b_failed": true, "epoch_fence_absent": true, "fallback_restart": true,
}

// hubStates maps the hub's update states (hub/selfupdate.go) onto the state closed set.
var hubStates = map[string]string{
	"idle": StateNotNeeded, "checking": StatePending, "available": StatePending,
	"downloading": StatePreparing, "resolving": StatePreparing, "building": StatePreparing,
	"backing_up": StatePreparing, "applying_backup": StatePreparing, "installing": StatePreparing,
	"waiting_idle": StateWaiting, "restarting": StateSwitching, "confirming": StateConfirming,
	"updated": StateSwitched, "rolled_back": StateRolledBack, "failed": StateFailed,
}

// deployStates maps a node's deploy phase (devices/deploy.go, deploy_legacy.go) onto the state closed set.
var deployStates = map[string]string{
	"transferring": StatePreparing, "waiting_idle": StateWaiting, "switching": StateSwitching,
}

// Version is a from, to or target version.
type Version struct {
	Version string `json:"version,omitempty"`
	Build   int64  `json:"build,omitempty"`
}

// Ref points at one thing that holds a layer back. Its title is for the authorized detail only.
type Ref struct {
	Kind  string `json:"kind"`
	ID    string `json:"id"`
	Title string `json:"title,omitempty"`
}

// Blocker is one code that holds a layer back, with how many things hold it there. Refs are examples (at most 5).
type Blocker struct {
	Code  string `json:"code"`
	Count int    `json:"count"`
	Refs  []Ref  `json:"refs,omitempty"`
}

// Error says why an item has no usable state. Message is for the authorized detail; the wire keeps the code.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
}

// Item is one layer's entry: the hub, one manager or one node.
type Item struct {
	Layer    string     `json:"layer"`
	ID       string     `json:"id"`
	Name     string     `json:"name,omitempty"`
	State    string     `json:"state"`
	From     Version    `json:"from"`
	To       Version    `json:"to"`
	Since    time.Time  `json:"since"`
	Deadline *time.Time `json:"deadline,omitempty"`
	Degraded []string   `json:"degraded,omitempty"`
	Blockers []Blocker  `json:"blockers,omitempty"`
	Error    *Error     `json:"error,omitempty"`
}

// Layers is the merged status: what the hub reports for the whole fleet at one revision.
type Layers struct {
	Epoch       string    `json:"epoch"`
	Revision    int       `json:"revision"`
	GeneratedAt time.Time `json:"generated_at"`
	Target      Version   `json:"target"`
	Overall     string    `json:"overall"`
	Items       []Item    `json:"items"`
}

// RedactedBlocker is a blocker with its code and count only.
type RedactedBlocker struct {
	Code  string `json:"code"`
	Count int    `json:"count"`
}

// RedactedError is an error with its code only.
type RedactedError struct {
	Code string `json:"code"`
}

// RedactedItem is Item without titles, refs or messages: the form the WebSocket event and the list carry.
type RedactedItem struct {
	Layer    string            `json:"layer"`
	ID       string            `json:"id"`
	Name     string            `json:"name,omitempty"`
	State    string            `json:"state"`
	From     Version           `json:"from"`
	To       Version           `json:"to"`
	Since    time.Time         `json:"since"`
	Deadline *time.Time        `json:"deadline,omitempty"`
	Degraded []string          `json:"degraded,omitempty"`
	Blockers []RedactedBlocker `json:"blockers,omitempty"`
	Error    *RedactedError    `json:"error,omitempty"`
}

// RedactedLayers is Layers in the redacted projection. It has no field a title or ref could travel in.
type RedactedLayers struct {
	Epoch       string         `json:"epoch"`
	Revision    int            `json:"revision"`
	GeneratedAt time.Time      `json:"generated_at"`
	Target      Version        `json:"target"`
	Overall     string         `json:"overall"`
	Items       []RedactedItem `json:"items"`
}

// HubInput is the hub's own update: its state, the versions it moves between and the conversations the restart
// would interrupt (Busy). Degraded names the §9 paths this update took.
type HubInput struct {
	State    string
	From     Version
	To       Version
	Busy     []Ref
	Degraded []string
}

// ManagerInput is one manager on the roster. Switch is nil when the manager sent no switch object (an older build).
type ManagerInput struct {
	ID     string
	Name   string
	Online bool
	Switch *assistantwire.SwitchStatus
}

// NodeInput is one computer's deploy state (proto.Machine.DeployPhase, LegacyRunners).
type NodeInput struct {
	ID            string
	Name          string
	DeployPhase   string
	LegacyRunners int
}

// Build merges the three layers into one status. epoch and revision are the hub's; the caller keeps them and bumps
// the revision when Equal says the status changed. Items come in layer order: the hub, managers by id, nodes by id.
func Build(now time.Time, epoch string, revision int, target Version, hub HubInput, managers []ManagerInput, nodes []NodeInput) Layers {
	items := []Item{hubItem(hub)}
	ms := slices.Clone(managers)
	slices.SortFunc(ms, func(a, b ManagerInput) int { return compareIDs(a.ID, b.ID) })
	for _, m := range ms {
		items = append(items, managerItem(m))
	}
	ns := slices.Clone(nodes)
	slices.SortFunc(ns, func(a, b NodeInput) int { return compareIDs(a.ID, b.ID) })
	for _, n := range ns {
		items = append(items, nodeItem(n))
	}
	return Layers{Epoch: epoch, Revision: revision, GeneratedAt: now, Target: target, Overall: overall(items), Items: items}
}

func compareIDs(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func hubItem(in HubInput) Item {
	it := Item{Layer: LayerHub, ID: HubID, Name: HubID, State: StateNotNeeded, From: in.From, To: in.To,
		Degraded: knownDegradations(in.Degraded)}
	if s, ok := hubStates[in.State]; ok {
		it.State = s
	} else {
		it.State = StateBlocked
		it.Blockers = append(it.Blockers, Blocker{Code: blockerOther, Count: 1})
	}
	if n := len(in.Busy); n > 0 {
		it.Blockers = append(it.Blockers, Blocker{Code: "conversation_turn", Count: n, Refs: capRefs(in.Busy)})
	}
	return it
}

func managerItem(in ManagerInput) Item {
	it := Item{Layer: LayerManager, ID: in.ID, Name: in.Name}
	switch {
	case !in.Online:
		it.State = StateBlocked
		it.Blockers = []Blocker{{Code: blockerOther, Count: 1}}
		it.Error = &Error{Code: "offline", Message: "the manager is not connected to the hub"}
	case in.Switch == nil:
		it.State = StateNotNeeded
		it.Error = &Error{Code: "no_switch_report", Message: "the manager sent no switch object (an older build)"}
	default:
		s := in.Switch
		it.State = switchState(s.State)
		it.Since = s.Since
		it.Deadline = s.Deadline
		it.To = Version{Version: s.Target.Version, Build: s.Target.Build}
		it.Degraded = knownDegradations(s.Degraded)
		for _, b := range s.Blockers {
			it.Blockers = append(it.Blockers, Blocker{Code: blockerCode(b.Code), Count: b.Count, Refs: capRefs(refsOf(b.Refs))})
		}
		if it.State == StateBlocked && len(it.Blockers) == 0 {
			// An unknown state is blocked, and says so with an other blocker rather than no reason at all.
			it.Blockers = []Blocker{{Code: blockerOther, Count: 1}}
		}
	}
	return it
}

func nodeItem(in NodeInput) Item {
	it := Item{Layer: LayerNode, ID: in.ID, Name: in.Name, State: StateNotNeeded}
	if in.DeployPhase != "" {
		if s, ok := deployStates[in.DeployPhase]; ok {
			it.State = s
		} else {
			it.State = StateBlocked
			it.Blockers = append(it.Blockers, Blocker{Code: blockerOther, Count: 1})
		}
	}
	if in.LegacyRunners > 0 {
		it.Blockers = append(it.Blockers, Blocker{Code: "legacy_runners", Count: in.LegacyRunners})
	}
	return it
}

// switchState maps a manager's reported state; one outside the closed set is blocked, not guessed at.
func switchState(s string) string {
	if overallRank[s] > 0 || s == StateNotNeeded {
		return s
	}
	return StateBlocked
}

func blockerCode(c string) string {
	if blockerCodes[c] {
		return c
	}
	return blockerOther
}

func knownDegradations(codes []string) []string {
	var out []string
	for _, c := range codes {
		if degradationCodes[c] && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out
}

func refsOf(refs []assistantwire.SwitchRef) []Ref {
	out := make([]Ref, 0, len(refs))
	for _, r := range refs {
		out = append(out, Ref{Kind: r.Kind, ID: r.ID, Title: r.Title})
	}
	return out
}

func capRefs(refs []Ref) []Ref {
	if len(refs) > maxRefs {
		refs = refs[:maxRefs]
	}
	return slices.Clone(refs)
}

func overall(items []Item) string {
	out := StateNotNeeded
	for _, it := range items {
		if overallRank[it.State] > overallRank[out] {
			out = it.State
		}
	}
	return out
}

// Redacted is the wire projection: codes and counts only, no titles, refs or messages.
func (l Layers) Redacted() RedactedLayers {
	out := RedactedLayers{Epoch: l.Epoch, Revision: l.Revision, GeneratedAt: l.GeneratedAt, Target: l.Target,
		Overall: l.Overall, Items: make([]RedactedItem, 0, len(l.Items))}
	for _, it := range l.Items {
		r := RedactedItem{Layer: it.Layer, ID: it.ID, Name: it.Name, State: it.State, From: it.From, To: it.To,
			Since: it.Since, Deadline: it.Deadline, Degraded: slices.Clone(it.Degraded)}
		for _, b := range it.Blockers {
			r.Blockers = append(r.Blockers, RedactedBlocker{Code: b.Code, Count: b.Count})
		}
		if it.Error != nil {
			r.Error = &RedactedError{Code: it.Error.Code}
		}
		out.Items = append(out.Items, r)
	}
	return out
}

// Find returns the item with id, with its titles and refs: the authorized detail.
func (l Layers) Find(id string) (Item, bool) {
	for _, it := range l.Items {
		if it.ID == id {
			return it, true
		}
	}
	return Item{}, false
}

// Equal says whether two snapshots say the same, ignoring when they were generated and their revision. The caller
// bumps the revision when they differ.
func (l Layers) Equal(o Layers) bool {
	a, b := l, o
	a.GeneratedAt, b.GeneratedAt = time.Time{}, time.Time{}
	a.Revision, b.Revision = 0, 0
	return reflect.DeepEqual(a, b)
}

// Since keeps when each item entered its current state, for items whose source does not say (the hub's, a node's).
// Stamp fills Since on every item that has none: the time the item took its present state.
type Since struct {
	at map[string]sinceEntry
}

type sinceEntry struct {
	state string
	since time.Time
}

// Stamp sets Since on each item lacking one, keeping the time an item has been in its state.
func (s *Since) Stamp(items []Item, now time.Time) {
	if s.at == nil {
		s.at = map[string]sinceEntry{}
	}
	seen := map[string]bool{}
	for i := range items {
		it := &items[i]
		key := it.Layer + "/" + it.ID
		seen[key] = true
		prev, ok := s.at[key]
		if !ok || prev.state != it.State {
			prev = sinceEntry{state: it.State, since: now}
			s.at[key] = prev
		}
		if it.Since.IsZero() {
			it.Since = prev.since
		}
	}
	for key := range s.at {
		if !seen[key] {
			delete(s.at, key)
		}
	}
}

// RedactedSwitch is a manager's switch object with codes and counts only, as the roster carries it.
type RedactedSwitch struct {
	State    string            `json:"state"`
	Since    time.Time         `json:"since"`
	Deadline *time.Time        `json:"deadline,omitempty"`
	Target   Version           `json:"target"`
	Degraded []string          `json:"degraded,omitempty"`
	Blockers []RedactedBlocker `json:"blockers,omitempty"`
}

// RedactSwitch projects a manager's switch object onto the wire: its state, its degradations and its blockers' codes
// and counts. Titles and refs never leave through it.
func RedactSwitch(s assistantwire.SwitchStatus) RedactedSwitch {
	out := RedactedSwitch{State: switchState(s.State), Since: s.Since, Deadline: s.Deadline,
		Target: Version{Version: s.Target.Version, Build: s.Target.Build}, Degraded: knownDegradations(s.Degraded)}
	for _, b := range s.Blockers {
		out.Blockers = append(out.Blockers, RedactedBlocker{Code: blockerCode(b.Code), Count: b.Count})
	}
	return out
}

// Summary is one layer's result as a history record keeps it: its state and degradations, nothing more.
type Summary struct {
	Layer    string   `json:"layer"`
	ID       string   `json:"id"`
	State    string   `json:"state"`
	Degraded []string `json:"degraded,omitempty"`
}

// Summary lists each item's result.
func (l Layers) Summary() []Summary {
	out := make([]Summary, 0, len(l.Items))
	for _, it := range l.Items {
		out = append(out, Summary{Layer: it.Layer, ID: it.ID, State: it.State, Degraded: slices.Clone(it.Degraded)})
	}
	return out
}
