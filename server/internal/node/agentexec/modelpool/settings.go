package modelpool

import (
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
)

// Settings is the one in-memory ledger of the mode, effort, model and
// connection-confirmation picks the phone or a terminal made for a session.
//
// It is state only. The node root keeps the mutex that covers every read and
// commit together with the session record and the other switch books, and
// calls the named operations while holding it; this package never imports the
// node root and does not hold a lock of its own. A carrier (the Claude
// terminal driver, the Codex connection or the assistant process) commits a
// change and confirms it through these operations; nothing else writes a row.
type Settings struct {
	rows    map[string]settingsRow
	driving map[string]bool
}

type settingsRow struct {
	mode        string
	effort      string
	modeAt      time.Time
	effortAt    time.Time
	effortModel string // Antigravity model the effort was shown with
	ack         Confirmation
	degraded    bool
	degradedSet bool
	codex       *codex.Pending
	app         *DesktopPick
	model       *modelswitch.PendingModel
	awaited     *modelswitch.AwaitedModel
}

// Confirmation is the mode a runtime connection last confirmed for a session.
// conn is that one connection, never reused: a reader takes the mode as
// confirmed only on the connection it asks about.
type Confirmation struct {
	mode string
	conn any
}

// NewConfirmation is mode as conn confirmed it, "" when conn confirms none.
func NewConfirmation(mode string, conn any) Confirmation { return Confirmation{mode: mode, conn: conn} }

// Mode is the confirmed mode, "" for none.
func (c Confirmation) Mode() string { return c.mode }

// By says that conn gave the confirmation. The zero one is by nil.
func (c Confirmation) By(conn any) bool { return c.conn == conn }

// DesktopPick is the model and/or effort the phone set for a Codex App chat's
// next turn, and when each was set.
type DesktopPick struct {
	model     string
	modelAt   time.Time
	effort    string
	hasEffort bool
	effortAt  time.Time
}

// Model is the picked model, "" for none.
func (p DesktopPick) Model() string { return p.model }

// Effort is the picked effort, "" for none.
func (p DesktopPick) Effort() string { return p.effort }

// ModelSince is the model when it was picked after at, else "".
func (p DesktopPick) ModelSince(at time.Time) string {
	if p.modelAt.After(at) {
		return p.model
	}
	return ""
}

// EffortSince is the effort when it was picked after at; "" with picked true is a pick of no effort at all.
func (p DesktopPick) EffortSince(at time.Time) (effort string, picked bool) {
	if p.hasEffort && p.effortAt.After(at) {
		return p.effort, true
	}
	return "", false
}

func (s *Settings) row(id string) settingsRow {
	if s.rows == nil {
		s.rows = map[string]settingsRow{}
	}
	return s.rows[id]
}

func (s *Settings) set(id string, r settingsRow) {
	if s.rows == nil {
		s.rows = map[string]settingsRow{}
	}
	s.rows[id] = r
}

// ModeEffort returns the recorded mode and effort with their observation times.
func (s *Settings) ModeEffort(id string) (mode, effort string, modeAt, effortAt time.Time) {
	r := s.row(id)
	return r.mode, r.effort, r.modeAt, r.effortAt
}

// Mode returns only the recorded mode.
func (s *Settings) Mode(id string) string { return s.row(id).mode }

// Effort returns only the recorded effort.
func (s *Settings) Effort(id string) string { return s.row(id).effort }

// View is a value snapshot of a row. The model pick is a copy, so callers
// cannot mutate the ledger through it.
type View struct {
	mode        string
	effort      string
	effortAt    time.Time
	effortModel string
	model       *modelswitch.PendingModel
}

// Mode is the recorded mode.
func (v View) Mode() string { return v.mode }

// EffortFor is the recorded effort when it was given to model, or to no model in particular, else "".
func (v View) EffortFor(model string) string {
	if v.effortModel != "" && model != "" && !agy.SameModel(model, v.effortModel) {
		return ""
	}
	return v.effort
}

// View returns a copy of the row fields the list and switch projections read.
func (s *Settings) View(id string) (View, bool) {
	r, ok := s.rows[id]
	if !ok {
		return View{}, false
	}
	v := View{mode: r.mode, effort: r.effort, effortAt: r.effortAt, effortModel: r.effortModel}
	v.model = copied(r.model)
	return v, true
}

// Ack returns the current connection confirmation.
func (s *Settings) Ack(id string) Confirmation { return s.row(id).ack }

// Degraded returns the auto-degraded flag and whether it was ever set.
func (s *Settings) Degraded(id string) (on, set bool) {
	r := s.row(id)
	return r.degraded, r.degradedSet
}

