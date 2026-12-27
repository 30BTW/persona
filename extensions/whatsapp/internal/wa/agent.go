package wa

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/whatsapp/internal/prompts"
)

// /agent anywhere in WhatsApp (porting the existing Feishu extension's /agent behavior):
// A fresh message from the owner starting with a configured trigger prefix (default "/agent")
// or structurally @-mentioning self starts or continues an assistant conversation through the
// Hub API, and replies by quoting the request with an AI reply footer.

const (
	agentMaxMessageAge     = 10 * time.Minute
	agentReceiptWindow     = 4 * time.Hour
	agentBusyFeedbackAfter = 2 * time.Minute
	agentWorkingAfter      = 30 * time.Minute
	agentKeep              = 72 * time.Hour
	agentContextMsgs       = 40

	agentPostTries      = 8
	agentPostBackoff    = 15 * time.Second
	agentPostBackoffMax = 30 * time.Minute

	agentSweepInterval    = 5 * time.Second
	agentStateFile        = "agent-state.json"
	agentStartUnconfirmed = "助手重启后无法确认这条请求的执行状态。请先核对原任务的进展，避免重复执行。"
	agentWorkingText      = "正在工作中，进展和结果会回复在这里。要停下来，发 /stop。"
	agentWaitingText      = "请求已收到，还在等处理结果。进展和结果会回复在这里，请勿重复提交。要停下来，发 /stop。"
	agentFailedTurnNotice = "这次处理没能完成，请稍后再试。"
	agentIncompleteAnswer = "暂时没能取回完整答复。请在原会话查看任务进展，避免重复执行。"
	agentEmptyAnswer      = "这次没有得出结论。"
)

var (
	agentEmptyGrace        = 90 * time.Second
	agentNotDeliveredGrace = 10 * time.Minute

	errReadsAsRequest = errors.New("refused: reply text matches a configured trigger prefix or command")
	errRunInvalidated = errors.New("agent run invalidated by account change")

	leadingMentionsRe = regexp.MustCompile(`^(?:@\S+\s+)+`)
)

// AgentRun tracks one WhatsApp /agent request and its lifecycle (persisted for 72h).
type AgentRun struct {
	MessageID            string           `json:"message_id"`
	ChatJID              string           `json:"chat_jid"`
	Chat                 string           `json:"chat,omitempty"`
	ChatKind             string           `json:"chat_kind,omitempty"` // dm | group
	SenderJID            string           `json:"sender_jid,omitempty"`
	SenderName           string           `json:"sender_name,omitempty"`
	RequestMine          bool             `json:"request_mine,omitempty"`
	RequestText          string           `json:"request_text,omitempty"`
	EphemeralExpiration  uint32           `json:"ephemeral_expiration,omitempty"`
	ReplyID              string           `json:"reply_id,omitempty"`
	ReplyIDs             []string         `json:"reply_ids,omitempty"`
	Task                 string           `json:"task"`
	State                string           `json:"state"` // running, waiting, replied, failed, stopped
	Replies              int              `json:"replies,omitempty"`
	Working              bool             `json:"working,omitempty"`
	ProgressTries        int              `json:"progress_tries,omitempty"`
	ProgressRetryAt      *time.Time       `json:"progress_retry_at,omitempty"`
	ProgressWaiting      bool             `json:"progress_waiting,omitempty"`
	ProgressSendID       string           `json:"progress_send_id,omitempty"`
	LiveSendID           string           `json:"live_send_id,omitempty"`
	LiveMessageID        string           `json:"live_message_id,omitempty"`
	LiveCreatedAt        *time.Time       `json:"live_created_at,omitempty"`
	LiveDigest           string           `json:"live_digest,omitempty"`
	LiveUpdatedAt        *time.Time       `json:"live_updated_at,omitempty"`
	LiveEdits            int              `json:"live_edits,omitempty"`
	MachineID            string           `json:"machine_id,omitempty"`
	SessionID            string           `json:"session_id,omitempty"`
	JoinedAt             *time.Time       `json:"joined_at,omitempty"`
	ClientMsgID          string           `json:"client_msg_id,omitempty"`
	DeliveryPending      bool             `json:"delivery_pending,omitempty"`
	AnchorSeen           bool             `json:"anchor_seen,omitempty"`
	EmptySince           *time.Time       `json:"empty_since,omitempty"`
	BackgroundWaitSince  *time.Time       `json:"background_wait_since,omitempty"`
	WaitBaselinePending  bool             `json:"wait_baseline_pending,omitempty"`
	WaitRev              int64            `json:"wait_rev,omitempty"`
	WaitUpdatedAt        *time.Time       `json:"wait_updated_at,omitempty"`
	WaitObservedBusy     bool             `json:"wait_observed_busy,omitempty"`
	WaitOpenTodos        bool             `json:"wait_open_todos,omitempty"`
	LastObservedRev      int64            `json:"last_observed_rev,omitempty"`
	LastObservedSeq      int              `json:"last_observed_seq,omitempty"`
	FullRead             *answerReadRetry `json:"full_read,omitempty"`
	MergedInto           string           `json:"merged_into,omitempty"`
	PostTries            int              `json:"post_tries,omitempty"`
	PostRetryAt          *time.Time       `json:"post_retry_at,omitempty"`
	PendingBodyDigest    string           `json:"pending_body_digest,omitempty"`
	PendingChunkIDs      []string         `json:"pending_chunk_ids,omitempty"`
	PendingSentChunks    int              `json:"pending_sent_chunks,omitempty"`
	PendingFallbackBody  string           `json:"pending_fallback_body,omitempty"`
	PendingFallbackError string           `json:"pending_fallback_error,omitempty"`
	Error                string           `json:"error,omitempty"`
	StartedAt            time.Time        `json:"started_at"`
	EndedAt              *time.Time       `json:"ended_at,omitempty"`
	Replaces             string           `json:"replaces,omitempty"`
	NamedLauncher        string           `json:"named_launcher,omitempty"`
	NamedMachine         string           `json:"named_machine,omitempty"`
	MatchedPrefix        string           `json:"matched_prefix,omitempty"`
	RoutePrefix          string           `json:"route_prefix,omitempty"`
	RouteTarget          string           `json:"route_target,omitempty"`
	RouteSource          string           `json:"route_source,omitempty"`
	RouteKey             string           `json:"route_key,omitempty"`
	RouteLauncher        string           `json:"route_launcher,omitempty"`
	RouteModel           string           `json:"route_model,omitempty"`
	RouteEffort          string           `json:"route_effort,omitempty"`
	RouteCandidateKey    string           `json:"route_candidate_key,omitempty"`
	MainSession          bool             `json:"main_session,omitempty"`
	StopPending          bool             `json:"stop_pending,omitempty"`

	// Runtime-only account generation & account JID guard; never persisted across restarts.
	accountGen  uint64
	accountJID  string
	invalidated bool
}

func (r AgentRun) isOpen() bool { return r.State == "running" || r.State == "waiting" }

func (r AgentRun) takesReplies() bool { return r.isOpen() || r.State == "replied" }

func (r *AgentRun) isSettledForFollowUp() bool {
	if r == nil || r.SessionID == "" {
		return false
	}
	return r.State == "replied" || r.State == "stopped" || r.State == "failed"
}

func (r AgentRun) quoteMessage() Message {
	return Message{
		ChatJID:             r.ChatJID,
		ID:                  r.MessageID,
		SenderJID:           r.SenderJID,
		SenderName:          r.SenderName,
		Mine:                r.RequestMine,
		Text:                r.RequestText,
		EphemeralExpiration: r.EphemeralExpiration,
	}
}

type persistedAgentState struct {
	AccountJID string               `json:"account_jid,omitempty"`
	Runs       []*AgentRun          `json:"runs,omitempty"`
	SentIDs    map[string]time.Time `json:"sent_ids,omitempty"`
	HandledIDs map[string]time.Time `json:"handled_ids,omitempty"`
}

type agentRunner struct {
	conn *Conn
	hub  *hubAPI
	rpc  HubRPCCaller
	file string

	baseCtx context.Context

	since time.Time

	persist sync.Mutex
	sendMu  sync.Mutex
	sweepMu sync.Mutex

	todoCache  map[string]bool
	todoReadAt time.Time

	mu             sync.Mutex
	accountGen     uint64
	accountJID     string
	runs           []*AgentRun
	sentIDs        map[string]time.Time
	handledIDs     map[string]time.Time
	routeCooldowns map[string]routeCooldownEntry
	routeQueries   map[string]time.Time
	sleepFn        func(context.Context, time.Duration) error
	writeStateFn   func(path string, data []byte) error

	wg sync.WaitGroup
}

