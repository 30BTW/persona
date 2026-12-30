package t3code

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentjson"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A T3 thread's queued messages (docs/integrations/engines.md "T3 Code", #30129). A message sent to a busy thread waits
// in T3 Code's own queue (`t3 thread send` queues it), and the bridge answers queued: true. The bridge lists that queue
// on the thread's row (Session.queued), so the apps show it above the composer, and takes Send now
// (caps.queue_send_now, session.queue.send_now):
//
//   - while a turn runs and nothing in the queue is held, it interrupts that turn without stop (t3_thread_interrupt), and
//     T3 Code starts the queue's head as the next turn;
//   - once the queue is held (Stop is T3 Code's thread.stop, which ends the turn and marks every queued run queueHeld,
//     and later messages queue held behind them), it takes the queued messages out with t3_queue cancel, all of them
//     first and in order, and sends each again with the bridge's own send, in order: the first starts a turn on a
//     stopped thread, the rest queue behind it, not held as nothing held is left. A turn that runs meanwhile is then
//     interrupted without stop, so they go now. T3 Code offers no public call to resume a held queue (its queue.resume
//     and queued-run.start are internal).
//
// T3 Code's t3_queue lists a queued message's run, text (cut at 1,000 characters) and whether it was cut; it says
// neither whether the run is held nor what the message carries besides its text. Both are in T3 Code's state database
// (the runs' queueHeld, the messages' attachments and context), which the bridge reads read-only, as it reads the
// Claude sessions there (t3codebridge_transcripts.go), and only for a Send now. A message that carries more than text
// (pictures, files, context references), or that T3 Code queued itself (a delegated task's result, a notification, a
// scheduled task), cannot be sent again as it was: a held queue holding one is refused whole, nothing moved, with a line
// saying to send them from T3 Code. So is a held queue the bridge cannot check that way.

// t3codeQueueProbeMost is the most threads whose queue one refresh reads: the live ones first, then those whose queue
// was not empty, then those that changed since their queue was read (each thread once, as the bridge starts).
const t3codeQueueProbeMost = 16

// t3codeQueuePages is the most pages (of 100) of one thread's queue the bridge reads.
const t3codeQueuePages = 10

// t3codeAttachmentOnly is the text T3 Code gives a message with attachments and no text of its own.
const t3codeAttachmentOnly = "[User attached one or more files without additional text. Respond using the conversation context and the attached files.]"

// t3codeQueued is a queued message as t3_queue answers it.
type t3codeQueued struct {
	RunID     string `json:"queuedRunId"`
	Text      string `json:"text"`
	Truncated bool   `json:"truncated"`
}

// t3codeQueueSeen is a thread's queue as the bridge last read it: what the thread's row shows (Session.queued) and the
// thread's key then (t3codeQueueKey), which says when to read it again.
type t3codeQueueSeen struct {
	key   string
	texts []string
}

// t3codeQueueKey changes whenever a thread's status, latest run or last update does.
func t3codeQueueKey(th t3codeThreadListed) string {
	return th.Status + "\x1f" + th.LatestRunID + "\x1f" + th.UpdatedAt
}

// t3codeAttachmentOnlyText reports whether text is what T3 Code gives a message with attachments and no text, with the
// "Ultrathink:" a Claude thread's highest effort puts before it.
func t3codeAttachmentOnlyText(text string) bool {
	s := strings.TrimSpace(text)
	if len(s) >= len("Ultrathink:") && strings.EqualFold(s[:len("Ultrathink:")], "Ultrathink:") {
		s = strings.TrimSpace(s[len("Ultrathink:"):])
	}
	return s == t3codeAttachmentOnly
}

// t3codeQueuedText is what Session.queued shows for q: "" for pictures or files only (as every runtime shows a
// picture-only message), its text with "…" when T3 Code cut it.
func t3codeQueuedText(q t3codeQueued) string {
	if t3codeAttachmentOnlyText(q.Text) {
		return ""
	}
	if q.Truncated {
		return q.Text + "…"
	}
	return q.Text
}

// listQueue reads threadID's queued messages, in the order T3 Code sends them, with m.
func (b *t3codeBridge) listQueue(ctx context.Context, m *t3codeMCP, threadID string) ([]t3codeQueued, error) {
	var out []t3codeQueued
	cursor := 0
	for page := 0; page < t3codeQueuePages; page++ {
		var res struct {
			Items      []t3codeQueued `json:"items"`
			NextCursor *int           `json:"nextCursor"`
		}
		args := agentjson.Object{"action": "list", "threadId": threadID, "cursor": cursor, "limit": 100}
		if err := m.call(ctx, "t3_queue", args, &res); err != nil {
			return nil, err
		}
		out = append(out, res.Items...)
		if res.NextCursor == nil || *res.NextCursor <= cursor {
			break
		}
		cursor = *res.NextCursor
	}
	return out, nil
}

