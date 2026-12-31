package record

import (
	"cmp"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
)

// sendFields is who an assistant conversation is and what it is told with every message. Only this file changes a field of it.
type sendFields struct {
	runtimeAssistant        bool
	origin                  string
	originKnown             bool
	isMain                  bool
	isLeader                bool
	mainCompactWindow       int
	supervisionInstructions string
	supervisionRole         assistantwire.SupervisionRole
	styleInstructions       string
	systemPrompt            string
	sessionProfile          string
	routerPreassignedID     string
	followsSetting          bool
	taskExecution           bool
	awaitingFirstMessage    bool
	opening                 *OpeningRecord
}

// clone returns f with its own copy of everything it points to.
func (f sendFields) clone() sendFields {
	f.opening = f.opening.Clone()
	return f
}

func decodeSend(w wireRow) sendFields {
	return sendFields{
		runtimeAssistant:        w.RuntimeAssistant,
		origin:                  w.Origin,
		originKnown:             w.OriginKnown,
		isMain:                  w.IsMain,
		isLeader:                w.IsLeader,
		mainCompactWindow:       w.MainCompactWindow,
		supervisionInstructions: w.SupervisionInstructions,
		supervisionRole:         w.SupervisionRole,
		styleInstructions:       w.StyleInstructions,
		systemPrompt:            w.SystemPrompt,
		sessionProfile:          w.SessionProfile,
		routerPreassignedID:     w.RouterPreassignedID,
		followsSetting:          w.FollowsSetting,
		taskExecution:           w.TaskExecution,
		awaitingFirstMessage:    w.AwaitingFirstMessage,
		opening:                 w.Opening,
	}
}

func (f sendFields) encode(w *wireRow) {
	w.RuntimeAssistant = f.runtimeAssistant
	w.Origin = f.origin
	w.OriginKnown = f.originKnown
	w.IsMain = f.isMain
	w.IsLeader = f.isLeader
	w.MainCompactWindow = f.mainCompactWindow
	w.SupervisionInstructions = f.supervisionInstructions
	w.SupervisionRole = f.supervisionRole
	w.StyleInstructions = f.styleInstructions
	w.SystemPrompt = f.systemPrompt
	w.SessionProfile = f.sessionProfile
	w.RouterPreassignedID = f.routerPreassignedID
	w.FollowsSetting = f.followsSetting
	w.TaskExecution = f.taskExecution
	w.AwaitingFirstMessage = f.awaitingFirstMessage
	w.Opening = f.opening
}

// OriginInbox is the origin of a conversation the Inbox keeps, which none of the owner's data reaches.
const OriginInbox = "inbox"

const originAside = "aside"

const routerProfile = string(assistantwire.SessionProfileRouter)

func runtimeAssistant(is bool) sendFields { return sendFields{runtimeAssistant: is} }

func inboxAssistant() sendFields {
	return sendFields{runtimeAssistant: true, origin: OriginInbox, originKnown: true}
}

func cameFrom(origin string, known bool) sendFields {
	return sendFields{origin: origin, originKnown: known}
}

func cursorAssistant(from recordwire.SendOrigin, main, follows bool, opening *OpeningRecord) sendFields {
	return sendFields{isMain: main, runtimeAssistant: true, origin: from.Origin, originKnown: from.Known, awaitingFirstMessage: true,
		followsSetting: follows, opening: opening.Clone()}
}

// forkedAssistant keeps the source's supervision identity on a branch that goes on as the same assistant.
func forkedAssistant(from recordwire.ForkSource) sendFields {
	return sendFields{origin: from.Origin, originKnown: from.Known, supervisionInstructions: from.Supervision, supervisionRole: from.Role,
		styleInstructions: from.Style, followsSetting: from.Follows}
}

func (f *sendFields) comeFrom(origin string, known bool) { f.origin, f.originKnown = origin, known }

func (f *sendFields) from(o recordwire.SendOrigin) bool {
	return f.origin == o.Origin && f.originKnown == o.Known
}

