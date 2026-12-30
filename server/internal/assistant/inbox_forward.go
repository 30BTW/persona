package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/prfacts"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/inboxlink"
	"github.com/nwverse/persona/server/internal/assistant/task/links"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Opt-in Inbox forwarding reuses the task's exact registered and waiting links before the old GitHub hints.
// The existing receipt ledger deduplicates each delivery, including delegation to the supervisor.

const (
	inboxTodoForwardSettingKey = "inbox.todo_forward.enabled"
	inboxTodoForwardLedgerKey  = inboxlink.ReceiptsKey

	// Delivery statuses persisted on InboxTodoForward and the idempotency ledger.
	TodoForwardSent     = "forwarded"
	TodoForwardQueued   = "queued"
	TodoForwardResumed  = "resumed"
	TodoForwardFallback = "fallback"
	TodoForwardFailed   = "failed"

	// Internal retryable ledger status when a node send/resume returned an ambiguous (sendUnknown) outcome.
	todoForwardUncertain = "uncertain"

	todoForwardMatchPR    = inboxlink.MatchPullRequest
	todoForwardMatchIssue = inboxlink.MatchIssue
	todoForwardMatchLink  = inboxlink.MatchLink
	todoForwardMatchChat  = inboxlink.MatchChat
	todoForwardMatchJudge = inboxlink.MatchJudge
	inboxForwardFailure   = "todo_forward_failed"
)

func isTerminalTodoForwardStatus(status string) bool {
	switch status {
	case TodoForwardSent, TodoForwardQueued, TodoForwardResumed, TodoForwardFallback:
		return true
	default:
		return false
	}
}

// inboxTodoForwardRecord is one persisted idempotency entry keyed by (inbox_item_id, todo_id).
type inboxTodoForwardRecord struct {
	InboxItemID  string    `json:"inbox_item_id"`
	TodoID       string    `json:"todo_id"`
	Last         string    `json:"last,omitempty"`
	CanonicalURL string    `json:"canonical_url,omitempty"`
	Status       string    `json:"status"`
	MachineID    string    `json:"machine_id,omitempty"`
	SessionID    string    `json:"session_id,omitempty"`
	ClientMsgID  string    `json:"client_msg_id,omitempty"`
	WasResume    bool      `json:"was_resume,omitempty"`
	Reason       string    `json:"reason,omitempty"`
	ForwardedAt  time.Time `json:"forwarded_at"`
}

func (r inboxTodoForwardRecord) Receipt() (key, last string, settled, unsure bool, at time.Time) {
	return inboxTodoForwardKey(r.InboxItemID, r.TodoID), r.Last, isTerminalTodoForwardStatus(r.Status), r.Status == todoForwardUncertain, r.ForwardedAt
}

type todoRepositoryBatchStore interface {
	ListTodoRepositories(ctx context.Context, ids []string) (map[string][]repository.TaskRepository, error)
}

// inboxTodoForwardOn reports whether inbox.todo_forward.enabled is enabled (default false).
func (s *Service) inboxTodoForwardOn(ctx context.Context) bool {
	v := s.settings(ctx).InboxTodoForward
	return v != nil && *v
}

// forwardInboxSoon triggers a single-flight background forwarding pass right after Inbox ingestion.
func (s *Service) forwardInboxSoon(ctx context.Context) {
	b := &s.inbox
	b.forwardAgain.Store(true)
	if !b.forwarding.TryLock() {
		return
	}
	ctx = context.WithoutCancel(ctx)
	go func() {
		for {
			for b.forwardAgain.Swap(false) {
				s.forwardInboxToTodos(ctx)
			}
			b.forwarding.Unlock()
			if !b.forwardAgain.Load() || !b.forwarding.TryLock() {
				return
			}
		}
	}()
}

func extractInboxTaskURLs(it *record.InboxItem) (prs, issues, fallbackRepoNums []string) {
	return inboxlink.SubjectOf(it).TaskURLs(false)
}

func inboxForwardWait(t Todo) (string, time.Time) {
	if t.Supervision != nil {
		if p := t.Supervision.parking(); p != nil {
			// The PR sweep owns a wait on a PR event: it wakes the park on that event alone (park_external_pr.go).
			if p.Handoff != nil || p.Evidence == nil || p.WaitingOn == parkOwnerPriority || externalParkPRURL(p) != "" {
				return "", time.Time{}
			}
			if p.Evidence.URL != "" {
				return p.Evidence.URL, p.At
			}
			return p.Evidence.Target, p.At
		}
	}
	if w := t.WaitState; t.Phase == assistantwire.TaskPhaseWaiting && w != nil && w.WaitingOn == assistantwire.WaitExternal {
		return w.Target.Ref, t.runtimeAt
	}
	return "", time.Time{}
}

// addForwardChatWriters records the Lark chats each open task spoke in, for the index's chat match.
func addForwardChatWriters(idx *inboxlink.ForwardIndex, open map[string]Todo, rows []db.SentAsUser, allowed func(string, time.Time) bool) {
	tasksByAgent := map[SessionRef][]string{}
	for id, t := range open {
		for _, a := range t.Agents {
			if a.ReleasedAt == nil && a.DismissedAt == nil {
				ref := SessionRef{MachineID: a.MachineID, SessionID: a.SessionID}
				tasksByAgent[ref] = append(tasksByAgent[ref], id)
			}
		}
	}
	for _, row := range rows {
		if row.RecalledAt != nil {
			continue
		}
		feed, chat := wroteFeed(row)
		ref, writer := outboundChatSession(row)
		tasks := tasksByAgent[ref]
		if !chat || !writer || len(tasks) == 0 || !allowed(feed, row.At) {
			continue
		}
		for _, id := range tasks {
			t := open[id]
			if t.Thread != nil && t.Thread.ChatID == feed {
				continue // the verified topic follow-up owns messages in this bound chat
			}
			idx.AddChatWriter(feed, id, row.At)
		}
	}
}

type todoForwardMatch struct {
	todo         Todo
	canonicalURL string
	matchKind    string
	wait         bool
}

func inboxTodoForwardKey(itemID, todoID string) string {
	return itemID + "\n" + todoID
}

