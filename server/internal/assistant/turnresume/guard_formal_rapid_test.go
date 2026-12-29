package turnresume

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extmgr/sourcechat"
	"github.com/nwverse/persona/server/internal/transcript"
	"pgregory.net/rapid"
)

// This is the executable stateful model of the four invariants across the
// channel run lifecycle, durable anchors, persisted reloads and interruption
// notices. It drives the real production sourcechat.Guard, channelroute.Anchors,
// channel.Run transitions and turnresume channel-notice decision; the expected
// answers are computed independently from the persisted JSON snapshot.

type formalRawStore struct {
	raw json.RawMessage
	err error
}

func (s *formalRawStore) Setting(_ context.Context, _ string, out any) (bool, error) {
	if s.err != nil {
		return false, s.err
	}
	if len(s.raw) == 0 {
		return false, nil
	}
	return true, json.Unmarshal(s.raw, out)
}

type formalKey struct{ machine, session string }

var formalKeys = []formalKey{
	{"box", "sess-1"},
	{"other", "sess-1"},
	{"box", "sess 2"},
}

var formalChats = map[string]string{
	"chat-a": "peer-a",
	"chat-b": "peer-b",
	"chat-c": "peer-c",
}

func formalPeer(_ context.Context, chatID string) (string, bool, error) {
	peer, ok := formalChats[chatID]
	return peer, ok, nil
}

type formalTestAnchor struct {
	Contribution string             `json:"contribution"`
	ReplyTo      string             `json:"reply_to"`
	ChatID       string             `json:"chat_id,omitempty"`
	TopicID      string             `json:"topic_id,omitempty"`
	Previous     []formalTestAnchor `json:"previous,omitempty"`
}

type formalTestState struct {
	Runs          []*channel.Run              `json:"runs,omitempty"`
	ChannelAnchor map[string]formalTestAnchor `json:"channel_anchor,omitempty"`
}

type formalPersisted struct {
	Runs          []*channel.Run       `json:"runs,omitempty"`
	ChannelAnchor channelroute.Anchors `json:"channel_anchor,omitempty"`
}

type formalTarget struct {
	chatID, peer, replyTo, kind string
	folded, topics              []string
	unknown                     bool
}

func formalAnchorEntries(st formalTestState, key formalKey) []formalTestAnchor {
	if st.ChannelAnchor == nil {
		return nil
	}
	a, ok := st.ChannelAnchor[url.PathEscape(key.machine)+"/"+url.PathEscape(key.session)]
	if !ok {
		return nil
	}
	out := []formalTestAnchor{a}
	return append(out, a.Previous...)
}

func formalLegacyAnchor(st formalTestState, key formalKey, replyTo string) (formalTestAnchor, bool) {
	if replyTo == "" {
		return formalTestAnchor{}, false
	}
	for _, a := range formalAnchorEntries(st, key) {
		if a.Contribution == "larkx" && a.ReplyTo == replyTo && a.ChatID != "" {
			return a, true
		}
	}
	return formalTestAnchor{}, false
}

func formalFolded(r *channel.Run) []string {
	var out []string
	for _, f := range r.Folded {
		if f.ReplyTo != "" && !slices.Contains(out, f.ReplyTo) {
			out = append(out, f.ReplyTo)
		}
	}
	return out
}

