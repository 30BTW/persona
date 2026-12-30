package todohistory

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

const (
	Reviews     = "review"
	Brief       = "brief"
	reviewLimit = 20
	reviewBytes = 256 << 10
	// The scope ledger is itself capped at 100. Leave room for the current
	// dispatch, clocks, completion and recent activity even at that boundary.
	briefLimit = 128
	briefBytes = 1 << 20
)

type event struct {
	At          json.RawMessage `json:"at"`
	Kind        string          `json:"kind"`
	Verdict     string          `json:"verdict"`
	UserCheck   bool            `json:"user_check"`
	Decided     string          `json:"decided"`
	DecidedTold time.Time       `json:"decided_told"`
	Todo        string          `json:"todo_id"`
	Round       string          `json:"round_id"`
	ReworkRound int             `json:"round"`
	By          string          `json:"by"`
	Approval    *struct {
		Conversation string   `json:"conversation"`
		Via          []string `json:"via"`
	} `json:"approval"`
	WorkMode       string          `json:"work_mode"`
	CompletionMode string          `json:"completion_mode"`
	DoneWhen       json.RawMessage `json:"done_when"`
	Note           string          `json:"note"`
	EstimateSource string          `json:"estimate_source"`
	Expect         int             `json:"expect_minutes"`
	AgentWait      *struct {
		Wake time.Time `json:"wake_sent_at"`
	} `json:"agent_wait"`
}

type selection struct {
	entries []json.RawMessage
	events  []event
	keep    []bool
	preview json.RawMessage
}

func decode(raw []byte) ([]json.RawMessage, error) {
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	return items, nil
}

// Select returns a mask in input order. Both writers use the same serialized
// byte budget. Copying the selected values preserves process-local identities.
func Select(kind string, raw []byte) ([]bool, error) {
	p, err := selectEvents(kind, raw)
	return p.keep, err
}

func selectEvents(kind string, raw []byte) (selection, error) {
	entries, err := decode(raw)
	if err != nil {
		return selection{}, err
	}
	n := len(entries)
	s := selection{entries: entries, events: make([]event, n), keep: make([]bool, n)}
	limit, budget := reviewLimit, reviewBytes
	if kind == Brief {
		limit, budget = briefLimit, briefBytes
	} else if kind != Reviews {
		return selection{}, errors.New("unknown history kind")
	}
	// One opening bracket plus a comma or closing bracket for each item.
	budget--
	for i, item := range entries {
		if len(item) == 0 || item[0] != '{' || json.Unmarshal(item, &s.events[i]) != nil {
			return selection{}, errors.New("invalid history event")
		}
		// Normalize insignificant jsonb whitespace and HTML escaping for both
		// freshly marshaled input and a previous PostgreSQL read.
		s.entries[i], err = json.Marshal(item)
		if err != nil {
			return selection{}, err
		}
	}
	// Priority is independent of chronology. Materialize in input order so
	// pending work can outlive intervening observations without moving them.
	pin := func(i int) {
		if i < 0 || s.keep[i] || limit == 0 {
			return
		}
		size := len(s.entries[i]) + 1
		if size > budget {
			return
		}
		s.keep[i] = true
		limit--
		budget -= size
	}
	if n > 0 && len(s.entries[n-1])+1 > budget {
		// A single legacy event may exceed the entire budget. Keep its state
		// transition visible, and store the complete event at the same position.
		s.preview, err = preview(s.entries[n-1], budget-1)
		if err != nil {
			return selection{}, err
		}
		s.keep[n-1] = true
		limit--
		budget -= len(s.preview) + 1
	} else {
		pin(n - 1)
	}
	seen := map[string]bool{}
	latest := func(i int, key string) {
		if !seen[key] {
			pin(i)
			seen[key] = true
		}
	}
	if kind == Reviews {
		if n > 0 && strings.HasPrefix(s.events[n-1].Note, "outward-promise:") {
			pin(n - 2)
		}
		for i := n - 1; i >= 0; i-- {
			e := s.events[i]
			if e.Verdict == "rework" || e.Verdict == "accepted" && !e.UserCheck || e.Verdict == "cancelled" {
				pin(i)
				break
			}
		}
		// A later rework does not acknowledge an owner recheck or a decision.
		for i := n - 1; i >= 0; i-- {
			e := s.events[i]
			if e.Verdict == "parked" && e.Decided != "" && e.DecidedTold.IsZero() {
				latest(i, "decided")
			}
			if e.Verdict == "accepted" || e.Verdict == "cancelled" {
				if !seen["acceptance"] && e.UserCheck {
					pin(i)
				}
				seen["acceptance"] = true
			}
		}
		// An outcome can still be awaiting delivery below a newer review.
		for i := n - 1; i >= 0; i-- {
			if w := s.events[i].AgentWait; w != nil && w.Wake.IsZero() {
				pin(i)
			}
		}
		for i := n - 1; i >= 0; i-- {
			e := s.events[i]
			if e.Verdict == "accepted" && !e.UserCheck || e.Verdict == "cancelled" {
				break
			}
			if e.Verdict == "rework" && e.By == "reviewer" {
				pin(i)
			}
		}
	} else {
		for i := n - 1; i >= 0; i-- {
			e := s.events[i]
			switch e.Kind {
			case "scope", "estimate":
				// These own approval provenance, effective criteria, revisions and
				// the cumulative 40/100 limit, including continuation rollback.
				latest(i, e.Kind)
				if e.WorkMode != "" {
					latest(i, "work_mode")
				}
				if e.CompletionMode != "" {
					latest(i, "completion_mode")
				}
				if len(e.DoneWhen) != 0 {
					latest(i, "criteria")
				}
			case "dispatch", "completion", "estimate_due", "overdue":
				latest(i, e.Kind)
			}
			if e.Expect > 0 {
				latest(i, "minutes")
			}
			if e.EstimateSource != "" {
				latest(i, "source")
			}
		}
		// A shared brief can have an active round for each linked task.
		// Keep each latest dispatch ahead of unrelated completed activity.
		done := map[[2]string]bool{}
		for i := n - 1; i >= 0; i-- {
			e := s.events[i]
			key := [2]string{e.Todo, e.Round}
			if e.Kind == "completion" {
				done[key] = true
			}
			if e.Kind == "dispatch" && e.Todo != "" && !seen["task:"+e.Todo] {
				seen["task:"+e.Todo] = true
				if !done[key] {
					pin(i)
				}
			}
		}
		for i := n - 1; i >= 0; i-- {
			e := s.events[i]
			if e.Kind == "scope" || e.Kind == "estimate" || e.By != "" || e.Approval != nil {
				pin(i)
			}
		}
	}
	for i := n - 1; i >= 0 && limit > 0; i-- {
		pin(i)
	}
	return s, nil
}

