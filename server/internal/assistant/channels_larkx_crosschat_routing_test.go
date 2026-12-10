package assistant

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
)

// Two bare larkx direct-chat messages with distinct inbound ids reproduce the 2026-12 cross-chat routing incident:
// the larkx plugin hands /agent messages to the hub without any chat identity, only the inbound message id (and an
// optional group thread) travels on channel.receive. Two rapid /agent turns in different direct chats therefore
// looked like one reply destination to the old fold guard, and the later run's ReplyTo carried the first answer
// into the wrong chat. The ids below are placeholders; only their distinctness matters.
const (
	larkxInboundD = "7000000000000000001" // /agent in one direct chat
	larkxInboundE = "7000000000000000002" // /agent in another direct chat
)

// larkxCrossChatService builds the threaded IM channel fixture with the production channel id "larkx" instead of
// the generic "examplechat", so the run id/ref matches the real sends key (channel:larkx_<inbound id>:<base>).
func larkxCrossChatService(t *testing.T, threads bool) (*Service, *fakeHub) {
	t.Helper()
	s, f, _ := threadsChannelService(t, threads)
	f.answerApp(AppChannels, ChannelsList, func(json.RawMessage) (any, error) {
		return map[string]any{"channels": []channel.View{{
			ID: "larkx", Name: "飞书 /agent", Kind: channel.KindIM, Source: channel.SourcePlugin,
			Installed: true, State: channel.StateConnected,
			Capabilities: channel.Capabilities{Format: channel.FormatPlain, MaxText: 4000, Asks: channel.AsksNone,
				Threads: threads, Push: true},
		}}}, nil
	})
	s.forgetChannelList()
	return s, f
}

// assertLarkxRefBoundTo reports whether ref is the run ref built for inbound id: "<channel>_<id>:<base>".
func assertLarkxRefBoundTo(t *testing.T, ref, channelID, inboundID string) {
	t.Helper()
	prefix := channelID + "_" + inboundID + ":"
	if !strings.HasPrefix(ref, prefix) {
		t.Fatalf("ref %q is not bound to inbound %s (want prefix %q)", ref, inboundID, prefix)
	}
}

// TestLarkxBareDMDifferentChatsRouteIndependently reproduces the incident shape: two bare larkx direct-chat /agent
// messages (no Chat/ChatID/ChatKind on the wire) arrive in quick succession on one channel while the first turn is
// still running. They must stay two runs and their answers must be sent back under their own inbound message ids.
func TestLarkxBareDMDifferentChatsRouteIndependently(t *testing.T) {
	s, f := larkxCrossChatService(t, true)
	msgD := channel.Message{ID: larkxInboundD, Text: "总结昨天的信息"}
	msgE := channel.Message{ID: larkxInboundE, Text: "总结这个feature-map quick start 是做什么的"}
	if err := s.channelForward(t.Context(), "larkx", msgD); err != nil {
		t.Fatal(err)
	}
	if err := s.channelForward(t.Context(), "larkx", msgE); err != nil {
		t.Fatal(err)
	}

	runs := s.channelRuns("larkx")
	if len(runs) != 2 {
		t.Fatalf("bare larkx DM messages from different chats were folded: %+v", runs)
	}
	byReply := map[string]channel.Run{}
	for _, r := range runs {
		if r.ReplyTo == "" {
			t.Fatalf("run %s lost its ReplyTo", r.ID)
		}
		byReply[r.ReplyTo] = r
		if got := r.Ext["reply_scope"]; got != "message:"+r.ReplyTo {
			t.Fatalf("run %s reply_scope = %q, want message:%s", r.ID, got, r.ReplyTo)
		}
	}
	for _, id := range []string{larkxInboundD, larkxInboundE} {
		r, ok := byReply[id]
		if !ok {
			t.Fatalf("no run bound to inbound %s: %+v", id, runs)
		}
		if want := "larkx_" + id; r.ID != want {
			t.Fatalf("run id for %s = %q, want %q", id, r.ID, want)
		}
	}
	for _, r := range runs {
		waitUntil(t, func() bool { _, live := s.channelRunByID(r.ID); return live != nil })
	}

	// The node echoes the client_msg_id on the user items, and each turn ends with its own answer.
	f.setItems(
		proto.Item{Seq: 1, Role: "user", Kind: proto.KindText, Text: msgD.Text,
			ClientMsgID: channel.ClientMsgID("larkx", msgD.ID)},
		proto.Item{Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "D-ANSWER-1208-SUMMARY"},
		proto.Item{Seq: 3, Role: "user", Kind: proto.KindText, Text: msgE.Text,
			ClientMsgID: channel.ClientMsgID("larkx", msgE.ID)},
		proto.Item{Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "E-ANSWER-FEATUREMAP"},
	)
	s.channelTurnEnded(t.Context(), "server", "m1")
	waitUntil(t, func() bool { return len(f.appParams(AppChannels, ChannelsSend)) == 2 })
	waitUntil(t, func() bool { return len(s.channelRuns("larkx")) == 0 })

	replies := f.appParams(AppChannels, ChannelsSend)
	if len(replies) != 2 {
		t.Fatalf("want 2 channel.send calls, got %d: %+v", len(replies), replies)
	}
	got := map[string]map[string]any{}
	for _, p := range replies {
		replyTo, _ := p["reply_to"].(string)
		got[replyTo] = p
		if p["kind"] != channel.OutAnswer {
			t.Errorf("send for %s kind = %v, want %q", replyTo, p["kind"], channel.OutAnswer)
		}
	}
	want := map[string]string{
		larkxInboundD: "D-ANSWER-1208-SUMMARY",
		larkxInboundE: "E-ANSWER-FEATUREMAP",
	}
	for id, text := range want {
		p, ok := got[id]
		if !ok {
			t.Fatalf("missing reply bound to inbound %s; replies=%+v", id, replies)
		}
		if p["text"] != text {
			t.Fatalf("answer for %s = %q, want %q (cross-chat routing)", id, p["text"], text)
		}
		assertLarkxRefBoundTo(t, p["ref"].(string), "larkx", id)
	}
}

