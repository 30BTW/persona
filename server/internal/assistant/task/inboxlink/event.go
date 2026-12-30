package inboxlink

import (
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxfollow/inboxfollowadapt"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Conversations are those of the open items ids that have a processing conversation.
func (l *Linker) Conversations(ids []string) (out []string) {
	l.book.Step(func(b *ledger.Step) {
		for _, id := range ids {
			if it := b.Item(id); it != nil && it.Open() && it.Agent != nil && it.Agent.SessionID != "" {
				out = append(out, id)
			}
		}
	})
	return out
}

// Waiting are the open items that wait for the task's progress.
func (l *Linker) Waiting(todo string) (ids []string) {
	l.book.Step(func(b *ledger.Step) {
		b.Kept(func(it *record.InboxItem) {
			if it.Open() && it.Handling != nil && it.Handling.State == record.HandlingWaiting && it.FollowedTask() == todo {
				ids = append(ids, it.ID)
			}
		})
	})
	return ids
}

// Following are the open items linked to the task or following it; open says whether any item is open at all.
func (l *Linker) Following(todo string) (ids []string, open bool) {
	l.book.Step(func(b *ledger.Step) {
		b.Kept(func(it *record.InboxItem) {
			if !it.Open() {
				return
			}
			open = true
			if taskOf(it) == todo || it.FollowedTask() == todo {
				ids = append(ids, it.ID)
			}
		})
	})
	return ids, open
}

// Open are the open items, and which task each follows or, of items, is linked to: pairs of task and item.
func (l *Linker) Open(items []ledger.Ref) (ids []string, pairs [][2]string) {
	l.book.Step(func(b *ledger.Step) {
		b.Kept(func(it *record.InboxItem) {
			if it.Open() {
				ids = append(ids, it.ID)
				if todo := it.FollowedTask(); todo != "" {
					pairs = append(pairs, [2]string{todo, it.ID})
				}
			}
		})
		for _, r := range items {
			if it := b.Of(r); it != nil && it.Open() && taskOf(it) != "" {
				pairs = append(pairs, [2]string{taskOf(it), it.ID})
			}
		}
	})
	return ids, pairs
}

// Rules are the settings an item takes its task's progress by, and which of the items with a conversation a model may
// read (readable), or it is not known of (unknown).
type Rules struct {
	sight             Sight
	twin              assistantwire.InboxAgentConfig
	policy            *assistantwire.InboxReplyPolicyConfig
	readable, unknown map[string]bool
}

func NewRules(sight Sight, twin assistantwire.InboxAgentConfig, policy *assistantwire.InboxReplyPolicyConfig, readable, unknown map[string]bool) Rules {
	return Rules{sight: sight, twin: twin, policy: policy, readable: readable, unknown: unknown}
}

// Event is what happened to a task, as its items are told it.
type Event struct {
	ev     taskapp.TerminalEvent
	todo   string
	said   inboxfollowadapt.Record
	others map[string]bool // the items another open task still has
	// accepted says whether an item's open pull request is one the accepted task still takes feedback on.
	accepted func(openPR string) bool
}

func NewEvent(ev taskapp.TerminalEvent, todo string, said inboxfollowadapt.Record, others map[string]bool, accepted func(openPR string) bool) Event {
	return Event{ev: ev, todo: todo, said: said, others: others, accepted: accepted}
}

// deed is what the event does to one item.
type deed struct{ archive, wake, due, ask, note bool }

func (d deed) none() bool { return !d.archive && !d.wake && !d.due && !d.ask && !d.note }

// Happened has the items ids take the event: done with the task, their conversation told, back to the user, or a line in
// their history. ready are the items whose conversation may be told at once, when their writes are saved.
func (l *Linker) Happened(e Event, r Rules, ids []string) (writes []*ledger.Write, ready []ledger.Ref) {
	policy, now := record.CompileReplyPolicy(r.policy), time.Now().UTC()
	l.book.Step(func(b *ledger.Step) {
		var waking []*ledger.Write
		fresh := map[*record.InboxItem]bool{}
		for _, id := range ids {
			it := b.Item(id)
			if it == nil {
				continue
			}
			do := e.decide(b, it, r, policy, now)
			if do.none() {
				continue
			}
			w := ledger.BeginWrite(it)
			if do.wake && !do.archive && !do.note {
				if e.tell(b, it, now) {
					fresh[it], waking = true, append(waking, w)
				}
				continue
			}
			e.apply(b, it, do, now)
			b.Settle(w)
			writes = append(writes, w)
		}
		if len(fresh) > 0 {
			b.AdmitFreshWakes(r.twin, now, fresh)
		}
		for _, w := range waking {
			b.Settle(w)
			writes = append(writes, w)
			if it := b.Of(w.Ref()); it != nil && it.Agent != nil && it.Agent.Wake {
				ready = append(ready, b.Ref(it))
			}
		}
	})
	return writes, ready
}

func (e Event) decide(b *ledger.Step, it *record.InboxItem, r Rules, policy record.ReplyPolicySpec, now time.Time) (do deed) {
	hidden := it.VisibilityExcluded || r.sight.hides(b, it)
	inFlight := r.unknown[it.ID] || it.Handling != nil && (it.Handling.State == record.HandlingLooking || it.Handling.State == record.HandlingAgent) || it.Agent != nil && (it.Agent.Wake || it.Handling == nil && it.Agent.State == record.AgentRunning)
	hasSession := it.Agent != nil && it.Agent.SessionID != ""
	var compiled error
	if policy.AppliesTo(it) {
		compiled = policy.AllowsOwnerDraft(it.ReplyPolicy, record.ReplyPolicyContentVersion(it))
	}
	pending := record.ReplyPolicyQueuePending(it, r.policy) || errors.Is(compiled, record.ErrReplyPolicyMissingSnapshot) || errors.Is(compiled, record.ErrReplyPolicyStaleSnapshot)
	allowed := !pending && !record.ReplyPolicyQueueBlocked(it, r.policy) && compiled == nil
	mark := it.TaskEventMark(assistantwire.TaskID(e.todo))
	lastKey, deferred := mark.Key, hasDeferredEvent(it, e.todo)
	if !r.twin.Enabled && deferred {
		lastKey = ""
	}
	twin := hasSession && r.twin.Enabled && r.readable[it.ID]
	twinReady, twinPending := twin && allowed, twin && pending
	canReply := record.ItemOffers(it).CanReply == assistantwire.InboxOfferedTrue
	if e.ev.IsProgress() {
		var f assistantwire.InboxFollow
		if it.Follow != nil {
			f = *it.Follow
		}
		do.wake, do.due, do.ask, do.note = taskapp.DecideItemProgress(e.ev, it.Open(), hidden, it.ExternallyRouted(), it.Handling != nil && it.Handling.State == record.HandlingWaiting, record.CurrentSuggestion(it) != nil, inFlight, canReply, it.Follow != nil, f.TargetKind, f.TaskID, f.Next, f.Checks, hasSession, twinReady, twinPending, lastKey, mark.WakeAt, now, deferred)
		return do
	}
	var chk inboxfollowadapt.TaskTerminalCheck
	chk.Event(e.ev.EventKind(), assistantwire.TaskID(e.todo), instant.At(e.ev.EventAt()))
	chk.Item(it.Open(), hidden, it.ExternallyRouted(), record.CurrentSuggestion(it) != nil, e.others[it.ID], e.ev.IsDone() && e.accepted(OpenPR(it)), inFlight)
	chk.Reply(canReply, it.Kind, it.Source, it.Tier, it.Lark != nil && it.Lark.AtMe, it.RepliedOf != "" && it.RepliedOf == it.Last || it.OwnSend(""))
	if it.Follow != nil {
		chk.Follow(it.Follow.TargetKind, it.Follow.TaskID, it.Follow.Next)
	}
	chk.Twin(hasSession, twinReady, twinPending)
	chk.Settlement(it.SettledOf, lastKey)
	chk.PersonalTask(e.ev.IsPersonal(), instant.At(it.UpdatedAt))
	dec := chk.Decide()
	return deed{archive: dec.IsArchiveDeterministic(), wake: dec.IsWakeTwinOnce(), due: dec.IsSurfaceOwnerDue()}
}

// tell queues the event for the item's conversation; false when it is told a newer one already.
func (e Event) tell(b *ledger.Step, it *record.InboxItem, now time.Time) bool {
	next := ""
	if it.Follow != nil {
		next = it.Follow.Next
	}
	if !queueEvent(it, record.InboxNote{Name: prompts.NoteTaskEvent, Text: e.said.EventKind, TaskID: e.said.TaskID, Who: e.said.Title, Next: next, Context: e.said.Summary}, now) {
		return false
	}
	e.note(b, it, now)
	return true
}

func (e Event) apply(b *ledger.Step, it *record.InboxItem, do deed, now time.Time) {
	switch {
	case do.archive:
		it.Suggestion = nil
		hasSession := it.Agent != nil && it.Agent.SessionID != ""
		if it.Agent != nil {
			it.Agent.Wake, it.Agent.Pending, it.Agent.DeferredAt, it.Agent.WakeSlot = false, nil, nil, false
		}
		if it.Handling != nil || hasSession {
			it.SetHandling(record.HandlingDone, "", now)
		}
		if it.Follow != nil {
			it.Follow.CheckAt, it.Follow.Due = nil, false
		}
		it.Done(now, record.DoneByManager)
		b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainDone, At: now, By: record.DoneByManager, Text: i18n.T(b.UserLang(), "assistant-inbox_chain.done_task"), Detail: e.said.ChainDetail, Link: linkTo(e.todo)})
		it.SettledOf = "todo:" + e.todo
		it.MarkTaskEvent(e.said.TaskID, e.said.DedupKey)
	case do.note:
		dropProgress(it, e.said.TaskID)
		e.note(b, it, now)
	default: // it is the user's again, now or as a question
		if it.Agent != nil {
			it.Agent.Wake, it.Agent.Back = false, ""
			it.DropWakes()
		}
		if it.Follow == nil {
			it.Follow = &assistantwire.InboxFollow{TargetKind: assistantwire.FollowTargetTask, TaskID: e.said.TaskID, Who: e.said.Who}
		}
		it.Follow.Due, it.Follow.CheckAt, it.Tier = do.due, nil, record.TierAction
		if do.due {
			it.Follow.Checks = 0
		}
		it.SetHandling(record.HandlingDone, "", now)
		e.note(b, it, now)
	}
}

