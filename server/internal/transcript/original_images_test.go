package transcript

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestParseAndFormatAttachedImageOriginals(t *testing.T) {
	text := "check this\n\n<attached_images>\n/work/model.jpg\npath:/work/model.jpg\noriginal[0]:/home/user/.persona/uploads/2026-12-27/Screenshot 1.png\noriginal[2]:~/.persona/uploads/2026-12-27/long.png\noriginal[3]:~/.persona/uploads/2026-12-27/long.png\noriginal[-1]:/bad/neg.png\noriginal[4]:relative.png\noriginal[5]:/bad/\x00ctrl.png\n</attached_images>"
	got := ParseAttachedImageOriginals(text)
	if len(got) != 3 {
		t.Fatalf("got %d originals (%#v), want 3", len(got), got)
	}
	if got[0] != "/home/user/.persona/uploads/2026-12-27/Screenshot 1.png" {
		t.Fatalf("got[0] = %q", got[0])
	}
	if got[2] != "~/.persona/uploads/2026-12-27/long.png" || got[3] != "~/.persona/uploads/2026-12-27/long.png" {
		t.Fatalf("got slices = %#v", got)
	}

	merged := AppendAttachedImageOriginals("hello", map[int]string{1: "/u/b.png", 0: "/u/a.png"})
	want := "hello\n\n<attached_images>\noriginal[0]:/u/a.png\noriginal[1]:/u/b.png\n</attached_images>"
	if merged != want {
		t.Fatalf("AppendAttachedImageOriginals = %q, want %q", merged, want)
	}

	prepended := AppendAttachedImageLines(merged, []string{"/tmp/m0.jpg", "/tmp/m1.jpg"}, true)
	wantPrepended := "hello\n\n<attached_images>\n/tmp/m0.jpg\n/tmp/m1.jpg\noriginal[0]:/u/a.png\noriginal[1]:/u/b.png\n</attached_images>"
	if prepended != wantPrepended {
		t.Fatalf("AppendAttachedImageLines(prepend=true) = %q, want %q", prepended, wantPrepended)
	}
}

func TestClaudeTranscriptPopulatesOriginalPathAndPreservesInPlaceholder(t *testing.T) {
	const tinyPNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="
	orig1 := "/example/.persona/uploads/2026-12-27/full-shot.png"
	origLong := "/example/.persona/uploads/2026-12-27/long-capture.png"

	userLine, err := json.Marshal(map[string]any{
		"type":      "user",
		"uuid":      "u1",
		"timestamp": "2026-12-27T10:00:00Z",
		"message": map[string]any{
			"role": "user",
			"content": []map[string]any{
				{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": tinyPNG}},
				{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/jpeg", "data": tinyPNG}},
				{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/jpeg", "data": tinyPNG}},
				{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/jpeg", "data": tinyPNG}},
				{
					"type": "text",
					"text": "look closely\n\n<attached_images>\noriginal[1]:" + orig1 + "\noriginal[2]:" + origLong + "\noriginal[3]:" + origLong + "\n</attached_images>",
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	queuedLine, err := json.Marshal(map[string]any{
		"type":      "attachment",
		"uuid":      "q1",
		"timestamp": "2026-12-27T10:01:00Z",
		"attachment": map[string]any{
			"type": "queued_command",
			"prompt": []map[string]any{
				{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/jpeg", "data": tinyPNG}},
				{"type": "text", "text": "queued check\n\n<attached_images>\noriginal[0]:" + orig1 + "\n</attached_images>"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	toolLine, err := json.Marshal(map[string]any{
		"type":      "user",
		"uuid":      "t1",
		"timestamp": "2026-12-27T10:02:00Z",
		"message": map[string]any{
			"role": "user",
			"content": []map[string]any{
				{
					"type":        "tool_result",
					"tool_use_id": "toolu_1",
					"content": []map[string]any{
						{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": tinyPNG}},
					},
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, []byte(string(userLine)+"\n"+string(queuedLine)+"\n"+string(toolLine)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := NewFile(path)
	items, err := f.Refresh()
	if err != nil {
		t.Fatal(err)
	}

	var userImgs []proto.Item
	var queuedImgs []proto.Item
	var toolImgs []proto.Item
	for _, it := range items {
		if it.Kind != proto.KindImage {
			continue
		}
		switch {
		case it.ToolUseID != "":
			toolImgs = append(toolImgs, it)
		case it.Queued:
			queuedImgs = append(queuedImgs, it)
		default:
			userImgs = append(userImgs, it)
		}
	}
	if len(userImgs) != 4 {
		t.Fatalf("got %d user images, want 4", len(userImgs))
	}
	// Image 0 is an unmodified small image (no original[0] entry).
	if userImgs[0].Image.OriginalPath != "" {
		t.Fatalf("userImgs[0].OriginalPath = %q, want empty", userImgs[0].Image.OriginalPath)
	}
	if userImgs[1].Image.OriginalPath != orig1 {
		t.Fatalf("userImgs[1].OriginalPath = %q, want %q", userImgs[1].Image.OriginalPath, orig1)
	}
	if userImgs[2].Image.OriginalPath != origLong || userImgs[3].Image.OriginalPath != origLong {
		t.Fatalf("long slices OriginalPath = (%q, %q), want %q", userImgs[2].Image.OriginalPath, userImgs[3].Image.OriginalPath, origLong)
	}
	// Placeholder must retain OriginalPath for lazy_images clients.
	placeholder := userImgs[1].Image.Placeholder()
	if !placeholder.Lazy || placeholder.Data != "" || placeholder.OriginalPath != orig1 {
		t.Fatalf("Placeholder = %#v, want Lazy=true OriginalPath=%q", placeholder, orig1)
	}
	if len(queuedImgs) != 1 || queuedImgs[0].Image.OriginalPath != orig1 {
		t.Fatalf("queuedImgs = %#v, want OriginalPath=%q", queuedImgs, orig1)
	}
	if len(toolImgs) != 1 || toolImgs[0].Image.OriginalPath != "" {
		t.Fatalf("toolImgs = %#v, want empty OriginalPath", toolImgs)
	}
}

func TestCodexRolloutMergesOriginalMetadataIntoSingleAttachedImagesBlock(t *testing.T) {
	line := `{"timestamp":"2026-12-27T10:00:00Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"m1","content":[{"type":"text","text":"compare these\n\n<attached_images>\noriginal[0]:/example/.persona/uploads/2026-12-27/original.png\n</attached_images>"},{"type":"local_image","path":"/example/.persona/uploads/2026-12-27/model.jpg"}]}}}`
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := NewFile(path)
	items, err := f.Refresh()
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 {
		t.Fatalf("got %d items, want 1", len(items))
	}
	want := "compare these\n\n<attached_images>\n/example/.persona/uploads/2026-12-27/model.jpg\noriginal[0]:/example/.persona/uploads/2026-12-27/original.png\n</attached_images>"
	if items[0].Text != want {
		t.Fatalf("codex item text = %q, want %q", items[0].Text, want)
	}
	if strings.Count(items[0].Text, "<attached_images>") != 1 {
		t.Fatalf("expected one <attached_images> block, got %q", items[0].Text)
	}
	// Navigation excerpt counts only the real photo, not the original[0]: metadata line twice.
	clean, count := inputIndexBody(items[0].Text)
	if clean != "compare these" || count != 1 {
		t.Fatalf("inputIndexBody = (%q, %d), want (%q, 1)", clean, count, "compare these")
	}
}