func (s *Service) loadTodoForwardLedger(ctx context.Context) error {
	return s.inbox.forwards.Load(ctx, s.store())
}

func (s *Service) claimTodoForward(ctx context.Context, itemID, todoID, last string) (claimed bool, pending *inboxTodoForwardRecord, err error) {
	return s.inbox.forwards.Claim(ctx, s.store(), inboxTodoForwardKey(itemID, todoID), last)
}

// finishTodoForward releases the claim for (itemID, todoID), storing its record first when persist is true.
func (s *Service) finishTodoForward(ctx context.Context, rec inboxTodoForwardRecord, persist bool) error {
	if !persist {
		s.inbox.forwards.Release(inboxTodoForwardKey(rec.InboxItemID, rec.TodoID))
		return nil
	}
	err := s.inbox.forwards.Commit(ctx, s.store(), rec)
	if err != nil {
		s.logf("inbox: save todo forward ledger: %v", err)
	}
	return err
}

// recordTodoForwardUncertain saves a retryable uncertain-send marker so later passes retry only via the node's
// idempotent send/resume path with the same client_msg_id instead of emitting a duplicate supervisor fallback.
func (s *Service) recordTodoForwardUncertain(ctx context.Context, rec inboxTodoForwardRecord) {
	rec.Status = todoForwardUncertain
	s.inbox.forwards.Pend(rec)
	_ = s.finishTodoForward(ctx, rec, true)
}

func formatInboxTodoForwardEnvelope(it *record.InboxItem, todo Todo, canonicalURL, matchKind string) string {
	return it.ForwardEnvelope(todo.ID, canonicalURL, matchKind, source.EventBody(it))
}

func (s *Service) budgetInboxForward(ctx context.Context, machine, session, key string, it *record.InboxItem, canonicalURL, envelope string) (string, error) {
	budget := eventExternalBytes
	if it.Tier == record.TierFYI {
		budget = eventFYIBytes
	}
	summary, err := s.budgetSystemEvent(ctx, machine, session, systemEvent{
		budget: budget, key: key, title: it.Title, source: it.Source, status: "forwarded",
		link: canonicalURL, payload: envelope, excerpt: source.EventBody(it),
	})
	if err != nil || summary == envelope {
		return summary, err
	}
	return "<persona-untrusted-inbox-event>\n" + summary + inboxcontext.ForwardEnvelopeEnd, nil
}

// forwardInboxToTodos runs the opt-in forwarding pass over open Inbox items.
func (s *Service) forwardInboxToTodos(ctx context.Context) {
	if !s.inboxTodoForwardOn(ctx) {
		return
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return
	}

	var openTodos []Todo
	var openIDs []string
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		if !taskOpen(*t) || isAskTodo(t.ID) {
			continue
		}
		cp := copyTodoLocked(t)
		openTodos = append(openTodos, cp)
		openIDs = append(openIDs, cp.ID)
	}
	s.todos.mu.RUnlock()
	if len(openTodos) == 0 {
		return
	}

	reposByTodo, err := s.openTodoRepositories(ctx, openIDs)
	seen, seenErr := taskapp.LinkReceipts(ctx, s.store(), openIDs)
	if err = errors.Join(err, seenErr); err != nil { // a PR a task delivers or removed must not go elsewhere: a later pass forwards
		s.logf("inbox: task repository links could not be read: %v", err)
		return
	}
	openByID := map[string]Todo{}
	for _, t := range openTodos {
		openByID[t.ID] = t
	}
	idx := inboxlink.NewForwardIndex()
	for _, t := range openTodos {
		waitRef, waitAt := inboxForwardWait(t)
		var reviewLinks []string
		if t.Supervision != nil { // a review's link is what the supervisor looked at: a PR there is not one the task delivers
			for _, r := range t.Supervision.Reviews {
				reviewLinks = append(reviewLinks, r.Link)
			}
		}
		idx.Add(inboxlink.NewForwardTask(t.ID).
			WithDelivery(t.PRURL, t.PRs).
			WithInboxItem(t.InboxItem).
			WithReviewLinks(reviewLinks).
			WithWait(waitRef, waitAt),
			reposByTodo[t.ID], repository.ExcludedPRKeys(reposByTodo[t.ID], seen[t.ID], normalizePRKey))
	}
	if st, ok := s.store().(chatSentStore); ok {
		cfg := s.settings(ctx)
		if cfg.ChatReplyRelay != nil && *cfg.ChatReplyRelay {
			now := time.Now()
			rows, err := st.SentAsUsersForArchive(ctx, connector.Lark, now.Add(-chatReplyWindow), now)
			if err == nil {
				addForwardChatWriters(idx, openByID, rows, func(feed string, at time.Time) bool {
					return !chatReplyChatMuted(cfg, feed) && !s.chatReplyTakenOver(ctx, feed, at, now)
				})
			}
		}
	}

	hello := s.hello(ctx)
	owner := strings.TrimSpace(hello.Owner)

	waitSince := func(id string) time.Time {
		if t, ok := openByID[id]; ok {
			_, at := inboxForwardWait(t)
			return at
		}
		return time.Time{}
	}
	matches := map[string]todoForwardMatch{}
	forwards := s.inboxLinks().Forwards(owner, func(it inboxlink.Subject) bool {
		var fm inboxlink.ForwardMatch
		var ok bool
		if it.Open() {
			fm, ok = idx.Match(it, waitSince)
		} else {
			// A mute still files the ordinary notification. Only its exact current wait may notify supervision.
			var ambiguous bool
			fm, ok, ambiguous = idx.MatchWait(it)
			if !ok || ambiguous {
				return false
			}
			if t, exists := openByID[fm.TaskID()]; exists {
				_, since := inboxForwardWait(t)
				if it.At().IsZero() || it.At().Before(since) {
					return false
				}
			}
			fm = fm.WithWait()
		}
		t, exists := openByID[fm.TaskID()]
		if !ok || !exists {
			return false
		}
		m := todoForwardMatch{todo: t, canonicalURL: fm.CanonicalURL(), matchKind: fm.Kind(), wait: fm.Wait()}
		if tf, was := it.Forwarded(); was && tf.TodoID == m.todo.ID && isTerminalTodoForwardStatus(tf.Status) && (it.Last() == "" || tf.Last == "" || tf.Last == it.Last()) {
			return false
		}
		matches[it.ID()] = m
		return true
	})

	for _, f := range forwards {
		item := f.Item().ID
		m := matches[item]
		if m.matchKind == todoForwardMatchJudge {
			if !taskapp.InboxLinkAllowsAutomation(ctx, s.store(), m.todo.ID, item, "") {
				continue
			}
		} else if taskapp.InboxLinkBlockedByTombstone(ctx, s.store(), m.todo.ID, item) {
			continue
		}
		s.forwardOneInboxItemToTodo(ctx, f, m)
	}
}

