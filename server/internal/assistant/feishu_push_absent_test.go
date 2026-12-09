//go:build !assistant_shard || assistant_channels_ext

package assistant

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/pushgrade"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
)

// Every push entry point with the lark module absent or switched off (#13404, open question 2): nil, and notify_user's
// copy report says skipped for the Feishu copy.
func TestFeishuPushesAreSkippedWithoutTheLarkModule(t *testing.T) {
	s := serviceWithLarkOff(t)
	ctx := context.Background()

	r := newCopyReport(1)
	if err := s.feishuPushTold(ctx, "m1", "s1", "title", "body", "", r); err != nil {
		t.Fatalf("pushTold: %v", err)
	}
	copies := r.wait(time.Second)
	if len(copies) != 1 || copies[0].channel != channel.Feishu || copies[0].state != copySkipped {
		t.Fatalf("copies %+v, want one skipped Feishu copy", copies)
	}
	if err := (recordingHost{s: s}).FeishuPushKeyed(ctx, "m1", "s1", "title", "body", "key"); err != nil {
		t.Fatalf("recording push would retry: %v", err)
	}
	s.feishuPush("m1", "s1", "title", "body")
	remind := time.Now().Add(time.Minute)
	done := make(chan struct{})
	go func() {
		defer close(done)
		sendTestLarkReminder(s, "m1", "s1", "title", "body", Todo{ID: "todo_1", RemindAt: &remind})
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the reminder keeps trying")
	}
	s.feishuAgentDone("m1", proto.Session{SessionID: "s2"}, "head", "text", "place", false)
	s.feishuMirror(ctx, "m1", "s1")
}

// A skipped copy is not told in notify_user's answer: a hub without Feishu answers as with no copy at all.
func TestNotifyAnswerLeavesOutSkippedCopies(t *testing.T) {
	devices := 1
	res := NotifyResult{OK: true, Devices: &devices}
	skipped := []pushgrade.Copy{{Channel: channel.Feishu, State: pushgrade.CopySkipped}}
	if got, want := pushgrade.AnswerText("en", res, skipped), pushgrade.AnswerText("en", res, nil); got != want {
		t.Fatalf("%q, want %q", got, want)
	}
	zero := 0
	res = NotifyResult{OK: true, Devices: &zero, Reason: "no_device"}
	if got, want := pushgrade.AnswerText("en", res, skipped), pushgrade.AnswerText("en", res, nil); got != want {
		t.Fatalf("%q, want %q", got, want)
	}
}

// With the module on, a bot that is not ready is still no skipped copy: it keeps what it did.
func TestFeishuPushWithTheModuleOnIsNotSkipped(t *testing.T) {
	needsLarkLayer(t)
	s := newTestService(t, newFakeHub())
	r := newCopyReport(1)
	_ = s.feishuPushTold(context.Background(), "m1", "s1", "title", "body", "", r)
	for _, c := range r.wait(time.Second) {
		if c.state == copySkipped {
			t.Fatalf("skipped with the module on: %+v", c)
		}
	}
}
