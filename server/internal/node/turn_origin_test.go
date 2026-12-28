package node

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestSessionItemsEmitsTaggedTurnOriginForLongTurn(t *testing.T) {
	dir := t.TempDir()
	proj := filepath.Join(dir, ".claude", "projects", "-tmp-demo")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	sid := "11111111-1111-4111-8111-111111111111"
	sentAt := time.Now().UTC().Truncate(time.Second)

	var lines strings.Builder
	appendLine := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		lines.Write(b)
		lines.WriteByte('\n')
	}
	appendLine(map[string]any{
		"type":      "user",
		"uuid":      "u-open",
		"timestamp": sentAt.Format(time.RFC3339Nano),
		"message":   map[string]any{"role": "user", "content": "Merge every finished PR now"},
	})
	parent := "u-open"
	for i := 0; i < 1050; i++ {
		aid := fmt.Sprintf("a-%d", i)
		tid := fmt.Sprintf("t-%d", i)
		callID := fmt.Sprintf("toolu_%d", i)
		appendLine(map[string]any{
			"type": "assistant", "uuid": aid, "parentUuid": parent, "timestamp": sentAt.Add(time.Duration(i+1) * time.Millisecond).Format(time.RFC3339Nano),
			"message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "tool_use", "id": callID, "name": "Bash", "input": map[string]any{"command": "true"}}}},
		})
		appendLine(map[string]any{
			"type": "user", "uuid": tid, "parentUuid": aid, "timestamp": sentAt.Add(time.Duration(i+2) * time.Millisecond).Format(time.RFC3339Nano),
			"message": map[string]any{"role": "user", "content": []map[string]any{{"type": "tool_result", "tool_use_id": callID, "content": "ok"}}},
		})
		parent = tid
	}
	path := filepath.Join(proj, sid+".jsonl")
	if err := os.WriteFile(path, []byte(lines.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	n := assistantNode(t)
	n.paths[sid] = path
	n.pathsAt = map[string]time.Time{sid: time.Now()}
	n.echoes.expect(echoRecord{
		SessionID:   sid,
		ClientMsgID: "msg-owner-1",
		Text:        "Merge every finished PR now",
		SentAt:      sentAt,
	})

	raw, err := nodeCall(t, n, "session.items", map[string]any{"session_id": sid, "turns": 1, "lazy_images": true})
	if err != nil {
		t.Fatalf("session.items: %v", err)
	}
	var page proto.TurnOriginPage
	if err := json.Unmarshal(raw, &page); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(page.Items) != 2000 {
		t.Fatalf("len(items) = %d, want 2000", len(page.Items))
	}
	if page.TurnOrigin == nil || !page.TurnOrigin.Complete || page.TurnOrigin.Opening == nil {
		t.Fatalf("turn_origin = %+v, want Complete with Opening", page.TurnOrigin)
	}
	if page.TurnOrigin.Opening.Text != "Merge every finished PR now" {
		t.Fatalf("Opening.Text = %q", page.TurnOrigin.Opening.Text)
	}
	if page.TurnOrigin.Opening.ClientMsgID != "msg-owner-1" {
		t.Fatalf("Opening.ClientMsgID = %q, want msg-owner-1", page.TurnOrigin.Opening.ClientMsgID)
	}
	if len(page.TurnOrigin.UserItems) != 1 || page.TurnOrigin.UserItems[0].ClientMsgID != "msg-owner-1" {
		t.Fatalf("UserItems = %+v, want 1 item tagged with msg-owner-1", page.TurnOrigin.UserItems)
	}

	// Historical backward page (before_seq > 0) must not emit latest turn_origin.
	olderRaw, err := nodeCall(t, n, "session.items", map[string]any{"session_id": sid, "turns": 1, "before_seq": page.Items[0].Seq, "lazy_images": true})
	if err != nil {
		t.Fatalf("older session.items: %v", err)
	}
	var older proto.TurnOriginPage
	if err := json.Unmarshal(olderRaw, &older); err != nil {
		t.Fatalf("unmarshal older: %v", err)
	}
	if older.TurnOrigin != nil {
		t.Fatalf("expected nil turn_origin for before_seq > 0, got %+v", older.TurnOrigin)
	}
}