// learnOrigin fills in an origin the record does not know yet.
func (f *sendFields) learnOrigin(origin string, known bool) bool {
	if !known || f.originKnown {
		return false
	}
	f.origin, f.originKnown = origin, true
	return true
}

// knowOrigin has the manager's word that the origin is what the record says.
func (f *sendFields) knowOrigin() bool { return setIf(&f.originKnown, true, true) }

func (f *sendFields) markRuntimeAssistant(is bool) bool { return setIf(&f.runtimeAssistant, true, is) }

func (f *sendFields) setMain(main bool) bool { return setIf(&f.isMain, main, true) }

func (f *sendFields) managed() bool { return f.isMain || f.isLeader }

func (f *sendFields) takePolicy(p recordwire.RuntimePolicy) (changed bool) {
	changed = setIf(&f.supervisionInstructions, p.Policy, p.Supported)
	changed = setIf(&f.styleInstructions, p.Style, p.Supported) || changed
	changed = setIf(&f.systemPrompt, p.Prompt, p.Supported) || changed
	changed = setIf(&f.supervisionRole, p.Role, p.Supported && p.RoleKnown) || changed
	return setIf(&f.sessionProfile, routerProfile, p.Router) || changed
}

// told merges the opening a delivered message told the conversation, unless nil.
func (f *sendFields) told(opening *OpeningRecord) {
	if opening != nil {
		f.opening = MergeOpening(f.opening, opening)
	}
}

// opened records that a new conversation waits for its first message. preassigned is the id it was asked for as, when
// the runtime chose another one.
func (f *sendFields) opened(preassigned string) {
	f.awaitingFirstMessage = true
	if preassigned != "" {
		f.routerPreassignedID = preassigned
	}
}

func (f *sendFields) execute(strict bool) { f.taskExecution = strict }

// keep takes over from prev, the record a start or a switch replaces, what f leaves open. An isolated conversation has
// no opening. The session profile and the router's custom prompt and correlation latch, so no later write clears them.
func (f *sendFields) keep(prev sendFields, isolated bool) {
	if isolated {
		f.opening = nil
	} else {
		f.opening = MergeOpening(prev.opening, f.opening)
	}
	if prev.sessionProfile != "" {
		f.sessionProfile = prev.sessionProfile
	}
	if f.systemPrompt == "" {
		f.systemPrompt = prev.systemPrompt
	}
	if f.routerPreassignedID == "" {
		f.routerPreassignedID = prev.routerPreassignedID
	}
}

// keepRuntimeAssistant latches the runtime assistant identity unless a terminal took the conversation's place.
func (f *sendFields) keepRuntimeAssistant(other sendFields, terminal bool) {
	f.runtimeAssistant = f.runtimeAssistant || other.runtimeAssistant && !terminal
}

// SaveOpeningTools records the first tool list offered against the opening revision the process read. The revision is
// checked against the row current under the store lock: an offer sampled before a compaction refresh cannot replace the
// new record's list.
func (s *Store) SaveOpeningTools(id string, revision int64, list, digest string) {
	s.update(id, func(v *row) (changed bool) {
		v.send.opening, changed = v.send.opening.RecordTools(revision, list, digest)
		return changed
	})
}

// SaveCompactPolicy stores the supervision instructions, role and style, creating the row when missing.
func (s *Store) SaveCompactPolicy(id, launcher, cwd, supervision string, role assistantwire.SupervisionRole, style string) {
	s.updateOrCreate(id, row{launch: launchedAt(launcher, cwd, time.Time{})}, func(v *row) bool {
		f := &v.send
		f.supervisionInstructions, f.supervisionRole, f.styleInstructions = supervision, role, style
		v.launch.setCwd(cwd, v.launch.cwd == "")
		return true
	})
}

