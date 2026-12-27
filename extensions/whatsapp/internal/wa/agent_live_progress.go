package wa

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Live progress updates via WhatsApp message editing (matching the existing Feishu extension's /agent):
// never renders tool arguments, file paths, commands, or outputs—only a fixed 4-stage safe receipt
// updated in place until the final answer replaces it.

const (
	agentLiveProgressOff    = "off"
	agentLiveProgressDirect = "direct"
	agentLiveProgressAll    = "all"

	agentLiveProgressAfter    = 10 * time.Second
	agentLiveProgressMinEvery = 4 * time.Second
	agentLiveProgressMaxEdits = 10
	// WhatsApp enforces a ~15-minute edit window on sent messages; stop editing well before it expires
	// and fall back to a fresh quoted reply for the final answer once past this window.
	whatsappEditWindow = 14 * time.Minute
)

func (c Config) agentLiveProgressMode() string {
	switch c.AgentLiveProgress {
	case agentLiveProgressDirect, agentLiveProgressAll:
		return c.AgentLiveProgress
	default:
		return agentLiveProgressOff
	}
}

func (c Config) liveProgressAllowed(r *AgentRun) bool {
	if r == nil {
		return false
	}
	switch c.agentLiveProgressMode() {
	case agentLiveProgressDirect:
		return r.ChatKind == "dm"
	case agentLiveProgressAll:
		return true
	default:
		return false
	}
}

func liveProgressText(started, now time.Time) string {
	elapsed := now.Sub(started)
	if elapsed < 0 {
		elapsed = 0
	}
	elapsedText := "已用时不到 1 分钟"
	if minutes := int(elapsed.Minutes()); minutes >= 1 {
		elapsedText = fmt.Sprintf("已用时 %d 分钟", minutes)
	}
	return "✅ 已收到指令\n" +
		"✅ 上下文已准备\n" +
		"🔄 正在处理 · " + elapsedText + "…\n" +
		"⏳ 等待投递回复"
}

func (a *agentRunner) canEditLiveMessage(r *AgentRun, now time.Time) bool {
	if r == nil || r.LiveMessageID == "" {
		return false
	}
	if r.LiveCreatedAt != nil && now.Sub(*r.LiveCreatedAt) >= whatsappEditWindow {
		return false
	}
	return true
}

// updateLiveProgress posts or edits the single live progress message while the session is busy.
func (a *agentRunner) updateLiveProgress(ctx context.Context, r *AgentRun, now time.Time, mainSession, superseded bool) {
	if r == nil || superseded || !a.cfg().liveProgressAllowed(r) {
		return
	}
	a.mu.Lock()
	if !r.isOpen() || now.Sub(r.StartedAt) < agentLiveProgressAfter {
		a.mu.Unlock()
		return
	}
	if r.LiveUpdatedAt != nil && now.Sub(*r.LiveUpdatedAt) < agentLiveProgressMinEvery {
		a.mu.Unlock()
		return
	}
	started, replies, liveID := r.StartedAt, r.Replies, r.LiveMessageID
	canEdit := a.canEditLiveMessage(r, now)
	a.mu.Unlock()

	if liveID != "" && !canEdit {
		return
	}

	body := whatsappAgentReply(liveProgressText(started, now), a.cfg().agentReplySuffix())
	if a.readsAsRequest(body) {
		return
	}
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(body)))

	a.sendMu.Lock()
	defer a.sendMu.Unlock()
	a.mu.Lock()
	if !a.runActiveLocked(r) || !r.isOpen() || r.Replies != replies || r.LiveMessageID != liveID {
		a.mu.Unlock()
		return
	}
	if liveID != "" && (r.LiveDigest == digest || r.LiveEdits >= agentLiveProgressMaxEdits || !a.canEditLiveMessage(r, now)) {
		a.mu.Unlock()
		return
	}
	chatJID := r.ChatJID
	accountJID := r.accountJID
	a.mu.Unlock()
	sendCtx := withExpectedAccount(ctx, accountJID)

	if liveID == "" {
		a.mu.Lock()
		if !a.runActiveLocked(r) || !r.isOpen() || r.Working || r.Replies != replies || len(r.PendingChunkIDs) > 0 ||
			r.ProgressTries >= agentPostTries || (r.ProgressRetryAt != nil && now.Before(*r.ProgressRetryAt)) ||
			a.supersededByNewerRunLocked(r) {
			a.mu.Unlock()
			return
		}
		prevLiveSendID := r.LiveSendID
		prevTries := r.ProgressTries
		prevRetryAt := r.ProgressRetryAt
		if r.LiveSendID == "" {
			r.LiveSendID = a.newMessageID()
		}
		sendID := r.LiveSendID
		r.ProgressTries++
		retry := now.Add(agentPostWait(r.ProgressTries)).UTC()
		r.ProgressRetryAt = &retry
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
			if a.runActiveLocked(r) {
				r.LiveSendID = prevLiveSendID
				r.ProgressTries = prevTries
				r.ProgressRetryAt = prevRetryAt
				for _, k := range addedKeys {
					delete(a.sentIDs, k)
				}
			}
			a.mu.Unlock()
			return
		}

		ids, err := a.sendRawQuotedChunksWithIDs(ctx, r, []string{body}, []string{sendID})
		if err != nil || len(ids) == 0 {
			if err != nil && !errors.Is(err, errRunInvalidated) {
				a.logf("whatsapp agent: live progress for %s: %v", r.MessageID, err)
			}
			return
		}
		id := ids[0]
		nowUTC := now.UTC()
		a.mu.Lock()
		if !a.runActiveLocked(r) {
			a.mu.Unlock()
			return
		}
		if r.isOpen() && r.Replies == replies {
			r.LiveMessageID = id
			r.LiveCreatedAt = &nowUTC
			r.LiveDigest = digest
			r.LiveUpdatedAt = &nowUTC
			r.LiveEdits = 0
			r.Working = true
			r.ProgressRetryAt = nil
			if !slices.Contains(r.ReplyIDs, id) {
				r.ReplyIDs = append(r.ReplyIDs, id)
			}
		}
		a.mu.Unlock()
		a.save()
		return
	}

	if a.conn == nil || a.conn.backend == nil || !a.conn.backend.IsConnected() {
		return
	}
	storeGen := a.conn.currentReplyGen()
	editCtx, cancel := context.WithTimeout(sendCtx, 20*time.Second)
	err := a.conn.backend.EditText(editCtx, chatJID, liveID, body)
	cancel()
	if err != nil {
		if !errors.Is(err, errRunInvalidated) {
			a.logf("whatsapp agent: edit live progress for %s: %v", r.MessageID, err)
		}
		return
	}
	nowUTC := now.UTC()
	a.mu.Lock()
	if !a.runActiveLocked(r) {
		a.mu.Unlock()
		return
	}
	if r.LiveMessageID == liveID {
		r.LiveDigest = digest
		r.LiveUpdatedAt = &nowUTC
		r.LiveEdits++
	}
	a.mu.Unlock()
	if a.conn.store != nil {
		a.conn.withStoreForGen(storeGen, func() {
			_ = a.conn.store.ApplyEdit(chatJID, liveID, body)
		})
	}
	a.save()
}