// preview preserves control fields first, leaving large prose and evidence in
// the immutable segment. A subsequent read always resolves the original.
func preview(raw json.RawMessage, budget int) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	out := map[string]json.RawMessage{}
	for _, key := range []string{"verdict", "rework_delivery", "quality_defect", "kind", "at", "by", "round", "round_id", "todo_id", "user_check", "waiting_on", "until", "decided", "decided_told", "outward_previous_state", "decision_key", "delivery_recheck", "agent_wait", "stalled_rework_rounds", "rework_kind", "work_mode", "completion_mode", "expect_minutes", "estimate_source", "done_when", "approval"} {
		if v, ok := fields[key]; ok && len(v)+len(key)+6 <= budget {
			out[key] = v
			budget -= len(v) + len(key) + 6
		}
	}
	// Keep a small instruction intact. A missing note signals that a retry
	// needs the archived event, never a partial set of checks.
	if out["rework_delivery"] != nil && len(fields["note"])+len(fields["checks"])+24 <= budget {
		for _, key := range []string{"note", "checks"} {
			if v := fields[key]; v != nil {
				out[key] = v
			}
		}
	}
	return json.Marshal(out)
}

// Summary is the part of archived brief events required on ordinary reads.
// It travels with the private cursor and never changes the public log shape.
type Summary struct {
	Scopes        int      `json:"archived_scopes,omitempty"`
	Conversations []string `json:"conversations,omitempty"`
}

func (s selection) summarize(prev Summary) Summary {
	out := Summary{Scopes: prev.Scopes, Conversations: slices.Clone(prev.Conversations)}
	add := func(ref string) {
		if ref != "" && !slices.Contains(out.Conversations, ref) {
			out.Conversations = append(out.Conversations, ref)
		}
	}
	for i, e := range s.events {
		if !s.keep[i] && (e.Kind == "scope" || e.Kind == "estimate") {
			out.Scopes++
		}
		if !s.keep[i] || i == len(s.events)-1 && s.preview != nil {
			add(e.By)
			if e.Approval != nil {
				add(e.Approval.Conversation)
				for _, v := range e.Approval.Via {
					add(v)
				}
			}
		}
	}
	return out
}

// Project returns the in-memory selection and matching cumulative summary.
func Project(kind string, raw []byte, prev Summary) ([]bool, json.RawMessage, Summary, error) {
	s, err := selectEvents(kind, raw)
	if err != nil {
		return nil, nil, prev, err
	}
	if kind == Brief {
		prev = s.summarize(prev)
	}
	return s.keep, s.preview, prev, nil
}