// PrepareSend records whose conversation id is before its process starts. It says whether the record took it: the id of
// a removed guest does not.
func (s *Store) PrepareSend(id, launcher, cwd, fileCwd string, e recordwire.SendExecution, from recordwire.SendOrigin, resume bool) (ran bool) {
	initial := row{launch: launchedAt(launcher, fileCwd, time.Time{}), model: printedModel(e.Model, e.Fingerprint, e.Effort), access: visiting(from.Visitor)}
	s.updateOrCreate(id, initial, func(v *row) bool {
		ran = true
		v.send.comeFrom(from.Origin, from.Known)
		v.access.setVisitor(from.Visitor) // a visitor's record stays one (storeLocked)
		if from.Router {
			v.send.sessionProfile = routerProfile
		}
		if (from.Origin != "" || from.Visitor || from.Router) && !e.Supervision {
			v.launch.runOn(launcher, cmp.Or(cwd, v.launch.cwd, fileCwd))
		}
		if !resume {
			v.model.run(e.Model, e.Fingerprint, e.Effort)
		}
		return true
	})
	return ran
}

// RememberSend records what conversation id's process was started with or goes on with, once it is known to run. A record
// that says so already is not written.
func (s *Store) RememberSend(id, launcher, cwd string, e recordwire.SendExecution, src modelhttp.Source, opened *OpeningRecord, fromRecovery, resume, hasInput bool) {
	s.updateOrCreate(id, row{}, func(v *row) bool {
		f := &v.send
		opening := PersistOpening(f.opening, opened, v.access.guest != nil || e.Visitor || v.access.visitor)
		newLauncher := v.launch.launcher != launcher
		changed := newLauncher || !f.opening.Equal(opening) ||
			!fromRecovery && (!v.model.runs(e.Model, e.Fingerprint, e.Effort) || v.model.modelFromRecovery && !e.PersistedModel)
		for _, set := range []bool{
			v.launch.setCwd(cwd, cwd != ""),
			setIf(&f.origin, e.Origin, true),
			setIf(&f.originKnown, e.OriginKnown, true),
			v.access.markVisitor(e.Visitor),
			v.model.setSource(src, true),
			setIf(&f.isMain, e.IsMain, true),
			setIf(&f.isLeader, e.IsLeader, true),
			setIf(&f.mainCompactWindow, e.MainCompactWindow, true),
			v.launch.setConfigDir(e.ConfigDir),
			setIf(&f.followsSetting, e.FollowsSetting, true),
			setIf(&f.sessionProfile, routerProfile, e.Router),
			setIf(&f.taskExecution, e.Strict, hasInput),
			setIf(&f.awaitingFirstMessage, true, !resume && !hasInput),
			f.takePolicy(recordwire.RuntimePolicy{Policy: e.Policy, Style: e.Style, Prompt: e.Prompt, Role: e.Role, Supported: true, RoleKnown: true}),
		} {
			changed = changed || set
		}
		if !changed {
			return false
		}
		v.launch.stampStart(time.Now().UTC())
		v.launch.setLauncher(launcher, true)
		f.opening = opening
		if !fromRecovery || newLauncher {
			v.model.run(e.Model, e.Fingerprint, e.Effort)
			if fromRecovery || !e.PersistedModel {
				v.model.fromRecovery(fromRecovery)
			}
		}
		return true
	})
}

// StartCursor records a new Cursor conversation.
func (s *Store) StartCursor(id, launcher, cwd, model, effort, mode string, explicit, main bool, from recordwire.SendOrigin, source modelhttp.Source, follows bool, opening *OpeningRecord) {
	s.put(id, row{launch: launchedAt(launcher, cwd, time.Time{}), model: sourcedModel(model, effort, source), mode: explicitMode(mode, explicit, ""),
		send: cursorAssistant(from, main, follows, opening)})
}

// CursorDelivered records a message Cursor took. It is no AcceptInput: a stop before it stays.
func (s *Store) CursorDelivered(id, launcher, cwd, mode string, explicit, main bool, opening *OpeningRecord) {
	s.update(id, func(v *row) bool {
		v.launch.fill(launcher, cwd)
		v.send.runtimeAssistant, v.send.awaitingFirstMessage = true, false
		v.send.told(opening)
		v.send.isMain = v.send.isMain || main
		if explicit && mode != "" {
			v.mode.choose(mode)
		}
		return true
	})
}