func newAgentRunner(conn *Conn, dataDir string, hub *hubAPI, rpc HubRPCCaller) *agentRunner {
	now := conn.now()
	file := ""
	if strings.TrimSpace(dataDir) != "" {
		file = filepath.Join(dataDir, agentStateFile)
	}
	a := &agentRunner{
		conn:       conn,
		hub:        hub,
		rpc:        rpc,
		file:       file,
		baseCtx:    context.Background(),
		since:      now.Add(-time.Minute),
		sentIDs:    map[string]time.Time{},
		handledIDs: map[string]time.Time{},
	}
	a.load()
	return a
}

func (a *agentRunner) now() time.Time {
	if a != nil && a.conn != nil && a.conn.now != nil {
		return a.conn.now()
	}
	return time.Now()
}

func (a *agentRunner) cfg() Config {
	if a != nil && a.conn != nil {
		return a.conn.cfg
	}
	return DefaultConfig()
}

func (a *agentRunner) bgCtx() context.Context {
	a.mu.Lock()
	ctx := a.baseCtx
	a.mu.Unlock()
	if ctx != nil {
		return ctx
	}
	return context.Background()
}

func (a *agentRunner) logf(format string, args ...any) {
	log.Printf(format, args...)
}

func (a *agentRunner) currentAccountJID() string {
	if a == nil || a.conn == nil {
		return ""
	}
	a.conn.mu.Lock()
	jid := NormalizeJID(a.conn.selfJID)
	a.conn.mu.Unlock()
	if jid != "" {
		return jid
	}
	if a.conn.backend != nil {
		_, bjid, _ := a.conn.backend.AccountInfo()
		return NormalizeJID(bjid)
	}
	return ""
}

func (a *agentRunner) reconcileAccount(jid string) {
	norm := NormalizeJID(jid)
	if norm == "" {
		return
	}
	a.mu.Lock()
	prev := a.accountJID
	if prev != "" && prev != norm {
		a.mu.Unlock()
		a.resetForAccountChange()
		a.mu.Lock()
	}
	a.accountJID = norm
	for _, r := range a.runs {
		if r != nil && r.accountJID == "" {
			r.accountJID = norm
		}
	}
	a.mu.Unlock()
}

func (a *agentRunner) load() {
	curAcc := a.currentAccountJID()
	a.accountJID = curAcc
	if a.file == "" {
		return
	}
	raw, err := readPrivateRegularFileBounded(a.file, maxAgentStateBytes)
	if err != nil {
		if !os.IsNotExist(err) {
			a.logf("whatsapp agent: read state %s: %v", a.file, err)
		}
		return
	}
	var st persistedAgentState
	if err := json.Unmarshal(raw, &st); err != nil {
		a.logf("whatsapp agent: decode state %s: %v", a.file, err)
		return
	}
	savedAcc := NormalizeJID(st.AccountJID)
	if savedAcc != "" && curAcc != "" && savedAcc != curAcc {
		// Persisted state belongs to a different WhatsApp account (e.g. crash after store wipe):
		// drop all old runs and remove the orphan file.
		_ = os.Remove(a.file)
		return
	}
	if a.accountJID == "" {
		a.accountJID = savedAcc
	}
	a.runs = st.Runs
	if st.SentIDs != nil {
		a.sentIDs = st.SentIDs
	}
	if st.HandledIDs != nil {
		a.handledIDs = st.HandledIDs
	}
	// Recover any run interrupted by a process restart: preserve persisted reply chunk IDs in sent_ids
	// so the sweep loop can retry remaining chunks under the same stable stanza ID without closing the run,
	// and never duplicate an interrupted start.
	now := a.now().UTC()
	for _, r := range a.runs {
		if r == nil {
			continue
		}
		r.accountGen = a.accountGen
		r.accountJID = a.accountJID
		if r.StopPending && (r.SessionID == "" || now.Sub(r.StartedAt) > agentKeep) {
			r.StopPending = false
		}
		for _, id := range r.PendingChunkIDs {
			if id != "" {
				a.sentIDs[a.msgKey(r.ChatJID, id)] = now
				a.sentIDs[id] = now
			}
		}
		if r.isOpen() && r.SessionID == "" && r.PendingFallbackBody == "" {
			if r.Replies != 0 || r.ChatJID == "" || r.MessageID == "" {
				r.State = "failed"
				r.Error = "unconfirmed start"
			} else {
				r.PendingFallbackBody = agentStartUnconfirmed
				r.PendingFallbackError = "unconfirmed start"
			}
		}
	}
}

func (a *agentRunner) save() {
	_ = a.saveChecked()
}

func (a *agentRunner) saveChecked() error {
	a.persist.Lock()
	defer a.persist.Unlock()

	curAcc := a.currentAccountJID()
	a.mu.Lock()
	if a.accountJID == "" && curAcc != "" {
		a.accountJID = curAcc
	}
	cut := a.now().Add(-agentKeep)
	kept := make([]*AgentRun, 0, len(a.runs))
	for _, r := range a.runs {
		if r == nil {
			continue
		}
		if r.StopPending && (r.SessionID == "" || !r.StartedAt.After(cut)) {
			r.StopPending = false
		}
		if r.isOpen() || r.PendingFallbackBody != "" || r.StartedAt.After(cut) {
			kept = append(kept, r)
		}
	}
	a.runs = kept
	for k, ts := range a.sentIDs {
		if ts.Before(cut) {
			delete(a.sentIDs, k)
		}
	}
	for k, ts := range a.handledIDs {
		if ts.Before(cut) {
			delete(a.handledIDs, k)
		}
	}
	st := persistedAgentState{
		AccountJID: a.accountJID,
		Runs:       a.runs,
		SentIDs:    a.sentIDs,
		HandledIDs: a.handledIDs,
	}
	raw, err := json.Marshal(st)
	a.mu.Unlock()
	if err != nil {
		return err
	}
	if a.file == "" {
		return nil
	}
	writeFn := a.writeStateFn
	if writeFn == nil {
		writeFn = atomicWritePrivateFile
	}
	if err := writeFn(a.file, raw); err != nil {
		a.logf("whatsapp agent: save state: %v", err)
		return err
	}
	return nil
}

func (a *agentRunner) runActiveLocked(r *AgentRun) bool {
	return r != nil && !r.invalidated && r.accountGen == a.accountGen
}

func (a *agentRunner) isAccountGenLocked(gen uint64) bool {
	return gen == a.accountGen
}

func (a *agentRunner) resetForAccountChange() {
	a.mu.Lock()
	a.accountGen++
	a.accountJID = ""
	for _, r := range a.runs {
		if r == nil {
			continue
		}
		r.invalidated = true
		r.State = "failed"
		r.Error = "account changed"
		r.StopPending = false
		r.PendingFallbackBody, r.PendingFallbackError = "", ""
		r.PostRetryAt = nil
		r.ProgressRetryAt = nil
	}
	a.runs = nil
	a.sentIDs = map[string]time.Time{}
	a.handledIDs = map[string]time.Time{}
	a.routeCooldowns = nil
	a.routeQueries = nil
	a.todoCache = nil
	a.todoReadAt = time.Time{}
	a.mu.Unlock()
	a.persist.Lock()
	if a.file != "" {
		_ = os.Remove(a.file)
	}
	a.persist.Unlock()
}

// Wait blocks until all in-flight goroutines spawned by the runner finish (used in tests).
func (a *agentRunner) Wait() {
	a.wg.Wait()
}

func (a *agentRunner) msgKey(chatJID, msgID string) string {
	canon := chatJID
	if a.conn != nil && a.conn.store != nil {
		if c := CanonicalizeChatJID(chatJID, a.conn.store); c != "" {
			canon = c
		}
	}
	return canon + "\x00" + strings.TrimSpace(msgID)
}

func (a *agentRunner) sameChatID(x, y string) bool {
	if x == "" || y == "" {
		return false
	}
	if x == y {
		return true
	}
	if a.conn != nil && a.conn.store != nil {
		return a.conn.store.SameIdentity(x, y)
	}
	return NormalizeJID(x) == NormalizeJID(y)
}