// readQueues reads the queues of some of threads (t3codeQueueProbeMost) into b.queues. A queue forms only behind a
// running turn, so the live threads are read on every refresh, a thread whose queue was not empty until it is empty
// (a held queue outlives its turn), and any other only once it changed since it was read. A thread whose read fails
// keeps what was read before; a thread no longer listed is forgotten.
func (b *t3codeBridge) readQueues(ctx context.Context, threads []t3codeThreadListed) {
	b.mu.Lock()
	var live, waiting, changed []int
	for i, th := range threads {
		s, seen := b.queues[th.ThreadID]
		switch {
		case t3codeLive(th.Status):
			live = append(live, i)
		case seen && len(s.texts) > 0:
			waiting = append(waiting, i)
		case !seen || s.key != t3codeQueueKey(th):
			changed = append(changed, i)
		}
	}
	b.mu.Unlock()
	order := append(append(live, waiting...), changed...)
	read := map[string]t3codeQueueSeen{}
	for _, i := range order[:min(len(order), t3codeQueueProbeMost)] {
		th := threads[i]
		queue, err := b.listQueue(ctx, b.mcp, th.ThreadID)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			continue
		}
		s := t3codeQueueSeen{key: t3codeQueueKey(th)}
		for _, q := range queue {
			s.texts = append(s.texts, t3codeQueuedText(q))
		}
		read[th.ThreadID] = s
	}
	b.mu.Lock()
	next := make(map[string]t3codeQueueSeen, len(threads))
	for _, th := range threads {
		if s, ok := read[th.ThreadID]; ok {
			next[th.ThreadID] = s
		} else if s, ok := b.queues[th.ThreadID]; ok {
			next[th.ThreadID] = s
		}
	}
	b.queues = next
	b.mu.Unlock()
}

// forgetQueue has the next refresh read threadID's queue again.
func (b *t3codeBridge) forgetQueue(threadID string) {
	b.mu.Lock()
	if s, ok := b.queues[threadID]; ok {
		s.key = ""
		b.queues[threadID] = s
	}
	b.mu.Unlock()
}

// t3codeQueuedRun is a queued run of a thread as T3 Code's state database keeps it: held or not, and what its message
// carries besides its text (other: a message T3 Code queued itself, or none at all).
type t3codeQueuedRun struct {
	RunID       string `json:"runId"`
	Held        int    `json:"held"`
	Attachments int    `json:"attachments"`
	Context     int    `json:"context"`
	Other       int    `json:"other"`
}

// t3codeQueuedRunsQuery is the queued runs of the thread %s (an SQL string) and their messages.
const t3codeQueuedRunsQuery = `SELECT r.run_id AS runId, ` +
	`CASE WHEN json_extract(r.payload_json, '$.queueHeld') THEN 1 ELSE 0 END AS held, ` +
	`COALESCE(json_array_length(json_extract(m.payload_json, '$.attachments')), 0) AS attachments, ` +
	`COALESCE(json_array_length(json_extract(m.payload_json, '$.context.records')), 0) AS context, ` +
	`CASE WHEN m.message_id IS NULL ` +
	`OR json_extract(m.payload_json, '$.delegatedCompletion') IS NOT NULL ` +
	`OR json_extract(m.payload_json, '$.notification') IS NOT NULL ` +
	`OR json_extract(m.payload_json, '$.scheduledTaskId') IS NOT NULL ` +
	`OR json_extract(m.payload_json, '$.workflowScript') IS NOT NULL THEN 1 ELSE 0 END AS other ` +
	`FROM orchestration_v2_projection_runs r LEFT JOIN orchestration_v2_projection_messages m ` +
	`ON m.message_id = json_extract(r.payload_json, '$.userMessageId') ` +
	`WHERE r.thread_id = %s AND r.status = 'queued'`