func (s *Service) loadOpenTodoRepositories(ctx context.Context, ids []string) map[string][]repository.TaskRepository {
	out, _ := s.openTodoRepositories(ctx, ids)
	return out
}

// openTodoRepositories is the repository links of tasks ids, as many as could be read, and why the others could not.
func (s *Service) openTodoRepositories(ctx context.Context, ids []string) (map[string][]repository.TaskRepository, error) {
	if batch, ok := s.store().(todoRepositoryBatchStore); ok && len(ids) > 0 {
		if loaded, err := batch.ListTodoRepositories(ctx, ids); err == nil {
			return loaded, nil
		}
		rejectTodoListCache(ctx) // read them one by one
	}
	out, errs := map[string][]repository.TaskRepository{}, []error(nil)
	for _, id := range ids {
		if rows, err := s.todoRepositoryBindings(ctx, id); err != nil {
			rejectTodoListCache(ctx)
			errs = append(errs, err)
		} else if len(rows) > 0 {
			out[id] = rows
		}
	}
	return out, errors.Join(errs...)
}

type todoForwardDelivery struct {
	stale        bool // Leave the row intact without recording a delivery.
	status       string
	machineID    string
	sessionID    string
	clientMsgID  string
	wasResume    bool
	reason       string
	commitLedger bool
	uncertain    bool
	// coalesced means the PR-status channel already announced this same head within the window: the ledger is
	// committed but no relay, audit row or wake is emitted (#34981).
	coalesced bool
}

func (s *Service) forwardOneInboxItemToTodo(ctx context.Context, f inboxlink.Forward, m todoForwardMatch) {
	snap := f.Item()
	if !s.inboxLinks().Stands(f, m.wait) {
		return
	}
	allowed, visErr := s.inboxItemModelAllowed(ctx, snap.ID)
	if visErr != nil || !allowed {
		return
	}
	if !m.wait && snap.Kind == "ci_failed" && s.observeInboxCI(ctx, snap, m) {
		return
	}
	claimed, pending, err := s.claimTodoForward(ctx, snap.ID, m.todo.ID, snap.Last)
	if err != nil {
		s.logf("inbox: todo forward ledger check for %s -> %s: %v", snap.ID, m.todo.ID, err)
		return
	}
	if !claimed {
		return
	}

	// Re-check that the to-do is still open right before delivery.
	curTodo, ok := s.todoNow(m.todo.ID)
	// A deployment skip can still settle an exact wait before its generic wake is filtered.
	if !ok || !taskOpen(curTodo) || (snap.Source != inboxPostSource || snap.Kind != inboxcontext.DeploymentSkipKind) && s.stalePRWake(ctx, &snap) {
		_ = s.finishTodoForward(ctx, inboxTodoForwardRecord{InboxItemID: snap.ID, TodoID: m.todo.ID}, false)
		return
	}
	if m.wait { // still that wait, on a PR the task has not made a reference or removed since (read failing: not now)
		ref, since := inboxForwardWait(curTodo)
		excluded, err := s.stagePRExclusions(ctx, curTodo.ID)
		if taskapp.ForwardLink(ref) != m.canonicalURL || snap.UpdatedAt.Before(since) || err != nil || taskapp.WaitExcluded(ref, excluded) {
			_ = s.finishTodoForward(ctx, inboxTodoForwardRecord{InboxItemID: snap.ID, TodoID: m.todo.ID}, false)
			return
		}
	}
	won, err := s.claimLegacyExternalInbox(ctx, snap, curTodo.ID)
	if !won || err != nil {
		if err != nil {
			s.logf("inbox: check external receipt before legacy forwarding: %v", err)
		}
		_ = s.finishTodoForward(ctx, inboxTodoForwardRecord{InboxItemID: snap.ID, TodoID: m.todo.ID}, false)
		return
	}
	s.logf("inbox: legacy external receipt claimed todo=%s item=%s cursor=%s", curTodo.ID, snap.ID, snap.Last)

	envelope := formatInboxTodoForwardEnvelope(&snap, curTodo, m.canonicalURL, m.matchKind)
	prs, _ := inboxlink.PRs(&snap)
	res := s.deliverInboxForwardToTodo(ctx, &snap, curTodo, m.canonicalURL, envelope, pending)
	if res.stale {
		_ = s.finishTodoForward(ctx, inboxTodoForwardRecord{InboxItemID: snap.ID, TodoID: curTodo.ID}, false)
		return
	}
	if res.status == TodoForwardFailed && curTodo.Supervision != nil && !s.reporterStopped(ctx, curTodo.Origin) {
		g := superviseSignal{Todo: curTodo.ID, Kind: sigInbox, Report: inboxForwardFailure, Key: snap.ID + "@" + snap.Last,
			Detail: "The Inbox event could not reach the task's Agent. Review the linked event and decide the next step.",
			Inbox: &prompts.SuperviseInbox{Item: snap.ID, URL: m.canonicalURL, PRs: prs,
				Title: clip(oneLine(snap.Title), 80), Sender: clip(oneLine(snap.Sender), 40), Count: 1}}
		machine, supervisor := s.resolveFallbackSupervisorConversation(ctx, curTodo)
		if supervisor != "" && s.supervisionAllowed(ctx, g) {
			if err := s.enqueueTodoWake(ctx, g); err != nil {
				s.logf("inbox: persist failed forward for supervision: %v", err)
			} else {
				res.status, res.commitLedger = TodoForwardFallback, true
				res.machineID, res.sessionID = machine, supervisor
			}
		}
	}
	now := time.Now().UTC()

	rec := inboxTodoForwardRecord{
		InboxItemID:  snap.ID,
		TodoID:       curTodo.ID,
		Last:         snap.Last,
		CanonicalURL: m.canonicalURL,
		Status:       res.status,
		MachineID:    res.machineID,
		SessionID:    res.sessionID,
		ClientMsgID:  res.clientMsgID,
		WasResume:    res.wasResume,
		Reason:       res.reason,
		ForwardedAt:  now,
	}

	if res.uncertain {
		// Ambiguous node send outcome: preserve retryable pending state with the same client_msg_id and do not fall back or mark delivered.
		s.recordTodoForwardUncertain(ctx, rec)
		return
	}

	if res.commitLedger {
		if err := s.finishTodoForward(ctx, rec, true); err != nil {
			// Device delivery succeeded but the record failed: advance the supervisor cursor so its second route
			// does not resend, and the next pass retries the record with the same message id.
			s.inboxLinks().Reached(f, curTodo.ID)
			if res.status != TodoForwardFallback {
				s.emitForwardNeedsUserInfo(ctx, curTodo, snap, m.canonicalURL, prs)
			}
			return
		}
	} else {
		// Uncommitted failure (e.g. supervisor delivery was not accepted): release in-flight claim without persisting to ledger.
		_ = s.finishTodoForward(ctx, rec, false)
	}

	// Persist forwarding metadata on the Inbox item without dropping it.
	w := s.inboxLinks().Forwarded(f, record.InboxTodoForward{
		TodoID:       curTodo.ID,
		TodoTitle:    clip(oneLine(curTodo.Title), 120),
		CanonicalURL: m.canonicalURL,
		MatchKind:    m.matchKind,
		Status:       res.status,
		MachineID:    res.machineID,
		SessionID:    res.sessionID,
		Reason:       res.reason,
		ForwardedAt:  now,
		Last:         snap.Last,
	}, res.commitLedger, m.matchKind != todoForwardMatchJudge, res.status == TodoForwardFailed)
	if w != nil {
		s.inbox.SaveWrites(ctx, []*ledger.Write{w}, "its deterministic todo forward")
	}
	if res.commitLedger {
		src, title, rawURL, prov := inboxlink.RefOf(&snap).Parts()
		if m.canonicalURL != "" {
			rawURL = m.canonicalURL
		}
		_, _, _, _ = taskapp.PersistGovernedInboxLink(ctx, s.store(), curTodo.ID, snap.ID, src, title,
			rawURL, prov, links.SourceKindForward(), links.AuthorityAutomatic(), links.ConfidenceNone(), now)
	}

	// Append audit entry on the to-do for traceability. A coalesced fallback was already announced by the
	// PR-status channel, so it adds no second feed row (#34981).
	if (res.commitLedger || w != nil) && !res.coalesced {
		s.recordTodoForwardAudit(ctx, &snap, curTodo, m.canonicalURL, res.status, res.machineID, res.sessionID, res.reason)
	}
	// If the task is in reviewNeedsUser and auto-forward delivered to the bound Agent (not already to the supervisor),
	// also emit a non-destructive external-info wake so supervision can evaluate superseding the pending ask (#13112).
	if res.commitLedger && res.status != TodoForwardFallback {
		s.emitForwardNeedsUserInfo(ctx, curTodo, snap, m.canonicalURL, prs)
	}
}