func formalTopics(r *channel.Run) []string {
	var out []string
	add := func(v string) {
		if v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	add(r.Ext["topic_id"])
	for _, f := range r.Folded {
		add(f.Ext["topic_id"])
	}
	return out
}

func formalActive(st formalTestState, key formalKey) []formalTarget {
	var out []formalTarget
	for _, r := range st.Runs {
		if r.Channel != "larkx" || r.Recalled || r.ReceiptPending {
			continue
		}
		if r.SessionID != key.session || r.MachineID != key.machine {
			continue
		}
		chatID, topicExtra := r.Ext["chat_id"], ""
		if chatID == "" {
			if a, ok := formalLegacyAnchor(st, formalKey{r.MachineID, r.SessionID}, r.ReplyTo); ok {
				chatID, topicExtra = a.ChatID, a.TopicID
			}
		}
		if chatID == "" {
			continue
		}
		topics := formalTopics(r)
		if topicExtra != "" && !slices.Contains(topics, topicExtra) {
			topics = append(topics, topicExtra)
		}
		out = append(out, formalTarget{
			chatID: chatID, peer: formalChats[chatID], replyTo: r.ReplyTo,
			kind: r.Ext["chat_kind"], folded: formalFolded(r), topics: topics,
		})
	}
	return out
}

func formalGuest(st formalTestState, key formalKey) ([]formalTarget, bool) {
	var out []formalTarget
	failClosed := false
	for _, r := range st.Runs {
		if r.Channel != "larkx" || r.SessionID != key.session || r.MachineID != key.machine {
			continue
		}
		chatID := r.Ext["chat_id"]
		if chatID == "" {
			if a, ok := formalLegacyAnchor(st, formalKey{r.MachineID, r.SessionID}, r.ReplyTo); ok {
				chatID = a.ChatID
			}
		}
		t := formalTarget{chatID: chatID, peer: formalChats[chatID], replyTo: r.ReplyTo,
			kind: r.Ext["chat_kind"], folded: formalFolded(r), topics: formalTopics(r)}
		if chatID == "" {
			t.unknown, failClosed = true, true
		}
		out = append(out, t)
	}
	for _, a := range formalAnchorEntries(st, key) {
		if a.Contribution != "larkx" {
			continue
		}
		t := formalTarget{chatID: a.ChatID, peer: formalChats[a.ChatID], replyTo: a.ReplyTo, kind: "direct"}
		if a.TopicID != "" {
			t.topics = []string{a.TopicID}
		}
		if a.ChatID == "" {
			t.unknown, failClosed = true, true
		}
		out = append(out, t)
	}
	return out, failClosed
}

func formalDirect(t formalTarget) bool {
	return t.kind != "group" && t.kind != "topic"
}

func formalMatch(tool, chatID, userID string, t formalTarget) bool {
	if tool == sourcechat.ToolSend {
		return t.chatID != "" && chatID == t.chatID
	}
	return formalDirect(t) && t.peer != "" && userID != "" && userID == t.peer
}

func formalNonGuestBlock(tool, chatID, userID, replyTo string, media bool, targets []formalTarget) (blocked bool, backfill string) {
	matched := false
	for _, t := range targets {
		if !formalMatch(tool, chatID, userID, t) {
			continue
		}
		matched = true
		if media {
			if backfill == "" && t.replyTo != "" {
				backfill = t.replyTo
			}
			continue
		}
		if formalDirect(t) || replyTo == "" || replyTo == t.replyTo ||
			slices.Contains(t.folded, replyTo) || slices.Contains(t.topics, replyTo) {
			return true, ""
		}
	}
	if !matched {
		return false, ""
	}
	if media && tool == sourcechat.ToolSend {
		return false, backfill
	}
	return false, ""
}

func formalGuestBlock(tool, chatID, userID string, failClosed bool, targets []formalTarget) bool {
	if failClosed {
		return true
	}
	for _, t := range targets {
		if t.unknown {
			return true
		}
		if tool == sourcechat.ToolSend {
			if t.chatID != "" && chatID == t.chatID {
				return true
			}
			continue
		}
		if t.peer != "" && userID != "" && userID == t.peer {
			return true
		}
		if formalDirect(t) && t.peer == "" {
			return true
		}
	}
	return false
}

func formalNotice(st formalTestState, te db.TurnExecution) (channelAnchor, bool) {
	if te.ClientMsgID == "" || te.Machine == "" || te.Session == "" {
		return channelAnchor{}, false
	}
	var target formalTestAnchor
	found := false
	for _, a := range formalAnchorEntries(st, formalKey{te.Machine, te.Session}) {
		if a.Contribution != "" && a.ReplyTo != "" && channel.ClientMsgID(a.Contribution, a.ReplyTo) == te.ClientMsgID {
			target, found = a, true
			break
		}
	}
	if !found {
		return channelAnchor{}, false
	}
	for _, r := range st.Runs {
		if r.MachineID != te.Machine || r.SessionID != te.Session || r.Recalled {
			continue
		}
		if r.Channel != "" && r.Channel != target.Contribution {
			continue
		}
		owned := r.ReplyTo != "" && r.ReplyTo == target.ReplyTo || slices.Contains(r.MsgIDs, te.ClientMsgID)
		for _, f := range r.Folded {
			if f.ReplyTo != "" && f.ReplyTo == target.ReplyTo {
				owned = true
			}
		}
		if owned {
			return channelAnchor{}, false
		}
	}
	return channelAnchor{Contribution: target.Contribution, ReplyTo: target.ReplyTo}, true
}

type formalSM struct {
	runs    []*channel.Run
	anchors channelroute.Anchors
	seq     int64
	now     time.Time
	h       *resumeHarness
	cover   map[string]int
}

func newFormalSM() *formalSM {
	return &formalSM{
		anchors: channelroute.Anchors{},
		now:     time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC),
		h:       newResumeHarness(),
		cover:   map[string]int{},
	}
}