func (a *agentRunner) recordSentID(chatJID, msgID string) {
	msgID = strings.TrimSpace(msgID)
	if msgID == "" {
		return
	}
	now := a.now().UTC()
	a.mu.Lock()
	a.sentIDs[a.msgKey(chatJID, msgID)] = now
	// Also index by raw msgID alone in case an echo arrives before LID -> PN merge.
	a.sentIDs[msgID] = now
	a.mu.Unlock()
	a.save()
}

func (a *agentRunner) isSentID(chatJID, msgID string) bool {
	msgID = strings.TrimSpace(msgID)
	if msgID == "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.sentIDs[a.msgKey(chatJID, msgID)]; ok {
		return true
	}
	if _, ok := a.sentIDs[msgID]; ok {
		return true
	}
	for _, r := range a.runs {
		if r == nil {
			continue
		}
		if r.ReplyID == msgID || r.LiveMessageID == msgID || slices.Contains(r.ReplyIDs, msgID) {
			return true
		}
	}
	return false
}

func (a *agentRunner) isHandledLocked(chatJID, msgID string) bool {
	if _, ok := a.handledIDs[a.msgKey(chatJID, msgID)]; ok {
		return true
	}
	if _, ok := a.handledIDs[msgID]; ok {
		return true
	}
	return false
}

func (a *agentRunner) markHandledLocked(chatJID, msgID string, now time.Time) {
	ts := now.UTC()
	a.handledIDs[a.msgKey(chatJID, msgID)] = ts
	a.handledIDs[msgID] = ts
}

func (a *agentRunner) findLocked(match func(*AgentRun) bool) *AgentRun {
	for i := len(a.runs) - 1; i >= 0; i-- {
		if a.runs[i] != nil && match(a.runs[i]) {
			return a.runs[i]
		}
	}
	return nil
}

func (a *agentRunner) hasOpenRunForSessionLocked(exclude *AgentRun, machineID, sessionID string) bool {
	if sessionID == "" {
		return false
	}
	for _, r := range a.runs {
		if r == nil || r == exclude {
			continue
		}
		if r.isOpen() && r.MachineID == machineID && r.SessionID == sessionID {
			return true
		}
	}
	return false
}

func (a *agentRunner) soleRunInSession(run *AgentRun) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	count := 0
	for _, r := range a.runs {
		if r != nil && r.MachineID == run.MachineID && r.SessionID == run.SessionID {
			count++
		}
	}
	return count <= 1
}

func (a *agentRunner) newMessageID() string {
	if a != nil && a.conn != nil && a.conn.backend != nil {
		if id := strings.TrimSpace(a.conn.backend.GenerateMessageID()); id != "" {
			return id
		}
	}
	var b [9]byte
	_, _ = rand.Read(b[:])
	return "3EB0" + strings.ToUpper(hex.EncodeToString(b[:]))
}

// agentCandidateText returns the user-authored trigger text for m: media captions without the
// display-only "[图片] " / "[视频] " / "[文件] ...：" prefix, or m.Text for ordinary text messages.
func agentCandidateText(m Message) string {
	if c := strings.TrimSpace(m.Caption); c != "" {
		return c
	}
	switch m.Type {
	case "IMAGE":
		if strings.HasPrefix(m.Text, "[图片] ") {
			return strings.TrimSpace(strings.TrimPrefix(m.Text, "[图片] "))
		}
	case "VIDEO":
		if strings.HasPrefix(m.Text, "[视频] ") {
			return strings.TrimSpace(strings.TrimPrefix(m.Text, "[视频] "))
		}
	}
	return m.Text
}

func stripLeadingMentions(s string) string {
	return strings.TrimSpace(leadingMentionsRe.ReplaceAllString(strings.TrimSpace(s), ""))
}

// stripStructuredSelfMentions removes the exact @<user> mention tokens recorded from WhatsApp's
// structured ContextInfo.MentionedJID when self was mentioned.
func stripStructuredSelfMentions(text string, tokens []string) string {
	out := text
	for _, tok := range tokens {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		out = removeMentionToken(out, tok)
	}
	return strings.TrimSpace(out)
}

func removeMentionToken(text, tok string) string {
	lowerText := strings.ToLower(text)
	lowerTok := strings.ToLower(tok)
	var b strings.Builder
	i := 0
	for i < len(text) {
		idx := strings.Index(lowerText[i:], lowerTok)
		if idx < 0 {
			b.WriteString(text[i:])
			break
		}
		start := i + idx
		end := start + len(tok)
		// Require token boundary after @<digits> so @123 doesn't partially strip @12345.
		validEnd := end >= len(text)
		if !validEnd {
			r, _ := utf8.DecodeRuneInString(text[end:])
			validEnd = unicode.IsSpace(r) || r == ',' || r == '，' || r == ':' || r == '：' || r == '.' || r == '。' || r == '!' || r == '！' || r == '?' || r == '？'
		}
		if !validEnd {
			b.WriteString(text[i:end])
			i = end
			continue
		}
		b.WriteString(text[i:start])
		// Collapse one trailing space after stripped token.
		if end < len(text) && (text[end] == ' ' || text[end] == '\t') {
			end++
		}
		i = end
	}
	return strings.TrimSpace(b.String())
}

// matchAgentMessage checks whether m should trigger /agent under cfg.
func (a *agentRunner) matchAgentMessage(m Message, chatKind string) (task, matchedPrefix string, route *agentPrefixRoute, ok bool) {
	cfg := a.cfg()
	if !cfg.Agent {
		return "", "", nil, false
	}
	if m.Edited || m.ViewOnce || m.Type == "SYSTEM" {
		return "", "", nil, false
	}
	if a.isSentID(m.ChatJID, m.ID) {
		return "", "", nil, false
	}
	if !m.Mine {
		chatJID := m.ChatJID
		if a.conn != nil && a.conn.store != nil {
			chatJID = CanonicalizeChatJID(chatJID, a.conn.store)
		}
		return a.matchTrustedAgent(m, cfg, chatJID, chatKind)
	}
	suffix := cfg.agentReplySuffix()
	rawText := agentCandidateText(m)
	if agentReplyText(m.Text, suffix) || agentReplyText(rawText, suffix) {
		return "", "", nil, false
	}
	text := rawText
	if m.MentionsSelf {
		text = stripStructuredSelfMentions(text, m.SelfMentionTokens)
	}
	if agentReplyText(text, suffix) {
		return "", "", nil, false
	}
	if cfg.agentPrefixOn() {
		// Strip any leading @mention tokens before matching trigger prefixes.
		candidate := stripLeadingMentions(text)
		if t, p, rt, matched := matchAgentPrefixDetail(candidate, cfg, true); matched {
			return t, p, rt, true
		}
	}
	if m.MentionsSelf && cfg.agentSelfMentionOn() {
		return strings.TrimSpace(text), "", nil, true
	}
	return "", "", nil, false
}

// prepareIncoming is the single source of truth for both /agent dispatch and inbox filtering.
// Only assistant replies (by recorded sent ID, or owner-sent messages carrying the reply suffix)
// and requests/commands actually accepted for /agent execution return skipInbox=true.
// Caller persists the message with UpsertMessageWithOptions(..., skipInbox) and then invokes launch.
func (a *agentRunner) prepareIncoming(m Message, chatHint Chat, isLive bool) (skipInbox bool, launch func()) {
	if a == nil || !a.cfg().Agent {
		return false, nil
	}
	chatJID := m.ChatJID
	if a.conn != nil && a.conn.store != nil {
		if canon := CanonicalizeChatJID(chatJID, a.conn.store); canon != "" {
			chatJID = canon
		}
	}
	m.ChatJID = chatJID

	if a.isSentID(chatJID, m.ID) {
		return true, nil
	}
	suffix := a.cfg().agentReplySuffix()
	if m.Mine && agentReplyText(m.Text, suffix) {
		return true, nil
	}
	if !isLive || m.Edited || m.ViewOnce || m.Type == "SYSTEM" {
		return false, nil
	}
	if strings.TrimSpace(m.ID) == "" || !IsSupportedChatJID(chatJID) {
		return false, nil
	}
	chatKind := chatHint.Kind
	if chatKind == "" {
		chatKind = ChatKind(chatJID)
	}
	if accepted, stopLaunch := a.prepareStopEvent(chatJID, m); accepted {
		return true, stopLaunch
	}
	if accepted, listLaunch := a.prepareRoutesListEvent(chatJID, m); accepted {
		return true, listLaunch
	}
	task, matchedPrefix, route, ok := a.matchAgentMessage(m, chatKind)
	if !ok {
		return false, nil
	}
	now := a.now()
	if m.At.Before(a.since) || now.Sub(m.At) > agentMaxMessageAge {
		return false, nil
	}
	if !a.claim(chatJID, m, chatKind, now) {
		// Already accepted earlier (e.g., duplicate delivery of the same message ID): keep out of inbox.
		a.mu.Lock()
		already := a.isHandledLocked(chatJID, m.ID)
		a.mu.Unlock()
		return already, nil
	}
	return true, func() {
		a.wg.Add(1)
		go func() {
			defer a.wg.Done()
			a.runChat(a.bgCtx(), chatJID, chatKind, m, task, matchedPrefix, route)
		}()
	}
}