// RememberRuntimeSend records what send establishes on session id's record as it is now, and returns the record with it.
// Nothing is written when the record says all of it. mismatch: a visitor was given an id that is somebody else's (taken,
// which is asked while the order of writes is held and the records can be read).
func (s *Store) RememberRuntimeSend(id string, send recordwire.RuntimeSend, src modelhttp.Source, opening *OpeningRecord, taken func() bool) (_ View, mismatch bool) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	v, _ := s.readRow(id)
	from, f := send.From, &v.send
	if send.Started {
		v.mode.degrade(send.Degraded)
		preassigned := ""
		if from.Router {
			if asked := string(send.RequestedID); asked != id {
				preassigned = asked
			}
			v.launch.identify(send.StartOp)
		}
		f.opened(preassigned)
		f.takePolicy(send.Policy)
		f.told(opening)
	}
	v.access.markRemote(send.Remote)
	v.access.enforceOn(send.ReadonlyRuntime, send.Agy, send.Sandboxed)
	newOrigin := !send.KeepOrigin && !f.from(from)
	newSource := src.Role != "" && v.model.modelSource != src
	newGuest := send.Guest != nil && (v.access.guest == nil || v.access.guestKind == "")
	if !send.Started && send.Known && f.runtimeAssistant && f.isMain == send.Main && v.launch.launcher == send.Launcher && v.launch.cwd == send.Cwd &&
		(!send.HasInput || f.taskExecution == send.Strict) && (!send.Remote || send.RemoteBefore) && !newOrigin && !newSource && !newGuest && (!from.Visitor || v.access.visitor) {
		return View{id: id, row: v}, false
	}
	v.launch.stampStart(time.Now().UTC())
	if v.access.enforceReadonlyRuntime == "" {
		v.launch.setLauncher(send.Launcher, true)
	} else {
		v.launch.setLauncher(send.ReadonlyLauncher, v.launch.launcher == "")
	}
	v.launch.setCwd(send.Cwd, true)
	v.model.setSource(src, newSource)
	if newOrigin {
		f.comeFrom(from.Origin, from.Known)
	}
	f.runtimeAssistant, f.isMain = true, send.Main
	v.access.adoptGuest(send.Guest)
	if from.Visitor {
		if taken() {
			return View{id: id, row: v}, true
		}
		v.access.markVisitor(true)
	}
	if send.HasInput {
		f.taskExecution = send.Strict
	}
	s.putPersistLocked(id, v)
	return View{id: id, row: v}, false
}

// ConfirmRuntimeOrigin records the origin a delivered message gave a runtime conversation (recordwire.RuntimeSend.KeepOrigin).
func (s *Store) ConfirmRuntimeOrigin(id, launcher, cwd, origin string, known bool) {
	s.updateOrCreate(id, row{launch: launchedAt(launcher, cwd, time.Time{})}, func(v *row) bool {
		v.send.origin, v.send.originKnown, v.send.runtimeAssistant = origin, known, true
		v.launch.fill(launcher, cwd)
		return true
	})
}

// RuntimeDelivered records what a delivered message told the runtime: the instructions, and the opening unless nil.
// Nothing is written when sent, the record the message went out on, says so already.
func (s *Store) RuntimeDelivered(id string, sent View, p recordwire.RuntimePolicy, opening *OpeningRecord) {
	if !sent.row.send.takePolicy(p) && opening == nil {
		return
	}
	s.update(id, func(v *row) bool {
		v.send.takePolicy(p)
		if !v.access.isolated() {
			v.send.told(opening)
		}
		return true
	})
}

// await says whether the conversation still waits for its first message.
func (f *sendFields) await(first bool) { f.awaitingFirstMessage = first }

// reopen replaces the opening after a compaction.
func (f *sendFields) reopen(opening *OpeningRecord) { f.opening = opening }