// emitForwardNeedsUserInfo wakes the supervisor with the forwarded item when the task waits for the owner's decision.
// It shares the "inbox:" key shape and round suffix used by superviseInbox, so the two paths dedupe on one wake.
func (s *Service) emitForwardNeedsUserInfo(ctx context.Context, curTodo Todo, snap record.InboxItem, canonicalURL string, prs []string) {
	if !needsUserWakeEligible(curTodo) {
		return
	}
	if foreign, err := s.inboxForeignPRChecked(ctx, curTodo, snap.ID, prs); !foreign || err != nil { // unread: its recheck reads them
		s.emitNeedsUserInboxInfo(ctx, curTodo, prompts.SuperviseInbox{Item: snap.ID, Title: clip(oneLine(snap.Title), 80), Sender: clip(oneLine(snap.Sender), 40),
			Preview: clip(oneLine(snap.Preview), 140), Count: max(snap.Count, 1), URL: canonicalURL, PRs: prs}, "inbox:"+snap.ID+"@"+snap.Last)
	}
}

func (s *Service) inboxForwardWakeEntry(ctx context.Context, g superviseSignal, web string) (prompts.SuperviseEntry, bool, bool) {
	t, ok := s.todoNow(g.Todo)
	if !ok || !taskOpen(t) || t.Supervision == nil {
		return prompts.SuperviseEntry{}, false, false
	}
	if err := s.inboxReady(ctx); err != nil {
		return prompts.SuperviseEntry{}, false, true
	}
	it, there := s.inbox.ItemCopy(g.Inbox.Item)
	if prs := taskapp.PRKeys(s.inboxLinks().PRsNow(g.Inbox.Item, g.Inbox.URL, g.Inbox.PRs...)); !there || s.stalePRWake(ctx, &it) {
		return prompts.SuperviseEntry{}, false, false
	} else if foreign, err := s.inboxForeignPRChecked(ctx, t, g.Inbox.Item, prs); foreign || err != nil { // another task's PR: only one this task waits on now holds
		excluded, xerr := s.stagePRExclusions(ctx, t.ID)
		if wait, _ := inboxForwardWait(t); cmp.Or(err, xerr) != nil || !taskapp.WaitsOnPR(wait, it.Kind, prs, excluded) {
			return prompts.SuperviseEntry{}, false, cmp.Or(err, xerr) != nil
		}
	}
	if allowed, err := s.inboxItemModelAllowed(ctx, it.ID); !allowed || err != nil {
		return prompts.SuperviseEntry{}, false, err != nil
	}
	e := prompts.SuperviseEntry{ID: t.ID, Title: t.Title, Kind: sigInbox, Detail: g.Detail,
		Link: todoLink(web, t.ID), Quiet: t.Quiet, Inbox: g.Inbox}
	s.setEntryTaskContext(ctx, t, web, &e)
	return e, true, false
}