func (s *formalSM) next() int64 { s.seq++; s.now = s.now.Add(time.Second); return s.seq }

func (s *formalSM) raw(rt *rapid.T) (json.RawMessage, formalTestState) {
	raw, err := json.Marshal(formalPersisted{Runs: s.runs, ChannelAnchor: s.anchors})
	if err != nil {
		rt.Fatal(err)
	}
	var st formalTestState
	if err := json.Unmarshal(raw, &st); err != nil {
		rt.Fatal(err)
	}
	return raw, st
}

func (s *formalSM) StartRun(rt *rapid.T) {
	key := rapid.SampledFrom(formalKeys).Draw(rt, "key")
	ch := rapid.SampledFrom([]string{"larkx", "larkx", "larkx", "feishu"}).Draw(rt, "channel")
	reply := rapid.SampledFrom([]string{"m1", "m2", "m3"}).Draw(rt, "reply")
	chat := rapid.SampledFrom([]string{"chat-a", "chat-b", "chat-c", ""}).Draw(rt, "chat")
	kind := rapid.SampledFrom([]string{"direct", "group", "topic", ""}).Draw(rt, "kind")
	topic := rapid.SampledFrom([]string{"root-1", "root-2", ""}).Draw(rt, "topic")
	ext := map[string]string{}
	if chat != "" {
		ext["chat_id"] = chat
	}
	if kind != "" {
		ext["chat_kind"] = kind
	}
	if topic != "" {
		ext["topic_id"] = topic
	}
	seq := s.next()
	r := &channel.Run{
		ID: fmt.Sprintf("run-%d", seq), Channel: ch, ReplyTo: reply,
		MachineID: key.machine, SessionID: key.session, Base: int(seq), Started: s.now, Seen: true, Ext: ext,
	}
	if rapid.Bool().Draw(rt, "folded") {
		fext := map[string]string{}
		if rapid.Bool().Draw(rt, "foldedTopic") {
			fext["topic_id"] = "root-folded"
		}
		r.Folded = []channel.Folded{{ReplyTo: "m0", Ext: fext}}
	}
	if rapid.Bool().Draw(rt, "held") {
		r.Hold(int(seq)+1, s.now)
	}
	if rapid.Bool().Draw(rt, "recalled") {
		r.Recalled = true
	}
	if rapid.Bool().Draw(rt, "receiptPending") {
		r.ReceiptPending = true
	}
	s.runs = append(s.runs, r)
}

func (s *formalSM) FinishRun(rt *rapid.T) {
	if len(s.runs) == 0 {
		return
	}
	i := rapid.IntRange(0, len(s.runs)-1).Draw(rt, "index")
	s.runs = append(s.runs[:i], s.runs[i+1:]...)
}

func (s *formalSM) HoldRun(rt *rapid.T) {
	if len(s.runs) == 0 {
		return
	}
	r := s.runs[rapid.IntRange(0, len(s.runs)-1).Draw(rt, "index")]
	r.Hold(int(s.next()), s.now)
}

func (s *formalSM) AskAgainRun(rt *rapid.T) {
	if len(s.runs) == 0 {
		return
	}
	r := s.runs[rapid.IntRange(0, len(s.runs)-1).Draw(rt, "index")]
	r.AskAgain(int(s.next()), "m-next", "probe", s.now)
}

func (s *formalSM) RecallRun(rt *rapid.T) {
	if len(s.runs) == 0 {
		return
	}
	r := s.runs[rapid.IntRange(0, len(s.runs)-1).Draw(rt, "index")]
	r.Recalled = true
}