// queuedRuns reads threadID's queued runs from T3 Code's state database, by run id.
func (b *t3codeBridge) queuedRuns(ctx context.Context, threadID string) (map[string]t3codeQueuedRun, error) {
	if b.stateDB == "" {
		return nil, errors.New("T3 Code's state database is not known")
	}
	if strings.ContainsRune(threadID, 0) {
		return nil, errors.New("invalid thread id")
	}
	var rows []t3codeQueuedRun
	q := fmt.Sprintf(t3codeQueuedRunsQuery, "'"+strings.ReplaceAll(threadID, "'", "''")+"'")
	if err := querySQLite(ctx, b.stateDB, q, &rows); err != nil {
		return nil, err
	}
	out := make(map[string]t3codeQueuedRun, len(rows))
	for _, r := range rows {
		out[r.RunID] = r
	}
	return out, nil
}

// activeTurn reports whether threadID runs a turn now, as T3 Code reads the thread (its active run; from a server that
// leaves that out, its status).
func (b *t3codeBridge) activeTurn(ctx context.Context, threadID string) (bool, error) {
	var res struct {
		Thread struct {
			Status      string          `json:"status"`
			ActiveRunID json.RawMessage `json:"activeRunId"`
		} `json:"thread"`
	}
	if err := b.mcp.call(ctx, "t3_thread_read", agentjson.Object{"threadId": threadID, "limit": 1, "runLimit": 1}, &res); err != nil {
		return false, err
	}
	if raw := strings.TrimSpace(string(res.Thread.ActiveRunID)); raw != "" {
		var id string
		_ = json.Unmarshal(res.Thread.ActiveRunID, &id)
		return id != "", nil
	}
	switch res.Thread.Status {
	case "preparing", "starting", "running", "waiting":
		return true, nil
	}
	return false, nil
}

// interruptTurn interrupts threadID's running turn without stop: T3 Code ends the turn and goes on with its queue.
// ended is false when T3 Code found no turn running.
func (b *t3codeBridge) interruptTurn(ctx context.Context, threadID string) (ended bool, err error) {
	var res struct {
		Status string `json:"status"`
	}
	err = b.actOnThread(ctx, threadID, "send-now", "t3_thread_interrupt", agentjson.Object{"threadId": threadID}, &res)
	if err != nil {
		return false, t3codeSendNowRefusal(threadID, err, b.logf)
	}
	return res.Status != "no_active_run", nil
}

// t3codeSendNowRefusal is err, or the refusal of a thread above the bridge's ceiling for which no full-access session
// could be signed in (nothing was done in T3 Code).
func t3codeSendNowRefusal(threadID string, err error, logf func(string, ...any)) error {
	var signIn *t3codeSignInError
	if errors.As(err, &signIn) || t3codeEscalationDenied(err) {
		if logf != nil {
			logf("t3code bridge: sending thread %s's queue now: %v", threadID, err)
		}
		return refusal("t3code_send_now_access", i18n.T(i18n.Default, "rpc-errors.t3code_send_now_access"), nil)
	}
	return err
}

// onThread runs do with the bridge's own session where threadID's mode is within its ceiling, falling back to a
// full-access session when T3 Code refuses it as above the ceiling (the thread's mode changed since the last refresh),
// or directly with a full-access session otherwise: one session for every call do makes.
func (b *t3codeBridge) onThread(ctx context.Context, threadID, what string, do func(m *t3codeMCP) error) error {
	b.mu.Lock()
	mode := b.threads[threadID].RuntimeMode
	b.mu.Unlock()
	if t3codeWithinCeiling(mode) {
		err := do(b.mcp)
		if !t3codeEscalationDenied(err) {
			return err
		}
	}
	return b.withFullAccess(ctx, what, do)
}

// lockThread returns a per-thread mutex so sendNow, send and interrupt do not interleave on the same thread.
func (b *t3codeBridge) lockThread(threadID string) *sync.Mutex {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.threadLocks == nil {
		b.threadLocks = map[string]*sync.Mutex{}
	}
	m := b.threadLocks[threadID]
	if m == nil {
		m = &sync.Mutex{}
		b.threadLocks[threadID] = m
	}
	return m
}

// Keep originals out of Error(), which can reach diagnostics. The hub translates the
// markers in the recovery legend. Reserve room for the envelope on the 64 MiB runtime link.
func t3codeSendNowInDoubt(uncertain string, unsent ...string) error {
	return queueRecoveryError((64<<20)-(64<<10), uncertain, unsent)
}

// A toast can collapse whitespace. Keep literal status markers inside messages
// distinct from the prefixes and preserve runs of spaces through JSON decoding.
var recoveryEscapes = strings.NewReplacer("[-]", `\u005b-]`, "[?]", `\u005b?]`, "  ", ` \u0020`)

