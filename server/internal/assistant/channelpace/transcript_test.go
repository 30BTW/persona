package channelpace

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/histguard"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
)

type testPage struct {
	Items     []proto.Item `json:"items"`
	MoreAfter bool         `json:"more_after"`
	ToSeq     int          `json:"to_seq"`
	History   string       `json:"history"`
}

type tempErr struct{ msg string }

func (e tempErr) Error() string   { return e.msg }
func (e tempErr) Temporary() bool { return true }

// A turn that ended without words says why, when the conversation says; otherwise the plain line as before.
func TestEmptyAnswerSaysWhyItStopped(t *testing.T) {
	if got := EmptyAnswer("zh-Hans", "API 错误：overloaded"); got != "这一轮没有文字回答就停了：API 错误：overloaded" {
		t.Fatalf("with a reason: %q", got)
	}
	if got := EmptyAnswer("zh-Hans", " "); got != "（这一轮没有文字回答）" {
		t.Fatalf("without: %q", got)
	}
	if got := EmptyAnswer("en", "已中断"); !strings.Contains(got, "stopped without a text answer: 已中断") {
		t.Fatalf("en: %q", got)
	}
}

func TestReadTurnOrLiveRules(t *testing.T) {
	online := channel.Look{Exists: true, Online: true}
	for _, tc := range []struct {
		name      string
		look      channel.Look
		head      bool
		msgIDs    []string
		cached    []proto.Item
		live      []proto.Item
		liveErr   error
		wantLive  int
		wantFound bool
		wantAns   string
		wantErr   bool
	}{
		{
			name:   "live fallback finds exact msgID",
			look:   online,
			msgIDs: []string{"m1"},
			live: []proto.Item{
				{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "probe", ClientMsgID: "m1"},
				{ID: "a2", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "live reply"},
			},
			wantLive:  1,
			wantFound: true,
			wantAns:   "live reply",
		},
		{
			name:   "live fallback ignores probe without exact msgID",
			look:   online,
			msgIDs: []string{"m1"},
			live: []proto.Item{
				{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "probe", ClientMsgID: "other"},
				{ID: "a2", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "wrong reply"},
			},
			wantLive: 1,
		},
		{
			name:   "live fallback ignores empty client_msg_id even with matching probe",
			look:   online,
			msgIDs: []string{"m1"},
			live: []proto.Item{
				{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "probe"},
				{ID: "a2", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "wrong reply"},
			},
			wantLive: 1,
		},
		{
			name:   "offline skips live read",
			look:   channel.Look{Exists: true, Offline: true},
			msgIDs: []string{"m1"},
			live: []proto.Item{
				{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "probe", ClientMsgID: "m1"},
				{ID: "a2", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "live reply"},
			},
		},
		{
			name:   "missing session and offline device skips live read",
			look:   channel.Look{Exists: false, Online: false},
			msgIDs: []string{"m1"},
		},
		{
			name:   "empty msgIDs skips live read",
			look:   online,
			msgIDs: nil,
		},
		{
			name:   "head run skips live read",
			look:   online,
			head:   true,
			msgIDs: []string{"m1"},
		},
		{
			name:     "transient live error returned",
			look:     online,
			msgIDs:   []string{"m1"},
			liveErr:  tempErr{"boom"},
			wantLive: 1,
			wantErr:  true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			liveCalls := 0
			tr := NewTranscript(func(ctx context.Context, _ string, method string, _ any, out any) error {
				if method != assistantwire.DeviceSessionItems {
					return nil
				}
				var p testPage
				if histguard.LiveRead(ctx) {
					liveCalls++
					if tc.liveErr != nil {
						return tc.liveErr
					}
					p.Items = tc.live
				} else {
					p.Items = tc.cached
				}
				if n := len(p.Items); n > 0 {
					p.ToSeq = p.Items[n-1].Seq
				}
				b, _ := json.Marshal(p)
				return json.Unmarshal(b, out)
			}, "m", "s")
			r := &channel.Run{MsgIDs: tc.msgIDs, Probe: "probe", Head: tc.head, Started: time.Now()}
			rd, err := tr.ReadTurnOrLive(t.Context(), r, tc.look)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err=%v wantErr=%v", err, tc.wantErr)
			}
			if liveCalls != tc.wantLive || rd.Found != tc.wantFound || rd.Answer != tc.wantAns {
				t.Fatalf("liveCalls=%d rd=%+v", liveCalls, rd)
			}
		})
	}
}