func (e Event) note(b *ledger.Step, it *record.InboxItem, now time.Time) {
	addEntry(b, it, record.ChainCheck, "", now, e.said, linkTo(e.todo))
	it.MarkTaskEvent(e.said.TaskID, e.said.DedupKey)
}

func linkTo(todo string) *record.InboxChainLink {
	return &record.InboxChainLink{Type: record.LinkTodo, ID: todo}
}

func addEntry(b *ledger.Step, it *record.InboxItem, kind, via string, now time.Time, said inboxfollowadapt.Record, link *record.InboxChainLink) {
	text := i18n.T(b.UserLang(), said.ChainKey)
	if n := len(it.Chain); n > 0 {
		if e := it.Chain[n-1]; e.Kind == kind && e.Text == text && e.Detail == said.ChainDetail && e.Link != nil && e.Link.Type == link.Type && e.Link.ID == link.ID {
			return
		}
	}
	b.ChainAdd(it, record.InboxChainEntry{Kind: kind, At: now, Via: via, Text: text, Detail: said.ChainDetail, Link: link})
}

func deferredOf(n record.InboxNote, todo assistantwire.TaskID) bool {
	return n.Deferred && n.Name == prompts.NoteTaskEvent && n.TaskID == todo
}

func hasDeferredEvent(it *record.InboxItem, todo string) bool {
	return it.Agent != nil && slices.ContainsFunc(it.Agent.Pending, func(n record.InboxNote) bool { return deferredOf(n, assistantwire.TaskID(todo)) })
}