func queueRecoveryError(budget int, uncertain string, unsent []string) error {
	reason := "t3code_queue_recovery"
	var detail strings.Builder
	for i := -1; i < len(unsent); i++ {
		marker, text := "[?] ", uncertain
		if i >= 0 {
			marker, text = "[-] ", unsent[i]
		} else if uncertain == "" {
			continue
		}
		quoted, _ := json.Marshal(text)
		entry := marker + recoveryEscapes.Replace(string(quoted))
		// Count the quoted text as it will appear inside the RPC detail string.
		raw, _ := json.Marshal(entry)
		budget -= len(raw) - 2 // exclude the outer quotes
		if detail.Len() > 0 {
			budget -= 2 // escaped newline
		}
		if budget < 0 {
			reason = "t3code_queue_recovery_truncated"
			break
		}
		if detail.Len() > 0 {
			detail.WriteByte('\n')
		}
		detail.WriteString(entry)
	}
	data, _ := json.Marshal(agentjson.Object{"delivered": "unknown", "reason": reason, "detail": detail.String()})
	return &rpc.Error{Code: "send_now_in_doubt", Message: "T3 Code queue delivery is uncertain", Data: data}
}

// Never log a tool response, command stderr or recovery data. Only classify
// typed failures, since free-form errors may include the original message.
func (b *t3codeBridge) logQueueFailure(stage string, index, total int, err error, recheck string) {
	if b.logf == nil {
		return
	}
	var signIn *t3codeSignInError
	var transport net.Error
	var tool *t3codeToolError
	var protocol *t3codeRPCError
	cause := "unknown"
	switch {
	case errors.As(err, &signIn), t3codeEscalationDenied(err), errors.Is(err, errT3CodeSignedOut):
		cause = "access"
	case errors.Is(err, context.Canceled):
		cause = "canceled"
	case errors.As(err, &transport):
		cause = "transport"
	case errors.As(err, &tool), errors.As(err, &protocol):
		cause = "backend"
	case errors.Is(err, errT3CodeNoCLI):
		cause = "cli_unavailable"
	}
	b.logf("t3code bridge: send-now stage=%s item=%d/%d cause=%s recheck=%s", stage, index+1, total, cause, recheck)
}

// t3codeNotQueuedErr reports whether err is T3 Code explicitly refusing a cancel because the run is already no longer
// queued (started or removed in T3 Code), as opposed to a transport, timeout or access failure.
func t3codeNotQueuedErr(err error) bool {
	var te *t3codeToolError
	if !errors.As(err, &te) {
		return false
	}
	lower := strings.ToLower(te.Message)
	return strings.Contains(lower, "not queued") || strings.Contains(lower, "no longer queued")
}

// cancelHeldRuns cancels each run in queue in order via runOnThread (which may retry the callback on a full-access
// session after an escalation denial), preserving cursor progress across retries so already-cancelled runs are never
// retried or dropped and skipping runs already removed in T3 Code so later held runs are still cancelled.
func cancelHeldRuns(
	queue []t3codeQueued,
	texts []string,
	runOnThread func(func(cancel func(runID string) error) error) error,
) (canceledTexts []string, failedAt int, err error) {
	nextIdx := 0
	canceledTexts = make([]string, 0, len(queue))
	err = runOnThread(func(cancel func(runID string) error) error {
		for nextIdx < len(queue) {
			q := queue[nextIdx]
			if cerr := cancel(q.RunID); cerr != nil {
				if t3codeNotQueuedErr(cerr) {
					nextIdx++
					continue
				}
				return cerr
			}
			canceledTexts = append(canceledTexts, texts[nextIdx])
			nextIdx++
		}
		return nil
	})
	return canceledTexts, nextIdx, err
}