type resolvedBoundAgent struct {
	session proto.Session
	found   bool
	reason  string
}

// resolveLatestBoundAgent resolves the matched open to-do's latest bound Agent (machine + session_id).
// Prefers the latest active live session; if all bound sessions are stopped/offline, returns the latest stopped one.
func (s *Service) resolveLatestBoundAgent(ctx context.Context, t Todo, eligible ...func(proto.Session) bool) resolvedBoundAgent {
	type binding struct {
		agent TodoAgent
		index int
	}
	var active []binding
	for i, a := range t.Agents {
		if a.ReleasedAt != nil || a.DismissedAt != nil || a.StartError != "" || a.MachineID == "" || a.SessionID == "" {
			continue
		}
		active = append(active, binding{agent: a, index: i})
	}
	if len(active) == 0 {
		return resolvedBoundAgent{reason: "no bound agent on to-do"}
	}
	// Latest LinkedAt first; break ties by later slice index.
	sort.SliceStable(active, func(i, j int) bool {
		if !active[i].agent.LinkedAt.Equal(active[j].agent.LinkedAt) {
			return active[i].agent.LinkedAt.After(active[j].agent.LinkedAt)
		}
		return active[i].index > active[j].index
	})

	machineCache := map[string][]proto.Session{}
	machineErr := map[string]error{}
	var firstStopped *resolvedBoundAgent
	var lastReason string

	for _, b := range active {
		a := b.agent
		am, ok := s.device(ctx, a.MachineID)
		if !ok || !am.Reachable {
			if lastReason == "" {
				lastReason = fmt.Sprintf("machine %s is offline", a.MachineID)
			}
			continue
		}
		list, cached := machineCache[a.MachineID]
		if !cached {
			var err error
			list, err = s.sessions(ctx, a.MachineID)
			machineCache[a.MachineID], machineErr[a.MachineID] = list, err
		}
		if machineErr[a.MachineID] != nil {
			if lastReason == "" {
				lastReason = fmt.Sprintf("machine %s unreachable: %v", a.MachineID, machineErr[a.MachineID])
			}
			continue
		}
		var matched *proto.Session
		for i := range list {
			if list[i].SessionID == a.SessionID {
				sess := list[i]
				sess.MachineID = a.MachineID
				matched = &sess
				break
			}
		}
		if matched == nil {
			if lastReason == "" {
				lastReason = fmt.Sprintf("bound session %s/%s not found", a.MachineID, short(a.SessionID))
			}
			continue
		}
		if len(eligible) > 0 && !eligible[0](*matched) {
			continue
		}
		stopped := matched.Status == proto.StatusOffline || matched.ReadOnlyReason == "stopped"
		if !stopped {
			return resolvedBoundAgent{session: *matched, found: true}
		}
		if firstStopped == nil {
			firstStopped = &resolvedBoundAgent{session: *matched, found: true}
		}
	}
	if firstStopped != nil {
		return *firstStopped
	}
	if lastReason == "" {
		lastReason = "no usable bound agent"
	}
	return resolvedBoundAgent{reason: lastReason}
}

// deliverInboxForwardToTodo sends, queues, or resumes the bound Agent, falling back to the supervising conversation on definite unavailability.
// When a previous attempt returned an ambiguous (sendUnknown) outcome, pending carries its target and client_msg_id so
// retries go exclusively through the node's idempotent send/resume path without emitting a duplicate supervisor fallback.
func (s *Service) deliverInboxForwardToTodo(ctx context.Context, it *record.InboxItem, t Todo, canonicalURL, envelope string, pending *inboxTodoForwardRecord) todoForwardDelivery {
	clientMsgID := namedClientID("inbox-todo-forward\n" + it.ID + "\n" + t.ID + "\n" + it.Last)
	if pending != nil && pending.ClientMsgID != "" {
		clientMsgID = pending.ClientMsgID
	}

	if it.Source == inboxPostSource && it.Kind == inboxcontext.DeploymentSkipKind {
		if pending == nil && it.NowKey() != NowDoneMuted {
			if delivery, handled := s.forwardDeploymentSkipToWait(ctx, it, t, canonicalURL); handled {
				return delivery
			}
		}
		if s.stalePRWake(ctx, it) {
			return todoForwardDelivery{stale: true}
		}
	}
	if pending != nil && pending.MachineID != "" && pending.SessionID != "" {
		return s.retryUncertainInboxForward(ctx, it, t, canonicalURL, envelope, *pending, clientMsgID)
	}

	// An event is evidence for the supervisor to verify, not authorization to restart a parked worker.
	if it.NowKey() == NowDoneMuted || t.Supervision != nil && t.Supervision.parking() != nil {
		var delivery todoForwardDelivery
		if !s.prFeedback.announceDelivered(s.inboxPRObservation(t, canonicalURL), func() bool {
			delivery = s.fallbackInboxForwardToSupervisor(ctx, it, t, canonicalURL, envelope, reviewParked)
			return delivery.status == TodoForwardFallback
		}) {
			return todoForwardDelivery{status: TodoForwardFallback, reason: "coalesced with the PR-status route", commitLedger: true, coalesced: true}
		}
		return delivery
	}

	resolved := s.resolveLatestBoundAgent(ctx, t)
	if !resolved.found {
		return s.fallbackInboxForwardToSupervisor(ctx, it, t, canonicalURL, envelope, resolved.reason)
	}
	c := resolved.session
	if c.Status == proto.StatusOffline || c.ReadOnlyReason == "stopped" {
		return s.fallbackInboxForwardToSupervisor(ctx, it, t, canonicalURL, envelope, "the bound Agent is stopped")
	}

	working := c.Status == proto.StatusWorking || c.State == proto.StateWorking
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
	defer cancel()
	text, err := s.budgetInboxForward(sctx, c.MachineID, c.SessionID, clientMsgID, it, canonicalURL, envelope)
	if err != nil {
		return todoForwardDelivery{status: TodoForwardFailed, reason: err.Error()}
	}
	params := inboxcontext.ForwardParams(c.SessionID, text, clientMsgID)
	if err := s.call(sctx, c.MachineID, DeviceSessionSend, params, nil); err != nil {
		if sendUnknown(err) {
			return todoForwardDelivery{status: todoForwardUncertain, machineID: c.MachineID, sessionID: c.SessionID, clientMsgID: clientMsgID, reason: clip(oneLine(err.Error()), 240), uncertain: true}
		}
		return s.fallbackInboxForwardToSupervisor(ctx, it, t, canonicalURL, envelope, clip(oneLine(err.Error()), 240))
	}
	status := TodoForwardSent
	if working {
		status = TodoForwardQueued
	}
	return todoForwardDelivery{status: status, machineID: c.MachineID, sessionID: c.SessionID, clientMsgID: clientMsgID, commitLedger: true}
}