func (a *agentRunner) claim(chatJID string, m Message, chatKind string, now time.Time) bool {
	curAcc := a.currentAccountJID()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.accountJID == "" && curAcc != "" {
		a.accountJID = curAcc
	}
	if a.isHandledLocked(chatJID, m.ID) {
		return false
	}
	for _, r := range a.runs {
		if r != nil && a.sameChatID(r.ChatJID, chatJID) && r.MessageID == m.ID {
			return false
		}
	}
	a.markHandledLocked(chatJID, m.ID, now)
	a.runs = append(a.runs, &AgentRun{
		MessageID:           m.ID,
		ChatJID:             chatJID,
		ChatKind:            chatKind,
		SenderJID:           m.SenderJID,
		SenderName:          m.SenderName,
		RequestMine:         m.Mine,
		RequestText:         clipRunes(oneLine(m.Text), 200),
		EphemeralExpiration: m.EphemeralExpiration,
		State:               "running",
		StartedAt:           now.UTC(),
		accountGen:          a.accountGen,
		accountJID:          a.accountJID,
	})
	return true
}

func (a *agentRunner) runChat(ctx context.Context, chatJID, chatKind string, m Message, task, matchedPrefix string, route *agentPrefixRoute) {
	cfg := a.cfg()
	a.mu.Lock()
	run := a.findLocked(func(r *AgentRun) bool {
		return a.sameChatID(r.ChatJID, chatJID) && r.MessageID == m.ID
	})
	if run == nil {
		a.mu.Unlock()
		return
	}
	var pick agentPick
	if m.Mine && route == nil {
		pick, task = cfg.agentPick(task)
	}
	run.MatchedPrefix = matchedPrefix
	if route != nil {
		run.RoutePrefix, run.RouteTarget, run.RouteSource, run.RouteKey = route.Prefix, route.Target, route.Source, route.key()
		run.RouteLauncher, run.RouteModel, run.RouteEffort = route.Launcher, route.Model, route.Effort
	}
	run.Task = clipRunes(task, 500)
	run.NamedLauncher, run.NamedMachine = pick.Launcher, pick.Machine

	var resume, resumeMachine, resumedRouteTarget, resumedCandidateKey string
	var prevSettledFollowUp bool
	var restarted string
	gateContext := false
	now := a.now()
	if prev, explicitFollowUp := a.resumeFromDetailLocked(run, m, cfg.agentContinue(), cfg.agentContinueWindow(), now); prev != nil {
		gated := cfg.AgentContinueGate && resumeGated(prev)
		verdict, idleFor := resumeKeep, time.Duration(0)
		if gated {
			verdict, idleFor = a.resumeIdleVerdictLocked(run, prev, cfg.agentContinueIdle(), now)
		}
		if verdict != resumeKeep {
			run.Replaces = prev.SessionID
			restarted = resumeRestartNote(verdict, idleFor, 0)
			a.logf("whatsapp agent: %s opens a new conversation instead of %s, idle %s", run.MessageID, prev.SessionID, idleFor.Round(time.Minute))
		} else {
			resume, resumeMachine, resumedRouteTarget, resumedCandidateKey = prev.SessionID, prev.MachineID, prev.RouteTarget, prev.RouteCandidateKey
			prevSettledFollowUp = explicitFollowUp &&
				!prev.MainSession && prev.RouteTarget != agentRouteTargetMain &&
				prev.isSettledForFollowUp() &&
				!a.hasOpenRunForSessionLocked(run, prev.MachineID, prev.SessionID)
			gateContext = gated && !a.hasOpenRunForSessionLocked(run, prev.MachineID, prev.SessionID)
		}
	}
	routePromote := route != nil && route.Promote
	autoFollowUpPromote := m.Mine && prevSettledFollowUp
	a.mu.Unlock()
	a.save()

	if gateContext {
		if sess, ok := a.fetchSession(ctx, &AgentRun{MachineID: resumeMachine, SessionID: resume}); ok {
			if verdict := resumeContextVerdict(sess, cfg.agentContinueMaxTokens()); verdict != resumeKeep {
				a.mu.Lock()
				run.Replaces = resume
				a.mu.Unlock()
				restarted = resumeRestartNote(verdict, 0, sess.ContextTokens)
				a.logf("whatsapp agent: %s opens a new conversation instead of %s, context %d of %d", run.MessageID, resume, sess.ContextTokens, sess.ContextWindow)
				resume, resumeMachine, resumedRouteTarget, resumedCandidateKey = "", "", "", ""
				autoFollowUpPromote = false
			}
		}
	}

	cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	chatTitle, contextText := a.chatContext(cctx, chatJID, m)

	a.mu.Lock()
	if !a.runActiveLocked(run) {
		a.mu.Unlock()
		return
	}
	stopped := run.State == "stopped"
	if stopped {
		run.StopPending = false
	}
	if chatTitle != "" {
		run.Chat = chatTitle
	}
	a.mu.Unlock()
	if stopped {
		a.save()
		return
	}

	prefix := cfg.agentPrimaryPrefix()
	if matchedPrefix != "" {
		prefix = matchedPrefix
	}
	if route != nil {
		prefix = route.Prefix
	}
	in := prompts.AgentChatInput{
		Title:     chatTitle,
		Prefix:    prefix,
		Suffix:    cfg.agentReplySuffix(),
		Task:      task,
		Context:   contextText,
		RequestID: m.ID,
		Launcher:  pick.Launcher,
		Machine:   pick.Machine,
		Restarted: restarted,
	}
	if !m.Mine {
		in.Sender = strings.TrimSpace(m.SenderName)
		if in.Sender == "" {
			in.Sender = m.SenderJID
		}
	}
	promptWithMode := func(resumed, direct bool) string {
		in.Resumed = resumed
		in.DirectSession = direct
		return prompts.RenderAgentChat(in)
	}

	var s agentStarted
	var err error
	if route != nil {
		s, err = a.startRouteWithResilience(cctx, resumeMachine, resume, resumedRouteTarget, resumedCandidateKey, promptWithMode, cfg.AgentLauncher, route)
	} else {
		direct := m.Mine && resumedRouteTarget == agentRouteTargetSession
		s, err = a.startDefault(cctx, resumeMachine, resume, func(resumed bool) string { return promptWithMode(resumed, direct) }, cfg.AgentLauncher, pick, resumedRouteTarget, m.Mine)
	}
	if (s.replaced && resume != "") || (err == nil && (s.actualTarget != "" || s.actualCandidateKey != "")) {
		a.mu.Lock()
		if s.replaced && resume != "" {
			run.Replaces = resume
		}
		if err == nil {
			if s.actualTarget != "" {
				run.RouteTarget = s.actualTarget
			}
			if s.actualCandidateKey != "" {
				run.RouteCandidateKey = s.actualCandidateKey
			}
			if s.fallbackFrom != "" {
				if s.launcher != "" {
					run.RouteLauncher = s.launcher
				}
				if s.model != "" {
					run.RouteModel = s.model
				}
				if s.effort != "" {
					run.RouteEffort = s.effort
				}
			}
		}
		a.mu.Unlock()
	}

	namedLauncher := pick.Launcher
	if route != nil && route.Launcher != "" {
		namedLauncher = route.Launcher
	}
	shouldPromote := err == nil && !s.keepTitle && (routePromote || autoFollowUpPromote)
	a.finishStart(ctx, run, chatTitle, s, err, func() {
		if s.fallbackFrom != "" {
			a.tellRouteFallback(ctx, run, s.fallbackFrom, s.fallbackTo)
		} else {
			a.tellLauncher(ctx, run, namedLauncher, s.launcher)
		}
		if shouldPromote {
			a.promoteSessionUnread(ctx, s.machineID, s.sessionID)
		}
	})
}

