package wa

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/whatsapp/internal/connector"
)

const (
	inboxDays          = 8 * 24 * time.Hour
	inboxChatsLimit    = 150
	inboxContextLines  = 10
	inboxReplyDedup    = 10 * time.Minute
	inboxReplyCacheCap = 512
	maxReplyClientID   = 256
)

var (
	errReplyClientMismatch = errors.New("client_id already used with different reply parameters")
	errReplyAborted        = errors.New("inbox reply aborted unexpectedly")
)

type inflightReply struct {
	done        chan struct{}
	fingerprint string
	gen         uint64
	err         error
	panicked    bool
}

type completedReply struct {
	fingerprint string
	at          time.Time
}

// Collect builds InboxThings purely from the local SQLite index (zero WhatsApp requests):
//   - Unread direct messages (`kind: "dm"`) where the other party wrote last; closes automatically
//     when read elsewhere (`Read: true`) or when the user replied (`Done: DoneReplied`).
//   - Group chats with unread @mentions or replies to the user (`kind: "mention"`); closes when read.
//   - Muted and archived chats are excluded from the inbox (they remain archived to the knowledge base).
//   - Carries `Extra.RuleTier: "action"` as fallback (CapFallback) and stamps user `triage_rules` when set.
func (c *Conn) Collect(ctx context.Context) ([]connector.InboxThing, error) {
	if c.store == nil {
		return nil, nil
	}
	chats, _, err := c.store.ListChats(inboxChatsLimit, false, false, "all")
	if err != nil {
		return nil, err
	}
	now := c.now()
	var out []connector.InboxThing
	for _, ch := range chats {
		if ch.Archived || ch.IsMuted(now) || ch.LastMsgTS.IsZero() || now.Sub(ch.LastMsgTS) > inboxDays {
			continue
		}
		if ch.Kind != "dm" && ch.Kind != "group" {
			continue
		}
		if c.cfg.Agent && c.isSelfChat(ch.JID) {
			continue
		}

		ctxText := c.buildInboxContext(ch)
		tags := []connector.Tag{{Key: connector.TagChat, Value: ch.JID, Name: ch.Name}}
		if ch.Kind == "dm" {
			tags = append(tags, connector.Tag{Key: connector.TagSender, Value: ch.JID, Name: ch.Name})
		}

		thing := connector.InboxThing{
			Thread:   ch.JID,
			Title:    ch.Name,
			Sender:   ch.LastMsgFrom,
			Preview:  clipRunes(oneLine(ch.LastMsgText), 240),
			Context:  ctxText,
			At:       ch.LastMsgTS,
			OpenURL:  OpenChatURL(ch.JID),
			CanReply: true,
			Avatar:   avatarRef(ch.JID, ch.AvatarID),
			Tier:     connector.TierAction,
			Tags:     tags,
			Extra:    &connector.ThingExtra{RuleTier: string(connector.TierAction)},
		}
		if c.cfg.TriageRules != "" {
			thing.Tier = ""
			thing.Rules = c.cfg.TriageRules
		}

		safeName := sanitizeSingleLine(ch.Name)
		if safeName == "" {
			safeName = ch.JID
		}
		switch ch.Kind {
		case "dm":
			thing.Kind = "dm"
			thing.Label = "私聊"
			thing.Last = ch.LastMsgID
			thing.ReplyTo = fmt.Sprintf("回复 %s（WhatsApp 私聊）", safeName)
			switch {
			case ch.LastMsgMine:
				thing.Done = connector.DoneReplied
			case ch.UnreadCount == 0:
				thing.Read = true
			}
		case "group":
			if ch.LastMentionID == "" {
				continue
			}
			thing.Kind = "mention"
			thing.Label = "@你"
			thing.Last = ch.LastMentionID
			thing.ReplyTo = fmt.Sprintf("回复群聊 %s（群内所有成员可见）", safeName)
			if ch.MentionCount == 0 {
				thing.Read = true
			}
		}
		out = append(out, thing)
	}
	return out, nil
}