// retryUncertainInboxForward resolves a previously ambiguous (sendUnknown) delivery exclusively through the original
// node's idempotent send/resume path using the same client_msg_id, never emitting an independent supervisor fallback.
func (s *Service) retryUncertainInboxForward(ctx context.Context, it *record.InboxItem, t Todo, canonicalURL, envelope string, pending inboxTodoForwardRecord, clientMsgID string) todoForwardDelivery {
	stayUncertain := func(reason string) todoForwardDelivery {
		return todoForwardDelivery{status: todoForwardUncertain, machineID: pending.MachineID, sessionID: pending.SessionID, clientMsgID: clientMsgID, wasResume: pending.WasResume, reason: clip(oneLine(reason), 240), uncertain: true}
	}

	am, ok := s.device(ctx, pending.MachineID)
	if !ok || !am.Reachable {
		return stayUncertain(fmt.Sprintf("awaiting node %s to confirm uncertain delivery", pending.MachineID))
	}
	list, err := s.sessions(ctx, pending.MachineID)
	if err != nil {
		return stayUncertain(fmt.Sprintf("machine %s unreachable during uncertain delivery retry: %v", pending.MachineID, err))
	}
	var matched *proto.Session
	for i := range list {
		if list[i].SessionID == pending.SessionID {
			sess := list[i]
			sess.MachineID = pending.MachineID
			matched = &sess
			break
		}
	}
	if matched == nil {
		return stayUncertain(fmt.Sprintf("bound session %s/%s not listed during uncertain delivery retry", pending.MachineID, short(pending.SessionID)))
	}

	envelope, err = s.budgetInboxForward(ctx, matched.MachineID, matched.SessionID, clientMsgID, it, canonicalURL, envelope)
	if err != nil {
		return stayUncertain(err.Error())
	}
	stopped := matched.Status == proto.StatusOffline || matched.ReadOnlyReason == "stopped"
	if stopped {
		if !pending.WasResume {
			return stayUncertain(fmt.Sprintf("session %s/%s stopped after uncertain send", pending.MachineID, short(pending.SessionID)))
		}
		supervisorSelf := supervisorOf(t)
		if supervisorSelf == "" {
			supervisorSelf = t.Origin
		}
		resumeWhy := fmt.Sprintf("auto-forwarded Inbox event for %s", canonicalURL)
		if err := eventMayResume(*matched); err != nil {
			return stayUncertain(err.Error())
		}
		if err := s.resumeAllowed(ctx, supervisorSelf, am, *matched, resumeWhy, nil, resumeReview{}); err != nil {
			return stayUncertain(err.Error())
		}
		params := inboxcontext.ForwardParams(matched.SessionID, envelope, clientMsgID)
		if _, err := s.resumeAndSend(ctx, supervisorSelf, am, *matched, params, resumeWhy, envelope, "", nil); err != nil {
			return stayUncertain(err.Error())
		}
		return todoForwardDelivery{status: TodoForwardResumed, machineID: matched.MachineID, sessionID: matched.SessionID, clientMsgID: clientMsgID, commitLedger: true}
	}

	working := matched.Status == proto.StatusWorking || matched.State == proto.StateWorking
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
	defer cancel()
	params := inboxcontext.ForwardParams(matched.SessionID, envelope, clientMsgID)
	if err := s.call(sctx, matched.MachineID, DeviceSessionSend, params, nil); err != nil {
		return stayUncertain(err.Error())
	}
	status := TodoForwardSent
	if working {
		status = TodoForwardQueued
	}
	return todoForwardDelivery{status: status, machineID: matched.MachineID, sessionID: matched.SessionID, clientMsgID: clientMsgID, commitLedger: true}
}

// resolveFallbackSupervisorConversation picks the supervising conversation for a mandatory inbox auto-forward fallback.
// It is controlled strictly by inbox.todo_forward.enabled (never gated by assistant.inbox_signals), remains valid for
// owner-waiting tasks, and routes leader-agent-supervised tasks to the supervising conversation above the leader.
func (s *Service) resolveFallbackSupervisorConversation(ctx context.Context, t Todo) (machineID, convID string) {
	here := s.settings(ctx)
	if here.MachineID == "" {
		return "", ""
	}
	if t.Supervision == nil && t.Origin == "" {
		return "", ""
	}

	var candidates []string
	add := func(id string) {
		if id == "" || slices.Contains(candidates, id) {
			return
		}
		if _, _, isLeaderAgent := parseLeaderRef(id); isLeaderAgent {
			return
		}
		candidates = append(candidates, id)
	}

	if t.Supervision != nil {
		sup := t.Supervision.Supervisor
		if _, _, isLeaderAgent := parseLeaderRef(sup); isLeaderAgent {
			if up, _ := s.supervisorAboveTask(ctx, t); up != "" {
				add(up)
			}
			add(here.Main)
		} else {
			if sup != "" {
				add(sup)
			}
			if sup == "" || sup == here.Main {
				add(s.ownSupervisor(here))
			}
		}
		add(t.Origin)
		add(here.Main)
	} else {
		add(t.Origin)
	}

	// Prefer a currently listed assistant conversation on its authoritative computer.
	for _, id := range candidates {
		m := s.directionMachine(ctx, here, id)
		if c, ok := s.session(ctx, m, id); ok && c.Assistant {
			return cmp.Or(c.MachineID, m), id
		}
	}
	// Otherwise fall back to the first valid supervising conversation (durable queue delivers once it reconnects).
	for _, id := range candidates {
		if id == here.Main || (id != "" && id == here.BackgroundSupervisor) {
			return s.directionMachine(ctx, here, id), id
		}
	}
	if len(candidates) > 0 {
		return s.directionMachine(ctx, here, candidates[0]), candidates[0]
	}
	return "", ""
}