// sendNow sends threadID's queued messages now (see above). It answers {sent: true}, or refuses: nothing_queued, a held
// queue it cannot move, a thread it may not act in.
func (b *t3codeBridge) sendNow(ctx context.Context, threadID string) (any, error) {
	lock := b.lockThread(threadID)
	lock.Lock()
	defer lock.Unlock()

	sent := agentjson.Object{"sent": true}
	queue, err := b.listQueue(ctx, b.mcp, threadID)
	if err != nil {
		return nil, err
	}
	b.forgetQueue(threadID)
	defer b.wakeSoon()
	if len(queue) == 0 {
		return nil, refusal("nothing_queued", i18n.T(i18n.Default, "rpc-errors.nothing_queued"), nil)
	}
	running, err := b.activeTurn(ctx, threadID)
	if err != nil {
		return nil, err
	}
	runs, dbErr := b.queuedRuns(ctx, threadID)
	held := !running // a stopped thread's queue waits only when it is held
	if dbErr == nil {
		held = false
		for _, q := range queue {
			held = held || runs[q.RunID].Held != 0
		}
	}
	if !held {
		if running {
			if _, err := b.interruptTurn(ctx, threadID); err != nil {
				return nil, err
			}
		}
		// Not running (the turn ended meanwhile, or T3 Code found none): T3 Code starts the queue's head itself.
		return sent, nil
	}
	if dbErr != nil {
		b.logf("t3code bridge: reading thread %s's queued runs: %v", threadID, dbErr)
		return nil, refusal("t3code_send_now_unchecked", i18n.T(i18n.Default, "rpc-errors.t3code_send_now_unchecked"), nil)
	}
	texts, err := b.movable(ctx, threadID, queue, runs)
	if err != nil {
		return nil, err
	}
	canceledTexts, failedAt, err := cancelHeldRuns(queue, texts, func(do func(func(string) error) error) error {
		return b.onThread(ctx, threadID, "send-now", func(m *t3codeMCP) error {
			return do(func(runID string) error {
				return m.call(ctx, "t3_queue", agentjson.Object{"action": "cancel", "threadId": threadID, "queuedRunId": runID}, nil)
			})
		})
	})
	if err != nil {
		if len(canceledTexts) == 0 {
			b.logQueueFailure("cancel", failedAt, len(queue), err, "skipped")
			return nil, t3codeSendNowRefusal(threadID, err, nil)
		}
		// A lost cancel reply may mean the current run also left the queue.
		// Only offer it for review if we cannot confirm it is still there.
		check, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		remaining, checkErr := b.listQueue(check, b.mcp, threadID)
		recheck, uncertain := "absent", texts[failedAt]
		if checkErr != nil {
			recheck = "failed"
		}
		for _, q := range remaining {
			if q.RunID == queue[failedAt].RunID {
				recheck, uncertain = "queued", ""
				break
			}
		}
		b.logQueueFailure("cancel", failedAt, len(queue), err, recheck)
		return nil, t3codeSendNowInDoubt(uncertain, canceledTexts...)
	}
	if len(canceledTexts) == 0 {
		return nil, refusal("nothing_queued", i18n.T(i18n.Default, "rpc-errors.nothing_queued"), nil)
	}
	firstQueued := false
	for i, text := range canceledTexts {
		q, err := b.send(ctx, threadID, text, nil, false)
		if err != nil {
			b.logQueueFailure("resend", i, len(canceledTexts), err, "skipped")
			return nil, t3codeSendNowInDoubt(text, canceledTexts[i+1:]...)
		}
		if i == 0 {
			firstQueued = q
		}
	}
	if firstQueued { // the first re-sent message queued behind an active turn: interrupt it without stop so they go now
		if _, err := b.interruptTurn(ctx, threadID); err != nil {
			return nil, err
		}
	}
	return sent, nil
}

// movable is the text of each of queue to send again, in order, or the refusal of a queue that cannot move whole: a
// message with more than its text (runs: from T3 Code's state database), one T3 Code queued itself, or one too long to
// read whole.
func (b *t3codeBridge) movable(ctx context.Context, threadID string, queue []t3codeQueued, runs map[string]t3codeQueuedRun) ([]string, error) {
	unmovable := refusal("t3code_send_now_unmovable", i18n.T(i18n.Default, "rpc-errors.t3code_send_now_unmovable"), nil)
	texts := make([]string, 0, len(queue))
	for _, q := range queue {
		r, ok := runs[q.RunID]
		if !ok || r.Attachments > 0 || r.Context > 0 || r.Other != 0 || t3codeAttachmentOnlyText(q.Text) {
			return nil, unmovable
		}
		text := q.Text
		if q.Truncated {
			var whole t3codeQueued
			args := agentjson.Object{"action": "read", "threadId": threadID, "queuedRunId": q.RunID}
			if err := b.mcp.call(ctx, "t3_queue", args, &whole); err != nil {
				return nil, err
			}
			if whole.Truncated {
				return nil, unmovable
			}
			text = whole.Text
		}
		if strings.TrimSpace(text) == "" || t3codeAttachmentOnlyText(text) || strings.Contains(text, "](t3-context:") {
			return nil, unmovable
		}
		texts = append(texts, text)
	}
	return texts, nil
}