// CodexPending returns the waiting Codex thread pick, if any.
func (s *Settings) CodexPending(id string) *codex.Pending { return s.row(id).codex }

// CodexFor returns the pick only if it is the supplied snapshot and belongs to
// conn/thread; a pick left by another connection/thread is dropped first.
func (s *Settings) CodexFor(id, conn, thread string, snapshot *codex.Pending) *codex.Pending {
	r := s.row(id)
	if snapshot != nil && r.codex != snapshot {
		return nil
	}
	if r.codex != nil && !r.codex.BelongsTo(conn, thread) {
		r.codex = nil
		s.set(id, r)
	}
	return r.codex
}

// Desktop returns the Codex App pick and whether one exists.
func (s *Settings) Desktop(id string) (DesktopPick, bool) {
	r := s.row(id)
	if r.app == nil {
		return DesktopPick{}, false
	}
	return *r.app, true
}

// ModelPick returns a copy of the unconfirmed typed model pick, if any.
func (s *Settings) ModelPick(id string) *modelswitch.PendingModel { return copied(s.row(id).model) }

// AwaitedModel returns a copy of the model switch awaiting transcript confirmation, if any.
func (s *Settings) AwaitedModel(id string) *modelswitch.AwaitedModel {
	return copied(s.row(id).awaited)
}

// copied is a caller's or the ledger's own copy of what p points to, so neither writes the other's.
func copied[T any](p *T) *T {
	if p == nil {
		return nil
	}
	own := *p
	return &own
}

// Note records non-empty mode/effort values with one shared observation time.
// An empty value leaves the other field and its time untouched.
func (s *Settings) Note(id, mode, effort string, at time.Time) {
	r := s.row(id)
	if mode != "" {
		r.mode, r.modeAt = mode, at
	}
	if effort != "" {
		r.effort, r.effortAt = effort, at
	}
	s.set(id, r)
}

// Agy is the row as the Antigravity switch rules read it.
func (v View) Agy() agy.SwitchOrchMode {
	m := agy.SwitchOrchMode{Mode: v.mode, Effort: v.effort, EffortAt: v.effortAt, EffortModel: v.effortModel}
	if v.model != nil {
		m.Model = &agy.SwitchOrchPendingModel{Model: v.model.Model, From: v.model.From, At: v.model.At}
	}
	return m
}

// NoteAgy records a model and/or effort an Antigravity was switched to, as its own rules settle the two.
func (s *Settings) NoteAgy(id, model, from, effortModel, effort string, setEffort bool, now time.Time) {
	v, _ := s.View(id)
	m := v.Agy()
	agy.SwitchOrchNoteSwitch(&m, model, from, effortModel, effort, setEffort, now, modelswitch.PendingModelTTL)
	r := s.row(id)
	r.effort, r.effortAt, r.effortModel, r.model = m.Effort, m.EffortAt, m.EffortModel, nil
	if m.Model != nil {
		r.model = &modelswitch.PendingModel{Model: m.Model.Model, From: m.Model.From, At: m.Model.At}
	}
	if m.ClearAwaited {
		r.awaited = nil
	}
	s.set(id, r)
}

// SetDegraded records the auto-mode degradation bit.
func (s *Settings) SetDegraded(id string, on bool) {
	r := s.row(id)
	r.degraded, r.degradedSet = on, true
	s.set(id, r)
}

// SettleAck records what a connection answered, or drops the confirmation when it names no mode or no connection. A
// drop only takes back what the caller saw or what its own connection said, never one that arrived in between.
func (s *Settings) SettleAck(id string, seen, said Confirmation) {
	r := s.row(id)
	if said.mode == "" {
		if r.ack != seen && r.ack.conn != said.conn {
			return
		}
		said = Confirmation{}
	}
	r.ack = said
	s.set(id, r)
}

// ClearOnReadonlyBind drops the confirmation and tightens the cached mode for
// a session whose runtime just bound as read-only.
func (s *Settings) ClearOnReadonlyBind(id string, clearMode func(string) string) {
	r := s.row(id)
	r.ack = Confirmation{}
	r.mode = clearMode(r.mode)
	s.set(id, r)
}

// SetCodex stores the waiting Codex pick, or drops it (nil).
func (s *Settings) SetCodex(id string, p *codex.Pending) {
	r, ok := s.rows[id]
	if !ok && p == nil {
		return
	}
	r.codex = p
	s.set(id, r)
}

// MergeCodex merges a method-not-found pick into the row for conn/thread.
func (s *Settings) MergeCodex(id, conn, thread string, change codex.ModelChange, at time.Time) {
	r := s.row(id)
	r.codex = r.codex.Merge(conn, thread, change, at)
	s.set(id, r)
}