// isDirectSessionLocked reports whether r is a direct session (target=session) or shares
// (MachineID, SessionID) with an earlier direct-session run (including stored records loaded
// from disk after restart). Caller must hold a.mu.
func (a *agentRunner) isDirectSessionLocked(r *AgentRun) bool {
	if r == nil {
		return false
	}
	if r.RouteTarget == agentRouteTargetSession {
		return true
	}
	if r.SessionID == "" {
		return false
	}
	for _, other := range a.runs {
		if other != nil && other.RouteTarget == agentRouteTargetSession &&
			other.MachineID == r.MachineID && other.SessionID == r.SessionID {
			return true
		}
	}
	return false
}

// isBlockedDirectSessionForNonOwnerLocked reports whether run (not sent by the owner) must not
// continue in prev because prev belongs to a direct session opened by the owner or another sender.
// Caller must hold a.mu.
func (a *agentRunner) isBlockedDirectSessionForNonOwnerLocked(run, prev *AgentRun) bool {
	if run == nil || prev == nil || run.RequestMine {
		return false
	}
	if !a.isDirectSessionLocked(prev) {
		return false
	}
	if run.RouteTarget != agentRouteTargetSession {
		return true
	}
	if prev.RequestMine || prev.SenderJID == "" || run.SenderJID == "" || !a.sameChatID(prev.SenderJID, run.SenderJID) {
		return true
	}
	for _, other := range a.runs {
		if other != nil && other.SessionID != "" && other.MachineID == prev.MachineID && other.SessionID == prev.SessionID {
			if other.RequestMine || other.SenderJID == "" || !a.sameChatID(other.SenderJID, run.SenderJID) {
				return true
			}
		}
	}
	return false
}

func (a *agentRunner) resumeFromDetailLocked(run *AgentRun, m Message, how string, window time.Duration, now time.Time) (*AgentRun, bool) {
	if how == agentContinueNever {
		return nil, false
	}
	ok := func(r *AgentRun) bool {
		return r != nil && r != run && r.SessionID != "" &&
			a.sameChatID(r.ChatJID, run.ChatJID) &&
			(run.NamedMachine == "" || r.MachineID == run.NamedMachine) &&
			!a.isBlockedDirectSessionForNonOwnerLocked(run, r)
	}
	okQuote := func(r *AgentRun) bool {
		if !ok(r) {
			return false
		}
		if run.RouteKey != "" {
			return r.RouteKey == run.RouteKey
		}
		return !r.MainSession && r.RouteTarget != "main"
	}
	okChat := func(r *AgentRun) bool {
		if !ok(r) {
			return false
		}
		return r.RouteKey == run.RouteKey
	}
	if m.ReplyToID != "" {
		q := m.ReplyToID
		if quoted := a.findLocked(func(r *AgentRun) bool {
			return r != nil && r != run && r.SessionID != "" &&
				a.sameChatID(r.ChatJID, run.ChatJID) &&
				(r.MessageID == q ||
					(r.ReplyID != "" && r.ReplyID == q) ||
					(r.LiveMessageID != "" && r.LiveMessageID == q) ||
					slices.Contains(r.ReplyIDs, q))
		}); quoted != nil {
			if a.isBlockedDirectSessionForNonOwnerLocked(run, quoted) {
				return nil, false
			}
			if okQuote(quoted) {
				return a.replacementLocked(quoted, okQuote), true
			}
		}
	}
	if how == agentContinueChat && run.ChatJID != "" {
		if prev := a.findLocked(func(r *AgentRun) bool {
			return okChat(r) && now.Sub(r.StartedAt) <= window
		}); prev != nil {
			return a.replacementLocked(prev, okChat), false
		}
	}
	return nil, false
}

func (a *agentRunner) replacementLocked(prev *AgentRun, ok func(*AgentRun) bool) *AgentRun {
	for range len(a.runs) {
		next := a.findLocked(func(r *AgentRun) bool { return ok(r) && r.Replaces == prev.SessionID })
		if next == nil {
			break
		}
		prev = next
	}
	return prev
}

func (a *agentRunner) finishStart(ctx context.Context, run *AgentRun, chat string, s agentStarted, err error, beforeRename func()) {
	a.mu.Lock()
	if !a.runActiveLocked(run) {
		a.mu.Unlock()
		return
	}
	if chat != "" {
		run.Chat = chat
	}
	retryNotice := false
	stopped := run.State == "stopped"
	if err != nil {
		if !stopped {
			run.State = "failed"
		} else {
			run.StopPending = false
		}
		run.Error = safeHubMessage(err)
		if !stopped && run.ChatJID != "" && run.SessionID == "" && run.Replies == 0 {
			run.State = "running"
			run.PendingFallbackBody = waStartErrorForRun(run, err)
			run.PendingFallbackError = run.Error
			retryNotice = true
		}
	} else {
		joined := a.now().UTC()
		run.MachineID, run.SessionID, run.JoinedAt = s.machineID, s.sessionID, &joined
		run.MainSession = s.keepTitle
		run.ClientMsgID = s.clientMsgID
		run.DeliveryPending = s.deliveryPending
		run.AnchorSeen = false
		run.EmptySince = nil
		run.BackgroundWaitSince = nil
		run.PendingFallbackBody = ""
		run.PendingFallbackError = ""
		if stopped {
			run.StopPending = true
		}
	}
	var others []*AgentRun
	if stopped && err == nil {
		cut := a.now().UTC()
		if run.EndedAt != nil {
			cut = *run.EndedAt
		}
		others = a.stopOthersLocked(run, cut)
	}
	a.mu.Unlock()
	a.save()

	if stopped {
		if err == nil {
			if _, serr := a.stopAtHub(ctx, s.machineID, s.sessionID); serr != nil {
				a.logf("whatsapp agent: stop %s once started: %s", run.MessageID, safeHubMessage(serr))
				// Keep the run stopped (never revert back to running) with StopPending=true
				// so no answer is ever posted and the owner can send /stop again.
				if _, nerr := a.replyInChat(ctx, run, waStopErrorText(serr), a.cfg().agentReplySuffix()); nerr != nil && !errors.Is(nerr, errRunInvalidated) {
					a.logf("whatsapp agent: notify late stop failure for %s: %v", run.MessageID, nerr)
				}
			} else {
				a.mu.Lock()
				if a.runActiveLocked(run) {
					run.StopPending = false
					a.clearStopPendingSameSessionLocked(run.MachineID, run.SessionID)
				}
				a.mu.Unlock()
				a.save()
			}
		}
		a.retireLiveProgress(ctx, run)
		for _, r := range others {
			a.retireLiveProgress(ctx, r)
		}
		return
	}
	if err != nil {
		a.logf("whatsapp agent: start for %s: %s", run.MessageID, safeHubMessage(err))
		if retryNotice {
			a.postPendingFallback(ctx, run, a.now())
		} else {
			_ = a.postReplyOpts(ctx, run, waStartErrorForRun(run, err), true, false, "failed", run.Error, nil)
		}
		return
	}
	if beforeRename != nil {
		beforeRename()
	}
	if s.keepTitle || a.hub == nil {
		return
	}
	titlePrefix := a.cfg().agentPrimaryPrefix()
	if run.MatchedPrefix != "" {
		titlePrefix = run.MatchedPrefix
	} else if run.RoutePrefix != "" {
		titlePrefix = run.RoutePrefix
	}
	title := titlePrefix + " · " + run.Chat
	if run.Task != "" {
		title += " · " + run.Task
	}
	rctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	path := "/api/v1/sessions/" + url.PathEscape(s.machineID) + "/" + url.PathEscape(s.sessionID) + "/rename"
	if err := a.hub.call(rctx, http.MethodPost, path, map[string]any{"title": clipRunes(oneLine(title), 80)}, nil); err != nil {
		a.logf("whatsapp agent: rename conversation: %v", err)
	}
}