func TestReadTurnOrLiveCrossGenerationPaginationRescans(t *testing.T) {
	liveCalls := 0
	livePages := []testPage{
		{Items: []proto.Item{{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "q", ClientMsgID: "m1"}}, MoreAfter: true, ToSeq: 1, History: "gen1"},
		{Items: []proto.Item{{ID: "a2", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "wrong gen2 reply"}}, MoreAfter: false, ToSeq: 2, History: "gen2"},
		{Items: []proto.Item{
			{ID: "u1b", Seq: 1, Role: "user", Kind: proto.KindText, Text: "q", ClientMsgID: "m1"},
			{ID: "a2b", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "right gen2 reply"},
		}, MoreAfter: false, ToSeq: 2, History: "gen2"},
	}
	tr := NewTranscript(func(ctx context.Context, _ string, method string, _ any, out any) error {
		if method != assistantwire.DeviceSessionItems {
			return nil
		}
		var p testPage
		if histguard.LiveRead(ctx) {
			if liveCalls < len(livePages) {
				p = livePages[liveCalls]
			}
			liveCalls++
		} else {
			p.History = "gen1"
		}
		b, _ := json.Marshal(p)
		return json.Unmarshal(b, out)
	}, "m", "s")
	r := &channel.Run{MsgIDs: []string{"m1"}, Probe: "q", Base: 0, BaseHistory: "gen1"}
	rd, err := tr.ReadTurnOrLive(t.Context(), r, channel.Look{Exists: true, Online: true})
	if err != nil || !rd.Found || !rd.Rescanned || rd.Answer != "right gen2 reply" || liveCalls != 3 {
		t.Fatalf("rd=%+v err=%v liveCalls=%d", rd, err, liveCalls)
	}
}

