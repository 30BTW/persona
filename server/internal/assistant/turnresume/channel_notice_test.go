package turnresume

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestAnchorKey(t *testing.T) {
	if got := anchorKey("m1", "s1"); got != "m1/s1" {
		t.Fatalf("anchor key = %q", got)
	}
	if got := anchorKey("m/1", "s 1%"); got != url.PathEscape("m/1")+"/"+url.PathEscape("s 1%") {
		t.Fatalf("escaped anchor key = %q", got)
	}
}

// The continuation id prefix is shared with the channel read layer so an
// ordinary tooled resume is treated as the same channel turn.
func TestContinuationPrefixMatchesChannelContract(t *testing.T) {
	if !transcript.IsAutoResumeContinuationID(transcript.AutoResumeClientIDPrefix + "tok") {
		t.Fatal("turn-resume id must be recognized")
	}
	if transcript.IsAutoResumeContinuationID("larkx-123") {
		t.Fatal("channel id must not be treated as a resume continuation")
	}
}

func runNotice(t *testing.T, raw json.RawMessage, settingErr error, te db.TurnExecution) *fakeTurnHost {
	t.Helper()
	h := newResumeHarness()
	h.led.channelRaw = raw
	h.led.settingErr = settingErr
	h.comp.notifyInterruptedChannel(context.Background(), te)
	return h.fh
}

func anchorFor(contribution, replyTo string, seq int64) channelAnchor {
	return channelAnchor{Contribution: contribution, ReplyTo: replyTo, Sequence: seq}
}