func (a *agentRunner) chatContext(ctx context.Context, chatJID string, m Message) (string, string) {
	chatTitle := chatJID
	var chat Chat
	hasChat := false
	if a.conn != nil && a.conn.store != nil {
		if ch, ok, err := a.conn.store.GetChat(chatJID); err == nil && ok {
			chat, hasChat = ch, true
			if strings.TrimSpace(ch.Name) != "" {
				chatTitle = ch.Name
			}
		}
	}
	if a.conn != nil && a.conn.isSelfChat(chatJID) && (chatTitle == chatJID || strings.HasPrefix(chatTitle, "+")) {
		chatTitle = "我自己（Message yourself）"
	}

	var b strings.Builder
	// Optional KB context for this chat (best effort).
	if kbText := a.fetchKBChatContext(ctx, chatJID); kbText != "" {
		fmt.Fprintf(&b, "<persona-context kind=\"kb\" title=\"聊天知识库背景\">\n%s\n</persona-context>\n", prompts.ContextBody(kbText))
	}

	if m.ReplyToID != "" {
		quotedText := m.ReplyToText
		quotedFrom := m.ReplyToSender
		if a.conn != nil && a.conn.store != nil {
			if qm, ok, err := a.conn.store.GetMessage(chatJID, m.ReplyToID); err == nil && ok {
				if qm.Text != "" {
					quotedText = qm.Text
				}
				if qm.Mine {
					quotedFrom = "我"
				} else if qm.SenderName != "" {
					quotedFrom = qm.SenderName
				}
			}
		}
		if quotedText != "" {
			if quotedFrom == "" {
				quotedFrom = "对方"
			}
			quoteBody := prompts.ContextBody(fmt.Sprintf("%s：%s", prompts.ContextBody(quotedFrom), prompts.ContextBody(clipRunes(quotedText, 1200))))
			fmt.Fprintf(&b, "<persona-context kind=\"quote\" title=\"引用的消息\">\n%s\n</persona-context>\n", quoteBody)
		}
	}

	if a.conn != nil && a.conn.store != nil {
		msgs, err := a.conn.store.RecentMessagesForContext(chatJID, agentContextMsgs)
		if err == nil && len(msgs) > 0 {
			kindLabel := "WhatsApp 私聊"
			if hasChat && chat.Kind == "group" || IsGroupJID(chatJID) {
				kindLabel = "WhatsApp 群聊"
			}
			var lines strings.Builder
			fmt.Fprintf(&lines, "%s（%s，chat_id: %s）\n", prompts.ContextBody(chatTitle), kindLabel, prompts.ContextBody(chatJID))
			for _, msg := range msgs {
				if msg.ID == m.ID {
					continue
				}
				from := msg.SenderName
				if msg.Mine {
					from = "我"
				}
				if from == "" {
					from = msg.SenderJID
				}
				fmt.Fprintf(&lines, "%s %s：%s\n", a.conn.when(msg.At), prompts.ContextBody(from), prompts.ContextBody(clipRunes(oneLine(formatMessageText(msg)), lineCap)))
			}
			if lines.Len() > 0 {
				fmt.Fprintf(&b, "<persona-context kind=\"chat\" title=\"最近的 WhatsApp 聊天记录\">\n%s</persona-context>\n", prompts.ContextBody(strings.TrimSpace(lines.String())))
			}
		}
	}
	return chatTitle, b.String()
}