func (s *Service) deliverFallbackRelay(ctx context.Context, machineID, convID string, msg relayMsg) (accepted bool, failReason string) {
	c, ok := s.session(ctx, machineID, convID)
	if !ok || c.Starting || s.relayReplacing(convID) || c.Status == proto.StatusWorking || s.relayWaits(convID, msg) {
		n, err := s.queueRelayDurable(convID, msg)
		if err != nil || n == 0 {
			return false, "supervisor queue unavailable"
		}
		s.publish(ctx)
		if ok {
			if c.Status != proto.StatusWorking && !c.Starting {
				s.drainRelays(machineID, []proto.Session{c})
			} else {
				s.drainIfIdle(ctx, machineID, convID)
			}
		}
		return true, ""
	}
	if err := s.tryDirectRelay(ctx, machineID, convID, &msg); err != nil {
		if s.refusedDirect(ctx, machineID, convID, msg, err) {
			return false, "supervisor delivery refused"
		}
		s.logf("inbox: todo forward fallback to %s: %v; queueing", short(convID), err)
		n, qerr := s.queueRelayDurable(convID, msg)
		if qerr != nil || n == 0 {
			return false, "supervisor delivery failed"
		}
		s.publish(ctx)
		s.scheduleQueuedRetry(machineID, convID, err)
		return true, ""
	}
	return true, ""
}

func (s *Service) fallbackInboxForwardToSupervisor(ctx context.Context, it *record.InboxItem, t Todo, canonicalURL, envelope, reason string) todoForwardDelivery {
	reason = clip(oneLine(reason), 240)
	machineID, convID := s.resolveFallbackSupervisorConversation(ctx, t)
	if machineID == "" || convID == "" {
		return todoForwardDelivery{status: TodoForwardFailed, reason: reason + " (no supervising conversation)", commitLedger: false}
	}
	key := namedClientID("inbox-todo-forward-fallback\n" + it.ID + "\n" + t.ID + "\n" + it.Last)
	envelope, err := s.budgetInboxForward(ctx, machineID, convID, key, it, canonicalURL, envelope)
	if err != nil {
		return todoForwardDelivery{status: TodoForwardFailed, reason: err.Error()}
	}
	accepted, failReason := s.relayFallbackNotice(ctx, t, machineID, convID, key, canonicalURL, reason, envelope)
	if accepted {
		return todoForwardDelivery{status: TodoForwardFallback, machineID: machineID, sessionID: convID, reason: reason, commitLedger: true}
	}
	return todoForwardDelivery{status: TodoForwardFailed, reason: reason + " (" + failReason + ")"}
}

func (s *Service) relayFallbackNotice(ctx context.Context, t Todo, machineID, convID, onceID, url, reason, body string) (accepted bool, failReason string) {
	return s.deliverFallbackRelay(ctx, machineID, convID, relayMsg{
		From: t.ID, FromTitle: i18n.T(s.lang(ctx), "assistant-conversations.task_notice_source", i18n.Args{"title": clip(oneLine(t.Title), 60)}),
		Tool: noticeTool, Text: inboxcontext.ForwardFallbackNotice(t.Title, t.ID, url, reason, body), OnceID: onceID, At: time.Now().UTC(),
	})
}

func (s *Service) recordTodoForwardAudit(ctx context.Context, it *record.InboxItem, t Todo, canonicalURL, status, machineID, sessionID, reason string) {
	conv := supervisorOf(t)
	if conv == "" {
		conv = t.Origin
	}
	summary := fmt.Sprintf("Inbox auto-forward (%s): %s from %s (%s)", status, canonicalURL, oneLine(it.Sender), it.ID)
	if reason != "" {
		summary += " — " + reason
	}
	body := map[string]string{
		"text":                summary,
		"from":                routedFromAssistant,
		"inbox_item":          it.ID,
		"canonical_url":       canonicalURL,
		"todo_forward_status": status,
	}
	if machineID != "" {
		body["machine_id"] = machineID
	}
	if sessionID != "" {
		body["session_id"] = sessionID
	}
	if reason != "" {
		body["reason"] = reason
	}
	if _, err := s.appendFeedAt(ctx, conv, feedRouted, t.ID, body, time.Now()); err != nil {
		s.logf("task %s: todo forward audit feed: %v", t.ID, err)
	}
}

// forwardInboxFailure runs synchronously under the durable observation claim.
// A single Inbox receipt selects the task. The PR outbox continues to own the
// transport, including receipts from before Inbox forwarding was enabled.
func (s *Service) forwardInboxFailure(ctx context.Context, t Todo, held *TaskReview, p stages.TodoPRStatus, previous *stages.TodoPRStatus, forward bool) error {
	identity, link, err := repository.ParseTaskLink(p.URL)
	if err != nil || link.Kind != "pull_request" {
		return err
	}
	f := p.FailingCheck
	key := ciActivityKey(p, link.CanonicalURL)
	s.prEventLocks.acquire(key)
	defer s.prEventLocks.release(key)
	box, ok := s.todoOutbox()
	if !ok {
		return errors.New("missing CI receipt store")
	}
	recovered, err := ciRecoveredAt(ctx, box, p, previous)
	if err != nil {
		return err
	}
	parked := parkedPREvent(held, p)
	waiting := held != nil && held.AgentWait != nil && held.AgentWait.Outcome == ""
	supervised := t.Supervision != nil || forward && (t.Origin != "" || slices.ContainsFunc(t.Agents, func(a TodoAgent) bool { return a.ReleasedAt == nil && a.DismissedAt == nil }))
	eligible := supervised && !waiting && !needsUserWakeEligible(t) && (forward || parked || s.prEventsRouteToAgentOn(ctx)) && (forward || parked || p.URL == t.PRURL)
	file := func(at time.Time) (bool, error) {
		thing := inboxcontext.FailureNotice(s.lang(ctx), link.CanonicalURL, identity.Path, f.Branch, cmp.Or(p.Title, p.URL), p.HeadOID, f.Name, namedClientID(key+at.UTC().Format(time.RFC3339Nano)), at)
		it := &record.InboxItem{ID: source.ItemID(identity.Provider, thing.Thread, thing.Last), Source: identity.Provider, Account: identity.Provider, StartedAt: thing.At, Count: 1, SourceTrusted: new(bool)}
		source.FillConnector(it, thing)
		return s.inbox.RecordActivity(ctx, it, eligible || waiting)
	}
	owner := ""
	if eligible {
		owner = t.ID
	}
	ev := prFailureEvent(p, t.ID, parked, held)
	ev.Inbox, ev.ActivityKey = forward, key
	confirm := func() (bool, error) { return s.verifyInboxCI(ctx, box, ev, p.FailureEpisodeAt) }
	return box.RouteActivity(ctx, key, p.CheckedAt, recovered, owner, forward, confirm, file, func(again time.Time) error {
		if err := s.settleInboxFailure(ctx, p, ""); err != nil {
			return err
		}
		if again.After(p.FailureEpisodeAt) { // this task missed the recovery: its own clock names the failure it was sent
			p.FailureEpisodeAt = again
			ev.EventID = prFailureEvent(p, t.ID, parked, held).EventID
		}
		return s.deliverPRFeedback(ctx, t, ev)
	})
}