func TestInterruptedChannelNoticeMatrix(t *testing.T) {
	larkx := channel.ClientMsgID("larkx", "msg-1")
	appID := "3f2a9c1e-1111-4222-8333-444455556666"
	baseState := func(runs []channelRun, latest channelAnchor, previous ...channelAnchor) json.RawMessage {
		latest.Previous = previous
		raw, err := json.Marshal(channelState{
			Runs:          runs,
			ChannelAnchor: map[string]channelAnchor{anchorKey("m1", "s1"): latest},
		})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	owning := channelRun{MachineID: "m1", SessionID: "s1", Channel: "larkx", ReplyTo: "msg-1", MsgIDs: []string{larkx}}

	cases := []struct {
		name       string
		raw        json.RawMessage
		settingErr error
		te         db.TurnExecution
		wantPost   bool
		wantCh     string
		wantReply  string
	}{
		{name: "latest larkx anchor", raw: baseState(nil, anchorFor("larkx", "msg-1", 2)), te: db.TurnExecution{Machine: "m1", Session: "s1", ClientMsgID: larkx}, wantPost: true, wantCh: "larkx", wantReply: "msg-1"},
		{name: "previous larkx anchor", raw: baseState(nil, anchorFor("larkx", "msg-new", 2), anchorFor("larkx", "msg-1", 1)), te: db.TurnExecution{Machine: "m1", Session: "s1", ClientMsgID: larkx}, wantPost: true, wantCh: "larkx", wantReply: "msg-1"},
		{name: "shared previous different contribution", raw: baseState(nil, anchorFor("feishu", "msg-1", 2), anchorFor("larkx", "msg-1", 1)), te: db.TurnExecution{Machine: "m1", Session: "s1", ClientMsgID: larkx}, wantPost: true, wantCh: "larkx", wantReply: "msg-1"},
		{name: "feishu anchor", raw: baseState(nil, anchorFor("feishu", "msg-f", 1)), te: db.TurnExecution{Machine: "m1", Session: "s1", ClientMsgID: channel.ClientMsgID("feishu", "msg-f")}, wantPost: true, wantCh: "feishu", wantReply: "msg-f"},
		{name: "empty client msg id never posts", raw: baseState(nil, anchorFor("larkx", "msg-1", 1)), te: db.TurnExecution{Machine: "m1", Session: "s1"}, wantPost: false},
		{name: "app turn never posts", raw: baseState(nil, anchorFor("larkx", "msg-1", 1)), te: db.TurnExecution{Machine: "m1", Session: "s1", ClientMsgID: appID}, wantPost: false},
		{name: "web/cli style id never posts", raw: baseState(nil, anchorFor("larkx", "msg-1", 1)), te: db.TurnExecution{Machine: "m1", Session: "s1", ClientMsgID: "cli-abc"}, wantPost: false},
		{name: "system turn never posts", raw: baseState(nil, anchorFor("larkx", "msg-1", 1)), te: db.TurnExecution{Machine: "m1", Session: "s1", ClientMsgID: transcript.SystemTurnClientIDPrefix + "msg-1"}, wantPost: false},
		{name: "channel turn with no anchor match", raw: baseState(nil, anchorFor("larkx", "msg-other", 1)), te: db.TurnExecution{Machine: "m1", Session: "s1", ClientMsgID: larkx}, wantPost: false},
		{name: "live owning run suppresses", raw: baseState([]channelRun{owning}, anchorFor("larkx", "msg-1", 1)), te: db.TurnExecution{Machine: "m1", Session: "s1", ClientMsgID: larkx}, wantPost: false},
		{name: "live run by MsgIDs suppresses", raw: baseState([]channelRun{{MachineID: "m1", SessionID: "s1", Channel: "larkx", MsgIDs: []string{larkx}}}, anchorFor("larkx", "msg-1", 1)), te: db.TurnExecution{Machine: "m1", Session: "s1", ClientMsgID: larkx}, wantPost: false},
		{name: "live run by folded reply suppresses", raw: baseState([]channelRun{{MachineID: "m1", SessionID: "s1", Channel: "larkx", ReplyTo: "msg-2", Folded: []channel.Folded{{ReplyTo: "msg-1"}}}}, anchorFor("larkx", "msg-1", 1)), te: db.TurnExecution{Machine: "m1", Session: "s1", ClientMsgID: larkx}, wantPost: false},
		{name: "receipt pending live run suppresses", raw: baseState([]channelRun{{MachineID: "m1", SessionID: "s1", Channel: "larkx", ReplyTo: "msg-1", ReceiptPending: true}}, anchorFor("larkx", "msg-1", 1)), te: db.TurnExecution{Machine: "m1", Session: "s1", ClientMsgID: larkx}, wantPost: false},
		{name: "held live run suppresses", raw: baseState([]channelRun{{MachineID: "m1", SessionID: "s1", Channel: "larkx", ReplyTo: "msg-1", Held: true}}, anchorFor("larkx", "msg-1", 1)), te: db.TurnExecution{Machine: "m1", Session: "s1", ClientMsgID: larkx}, wantPost: false},
		{name: "recalled run does not suppress", raw: baseState([]channelRun{{MachineID: "m1", SessionID: "s1", Channel: "larkx", ReplyTo: "msg-1", Recalled: true}}, anchorFor("larkx", "msg-1", 1)), te: db.TurnExecution{Machine: "m1", Session: "s1", ClientMsgID: larkx}, wantPost: true, wantCh: "larkx", wantReply: "msg-1"},
		{name: "other machine run does not suppress", raw: baseState([]channelRun{{MachineID: "m2", SessionID: "s1", Channel: "larkx", ReplyTo: "msg-1"}}, anchorFor("larkx", "msg-1", 1)), te: db.TurnExecution{Machine: "m1", Session: "s1", ClientMsgID: larkx}, wantPost: true, wantCh: "larkx", wantReply: "msg-1"},
		{name: "other session run does not suppress", raw: baseState([]channelRun{{MachineID: "m1", SessionID: "s2", Channel: "larkx", ReplyTo: "msg-1"}}, anchorFor("larkx", "msg-1", 1)), te: db.TurnExecution{Machine: "m1", Session: "s1", ClientMsgID: larkx}, wantPost: true, wantCh: "larkx", wantReply: "msg-1"},
		{name: "other channel run does not suppress", raw: baseState([]channelRun{{MachineID: "m1", SessionID: "s1", Channel: "feishu", ReplyTo: "msg-1"}}, anchorFor("larkx", "msg-1", 1)), te: db.TurnExecution{Machine: "m1", Session: "s1", ClientMsgID: larkx}, wantPost: true, wantCh: "larkx", wantReply: "msg-1"},
		{name: "other message run does not suppress", raw: baseState([]channelRun{{MachineID: "m1", SessionID: "s1", Channel: "larkx", ReplyTo: "msg-2", MsgIDs: []string{"larkx-msg-2"}}}, anchorFor("larkx", "msg-1", 1)), te: db.TurnExecution{Machine: "m1", Session: "s1", ClientMsgID: larkx}, wantPost: true, wantCh: "larkx", wantReply: "msg-1"},
		{name: "store error posts nothing", raw: baseState(nil, anchorFor("larkx", "msg-1", 1)), settingErr: errors.New("unavailable"), te: db.TurnExecution{Machine: "m1", Session: "s1", ClientMsgID: larkx}, wantPost: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host := runNotice(t, tc.raw, tc.settingErr, tc.te)
			if tc.wantPost {
				if host.appCalls != 1 || len(host.appParams) != 1 || len(host.appMethods) != 1 {
					t.Fatalf("want one notice, got calls=%d params=%v", host.appCalls, host.appParams)
				}
				p := host.appParams[0]
				if host.appMethods[0] != assistantwire.ChannelsSend || p["channel"] != tc.wantCh || p["reply_to"] != tc.wantReply || p["kind"] != "answer" {
					t.Fatalf("notice params = %v method=%q", p, host.appMethods[0])
				}
				if text, _ := p["text"].(string); text == "" {
					t.Fatal("notice text must not be empty")
				}
				if ref, _ := p["ref"].(string); ref != "turn-interrupted-"+tc.wantCh+"-"+tc.wantReply {
					t.Fatalf("notice ref = %q", ref)
				}
			} else if host.appCalls != 0 {
				t.Fatalf("notice must be suppressed, got %v", host.appParams)
			}
		})
	}
}

func TestInterruptedChannelNoticeEscapedAndLegacyAnchorKeys(t *testing.T) {
	te := db.TurnExecution{Machine: "m/1", Session: "s 1%", ClientMsgID: channel.ClientMsgID("larkx", "msg-esc")}
	escaped := map[string]channelAnchor{
		"m%2F1/s%201%25": anchorFor("larkx", "msg-esc", 1),
	}
	raw, _ := json.Marshal(channelState{ChannelAnchor: escaped})
	host := runNotice(t, raw, nil, te)
	if host.appCalls != 1 || host.appParams[0]["reply_to"] != "msg-esc" {
		t.Fatalf("escaped key must resolve: calls=%d params=%v", host.appCalls, host.appParams)
	}
	legacy := map[string]channelAnchor{
		"m/1/s 1%": anchorFor("larkx", "msg-esc", 1),
	}
	raw, _ = json.Marshal(channelState{ChannelAnchor: legacy})
	host = runNotice(t, raw, nil, te)
	if host.appCalls != 1 || host.appParams[0]["reply_to"] != "msg-esc" {
		t.Fatalf("raw legacy key must resolve: calls=%d params=%v", host.appCalls, host.appParams)
	}
}