func queueEvent(it *record.InboxItem, n record.InboxNote, now time.Time) bool {
	if it.Agent == nil {
		return false
	}
	next, coalesced, rejected := taskapp.QueueDeferredTaskEventNote(it.Agent.Pending, n,
		func(cur record.InboxNote) bool { return deferredOf(cur, n.TaskID) },
		record.ProgressToken(n.Text),
		func(cur record.InboxNote) bool { return record.ProgressToken(cur.Text) },
		func(x record.InboxNote) record.InboxNote { x.Deferred = true; return x })
	if rejected {
		return false
	}
	if coalesced {
		it.Agent.Pending = next
		if it.Agent.DeferredAt == nil {
			t := now.UTC()
			it.Agent.DeferredAt = &t
		}
		return true
	}
	it.QueueWake(n, false, now)
	return true
}

func dropProgress(it *record.InboxItem, todo assistantwire.TaskID) {
	if a := it.Agent; a != nil {
		var left bool
		a.Pending, left = taskapp.DropDeferredTaskProgressNotes(a.Pending,
			func(n record.InboxNote) bool { return deferredOf(n, todo) && record.ProgressToken(n.Text) },
			func(n record.InboxNote) bool { return n.Deferred })
		if !left {
			a.DeferredAt = nil
		}
	}
}

