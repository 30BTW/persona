package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func oneShotNodeCall(at time.Time, id, cron string) []byte {
	line, _ := json.Marshal(map[string]any{
		"type": "assistant", "uuid": "call-" + id, "timestamp": at,
		"message": map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": id, "name": "CronCreate", "input": map[string]any{
				"cron": cron, "prompt": "Check the synthetic build", "recurring": false,
			}},
		}},
	})
	return line
}

func oneShotNodeResult(at time.Time, id string, next time.Time) []byte {
	line, _ := json.Marshal(map[string]any{
		"type": "user", "uuid": "result-" + id, "timestamp": at,
		"toolUseResult": map[string]any{"id": id, "nextFireAt": next.UnixMilli(), "recurring": false},
		"message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": id, "content": "Synthetic result without the tool name"},
		}},
	})
	return line
}

func oneShotNodeFire(at time.Time, id, cron string) []byte {
	line, _ := json.Marshal(map[string]any{
		"type": "system", "subtype": "scheduled_task_fire", "uuid": "fire-" + id, "timestamp": at,
		"taskId": id, "cron": cron, "prompt": "Check the synthetic build",
	})
	return line
}

func oneShotNodeWrite(t *testing.T, path string, lines ...[]byte) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range lines {
		if _, err := f.Write(append(line, '\n')); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestBackgroundTasksOneShotCronLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	now := time.Now()
	next := now.Add(time.Hour)
	const cron = "*/15 * * * *"
	oneShotNodeWrite(t, path, oneShotNodeCall(now.Add(-time.Minute), "job-a", cron), oneShotNodeResult(now.Add(-time.Minute+time.Second), "job-a", next))
	n := &Node{}
	_, loop, _, pending := n.backgroundTasks(path)
	if pending || loop == nil || loop.Kind != "wakeup" || loop.Cron != cron || loop.NextAt.UnixMilli() != next.UnixMilli() {
		t.Fatalf("incremental scan loop = %+v, pending=%v", loop, pending)
	}
	oneShotNodeWrite(t, path, oneShotNodeFire(next, "job-other", cron))
	if _, loop, _, _ = n.backgroundTasks(path); loop == nil {
		t.Fatal("a different job's fire cleared the incremental wake")
	}
	oneShotNodeWrite(t, path, oneShotNodeFire(next, "job-a", cron))
	if _, loop, _, _ = n.backgroundTasks(path); loop != nil {
		t.Fatalf("matching fire left the incremental wake behind: %+v", loop)
	}
}

func TestBackgroundTasksExpiresOneShotCron(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	now := time.Now()
	oneShotNodeWrite(t, path,
		oneShotNodeCall(now.Add(-20*time.Minute), "job-old", "*/15 * * * *"),
		oneShotNodeResult(now.Add(-20*time.Minute+time.Second), "job-old", now.Add(-16*time.Minute)))
	n := &Node{}
	if _, loop, _, _ := n.backgroundTasks(path); loop != nil {
		t.Fatalf("overdue one-shot wake survived the background scan: %+v", loop)
	}
}

func TestMetaExpiresCachedLoopWithoutFileChange(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	n := &Node{}
	n.transcriptMetaCache.Metas().Replace(map[string]quickMeta{path: {
		size: st.Size(), mtime: st.ModTime(), readAt: now.Add(-time.Hour),
		loop: &proto.LoopInfo{Kind: "wakeup", NextAt: now.Add(-16 * time.Minute)},
	}})
	if got := n.meta(path, st); got.loop != nil {
		t.Fatalf("unchanged-file cache kept an overdue wake: %+v", got.loop)
	}
}