func TestReadReceiptOrLiveRules(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	completed := []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "q", ClientMsgID: "m1"},
		{ID: "a2", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "live receipt answer"},
		{ID: "d3", Seq: 3, Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{UserItemID: "u1", DurationMS: 120}},
	}
	for _, tc := range []struct {
		name     string
		look     channel.Look
		deadline bool
		msgIDs   []string
		cached   []proto.Item
		live     []proto.Item
		liveErr  error
		wantLive int
		wantNil  bool
		wantAns  string
		wantEnd  channel.End
		wantErr  bool
	}{
		{
			name:     "saved hit skips live",
			look:     channel.Look{Now: now, Exists: true, Online: true},
			deadline: true,
			msgIDs:   []string{"m1"},
			cached:   completed,
			wantLive: 0,
			wantAns:  "live receipt answer",
		},
		{
			name:     "deadline saved miss recovers live exact msgID",
			look:     channel.Look{Now: now, Exists: true, Online: true},
			deadline: true,
			msgIDs:   []string{"m1"},
			live:     completed,
			wantLive: 1,
			wantAns:  "live receipt answer",
		},
		{
			name:     "offline receipt skips live",
			look:     channel.Look{Now: now, Exists: true, Offline: true},
			deadline: true,
			msgIDs:   []string{"m1"},
			live:     completed,
			wantEnd:  channel.EndOffline,
		},
		{
			name:     "missing session and offline device skips live",
			look:     channel.Look{Now: now, Exists: false, Online: false},
			deadline: true,
			msgIDs:   []string{"m1"},
			live:     completed,
			wantEnd:  channel.EndOffline,
		},
		{
			name:     "empty msgIDs skips live",
			look:     channel.Look{Now: now, Exists: true, Online: true},
			deadline: true,
			msgIDs:   nil,
			wantEnd:  channel.EndGaveUp,
		},
		{
			name:     "transient live error at deadline defers",
			look:     channel.Look{Now: now, Exists: true, Online: true},
			deadline: true,
			msgIDs:   []string{"m1"},
			liveErr:  tempErr{"temporary"},
			wantLive: 1,
			wantNil:  true,
			wantErr:  true,
		},
		{
			name:     "context deadline exceeded at deadline defers",
			look:     channel.Look{Now: now, Exists: true, Online: true},
			deadline: true,
			msgIDs:   []string{"m1"},
			liveErr:  context.DeadlineExceeded,
			wantLive: 1,
			wantNil:  true,
			wantErr:  true,
		},
		{
			name:     "permanent live error at deadline terminates",
			look:     channel.Look{Now: now, Exists: true, Online: true},
			deadline: true,
			msgIDs:   []string{"m1"},
			liveErr:  errors.New("permission denied"),
			wantLive: 1,
			wantEnd:  channel.EndGaveUp,
			wantErr:  true,
		},
		{
			name:     "transient live error before deadline defers",
			look:     channel.Look{Now: now, Exists: true, Online: true},
			deadline: false,
			msgIDs:   []string{"m1"},
			liveErr:  errors.New("temporary"),
			wantLive: 1,
			wantNil:  true,
			wantErr:  true,
		},
		{
			name:     "EndGone is not deferred by live read",
			look:     channel.Look{Now: now, Exists: false, Online: true},
			deadline: true,
			msgIDs:   []string{"m1"},
			liveErr:  tempErr{"should not be called"},
			wantLive: 0,
			wantEnd:  channel.EndGone,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			liveCalls := 0
			tr := NewTranscript(func(ctx context.Context, _ string, method string, _ any, out any) error {
				if method != assistantwire.DeviceSessionItems {
					return nil
				}
				var p testPage
				if histguard.LiveRead(ctx) {
					liveCalls++
					if tc.liveErr != nil {
						return tc.liveErr
					}
					p.Items = tc.live
					p.History = "gen2"
				} else {
					p.Items = tc.cached
					p.History = "gen1"
				}
				if n := len(p.Items); n > 0 {
					p.ToSeq = p.Items[n-1].Seq
				}
				b, _ := json.Marshal(p)
				return json.Unmarshal(b, out)
			}, "m", "s")
			started := now.Add(-time.Minute)
			if tc.deadline {
				started = now.Add(-channel.RunMost - time.Second)
			}
			r := channel.Run{MsgIDs: tc.msgIDs, Probe: "q", Base: 0, BaseHistory: "gen1", Started: started, Seen: true, ReceiptPending: true}
			if tc.name == "EndGone is not deferred by live read" {
				r.Started = now.Add(-channel.MissingAfter - time.Second)
			}
			step := r.Check(tc.look)
			res, err := tr.ReadReceiptOrLive(t.Context(), r, tc.look, step, func() bool { return true })
			if (err != nil) != tc.wantErr {
				t.Fatalf("err=%v wantErr=%v", err, tc.wantErr)
			}
			if liveCalls != tc.wantLive {
				t.Fatalf("liveCalls=%d want=%d", liveCalls, tc.wantLive)
			}
			if tc.wantNil {
				if res != nil {
					t.Fatalf("res=%+v want nil", res)
				}
				return
			}
			if res == nil || res.Answer != tc.wantAns || res.End != tc.wantEnd {
				t.Fatalf("res=%+v wantAns=%q wantEnd=%q", res, tc.wantAns, tc.wantEnd)
			}
		})
	}
}