// Asking are the open items that came back to the user because nothing new was heard of their task often enough, by
// task: only todo's, or every one for "".
func (l *Linker) Asking(todo string) map[string][]taskapp.RecoveryCandidate {
	out := map[string][]taskapp.RecoveryCandidate{}
	l.book.Step(func(b *ledger.Step) {
		b.Kept(func(it *record.InboxItem) {
			tid := it.FollowedTask()
			if tid == "" || todo != "" && tid != todo || !it.Open() || it.Handling == nil || it.Handling.State != record.HandlingDone ||
				it.Follow.Checks < record.FollowUpAskChecks || it.Follow.CheckAt != nil || suggests(it) {
				return
			}
			out[tid] = append(out[tid], taskapp.NewRecoveryCandidate(it.ID, taskOf(it) == tid))
		})
	})
	return out
}

func suggests(it *record.InboxItem) bool {
	return it.Suggestion != nil || record.CurrentSuggestion(it) != nil || it.Agent != nil && it.Agent.State == record.AgentDrafted
}

// Recovery is a task that goes on again: edge as it just happened, else active says whether it advances, and progress
// when it last did.
type Recovery struct {
	todo         string
	said         inboxfollowadapt.Record
	edge, active bool
	progress     time.Time
}

func NewRecovery(todo string, said inboxfollowadapt.Record, edge, active bool, progress time.Time) Recovery {
	return Recovery{todo: todo, said: said, edge: edge, active: active, progress: progress}
}

// Recovered has the items ids wait for the task again.
func (l *Linker) Recovered(r Recovery, v Sight, ids []string) (writes []*ledger.Write) {
	now := time.Now().UTC()
	l.book.Step(func(b *ledger.Step) {
		for _, id := range ids {
			it := b.Item(id)
			if it == nil || it.Follow == nil || it.Handling == nil {
				continue
			}
			a := it.Agent
			inFlight := a != nil && (a.Wake || a.DeferredAt != nil || it.ConversationRunning() || a.State == record.AgentQueued || a.State == record.AgentRunning)
			unread := a != nil && (a.SessionID != "" || a.Of != "") && a.Of != it.Last
			if !taskapp.ShouldSelfHealItem(r.todo, it.Open(), it.VisibilityExcluded || v.hides(b, it), it.ExternallyRouted(), it.Tier, suggests(it), it.Handling.State == record.HandlingDone, inFlight, unread, it.Handling.Since, it.Follow.TargetKind, it.Follow.TaskID, it.Follow.Checks, it.Follow.CheckAt != nil, r.edge, r.active, r.progress) {
				continue
			}
			w := ledger.BeginWrite(it)
			at := inboxfollowadapt.DefaultFollow(assistantwire.FollowTargetTask, instant.At(now)).CheckAt
			it.Follow.Checks, it.Follow.Due, it.Follow.CheckAt = 0, false, &at
			if a != nil {
				a.Wake, a.Back = false, ""
				if a.SessionID == "" {
					a.Of = it.Last
				}
			}
			it.SetHandling(record.HandlingWaiting, "", now)
			it.ForgetTaskEvent(assistantwire.TaskID(r.todo))
			addEntry(b, it, record.ChainWaiting, record.ViaAssistant, now, r.said, linkTo(r.todo))
			b.Settle(w)
			writes = append(writes, w)
		}
	})
	return writes
}