func (s *formalSM) ReceiptPending(rt *rapid.T) {
	if len(s.runs) == 0 {
		return
	}
	r := s.runs[rapid.IntRange(0, len(s.runs)-1).Draw(rt, "index")]
	r.ReceiptPending = true
}

func (s *formalSM) FoldRun(rt *rapid.T) {
	if len(s.runs) < 2 {
		return
	}
	i := rapid.IntRange(0, len(s.runs)-1).Draw(rt, "i")
	j := rapid.IntRange(0, len(s.runs)-1).Draw(rt, "j")
	if i == j {
		return
	}
	older, newer := s.runs[i], s.runs[j]
	newer.Fold(older)
	s.runs = append(s.runs[:i], s.runs[i+1:]...)
}

func (s *formalSM) UnfoldRun(rt *rapid.T) {
	for i := len(s.runs) - 1; i >= 0; i-- {
		r := s.runs[i]
		if len(r.Folded) == 0 {
			continue
		}
		ref := r.Folded[len(r.Folded)-1].ReplyTo
		if _, ok := r.Unfold(ref, channel.ClientMsgID(r.Channel, ref)); ok {
			return
		}
	}
}

func (s *formalSM) AddAnchor(rt *rapid.T) {
	key := rapid.SampledFrom(formalKeys).Draw(rt, "key")
	ch := rapid.SampledFrom([]string{"larkx", "larkx", "feishu"}).Draw(rt, "channel")
	reply := rapid.SampledFrom([]string{"m1", "m2", "m3"}).Draw(rt, "reply")
	chat := rapid.SampledFrom([]string{"chat-a", "chat-b", "chat-c", ""}).Draw(rt, "chat")
	topic := rapid.SampledFrom([]string{"root-1", "root-2", ""}).Draw(rt, "topic")
	seq := s.next()
	s.anchors = s.anchors.With(key.machine, key.session, assistantwire.ChannelAnchor{
		Contribution: ch, ReplyTo: reply, ChatID: assistantwire.ChannelChatID(chat),
		TopicID: assistantwire.ChannelTopicID(topic), Sequence: seq,
	})
}

func (s *formalSM) Unbind(rt *rapid.T) {
	ch := rapid.SampledFrom([]string{"larkx", "feishu"}).Draw(rt, "channel")
	s.anchors = s.anchors.Without(ch)
}

func (s *formalSM) Restart(rt *rapid.T) {
	raw, _ := s.raw(rt)
	st1 := &formalRawStore{raw: append([]byte(nil), raw...)}
	st2 := &formalRawStore{raw: append([]byte(nil), raw...)}
	g1, g2 := sourcechat.NewGuard(st1, formalPeer), sourcechat.NewGuard(st2, formalPeer)
	ctx := context.Background()
	for _, key := range formalKeys {
		for _, call := range []struct{ tool, args string }{
			{sourcechat.ToolSend, `{"chat":"chat-a","text":"hello"}`},
			{sourcechat.ToolSend, `{"chat":"chat-b","image":"/tmp/a.png"}`},
			{sourcechat.ToolSendDM, `{"user":"peer-a","text":"hello"}`},
		} {
			args := json.RawMessage(call.args)
			r1 := g1.Check(ctx, key.machine, key.session, call.tool, args)
			r2 := g2.Check(ctx, key.machine, key.session, call.tool, args)
			if r1.Blocked() != r2.Blocked() || string(r1.Args()) != string(r2.Args()) {
				rt.Fatalf("restart reload diverged: %+v vs %+v", r1, r2)
			}
			s.cover["restart"]++
		}
	}
}