// TestLarkxBareDMRealProjectionOrder covers the production transcript shape: the manager projection stores the
// rendered user item without client_msg_id, and the queued second input is appended only after the first answer.
// Answer extraction then anchors each run by its probe and the turn boundary, not by an echoed id.
func TestLarkxBareDMRealProjectionOrder(t *testing.T) {
	s, f := larkxCrossChatService(t, true)
	msgD := channel.Message{ID: larkxInboundD, Text: "总结昨天的信息"}
	msgE := channel.Message{ID: larkxInboundE, Text: "总结这个feature-map quick start 是做什么的"}
	if err := s.channelForward(t.Context(), "larkx", msgD); err != nil {
		t.Fatal(err)
	}
	if err := s.channelForward(t.Context(), "larkx", msgE); err != nil {
		t.Fatal(err)
	}
	if runs := s.channelRuns("larkx"); len(runs) != 2 {
		t.Fatalf("real-shape messages were folded: %+v", runs)
	}

	// Rendered ChannelMessage wrapper (the probe text appears inside it), no client_msg_id, clean turn order.
	f.setItems(
		proto.Item{Seq: 1, Role: "user", Kind: proto.KindText,
			Text: "<persona-context kind=\"context\" title=\"飞书 /agent\">\n" + msgD.Text},
		proto.Item{Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "D-ANSWER-1208-SUMMARY"},
		proto.Item{Seq: 3, Role: "user", Kind: proto.KindText,
			Text: "<persona-context kind=\"context\" title=\"飞书 /agent\">\n" + msgE.Text},
		proto.Item{Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "E-ANSWER-FEATUREMAP"},
	)
	s.channelTurnEnded(t.Context(), "server", "m1")
	waitUntil(t, func() bool { return len(f.appParams(AppChannels, ChannelsSend)) == 2 })

	replies := f.appParams(AppChannels, ChannelsSend)
	if len(replies) != 2 {
		t.Fatalf("want 2 replies, got %d: %+v", len(replies), replies)
	}
	gotText := map[string]string{}
	for _, p := range replies {
		replyTo, _ := p["reply_to"].(string)
		text, _ := p["text"].(string)
		gotText[replyTo] = text
		assertLarkxRefBoundTo(t, p["ref"].(string), "larkx", replyTo)
	}
	if gotText[larkxInboundD] != "D-ANSWER-1208-SUMMARY" {
		t.Errorf("D reply = %q, want D answer", gotText[larkxInboundD])
	}
	if gotText[larkxInboundE] != "E-ANSWER-FEATUREMAP" {
		t.Errorf("E reply = %q, want E answer", gotText[larkxInboundE])
	}
}

// TestLarkxBareDMSameDestinationFolds pins the other half of the model: the regression guard must not ban folding
// outright. Two messages that really share a reply destination still merge into one run and one answer.
func TestLarkxBareDMSameDestinationFolds(t *testing.T) {
	t.Run("legacy non-thread channel folds bare messages", func(t *testing.T) {
		s, _, _ := threadsChannelService(t, false)
		if err := s.channelForward(t.Context(), "examplechat", channel.Message{ID: "m1", Text: "first"}); err != nil {
			t.Fatal(err)
		}
		if err := s.channelForward(t.Context(), "examplechat", channel.Message{ID: "m2", Text: "second"}); err != nil {
			t.Fatal(err)
		}
		runs := s.channelRuns("examplechat")
		if len(runs) != 1 {
			t.Fatalf("same destination must fold, got %d runs: %+v", len(runs), runs)
		}
		r := runs[0]
		if r.ReplyTo != "m2" || r.ID != "examplechat_m2" {
			t.Fatalf("fold owner = id %s reply %s, want examplechat_m2/m2", r.ID, r.ReplyTo)
		}
		if len(r.Folded) != 1 || r.Folded[0].ReplyTo != "m1" {
			t.Fatalf("folded list = %+v, want m1", r.Folded)
		}
	})

	t.Run("shared external thread folds on a thread-capable channel", func(t *testing.T) {
		s, _, _ := threadsChannelService(t, true)
		// In the admission flow the first delivered turn commits the thread-to-conversation binding before the next
		// receipt is delivered; seed it here so both forwards route to the same session.
		if !s.seedThreadBinding("examplechat", "chat:root", "server", "m1") {
			t.Fatal("could not seed the shared thread binding")
		}
		msg := func(id string) channel.Message {
			return channel.Message{ID: id, Text: id, Thread: "chat:root"}
		}
		if err := s.channelForward(t.Context(), "examplechat", msg("t1")); err != nil {
			t.Fatal(err)
		}
		if err := s.channelForward(t.Context(), "examplechat", msg("t2")); err != nil {
			t.Fatal(err)
		}
		runs := s.channelRuns("examplechat")
		if len(runs) != 1 {
			t.Fatalf("shared thread must fold, got %d runs: %+v", len(runs), runs)
		}
		r := runs[0]
		if r.ReplyTo != "t2" || len(r.Folded) != 1 || r.Folded[0].ReplyTo != "t1" {
			t.Fatalf("shared-thread fold wrong: owner=%s reply=%s folded=%+v", r.ID, r.ReplyTo, r.Folded)
		}
	})
}