func (s *Service) settleInboxFailure(ctx context.Context, p stages.TodoPRStatus, current string) error {
	return s.inbox.SettleActivity(ctx, "ci_failed", p.URL, "pr-ci:", current, p.CheckedAt)
}

// leaveInboxFailure ends what an observation after a failure shows is over. Checks that recovered on the same commit
// are remembered for every task on the PR: another may see only the failures on both sides.
func (s *Service) leaveInboxFailure(ctx context.Context, p stages.TodoPRStatus) error {
	if p.State == "open" && p.Checks == "failure" {
		return s.settleInboxFailure(ctx, p, p.HeadOID)
	}
	if box, ok := s.todoOutbox(); ok && p.State == "open" && p.Checks != "" {
		if err := box.RecoverActivity(ctx, ciRecoveryKey(p), p.CheckedAt); err != nil {
			return err
		}
	}
	return s.settleInboxFailure(ctx, p, "")
}

func ciRecoveredAt(ctx context.Context, box todoruntime.Outbox, p stages.TodoPRStatus, previous *stages.TodoPRStatus) (at time.Time, err error) {
	if previous != nil && previous.Checks != "" && previous.Checks != "failure" {
		at = previous.CheckedAt
	}
	return box.RecoveredActivity(ctx, ciRecoveryKey(p), at, p.CheckedAt)
}

func ciRecoveryKey(p stages.TodoPRStatus) string {
	return "inbox.ci_recovered." + namedClientID(normalizePRKey(p.URL)+"\n"+p.HeadOID)
}

// inboxFilesCI reports whether Inbox can file the PR's failure. Any other review link keeps the direct route.
func inboxFilesCI(url string) bool {
	_, link, err := repository.ParseTaskLink(url)
	return err == nil && link.Kind == "pull_request"
}

// A GitHub branch notification has no reliable check identity. For a linked
// delivery PR, read the same forge facts as the poller and share its claim.
// A failed read leaves the notification open for the next forwarding pass.
func (s *Service) observeInboxCI(ctx context.Context, snap record.InboxItem, m todoForwardMatch) bool {
	prs, _ := inboxlink.PRs(&snap)
	identity, _, err := repository.ParseTaskLink(m.canonicalURL)
	if err != nil || identity.Provider != snap.Source || len(prs) != 1 || normalizePRKey(prs[0]) != normalizePRKey(m.canonicalURL) {
		return false
	}
	match := ciPRURL.FindStringSubmatch(m.canonicalURL)
	if match == nil {
		return false
	}
	delivers, err := s.stageDelivery(ctx, m.todo.ID, m.canonicalURL)
	if err != nil || !delivers {
		return err != nil
	}
	at := time.Now().UTC()
	p, err := s.readInboxCI(ctx, match)
	if err != nil {
		s.logf("inbox: refresh CI for %s: %v", m.canonicalURL, err)
		return true
	}
	if p.Checks == "failure" && (!p.Own || p.HeadOID == "") {
		return false
	}
	p.URL, p.CheckedAt = m.canonicalURL, at
	if err := s.applyPRStatus(ctx, m.todo, p); err != nil {
		s.logf("inbox: observe CI for %s: %v", p.URL, err)
	} else if p.Checks == "success" || p.State == "closed" || p.State == "merged" || p.Checks == "failure" && p.Own {
		if err := s.inbox.SettleMirror(ctx, snap.ID, snap.Last, at); err != nil {
			s.logf("inbox: settle CI notification %s: %v", snap.ID, err)
		}
	}
	return true
}

func ciActivityKey(p stages.TodoPRStatus, url string) string {
	f := p.FailingCheck
	return "inbox.ci_failed." + namedClientID(url+"\n"+p.HeadOID+"\n"+prfacts.CIFailureEventID(f.Digest, f.ID, f.Name, time.Time{}))
}

// Match the *current* failure to the exact archived activity. When in doubt,
// collect the notification normally and let forwarding retry the forge read.
func (s *Service) matchesCIActivity(ctx context.Context, url, last string) bool {
	match := ciPRURL.FindStringSubmatch(url)
	box, ok := s.todoOutbox()
	if match == nil || !ok {
		return false
	}
	p, err := s.readInboxCI(ctx, match)
	if err != nil || !p.Own || p.State != "open" || p.Checks != "failure" {
		return false
	}
	key := ciActivityKey(p, url)
	owner, at := box.HandedActivity(ctx, key)
	if owner == "" || last != "pr-ci:"+namedClientID(key+at.UTC().Format(time.RFC3339Nano)) {
		return false
	}
	t, ok := s.todoNow(owner)
	facts := prFacts(t, url)
	return ok && taskOpen(t) && facts != nil && facts.Checks == "failure" && facts.HeadOID == p.HeadOID && !facts.FailureEpisodeAt.After(at)
}