func (s *formalSM) Check(rt *rapid.T) {
	raw, st := s.raw(rt)
	ctx := context.Background()
	guestCtx := connector.WithSpaceToolCallScope(ctx, true, "", true, true, "sess-guest", connector.SpaceBinding{})
	store := &formalRawStore{raw: raw}
	g := sourcechat.NewGuard(store, formalPeer)
	guestGuard := sourcechat.NewGuard(store, formalPeer)

	replyChoices := []string{"", "other-msg", "m0", "root-1", "root-2", "root-folded"}
	for _, r := range st.Runs {
		for _, v := range []string{r.ReplyTo, r.Ext["topic_id"]} {
			if v != "" && !slices.Contains(replyChoices, v) {
				replyChoices = append(replyChoices, v)
			}
		}
		for _, f := range r.Folded {
			if f.ReplyTo != "" && !slices.Contains(replyChoices, f.ReplyTo) {
				replyChoices = append(replyChoices, f.ReplyTo)
			}
		}
	}
	chatChoices := []string{"chat-a", "chat-b", "chat-c", "chat-none"}
	userChoices := []string{"peer-a", "peer-b", "peer-c", "peer-none"}

	for _, key := range formalKeys {
		targets := formalActive(st, key)
		for _, tool := range []string{sourcechat.ToolSend, sourcechat.ToolSendDM} {
			for _, media := range []bool{false, true} {
				chats, users := chatChoices, userChoices
				if tool == sourcechat.ToolSendDM {
					chats = []string{""}
				} else {
					users = []string{""}
				}
				for _, chat := range chats {
					for _, user := range users {
						for _, replyTo := range replyChoices {
							payload := map[string]any{}
							if chat != "" {
								payload["chat"] = chat
							}
							if user != "" {
								payload["user"] = user
							}
							if !media {
								payload["text"] = "hello"
							} else {
								payload["image"] = "/tmp/a.png"
							}
							if replyTo != "" {
								payload["reply_to"] = replyTo
							}
							args, _ := json.Marshal(payload)
							wantBlocked, wantBackfill := formalNonGuestBlock(tool, chat, user, replyTo, media, targets)
							got := g.Check(ctx, key.machine, key.session, tool, args)
							if got.Blocked() != wantBlocked {
								rt.Fatalf("non-guest %s %s machine=%q session=%q blocked=%v want %v (targets=%+v)",
									tool, args, key.machine, key.session, got.Blocked(), wantBlocked, targets)
							}
							if !wantBlocked && media && tool == sourcechat.ToolSend {
								wantReply := replyTo
								if wantReply == "" {
									wantReply = wantBackfill
								}
								var fields map[string]any
								if json.Unmarshal(got.Args(), &fields) != nil {
									rt.Fatalf("media args %s are not JSON", got.Args())
								}
								if gotReply, _ := fields["reply_to"].(string); gotReply != wantReply {
									rt.Fatalf("media %s reply_to=%q, want %q (input %s)", got.Args(), gotReply, wantReply, args)
								}
								if wantBackfill != "" && replyTo == "" {
									s.cover["media_backfill"]++
								}
							}
							if wantBlocked {
								if tool == sourcechat.ToolSend && !media {
									s.cover["direct_block"]++
								}
								if media || replyTo == "other-msg" {
									s.cover["strict_block"]++
								}
							} else if tool == sourcechat.ToolSend && !media && replyTo == "other-msg" {
								s.cover["cross_topic_allow"]++
							}
						}
					}
				}
			}
		}
	}

	// Guest fail-closed over all runs (any lifecycle state) and durable anchors.
	for _, key := range formalKeys {
		targets, failClosed := formalGuest(st, key)
		for _, tool := range []string{sourcechat.ToolSend, sourcechat.ToolSendDM} {
			for _, media := range []bool{false, true} {
				for _, chat := range chatChoices {
					for _, user := range userChoices {
						for _, replyTo := range []string{"", "other-msg"} {
							payload := map[string]any{}
							if tool == sourcechat.ToolSend {
								payload["chat"] = chat
							} else {
								payload["user"] = user
							}
							if media {
								payload["file"] = "/tmp/a.zip"
							} else {
								payload["text"] = "hello"
							}
							if replyTo != "" {
								payload["reply_to"] = replyTo
							}
							args, _ := json.Marshal(payload)
							want := formalGuestBlock(tool, chat, user, failClosed, targets)
							got := guestGuard.Check(guestCtx, key.machine, key.session, tool, args)
							if got.Blocked() != want {
								rt.Fatalf("guest %s %s blocked=%v want %v (targets=%+v failClosed=%v)",
									tool, args, got.Blocked(), want, targets, failClosed)
							}
							if want {
								s.cover["guest_block"]++
							}
						}
					}
				}
			}
		}
	}
	// A store error fails closed for guests and leaves the normal gate for non-guests.
	broken := &formalRawStore{err: errors.New("store unavailable")}
	gb := sourcechat.NewGuard(broken, formalPeer)
	if !gb.Check(guestCtx, "box", "sess-1", sourcechat.ToolSend, json.RawMessage(`{"chat":"chat-none","text":"x"}`)).Blocked() {
		rt.Fatal("guest store error must block")
	}
	if gb.Check(ctx, "box", "sess-1", sourcechat.ToolSend, json.RawMessage(`{"chat":"chat-none","text":"x"}`)).Blocked() {
		rt.Fatal("non-guest store error must not invent a target")
	}
	s.cover["guest_store_error"]++

	// Interruption notice: only exact channel client_msg_id anchors, latest or previous, and
	// no live non-recalled run owning the message on the same (machine, session).
	s.h.led.settingErr = nil
	for _, key := range formalKeys {
		for _, a := range formalAnchorEntries(st, key) {
			if a.Contribution == "" || a.ReplyTo == "" {
				continue
			}
			te := db.TurnExecution{Machine: key.machine, Session: key.session,
				ClientMsgID: channel.ClientMsgID(a.Contribution, a.ReplyTo)}
			want, ok := formalNotice(st, te)
			s.h.fh.appCalls, s.h.fh.appMethods, s.h.fh.appParams = 0, nil, nil
			s.h.led.channelRaw = raw
			s.h.comp.notifyInterruptedChannel(ctx, te)
			if ok {
				if s.h.fh.appCalls != 1 || s.h.fh.appParams[0]["channel"] != want.Contribution || s.h.fh.appParams[0]["reply_to"] != want.ReplyTo {
					rt.Fatalf("notice for %+v = calls %d params %v, want %s/%s", te, s.h.fh.appCalls, s.h.fh.appParams, want.Contribution, want.ReplyTo)
				}
				s.cover["notice_post"]++
			} else if s.h.fh.appCalls != 0 {
				rt.Fatalf("notice for %+v must be suppressed, got %v", te, s.h.fh.appParams)
			} else {
				s.cover["notice_suppress"]++
			}
		}
		nonChannel := []string{"", "3f2a9c1e-1111-4222-8333-444455556666", "cli-1", transcript.SystemTurnClientIDPrefix + "larkx-m1"}
		for _, id := range nonChannel {
			te := db.TurnExecution{Machine: key.machine, Session: key.session, ClientMsgID: id}
			s.h.fh.appCalls, s.h.fh.appMethods, s.h.fh.appParams = 0, nil, nil
			s.h.led.channelRaw = raw
			s.h.comp.notifyInterruptedChannel(ctx, te)
			if s.h.fh.appCalls != 0 {
				rt.Fatalf("non-channel turn %q posted a channel notice: %v", id, s.h.fh.appParams)
			}
			s.cover["non_channel_no_post"]++
		}
	}
}