// retireLiveProgress turns a live progress message into a short terminal note when the run ends via
// another path (such as /stop, multi-chunk final reply, or failure).
func (a *agentRunner) retireLiveProgress(ctx context.Context, r *AgentRun) {
	if r == nil {
		return
	}
	a.sendMu.Lock()
	defer a.sendMu.Unlock()
	a.retireLiveProgressSendLocked(ctx, r)
}

// retireLiveProgressSendLocked retires the live progress message while the caller already holds a.sendMu.
func (a *agentRunner) retireLiveProgressSendLocked(ctx context.Context, r *AgentRun) {
	if r == nil {
		return
	}
	a.mu.Lock()
	if !a.runActiveLocked(r) {
		a.mu.Unlock()
		return
	}
	id := r.LiveMessageID
	state := r.State
	chatJID := r.ChatJID
	accountJID := r.accountJID
	canEdit := a.canEditLiveMessage(r, a.now())
	r.LiveMessageID, r.LiveCreatedAt, r.LiveDigest, r.LiveUpdatedAt, r.LiveEdits = "", nil, "", nil, 0
	a.mu.Unlock()
	if id == "" || !canEdit {
		a.save()
		return
	}
	text := "本次处理已结束。"
	switch state {
	case "replied":
		text = "✅ 已完成，最终答复见下一条。"
	case "failed":
		text = "本次处理未能完成。"
	case "stopped":
		text = "已停止处理。"
	}
	body := whatsappAgentReply(text, a.cfg().agentReplySuffix())
	if a.conn != nil && a.conn.backend != nil && a.conn.backend.IsConnected() {
		storeGen := a.conn.currentReplyGen()
		editCtx, cancel := context.WithTimeout(withExpectedAccount(ctx, accountJID), 10*time.Second)
		err := a.conn.backend.EditText(editCtx, chatJID, id, body)
		cancel()
		if err != nil {
			if !errors.Is(err, errRunInvalidated) {
				a.logf("whatsapp agent: close live progress for %s: %v", r.MessageID, err)
			}
		} else if a.conn.store != nil {
			a.mu.Lock()
			stillActive := a.runActiveLocked(r)
			a.mu.Unlock()
			if stillActive {
				a.conn.withStoreForGen(storeGen, func() {
					_ = a.conn.store.ApplyEdit(chatJID, id, body)
				})
			}
		}
	}
	a.mu.Lock()
	stillActive := a.runActiveLocked(r)
	a.mu.Unlock()
	if stillActive {
		a.save()
	}
}

func liveEditCanFallback(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, token := range []string{"not found", "forbidden", "expired", "not editable", "unsupported", "invalid", "too old", "400", "403", "404"} {
		if strings.Contains(msg, token) {
			return true
		}
	}
	return false
}