func (a *agentRunner) fetchKBChatContext(ctx context.Context, chatJID string) string {
	if a.hub == nil || chatJID == "" {
		return ""
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var res struct {
		Summary string `json:"summary"`
	}
	path := "/api/v1/kb/chats/whatsapp-" + url.PathEscape(chatJID) + "/context"
	if err := a.hub.call(cctx, http.MethodGet, path, nil, &res); err != nil {
		return ""
	}
	return strings.TrimSpace(res.Summary)
}

// toolAgentReply executes the whatsapp_agent_reply MCP tool called by the model.
func (a *agentRunner) toolAgentReply(ctx context.Context, args json.RawMessage) (string, error) {
	if a == nil || !a.cfg().Agent {
		return "", errors.New("/agent is off")
	}
	trimmed := bytes.TrimSpace(args)
	if err := checkStrictJSONObject(trimmed, maxToolArgBytes, true, nil); err != nil {
		return "", fmt.Errorf("arguments: %w", err)
	}
	var in struct {
		Text    string `json:"text"`
		Request string `json:"request"`
		Final   *bool  `json:"final"`
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return "", fmt.Errorf("arguments: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return "", errors.New("arguments: trailing data")
	}
	if strings.TrimSpace(in.Text) == "" {
		return "", errors.New("text is required")
	}
	reqID := strings.TrimSpace(in.Request)
	if reqID == "" {
		return "", errors.New("request is required")
	}
	now := a.now()
	a.mu.Lock()
	run := a.findLocked(func(r *AgentRun) bool {
		return r.MessageID == reqID && r.takesReplies() && now.Sub(r.StartedAt) <= agentKeep
	})
	a.mu.Unlock()
	if run == nil {
		return "", errors.New("no /agent request with that id takes replies (not found, stopped with /stop, or older than three days)")
	}
	final := in.Final == nil || *in.Final
	if err := a.postReplyOpts(ctx, run, strings.TrimSpace(in.Text), final, true, "replied", "", nil); err != nil {
		a.logf("whatsapp agent: reply to %s: %v", run.MessageID, err)
		return "", err
	}
	if !final {
		a.captureWaitBaseline(ctx, run)
		return "Posted quoted reply in WhatsApp. Kept the request open while work continues; call whatsapp_agent_reply again with final=true when the final result is ready.", nil
	}
	return "Posted quoted reply in WhatsApp. Call it again only with a meaningful update or final result, not for every step.", nil
}

func (a *agentRunner) readsAsRequest(body string) bool {
	cfg := a.cfg()
	if !cfg.Agent {
		return false
	}
	suffix := cfg.agentReplySuffix()
	if agentReplyText(body, suffix) {
		return false
	}
	req := false
	if cfg.agentPrefixOn() {
		_, _, _, req = matchAgentPrefixDetail(stripLeadingMentions(body), cfg, true)
	}
	m := Message{Mine: true, Type: "TEXT", Text: body}
	return req || whatsappAgentStop(m, suffix) || whatsappAgentRoutesList(m, cfg)
}

type sweepReplySnapshot struct {
	state   string
	replies int
}

func (a *agentRunner) recordSentIDLocked(chatJID, msgID string, now time.Time) {
	msgID = strings.TrimSpace(msgID)
	if msgID == "" {
		return
	}
	ts := now.UTC()
	a.sentIDs[a.msgKey(chatJID, msgID)] = ts
	a.sentIDs[msgID] = ts
}

func chunksDigest(chunks []string) string {
	sum := sha256.Sum256([]byte(strings.Join(chunks, "\x00")))
	return hex.EncodeToString(sum[:])
}

func (a *agentRunner) postReplyOpts(ctx context.Context, run *AgentRun, text string, final, byModel bool, finalState, finalErr string, observed *sweepReplySnapshot) error {
	a.sendMu.Lock()
	defer a.sendMu.Unlock()

	a.mu.Lock()
	if !a.runActiveLocked(run) {
		a.mu.Unlock()
		return errRunInvalidated
	}
	if observed != nil && (!run.isOpen() || run.State != observed.state || run.Replies != observed.replies) {
		a.mu.Unlock()
		return nil
	}
	liveID := run.LiveMessageID
	canEditLive := a.canEditLiveMessage(run, a.now())
	chatJID := run.ChatJID
	accountJID := run.accountJID
	a.mu.Unlock()
	sendCtx := withExpectedAccount(ctx, accountJID)

	suffix := a.cfg().agentReplySuffix()
	chunks := splitWhatsAppReply(text, suffix, whatsappAgentChunkRunes)
	if len(chunks) == 0 {
		return nil
	}
	for _, chunk := range chunks {
		if a.readsAsRequest(chunk) {
			a.logf("whatsapp agent: reply for %s refused: reads as a request", run.MessageID)
			return errReadsAsRequest
		}
	}

	bodyDigest := chunksDigest(chunks)
	var sentIDs []string
	reusedLive := false
	if len(chunks) == 1 && liveID != "" && canEditLive && a.conn != nil && a.conn.backend != nil && a.conn.backend.IsConnected() {
		storeGen := a.conn.currentReplyGen()
		editCtx, cancel := context.WithTimeout(sendCtx, 20*time.Second)
		editErr := a.conn.backend.EditText(editCtx, chatJID, liveID, chunks[0])
		cancel()
		if editErr == nil {
			reusedLive = true
			sentIDs = []string{liveID}
			if a.conn.store != nil {
				a.mu.Lock()
				stillActive := a.runActiveLocked(run)
				a.mu.Unlock()
				if stillActive {
					a.conn.withStoreForGen(storeGen, func() {
						_ = a.conn.store.ApplyEdit(chatJID, liveID, chunks[0])
					})
				}
			}
		} else if errors.Is(editErr, errRunInvalidated) || !liveEditCanFallback(editErr) {
			return editErr
		} else {
			a.logf("whatsapp agent: live edit fallback for %s (%v); sending quoted reply instead", run.MessageID, editErr)
		}
	}
	if !reusedLive {
		now := a.now()
		a.mu.Lock()
		if !a.runActiveLocked(run) {
			a.mu.Unlock()
			return errRunInvalidated
		}
		// An automatic failure notice cannot replace an answer that may already have been accepted.
		if observed != nil && finalState == "failed" && len(run.PendingChunkIDs) > 0 && run.PendingBodyDigest != bodyDigest {
			a.mu.Unlock()
			return errors.New("a different reply is still unconfirmed")
		}
		prevDigest := run.PendingBodyDigest
		prevChunkIDs := append([]string(nil), run.PendingChunkIDs...)
		prevSentChunks := run.PendingSentChunks
		createdPlan := false
		var addedSentKeys []string
		if run.PendingBodyDigest != bodyDigest || len(run.PendingChunkIDs) != len(chunks) {
			ids := make([]string, len(chunks))
			for i := range chunks {
				ids[i] = a.newMessageID()
				k1 := a.msgKey(chatJID, ids[i])
				if _, ok := a.sentIDs[k1]; !ok {
					addedSentKeys = append(addedSentKeys, k1)
				}
				if _, ok := a.sentIDs[ids[i]]; !ok {
					addedSentKeys = append(addedSentKeys, ids[i])
				}
				a.recordSentIDLocked(chatJID, ids[i], now)
			}
			run.PendingBodyDigest = bodyDigest
			run.PendingChunkIDs = ids
			run.PendingSentChunks = 0
			createdPlan = true
		}
		startIdx := run.PendingSentChunks
		if startIdx < 0 || startIdx > len(chunks) {
			startIdx = 0
		}
		chunkIDs := append([]string(nil), run.PendingChunkIDs...)
		quote := run.quoteMessage()
		a.mu.Unlock()

		if a.conn != nil && a.conn.store != nil {
			if m, ok, err := a.conn.store.GetMessage(chatJID, run.MessageID); err == nil && ok {
				if m.EphemeralExpiration == 0 {
					m.EphemeralExpiration = run.EphemeralExpiration
				}
				quote = m
			}
		}

		for i := startIdx; i < len(chunks); i++ {
			if a.conn == nil || a.conn.backend == nil || !a.conn.backend.IsConnected() {
				if createdPlan && i == startIdx {
					a.mu.Lock()
					if a.runActiveLocked(run) && run.PendingBodyDigest == bodyDigest && run.PendingSentChunks == 0 {
						run.PendingBodyDigest = prevDigest
						run.PendingChunkIDs = prevChunkIDs
						run.PendingSentChunks = prevSentChunks
						for _, k := range addedSentKeys {
							delete(a.sentIDs, k)
						}
					}
					a.mu.Unlock()
				}
				return errNotConnected
			}
			msgID := chunkIDs[i]
			a.mu.Lock()
			if !a.runActiveLocked(run) {
				a.mu.Unlock()
				return errRunInvalidated
			}
			a.recordSentIDLocked(chatJID, msgID, a.now())
			a.mu.Unlock()
			// Persist the stable stanza ID before WhatsApp can accept the message, so any retry
			// after a timeout, disconnect, or process restart reuses the exact same ID.
			if err := a.saveChecked(); err != nil {
				if createdPlan && i == startIdx {
					a.mu.Lock()
					if a.runActiveLocked(run) && run.PendingBodyDigest == bodyDigest && run.PendingSentChunks == 0 {
						run.PendingBodyDigest = prevDigest
						run.PendingChunkIDs = prevChunkIDs
						run.PendingSentChunks = prevSentChunks
						for _, k := range addedSentKeys {
							delete(a.sentIDs, k)
						}
					}
					a.mu.Unlock()
				}
				return fmt.Errorf("persisting the reply identity before sending: %w", err)
			}

			storeGen := a.conn.currentReplyGen()
			rec, err := a.conn.backend.SendTextWithID(sendCtx, chatJID, msgID, chunks[i], &quote)
			if err != nil {
				return err
			}
			if rec.ID == "" {
				rec.ID = msgID
			}
			a.mu.Lock()
			if !a.runActiveLocked(run) {
				a.mu.Unlock()
				return errRunInvalidated
			}
			a.recordSentIDLocked(chatJID, rec.ID, a.now())
			run.PendingSentChunks = i + 1
			if run.ReplyID == "" {
				run.ReplyID = rec.ID
			}
			if !slices.Contains(run.ReplyIDs, rec.ID) {
				run.ReplyIDs = append(run.ReplyIDs, rec.ID)
			}
			a.mu.Unlock()
			a.recordLocalSent(storeGen, chatJID, rec, chunks[i], &quote)
			if err := a.saveChecked(); err != nil {
				a.logf("whatsapp agent: persist chunk progress for %s: %v", run.MessageID, err)
			}
			sentIDs = append(sentIDs, rec.ID)
		}
	}

	nowUTC := a.now().UTC()
	a.mu.Lock()
	if !a.runActiveLocked(run) {
		a.mu.Unlock()
		return errRunInvalidated
	}
	if reusedLive {
		run.LiveMessageID, run.LiveCreatedAt, run.LiveDigest, run.LiveUpdatedAt, run.LiveEdits = "", nil, "", nil, 0
	}
	run.PendingBodyDigest = ""
	run.PendingChunkIDs = nil
	run.PendingSentChunks = 0
	run.FullRead = nil
	run.AnchorSeen = true
	wasOpen := run.isOpen()
	run.Replies++
	for _, id := range sentIDs {
		if id == "" {
			continue
		}
		if run.ReplyID == "" {
			run.ReplyID = id
		}
		if !slices.Contains(run.ReplyIDs, id) {
			run.ReplyIDs = append(run.ReplyIDs, id)
		}
	}
	run.PostTries = 0
	run.PostRetryAt = nil
	run.PendingFallbackBody = ""
	run.PendingFallbackError = ""
	if final {
		if finalState == "" {
			finalState = "replied"
		}
		if wasOpen {
			run.State = finalState
			if finalState == "failed" {
				if finalErr != "" {
					run.Error = finalErr
				}
				run.DeliveryPending = false
				run.EmptySince = nil
				run.BackgroundWaitSince = nil
			} else {
				run.Error = ""
			}
		}
		run.WaitBaselinePending = false
		run.WaitRev = 0
		run.WaitUpdatedAt = nil
		run.WaitObservedBusy = false
		run.WaitOpenTodos = false
		run.EndedAt = &nowUTC
	} else if wasOpen {
		run.State = "waiting"
		run.WaitBaselinePending = true
		run.WaitObservedBusy = false
	}
	hadLiveLeft := run.LiveMessageID != ""
	a.mu.Unlock()
	a.save()

	if hadLiveLeft && final {
		a.retireLiveProgressSendLocked(ctx, run)
	}
	if byModel {
		firstID := ""
		if len(sentIDs) > 0 {
			firstID = sentIDs[0]
		}
		a.recordSent(ctx, run, text, firstID)
	}
	return nil
}

func (a *agentRunner) replyInChat(ctx context.Context, run *AgentRun, text, suffix string) ([]string, error) {
	chunks := splitWhatsAppReply(text, suffix, whatsappAgentChunkRunes)
	if len(chunks) == 0 {
		return nil, nil
	}
	return a.sendRawQuotedChunks(ctx, run, chunks)
}

func (a *agentRunner) sendRawQuotedChunks(ctx context.Context, run *AgentRun, chunks []string) ([]string, error) {
	return a.sendRawQuotedChunksWithIDs(ctx, run, chunks, nil)
}

func (a *agentRunner) sendRawQuotedChunksWithIDs(ctx context.Context, run *AgentRun, chunks, ids []string) ([]string, error) {
	if a.conn == nil || a.conn.backend == nil || !a.conn.backend.IsConnected() {
		return nil, errNotConnected
	}
	a.mu.Lock()
	if !a.runActiveLocked(run) {
		a.mu.Unlock()
		return nil, errRunInvalidated
	}
	quote := run.quoteMessage()
	chatJID := run.ChatJID
	msgIDRef := run.MessageID
	ephemeral := run.EphemeralExpiration
	accountJID := run.accountJID
	a.mu.Unlock()
	sendCtx := withExpectedAccount(ctx, accountJID)

	if a.conn.store != nil {
		if m, ok, err := a.conn.store.GetMessage(chatJID, msgIDRef); err == nil && ok {
			if m.EphemeralExpiration == 0 {
				m.EphemeralExpiration = ephemeral
			}
			quote = m
		}
	}
	out := make([]string, 0, len(chunks))
	for i, chunk := range chunks {
		a.mu.Lock()
		active := a.runActiveLocked(run)
		a.mu.Unlock()
		if !active {
			return out, errRunInvalidated
		}
		msgID := ""
		if i < len(ids) {
			msgID = ids[i]
		}
		storeGen := a.conn.currentReplyGen()
		rec, err := a.conn.backend.SendTextWithID(sendCtx, chatJID, msgID, chunk, &quote)
		if err != nil {
			return out, err
		}
		if rec.ID == "" {
			rec.ID = msgID
		}
		a.mu.Lock()
		stillActive := a.runActiveLocked(run)
		a.mu.Unlock()
		if !stillActive {
			return out, errRunInvalidated
		}
		a.recordSentID(chatJID, rec.ID)
		a.recordLocalSent(storeGen, chatJID, rec, chunk, &quote)
		out = append(out, rec.ID)
	}
	return out, nil
}

func (a *agentRunner) recordLocalSent(expectedGen uint64, chatJID string, receipt SendReceipt, text string, quote *Message) {
	if a.conn == nil || a.conn.store == nil {
		return
	}
	a.conn.withStoreForGen(expectedGen, func() {
		a.conn.mu.Lock()
		selfJID := a.conn.selfJID
		a.conn.mu.Unlock()
		msg := Message{
			ChatJID:    chatJID,
			ID:         receipt.ID,
			SenderJID:  selfJID,
			SenderName: "我",
			Mine:       true,
			Type:       "TEXT",
			Text:       text,
			At:         receipt.At,
		}
		if quote != nil {
			msg.ReplyToID = quote.ID
			msg.ReplyToSender = quote.SenderJID
			msg.ReplyToText = clipRunes(oneLine(quote.Text), 200)
		}
		_, _ = a.conn.store.UpsertMessageWithOptions(msg, Chat{JID: chatJID, Kind: ChatKind(chatJID)}, true, true)
	})
}

func (a *agentRunner) postPendingFallback(ctx context.Context, r *AgentRun, now time.Time) {
	a.mu.Lock()
	if !a.runActiveLocked(r) {
		a.mu.Unlock()
		return
	}
	body := r.PendingFallbackBody
	finalErr := r.PendingFallbackError
	if body == "" || (r.PostRetryAt != nil && now.Before(*r.PostRetryAt)) {
		a.mu.Unlock()
		return
	}
	observed := sweepReplySnapshot{state: r.State, replies: r.Replies}
	a.mu.Unlock()

	if err := a.postReplyOpts(ctx, r, body, true, false, "failed", finalErr, &observed); err != nil {
		a.postFailed(ctx, r, err, now)
	}
}

func agentPostWait(tries int) time.Duration {
	d := agentPostBackoff
	for i := 1; i < tries && d < agentPostBackoffMax; i++ {
		d *= 2
	}
	return min(d, agentPostBackoffMax)
}

func (a *agentRunner) postFailed(ctx context.Context, run *AgentRun, err error, now time.Time) {
	if errors.Is(err, errRunInvalidated) {
		return
	}
	a.mu.Lock()
	if !a.runActiveLocked(run) {
		a.mu.Unlock()
		return
	}
	if errors.Is(err, errNotConnected) && run.isOpen() {
		wait := agentPostWait(max(run.PostTries, 1))
		at := now.Add(wait).UTC()
		run.PostRetryAt = &at
		a.mu.Unlock()
		a.save()
		a.logf("whatsapp agent: reply to %s delayed while disconnected (retry in %s)", run.MessageID, wait)
		return
	}
	run.PostTries++
	tries := run.PostTries
	ended := run.State == "failed"
	if !ended && run.isOpen() {
		if errors.Is(err, errReadsAsRequest) || tries >= agentPostTries {
			end := now.UTC()
			run.State, run.EndedAt, run.PostRetryAt, ended = "failed", &end, nil, true
			run.Error = fmt.Sprintf("reply delivery failed after %d attempts: %s", tries, scrubError(err))
		} else {
			at := now.Add(agentPostWait(tries)).UTC()
			run.PostRetryAt = &at
		}
	}
	if ended {
		run.PendingFallbackBody = ""
		run.PendingFallbackError = ""
		run.PostRetryAt = nil
	}
	a.mu.Unlock()
	a.save()
	if ended {
		a.logf("whatsapp agent: gave up posting the answer to %s (try %d of %d): %s", run.MessageID, tries, agentPostTries, scrubError(err))
		a.retireLiveProgress(ctx, run)
		return
	}
	a.logf("whatsapp agent: posting the answer to %s failed (try %d of %d, again in %s): %s", run.MessageID, tries, agentPostTries, agentPostWait(tries), scrubError(err))
}

// working sends one status note with a fixed message ID, bounded retries, and exponential backoff,
// independent of the final answer's retry identity.
func (a *agentRunner) working(ctx context.Context, run *AgentRun, now time.Time, waiting bool) {
	if !a.sendMu.TryLock() {
		return
	}
	defer a.sendMu.Unlock()
	a.mu.Lock()
	if !a.runActiveLocked(run) || !run.isOpen() || run.Working || run.Replies != 0 || run.LiveMessageID != "" ||
		len(run.PendingChunkIDs) > 0 || run.ProgressTries >= agentPostTries ||
		(run.ProgressRetryAt != nil && now.Before(*run.ProgressRetryAt)) ||
		a.supersededByNewerRunLocked(run) {
		a.mu.Unlock()
		return
	}
	prevWaiting := run.ProgressWaiting
	prevSendID := run.ProgressSendID
	prevTries := run.ProgressTries
	prevRetryAt := run.ProgressRetryAt
	if run.ProgressTries == 0 {
		run.ProgressWaiting = waiting
	}
	if run.ProgressSendID == "" {
		run.ProgressSendID = a.newMessageID()
	}
	sendID := run.ProgressSendID
	chatJID := run.ChatJID
	text := agentWorkingText
	if run.ProgressWaiting {
		text = agentWaitingText
	}
	run.ProgressTries++
	retry := now.Add(agentPostWait(run.ProgressTries)).UTC()
	run.ProgressRetryAt = &retry
	var addedKeys []string
	k1 := a.msgKey(chatJID, sendID)
	if _, ok := a.sentIDs[k1]; !ok {
		addedKeys = append(addedKeys, k1)
	}
	if _, ok := a.sentIDs[sendID]; !ok {
		addedKeys = append(addedKeys, sendID)
	}
	a.recordSentIDLocked(chatJID, sendID, now)
	a.mu.Unlock()
	if a.saveChecked() != nil {
		a.mu.Lock()
		if a.runActiveLocked(run) {
			run.ProgressWaiting = prevWaiting
			run.ProgressSendID = prevSendID
			run.ProgressTries = prevTries
			run.ProgressRetryAt = prevRetryAt
			for _, k := range addedKeys {
				delete(a.sentIDs, k)
			}
		}
		a.mu.Unlock()
		return
	}

	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	body := whatsappAgentReply(text, a.cfg().agentReplySuffix())
	ids, err := a.sendRawQuotedChunksWithIDs(cctx, run, []string{body}, []string{sendID})
	if errors.Is(err, errRunInvalidated) {
		return
	}
	a.mu.Lock()
	if !a.runActiveLocked(run) {
		a.mu.Unlock()
		return
	}
	if err == nil {
		run.Working = true
		run.ProgressRetryAt = nil
		for _, id := range ids {
			if id != "" && !slices.Contains(run.ReplyIDs, id) {
				run.ReplyIDs = append(run.ReplyIDs, id)
			}
		}
	}
	a.mu.Unlock()
	a.save()
	if err != nil {
		a.logf("whatsapp agent: working note for %s: %s", run.MessageID, scrubError(err))
	}
}

func (a *agentRunner) loop(ctx context.Context) {
	a.mu.Lock()
	a.baseCtx = ctx
	a.mu.Unlock()
	ticker := time.NewTicker(agentSweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if a.cfg().Agent {
				a.sweep(ctx, a.now())
			}
		}
	}
}