func (c *Conn) buildInboxContext(ch Chat) string {
	msgs, err := c.store.RecentMessagesForContext(ch.JID, inboxContextLines)
	if err != nil || len(msgs) == 0 {
		return ""
	}
	kindLabel := "WhatsApp 私聊"
	if ch.Kind == "group" {
		kindLabel = "WhatsApp 群"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s（%s）\n", ch.Name, kindLabel)
	for _, m := range msgs {
		from := m.SenderName
		if m.Mine {
			from = "我"
		}
		line := formatMessageText(m)
		fmt.Fprintf(&b, "%s %s：%s\n", c.when(m.At), from, clipRunes(oneLine(line), lineCap))
	}
	return b.String()
}

// Reply sends the user's confirmed inbox reply directly to the WhatsApp conversation.
// Retries carrying the same ClientID are coalesced in-flight and deduplicated so concurrent
// or retried calls never double-send, while conflicting payloads on the same ClientID fail.
func (c *Conn) Reply(ctx context.Context, r connector.InboxReply) error {
	if ctx == nil {
		ctx = context.Background()
	}
	chatJID := CanonicalizeChatJID(r.Thread, c.store)
	if !IsSupportedChatJID(chatJID) {
		return fmt.Errorf("无效的 WhatsApp 会话 %q", r.Thread)
	}
	text := strings.TrimSpace(r.Text)
	if text == "" {
		return errors.New("回复内容不能为空")
	}
	if hasUnsafeMultilineControl(text) {
		return errors.New("回复内容包含不支持的控制字符")
	}
	if runeCount := len([]rune(text)); runeCount > textMost {
		return fmt.Errorf("回复内容有 %d 字，WhatsApp 单条最多 %d 字", runeCount, textMost)
	}
	clientID := strings.TrimSpace(r.ClientID)
	if clientID != "" && (len(clientID) > maxReplyClientID || hasUnsafeSingleLineControl(clientID)) {
		return errors.New("无效的回复请求标识")
	}
	if c.backend == nil || !c.backend.IsConnected() {
		return errNotConnected
	}

	lastID := strings.TrimSpace(r.Last)
	fp := chatJID + "\x00" + lastID + "\x00" + text
	var cur *inflightReply
	var startGen uint64
	if clientID != "" {
		c.replyMu.Lock()
		c.pruneReplyCacheLocked()
		if prev, dup := c.sentReply[clientID]; dup {
			if prev.fingerprint != fp {
				c.replyMu.Unlock()
				return errReplyClientMismatch
			}
			c.touchReplyOrderLocked(clientID)
			c.replyMu.Unlock()
			return nil
		}
		if prev, running := c.replyRunning[clientID]; running && prev.gen == c.replyGen.Load() {
			if prev.fingerprint != fp {
				c.replyMu.Unlock()
				return errReplyClientMismatch
			}
			onWait := c.onReplyWait
			c.replyMu.Unlock()
			if onWait != nil {
				onWait()
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-prev.done:
			}
			if prev.panicked {
				return errReplyAborted
			}
			return prev.err
		}
		if err := ctx.Err(); err != nil {
			c.replyMu.Unlock()
			return err
		}
		if c.replyRunning == nil {
			c.replyRunning = map[string]*inflightReply{}
		}
		startGen = c.replyGen.Load()
		cur = &inflightReply{
			done:        make(chan struct{}),
			fingerprint: fp,
			gen:         startGen,
		}
		c.replyRunning[clientID] = cur
		c.replyMu.Unlock()
	} else {
		if err := ctx.Err(); err != nil {
			return err
		}
		c.replyMu.Lock()
		startGen = c.replyGen.Load()
		c.replyMu.Unlock()
	}

	completed := false
	defer func() {
		if cur != nil && !completed {
			c.replyMu.Lock()
			cur.panicked = true
			cur.err = errReplyAborted
			if c.replyGen.Load() == cur.gen && c.replyRunning[clientID] == cur {
				delete(c.replyRunning, clientID)
			}
			close(cur.done)
			c.replyMu.Unlock()
		}
	}()

	// Quote the referenced message in group chats when we have it locally.
	var quote *Message
	if lastID != "" && IsGroupJID(chatJID) && c.store != nil {
		if m, ok, err := c.store.GetMessage(chatJID, lastID); err == nil && ok {
			quote = &m
		}
	}

	receipt, err := c.backend.SendText(ctx, chatJID, text, quote)
	if err != nil {
		scrubbed := errors.New(scrubError(err))
		completed = true
		if cur != nil {
			c.replyMu.Lock()
			cur.err = scrubbed
			if c.replyGen.Load() == cur.gen && c.replyRunning[clientID] == cur {
				delete(c.replyRunning, clientID)
			}
			close(cur.done)
			c.replyMu.Unlock()
		}
		return scrubbed
	}

	completed = true
	c.replyMu.Lock()
	sameGen := c.replyGen.Load() == startGen
	if cur != nil {
		if sameGen && c.replyRunning[clientID] == cur {
			delete(c.replyRunning, clientID)
		}
		if sameGen {
			c.recordReplyDoneLocked(clientID, fp, c.now())
		}
		close(cur.done)
	}
	beforeRecord := c.onBeforeReplyRecord
	c.replyMu.Unlock()

	// Record the sent reply locally and clear unread/mention counters immediately
	// unless the session logged out or switched accounts while SendText was in flight
	// or before the synchronized local store write runs.
	if sameGen {
		if beforeRecord != nil {
			beforeRecord()
		}
		c.recordSentMessageForGen(startGen, chatJID, receipt, text, quote)
	}
	return nil
}

func (c *Conn) touchReplyOrderLocked(id string) {
	for i, existing := range c.replyOrder {
		if existing == id {
			copy(c.replyOrder[i:], c.replyOrder[i+1:])
			c.replyOrder[len(c.replyOrder)-1] = id
			return
		}
	}
	c.replyOrder = append(c.replyOrder, id)
}

func (c *Conn) recordReplyDoneLocked(id, fp string, now time.Time) {
	if c.sentReply == nil {
		c.sentReply = map[string]completedReply{}
	}
	c.sentReply[id] = completedReply{fingerprint: fp, at: now}
	c.touchReplyOrderLocked(id)
	for len(c.replyOrder) > inboxReplyCacheCap {
		oldest := c.replyOrder[0]
		delete(c.sentReply, oldest)
		c.replyOrder[0] = ""
		c.replyOrder = c.replyOrder[1:]
	}
}

func (c *Conn) pruneReplyCacheLocked() {
	cutoff := c.now().Add(-inboxReplyDedup)
	kept := c.replyOrder[:0]
	for _, id := range c.replyOrder {
		entry, ok := c.sentReply[id]
		if !ok || entry.at.Before(cutoff) {
			delete(c.sentReply, id)
			continue
		}
		kept = append(kept, id)
	}
	for i := len(kept); i < len(c.replyOrder); i++ {
		c.replyOrder[i] = ""
	}
	c.replyOrder = kept
}

func (c *Conn) recordSentMessageForGen(expectedGen uint64, chatJID string, receipt SendReceipt, text string, quote *Message) bool {
	if c.store == nil {
		return false
	}
	if !c.withStoreForGen(expectedGen, func() {
		c.recordSentMessageStoreLocked(chatJID, receipt, text, quote)
	}) {
		return false
	}
	c.notifyChats()
	c.notifyInbox()
	return true
}

func (c *Conn) recordSentMessageStoreLocked(chatJID string, receipt SendReceipt, text string, quote *Message) {
	c.mu.Lock()
	selfJID := c.selfJID
	c.mu.Unlock()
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
	_, _ = c.store.UpsertMessage(msg, Chat{JID: chatJID, Kind: ChatKind(chatJID)}, true)
	_ = c.store.SetChatRead(chatJID, true)
}
