package assistantrecovery

import (
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agyinput"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestStreamStatus(t *testing.T) {
	for id := 400; id <= 599; id++ {
		text := fmt.Sprintf("stream error: stream ID %d; INTERNAL_ERROR", id)
		if RecoverableError(true, text, false) || modelpool.CodexLimitCode("", text) != "" || Reason(text) == proto.ModelRecoveryReasonRateLimit {
			t.Errorf("unexpected model switch or throttling for %s", text)
		}
	}
	now := time.Now()
	retry := func(s string) bool {
		run := &proto.Compaction{State: proto.CompactionFailed, StartedAt: now, FinishedAt: &now, Error: s}
		return record.RetryEligible(false, now, run, now.Add(record.RetryDelay))
	}
	rapid.Check(t, func(t *rapid.T) {
		id := rapid.IntRange(400, 599).Draw(t, "id")
		code := rapid.IntRange(400, 599).Draw(t, "status")
		status := fmt.Sprintf("HTTP %d", code)
		for _, s := range []string{fmt.Sprintf("stream ID %d; %s", id, status), fmt.Sprintf("%s ... stream_id=%d", status, id)} {
			if retry(s) != retry(status) ||
				agyinput.Transient401(s, "UNAUTHENTICATED missing credentials") != (code == 401) ||
				modelpool.AgyThoughtLevelUnsupported(-32602, s, nil) != (code != 429) ||
				usagequota.HasCursorAuthPromptOutput([]byte(s)) != (code == 401 || code == 403) ||
				RecoverableError(true, s, false) != (code == 429 || code >= 500) || Reason(s) != Reason(status) ||
				modelpool.CodexLimitCode("", s) != modelpool.CodexLimitCode("", status) ||
				modelpool.CodexLimitCode("", s+" quota") != modelpool.CodexLimitCode("", status+" quota") {
				t.Fatalf("wrong classification for %q", s)
			}
		}
	})
}