// DropCodexIf drops the pick only when it belongs to conn/thread.
func (s *Settings) DropCodexIf(id, conn, thread string) bool {
	r := s.row(id)
	if r.codex == nil || !r.codex.BelongsTo(conn, thread) {
		return false
	}
	r.codex = nil
	s.set(id, r)
	return true
}

// TakeCodex consumes the carried parts of a pick for the current connection;
// an old connection's call cannot consume a newer one's choice.
func (s *Settings) TakeCodex(id, conn, thread, model, effort string) (clearEffort bool) {
	r := s.row(id)
	if r.codex == nil {
		return false
	}
	remaining, clear := r.codex.Taken(conn, thread, model, effort)
	r.codex = remaining
	s.set(id, r)
	return clear
}

// SetModelPick stores a copy of the typed /model pick, in place of any switch still awaited.
func (s *Settings) SetModelPick(id string, p *modelswitch.PendingModel) {
	r := s.row(id)
	r.model, r.awaited = copied(p), nil
	s.set(id, r)
}

// SetAwaitedModel stores a copy of the switch awaiting transcript confirmation.
func (s *Settings) SetAwaitedModel(id string, a *modelswitch.AwaitedModel) {
	r := s.row(id)
	r.awaited = copied(a)
	s.set(id, r)
}

// SettleAwaited applies what the transcript, now size bytes long, says of the switch was: read says it could be read,
// recorded that it names the switch's model. The switch is known by its value, time included: one made since, or one another read
// has already moved on, is left alone.
func (s *Settings) SettleAwaited(id string, was *modelswitch.AwaitedModel, now time.Time, size int64, read, recorded bool) {
	r := s.row(id)
	if r.awaited == nil || was == nil || *r.awaited != *was {
		return
	}
	decision, checked, pick := modelswitch.AdvanceAwaitedDecision((*modelswitch.AwaitedSwitch)(r.awaited), now, size, read, recorded)
	switch decision {
	case modelswitch.AwaitedPromote:
		r.model, r.awaited = (*modelswitch.PendingModel)(pick), nil
	case modelswitch.AwaitedDrop:
		r.awaited = nil
	case modelswitch.AwaitedAdvance:
		next := *r.awaited
		next.Checked = checked
		r.awaited = &next
	}
	s.set(id, r)
}

// ClearModelPick drops both the pending typed pick and the awaited switch.
func (s *Settings) ClearModelPick(id string) {
	if r, ok := s.rows[id]; ok {
		r.model, r.awaited = nil, nil
		s.rows[id] = r
	}
}

// PickDesktop records what the Codex App's window has after a pick: model and/or effort when set, no effort at all for
// a model that takesNone, and no choice of effort any more where an earlier "none" was cleared.
func (s *Settings) PickDesktop(id, model, effort string, takesNone, cleared bool, now time.Time) {
	r := s.row(id)
	var pick DesktopPick
	if r.app != nil {
		pick = *r.app
	}
	if model != "" {
		pick.model, pick.modelAt = model, now
	}
	switch {
	case takesNone:
		pick.effort, pick.hasEffort, pick.effortAt = "", true, now
	case effort != "":
		pick.effort, pick.hasEffort, pick.effortAt = effort, true, now
	case cleared && pick.hasEffort && pick.effort == "":
		pick.hasEffort, pick.effortAt = false, time.Time{}
	}
	r.app = &pick
	s.set(id, r)
}

// Delete removes the whole row (session forgotten or closed).
func (s *Settings) Delete(id string) { delete(s.rows, id) }

// TransferModelEffort carries the model pick and effort/time from oldID onto
// an existing or new newID row, leaving the new row's other fields intact
// (desktop open reuses a conversation under a new id).
func (s *Settings) TransferModelEffort(oldID, newID string) {
	old, ok := s.rows[oldID]
	if !ok {
		return
	}
	cur := s.row(newID)
	if old.model != nil {
		model := *old.model
		cur.model = &model
	}
	if old.effort != "" {
		cur.effort, cur.effortAt = old.effort, old.effortAt
	}
	s.set(newID, cur)
}

// Driving reports whether the node is working the session's TUI itself.
func (s *Settings) Driving(id string) bool {
	return s.driving[id]
}

// BeginDrive marks the node working the session's TUI.
func (s *Settings) BeginDrive(id string) {
	if s.driving == nil {
		s.driving = map[string]bool{}
	}
	s.driving[id] = true
}

// EndDrive clears the TUI-working mark.
func (s *Settings) EndDrive(id string) {
	delete(s.driving, id)
}