func TestFormalGuardChannelNoticeStateMachine(t *testing.T) {
	sm := newFormalSM()
	rapid.Check(t, func(rt *rapid.T) {
		for range rapid.IntRange(8, 18).Draw(rt, "steps") {
			switch rapid.IntRange(0, 9).Draw(rt, "action") {
			case 0:
				sm.StartRun(rt)
			case 1:
				sm.FinishRun(rt)
			case 2:
				sm.HoldRun(rt)
			case 3:
				sm.AskAgainRun(rt)
			case 4:
				sm.RecallRun(rt)
			case 5:
				sm.ReceiptPending(rt)
			case 6:
				sm.FoldRun(rt)
			case 7:
				sm.UnfoldRun(rt)
			case 8:
				sm.AddAnchor(rt)
			case 9:
				if rapid.Bool().Draw(rt, "unbind") {
					sm.Unbind(rt)
				} else {
					sm.Restart(rt)
				}
			}
			sm.Check(rt)
		}
	})
	for _, key := range []string{"direct_block", "cross_topic_allow", "media_backfill", "strict_block",
		"guest_block", "guest_store_error", "notice_post", "notice_suppress", "non_channel_no_post", "restart"} {
		if sm.cover[key] == 0 {
			t.Fatalf("formal state machine did not cover %q: %v", key, sm.cover)
		}
	}
}