func TestReadReceiptOrLiveRetryAndHistoryEdgeCases(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	look := channel.Look{Now: now, Exists: true, Online: true}
	started := now.Add(-channel.RunMost - time.Second)
	completed := []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "q", ClientMsgID: "m1"},
		{ID: "a2", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "recovered answer"},
		{ID: "d3", Seq: 3, Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{UserItemID: "u1", DurationMS: 120}},
	}

	t.Run("consecutive transient errors recover within budget", func(t *testing.T) {
		attempt, retries := 0, 0
		tr := NewTranscript(func(ctx context.Context, _ string, method string, _ any, out any) error {
			if method != assistantwire.DeviceSessionItems {
				return nil
			}
			var p testPage
			if histguard.LiveRead(ctx) {
				attempt++
				if attempt <= 2 {
					return tempErr{"temporary"}
				}
				p = testPage{Items: completed, ToSeq: 3, History: "gen2"}
			} else {
				p = testPage{History: "gen1"}
			}
			b, _ := json.Marshal(p)
			return json.Unmarshal(b, out)
		}, "m", "s")
		r := channel.Run{MsgIDs: []string{"m1"}, Probe: "q", BaseHistory: "gen1", Started: started, Seen: true, ReceiptPending: true}
		step := r.Check(look)
		retry := func() bool {
			if retries >= 2 {
				return false
			}
			retries++
			return true
		}
		for i := range 2 {
			res, err := tr.ReadReceiptOrLive(t.Context(), r, look, step, retry)
			if res != nil || err == nil {
				t.Fatalf("attempt %d: res=%+v err=%v, want deferred", i+1, res, err)
			}
		}
		res, err := tr.ReadReceiptOrLive(t.Context(), r, look, step, retry)
		if err != nil || res == nil || res.Answer != "recovered answer" || retries != 2 {
			t.Fatalf("final: res=%+v err=%v retries=%d", res, err, retries)
		}
	})

	t.Run("consecutive transient errors terminate when budget exhausted", func(t *testing.T) {
		retries := 0
		tr := NewTranscript(func(ctx context.Context, _ string, method string, _ any, out any) error {
			if method != assistantwire.DeviceSessionItems {
				return nil
			}
			if histguard.LiveRead(ctx) {
				return tempErr{"still failing"}
			}
			b, _ := json.Marshal(testPage{History: "gen1"})
			return json.Unmarshal(b, out)
		}, "m", "s")
		r := channel.Run{MsgIDs: []string{"m1"}, Probe: "q", BaseHistory: "gen1", Started: started, Seen: true, ReceiptPending: true}
		step := r.Check(look)
		retry := func() bool {
			if retries >= DeadlineReceiptRetries {
				return false
			}
			retries++
			return true
		}
		for range DeadlineReceiptRetries {
			res, err := tr.ReadReceiptOrLive(t.Context(), r, look, step, retry)
			if res != nil || err == nil {
				t.Fatalf("expected deferred while budget remains: res=%+v err=%v", res, err)
			}
		}
		res, err := tr.ReadReceiptOrLive(t.Context(), r, look, step, retry)
		if err == nil || res == nil || res.End != channel.EndGaveUp {
			t.Fatalf("expected terminal EndGaveUp after budget exhausted: res=%+v err=%v", res, err)
		}
	})

	t.Run("cached ErrHistoryChanged falls back to live and defers on double change", func(t *testing.T) {
		cachedPages := []testPage{
			{Items: []proto.Item{{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "q", ClientMsgID: "m1"}}, MoreAfter: true, ToSeq: 1, History: "gen1"},
			{Items: []proto.Item{{ID: "a2", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "bad"}}, MoreAfter: false, ToSeq: 2, History: "gen2"},
			{Items: []proto.Item{{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "q", ClientMsgID: "m1"}}, MoreAfter: true, ToSeq: 1, History: "gen2"},
			{Items: []proto.Item{{ID: "a2", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "bad2"}}, MoreAfter: false, ToSeq: 2, History: "gen3"},
		}
		cIdx := 0
		tr := NewTranscript(func(ctx context.Context, _ string, method string, _ any, out any) error {
			if method != assistantwire.DeviceSessionItems {
				return nil
			}
			var p testPage
			if histguard.LiveRead(ctx) {
				p = testPage{Items: completed, ToSeq: 3, History: "gen3"}
			} else if cIdx < len(cachedPages) {
				p = cachedPages[cIdx]
				cIdx++
			}
			b, _ := json.Marshal(p)
			return json.Unmarshal(b, out)
		}, "m", "s")
		r := channel.Run{MsgIDs: []string{"m1"}, Probe: "q", BaseHistory: "gen1", Started: started, Seen: true, ReceiptPending: true}
		step := r.Check(look)
		res, err := tr.ReadReceiptOrLive(t.Context(), r, look, step, func() bool { return true })
		if err != nil || res == nil || res.Answer != "recovered answer" {
			t.Fatalf("expected live recovery after cached ErrHistoryChanged: res=%+v err=%v", res, err)
		}

		// When live also keeps changing generation, defer instead of returning not_delivered while budget remains.
		cIdx = 0
		lIdx := 0
		tr2 := NewTranscript(func(ctx context.Context, _ string, method string, _ any, out any) error {
			if method != assistantwire.DeviceSessionItems {
				return nil
			}
			var p testPage
			if histguard.LiveRead(ctx) {
				p = cachedPages[lIdx%len(cachedPages)]
				lIdx++
			} else {
				p = cachedPages[cIdx%len(cachedPages)]
				cIdx++
			}
			b, _ := json.Marshal(p)
			return json.Unmarshal(b, out)
		}, "m", "s")
		res, err = tr2.ReadReceiptOrLive(t.Context(), r, look, step, func() bool { return true })
		if res != nil || !errors.Is(err, channel.ErrHistoryChanged) {
			t.Fatalf("expected deferred ErrHistoryChanged: res=%+v err=%v", res, err)
		}
	})
}
