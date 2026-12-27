package wa

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Stopping an /agent request (matching the existing Feishu extension's /agent):
// "/stop", "/停止", or "/停" sent by the owner stops the quoted request (or the latest active
// request in the same chat when not quoting), interrupts the Hub conversation and delegated tasks,
// retires any live progress bubble, and replies with a summary.

var agentStopWords = []string{"/stop", "/停止", "/停"}

func whatsappAgentStop(m Message, suffix string) bool {
	if !m.Mine || m.Edited || m.ViewOnce || m.Type == "SYSTEM" {
		return false
	}
	raw := agentCandidateText(m)
	if agentReplyText(m.Text, suffix) || agentReplyText(raw, suffix) {
		return false
	}
	text := strings.TrimSpace(stripLeadingMentions(strings.TrimSpace(raw)))
	text = strings.TrimRight(text, " 。.!！")
	for _, w := range agentStopWords {
		if strings.EqualFold(text, w) {
			return true
		}
	}
	return false
}

// stopTarget locates the run targeted by a /stop message; caller holds a.mu.
// When the /stop quotes a specific message, only a run matching that request or one of its replies
// is targeted. When unquoted in WhatsApp's flat chat, the latest open run in that chat is targeted.
func (a *agentRunner) stopTargetLocked(chatJID string, m Message) *AgentRun {
	sameChat := func(r *AgentRun) bool { return r != nil && a.sameChatID(r.ChatJID, chatJID) }
	if m.ReplyToID != "" {
		q := m.ReplyToID
		return a.findLocked(func(r *AgentRun) bool {
			return sameChat(r) && (r.MessageID == q ||
				(r.ReplyID != "" && r.ReplyID == q) ||
				(r.LiveMessageID != "" && r.LiveMessageID == q) ||
				slices.Contains(r.ReplyIDs, q))
		})
	}
	// Prefer an open run in the chat over a previously stopped run whose Hub stop is still pending retry.
	if r := a.findLocked(func(r *AgentRun) bool {
		return sameChat(r) && r.isOpen()
	}); r != nil {
		return r
	}
	now := a.now()
	return a.findLocked(func(r *AgentRun) bool {
		return sameChat(r) && r.StopPending && r.SessionID != "" && now.Sub(r.StartedAt) <= agentKeep
	})
}

func (a *agentRunner) prepareStopEvent(chatJID string, m Message) (accepted bool, launch func()) {
	if !whatsappAgentStop(m, a.cfg().agentReplySuffix()) {
		return false, nil
	}
	now := a.now()
	if m.At.Before(a.since) || now.Sub(m.At) > agentMaxMessageAge {
		return false, nil
	}
	a.mu.Lock()
	if a.isHandledLocked(chatJID, m.ID) {
		a.mu.Unlock()
		return true, nil
	}
	a.markHandledLocked(chatJID, m.ID, now)
	run := a.stopTargetLocked(chatJID, m)
	a.mu.Unlock()
	a.save()
	if run == nil {
		return true, nil
	}
	return true, func() {
		a.wg.Add(1)
		go func() {
			defer a.wg.Done()
			a.stop(a.bgCtx(), run, m)
		}()
	}
}

type stopResult struct {
	Conversation bool `json:"conversation"`
	Tasks        []struct {
		Title string `json:"title"`
	} `json:"tasks"`
	Already bool `json:"already"`
}

func (a *agentRunner) stop(ctx context.Context, run *AgentRun, m Message) {
	a.mu.Lock()
	if !a.runActiveLocked(run) {
		a.mu.Unlock()
		return
	}
	gen := a.accountGen
	accountJID := run.accountJID
	if accountJID == "" {
		accountJID = a.accountJID
	}
	now := a.now().UTC()
	if run.StopPending && (run.SessionID == "" || now.Sub(run.StartedAt) > agentKeep) {
		run.StopPending = false
	}
	state, machine, session, stopPending := run.State, run.MachineID, run.SessionID, run.StopPending
	tookReplies := run.takesReplies()
	canRetryStop := tookReplies || (stopPending && session != "")
	var others []*AgentRun
	var text string
	needHubStop := false
	stoppedBeforeStart := false
	switch {
	case state == "stopped" && !stopPending:
		text = "这个请求已经停止了。"
	case !canRetryStop:
		text = "这个请求已经结束了。"
	case session == "":
		run.State, run.EndedAt = "stopped", &now
		run.StopPending = false
		run.PendingFallbackBody, run.PendingFallbackError = "", ""
		stoppedBeforeStart = true
		text = "已停止，还没开始处理。"
	default:
		// Mark stopped immediately so no answer may ever be posted once the owner sends /stop;
		// StopPending stays true until stopAtHub confirms so /stop can retry after a failure.
		run.State = "stopped"
		if run.EndedAt == nil {
			run.EndedAt = &now
		}
		run.StopPending = true
		run.PendingFallbackBody, run.PendingFallbackError = "", ""
		others = a.stopOthersLocked(run, now)
		needHubStop = true
	}
	a.mu.Unlock()

	if needHubStop {
		a.save()
		res, err := a.stopAtHub(ctx, machine, session)
		if err != nil {
			a.logf("whatsapp agent: stop %s: %s", run.MessageID, safeHubMessage(err))
			text = waStopErrorText(err)
		} else {
			a.mu.Lock()
			if !a.runActiveLocked(run) {
				a.mu.Unlock()
				return
			}
			run.StopPending = false
			a.clearStopPendingSameSessionLocked(machine, session)
			a.mu.Unlock()
			a.save()
			if res.Already {
				text = "已经结束了，没有还在做的事；之后也不会再回复。"
			} else {
				text = stoppedText("已停止", res)
			}
		}
		a.retireLiveProgress(ctx, run)
		for _, r := range others {
			a.retireLiveProgress(ctx, r)
		}
	} else if stoppedBeforeStart {
		a.save()
		a.retireLiveProgress(ctx, run)
	}
	if m.EphemeralExpiration == 0 && run != nil {
		a.mu.Lock()
		m.EphemeralExpiration = run.EphemeralExpiration
		a.mu.Unlock()
	}
	a.answerStopForAccount(ctx, gen, accountJID, m, text)
}

func (a *agentRunner) clearStopPendingSameSessionLocked(machine, session string) {
	if session == "" {
		return
	}
	for _, r := range a.runs {
		if r != nil && r.MachineID == machine && r.SessionID == session && r.StopPending {
			r.StopPending = false
		}
	}
}

func (a *agentRunner) stopOthersLocked(run *AgentRun, cut time.Time) []*AgentRun {
	if run.SessionID == "" {
		return nil
	}
	var stopped []*AgentRun
	for _, r := range a.runs {
		if r == nil || r == run || r.MachineID != run.MachineID || r.SessionID != run.SessionID ||
			(!r.takesReplies() && !r.StopPending) || !r.StartedAt.Before(cut) {
			continue
		}
		ended := cut
		r.State, r.EndedAt = "stopped", &ended
		r.StopPending = false
		r.PendingFallbackBody, r.PendingFallbackError = "", ""
		stopped = append(stopped, r)
	}
	return stopped
}

func (a *agentRunner) stopAtHub(ctx context.Context, machine, session string) (stopResult, error) {
	cctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	var res stopResult
	err := a.hub.call(cctx, http.MethodPost, "/api/v1/assistant/conversations/"+url.PathEscape(session)+"/stop", map[string]any{}, &res)
	var he *hubError
	notReporter := errors.As(err, &he) && he.status == http.StatusNotFound
	if err == nil || (!notReporter && !strings.Contains(err.Error(), "not a reporting conversation") && !strings.Contains(err.Error(), "404")) {
		return res, err
	}
	var list struct {
		Sessions []hubSession `json:"sessions"`
	}
	q := url.Values{"machine_id": {machine}, "session_id": {session}}
	if err := a.hub.call(cctx, http.MethodGet, "/api/v1/sessions", q, &list); err != nil {
		return res, err
	}
	for _, s := range list.Sessions {
		if s.MachineID == machine && s.SessionID == session && (s.Status == "working" || s.Starting) {
			if err := a.hub.call(cctx, http.MethodPost, "/api/v1/sessions/"+url.PathEscape(machine)+"/"+url.PathEscape(session)+"/interrupt", map[string]any{}, nil); err != nil {
				return res, err
			}
			res.Conversation = true
		}
	}
	res.Already = !res.Conversation
	return res, nil
}

func stoppedText(head string, res stopResult) string {
	var b strings.Builder
	b.WriteString(head)
	if !res.Conversation && len(res.Tasks) == 0 {
		b.WriteString("。")
		return b.String()
	}
	b.WriteString("：")
	if res.Conversation {
		b.WriteString("\n- 这次 /agent 的处理")
	}
	for _, t := range res.Tasks {
		b.WriteString("\n- 派出去的任务「" + clipRunes(oneLine(t.Title), 60) + "」")
	}
	return b.String()
}

func (a *agentRunner) answerStopForAccount(ctx context.Context, gen uint64, accountJID string, m Message, text string) {
	if a.conn == nil || a.conn.backend == nil || !a.conn.backend.IsConnected() {
		a.logf("whatsapp agent: cannot answer /stop %s: disconnected", m.ID)
		return
	}
	sendCtx := withExpectedAccount(ctx, accountJID)
	chunks := splitWhatsAppReply(text, a.cfg().agentReplySuffix(), whatsappAgentChunkRunes)
	quote := m
	for _, chunk := range chunks {
		a.mu.Lock()
		valid := a.isAccountGenLocked(gen)
		a.mu.Unlock()
		if !valid {
			return
		}
		storeGen := a.conn.currentReplyGen()
		rec, err := a.conn.backend.SendText(sendCtx, m.ChatJID, chunk, &quote)
		if err != nil {
			if !errors.Is(err, errRunInvalidated) {
				a.logf("whatsapp agent: answer /stop %s: %v", m.ID, err)
			}
			return
		}
		a.mu.Lock()
		stillValid := a.isAccountGenLocked(gen)
		a.mu.Unlock()
		if !stillValid {
			return
		}
		a.recordSentID(m.ChatJID, rec.ID)
		a.recordLocalSent(storeGen, m.ChatJID, rec, chunk, &quote)
	}
}

func (a *agentRunner) stoppedInApp(ctx context.Context) {
	a.mu.Lock()
	hasCandidate := false
	cut := a.now().Add(-agentKeep)
	for _, r := range a.runs {
		if r != nil && r.takesReplies() && r.SessionID != "" && r.StartedAt.After(cut) {
			hasCandidate = true
			break
		}
	}
	a.mu.Unlock()
	if !hasCandidate || a.hub == nil {
		return
	}
	var list struct {
		Reporters []struct {
			SessionID string     `json:"session_id"`
			StoppedAt *time.Time `json:"stopped_at"`
			StoppedBy string     `json:"stopped_by"`
		} `json:"reporters"`
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	err := a.hub.call(cctx, http.MethodGet, "/api/v1/assistant/reporters", nil, &list)
	cancel()
	if err != nil {
		return
	}
	var stopped, others []*AgentRun
	a.mu.Lock()
	for _, rep := range list.Reporters {
		if rep.StoppedAt == nil || rep.StoppedBy != "app" {
			continue
		}
		r := a.findLocked(func(r *AgentRun) bool {
			return r != nil && r.SessionID == rep.SessionID && r.StartedAt.Before(*rep.StoppedAt)
		})
		if r == nil || (!r.takesReplies() && !r.StopPending) {
			continue
		}
		now := a.now().UTC()
		r.State, r.EndedAt = "stopped", &now
		r.StopPending = false
		r.PendingFallbackBody, r.PendingFallbackError = "", ""
		stopped = append(stopped, r)
		others = append(others, a.stopOthersLocked(r, *rep.StoppedAt)...)
	}
	a.mu.Unlock()
	if len(stopped) == 0 {
		return
	}
	a.save()
	for _, r := range others {
		a.retireLiveProgress(ctx, r)
	}
	for _, r := range stopped {
		a.retireLiveProgress(ctx, r)
		if _, err := a.replyInChat(ctx, r, "已在助手端停止，之后不会再回复。", a.cfg().agentReplySuffix()); err != nil {
			a.logf("whatsapp agent: say %s was stopped in app: %v", r.MessageID, err)
		}
	}
}
