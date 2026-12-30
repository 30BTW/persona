package transcript

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"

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

func TestClaudeTranscriptOriginalPathKeepsRequestIndexWhenImagesDropped(t *testing.T) {
	const tinyPNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="
	oversized := strings.Repeat("A", maxImageLen+4)
	orig0 := "/example/.persona/uploads/2026-12-27/oversized-0.png"
	orig1 := "/example/.persona/uploads/2026-12-27/kept-1.png"
	orig2 := "/example/.persona/uploads/2026-12-27/kept-2.png"

	// Regular user message: tool_result image appears alongside user image blocks;
	// user image 0 exceeds maxImageLen and is dropped by imageOf, while user image 1
	// is retained and must receive original[1] (not original[0]), and user image 2
	// has no original entry and stays empty. The tool_result image must neither advance
	// the user image index nor receive any OriginalPath.
	userLine, err := json.Marshal(map[string]any{
		"type":      "user",
		"uuid":      "u-drop",
		"timestamp": "2026-12-27T11:00:00Z",
		"message": map[string]any{
			"role": "user",
			"content": []map[string]any{
				{
					"type":        "tool_result",
					"tool_use_id": "toolu_mix",
					"content": []map[string]any{
						{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": tinyPNG}},
					},
				},
				{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/jpeg", "data": oversized}},
				{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/jpeg", "data": tinyPNG}},
				{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": tinyPNG}},
				{
					"type": "text",
					"text": "check second\n\n<attached_images>\noriginal[0]:" + orig0 + "\noriginal[1]:" + orig1 + "\n</attached_images>",
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Queued command with images both before and after the text block:
	// user image 0 (before text) exceeds maxImageLen and is dropped,
	// user image 1 (before text) maps to original[1],
	// user image 2 (after text) maps to original[2].
	queuedLine, err := json.Marshal(map[string]any{
		"type":      "attachment",
		"uuid":      "q-drop",
		"timestamp": "2026-12-27T11:01:00Z",
		"attachment": map[string]any{
			"type": "queued_command",
			"prompt": []map[string]any{
				{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/jpeg", "data": oversized}},
				{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/jpeg", "data": tinyPNG}},
				{"type": "text", "text": "queued drop check\n\n<attached_images>\noriginal[0]:" + orig0 + "\noriginal[1]:" + orig1 + "\noriginal[2]:" + orig2 + "\n</attached_images>"},
				{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": tinyPNG}},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Regular user message where the only user image is dropped by imageOf alongside
	// a tool_result image: no user image is retained and the tool_result image must not
	// be bound to original[0].
	onlyDroppedUserLine, err := json.Marshal(map[string]any{
		"type":      "user",
		"uuid":      "u-only-drop",
		"timestamp": "2026-12-27T11:02:00Z",
		"message": map[string]any{
			"role": "user",
			"content": []map[string]any{
				{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/jpeg", "data": oversized}},
				{
					"type":        "tool_result",
					"tool_use_id": "toolu_only_drop",
					"content": []map[string]any{
						{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": tinyPNG}},
					},
				},
				{"type": "text", "text": "only oversized\n\n<attached_images>\noriginal[0]:" + orig0 + "\n</attached_images>"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Queued command where the only image is dropped by imageOf: emits text only, no image items.
	onlyDroppedQueuedLine, err := json.Marshal(map[string]any{
		"type":      "attachment",
		"uuid":      "q-only-drop",
		"timestamp": "2026-12-27T11:03:00Z",
		"attachment": map[string]any{
			"type": "queued_command",
			"prompt": []map[string]any{
				{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/jpeg", "data": oversized}},
				{"type": "text", "text": "queued only oversized\n\n<attached_images>\noriginal[0]:" + orig0 + "\n</attached_images>"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	var meta Meta
	userItems := ParseLine(1, userLine, &meta)
	var userImgs, userToolImgs []proto.Item
	for _, it := range userItems {
		if it.Kind != proto.KindImage {
			continue
		}
		if it.ToolUseID != "" {
			userToolImgs = append(userToolImgs, it)
		} else {
			userImgs = append(userImgs, it)
		}
	}
	if len(userImgs) != 2 {
		t.Fatalf("user retained images = %d, want 2", len(userImgs))
	}
	if userImgs[0].Image.OriginalPath != orig1 {
		t.Fatalf("userImgs[0].OriginalPath = %q, want %q", userImgs[0].Image.OriginalPath, orig1)
	}
	if userImgs[1].Image.OriginalPath != "" {
		t.Fatalf("userImgs[1].OriginalPath = %q, want empty", userImgs[1].Image.OriginalPath)
	}
	if len(userToolImgs) != 1 || userToolImgs[0].Image.OriginalPath != "" {
		t.Fatalf("userToolImgs = %#v, want 1 image with empty OriginalPath", userToolImgs)
	}

	queuedItems := ParseLine(2, queuedLine, &meta)
	var queuedImgs []proto.Item
	for _, it := range queuedItems {
		if it.Kind == proto.KindImage {
			queuedImgs = append(queuedImgs, it)
		}
	}
	if len(queuedImgs) != 2 {
		t.Fatalf("queued retained images = %d, want 2", len(queuedImgs))
	}
	if queuedImgs[0].Image.OriginalPath != orig1 {
		t.Fatalf("queuedImgs[0].OriginalPath = %q, want %q", queuedImgs[0].Image.OriginalPath, orig1)
	}
	if queuedImgs[1].Image.OriginalPath != orig2 {
		t.Fatalf("queuedImgs[1].OriginalPath = %q, want %q", queuedImgs[1].Image.OriginalPath, orig2)
	}

	onlyDroppedUserItems := ParseLine(3, onlyDroppedUserLine, &meta)
	for _, it := range onlyDroppedUserItems {
		if it.Kind != proto.KindImage {
			continue
		}
		if it.ToolUseID == "" {
			t.Fatalf("unexpected retained user image when all user images exceed maxImageLen: %#v", it)
		}
		if it.Image.OriginalPath != "" {
			t.Fatalf("tool_result image got OriginalPath %q, want empty", it.Image.OriginalPath)
		}
	}

	onlyDroppedQueuedItems := ParseLine(4, onlyDroppedQueuedLine, &meta)
	for _, it := range onlyDroppedQueuedItems {
		if it.Kind == proto.KindImage {
			t.Fatalf("unexpected retained queued image when all queued images exceed maxImageLen: %#v", it)
		}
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

func TestClaudeImageOnlyWithOriginalNotesKeepsTranscriptClean(t *testing.T) {
	const tinyPNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="
	orig0 := "/example/.persona/uploads/2026-12-30/a1b2c3d4.png"

	imageOnlyLine, err := json.Marshal(map[string]any{
		"type":      "user",
		"uuid":      "img-only-1",
		"timestamp": "2026-12-30T10:00:00Z",
		"message": map[string]any{
			"role": "user",
			"content": []map[string]any{
				{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": tinyPNG}},
				{"type": "text", "text": "<attached_images>\noriginal[0]:" + orig0 + "\n</attached_images>"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	followUpLine, err := json.Marshal(map[string]any{
		"type":      "user",
		"uuid":      "text-2",
		"timestamp": "2026-12-30T10:01:00Z",
		"message": map[string]any{
			"role":    "user",
			"content": "please forward this",
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	var meta Meta
	items := ParseLine(1, imageOnlyLine, &meta)
	if meta.FirstUser != "" {
		t.Fatalf("image-only original notes must not pollute Meta.FirstUser, got %q", meta.FirstUser)
	}
	var imgItems []proto.Item
	var textItems []proto.Item
	for _, it := range items {
		switch it.Kind {
		case proto.KindImage:
			imgItems = append(imgItems, it)
		case proto.KindText:
			textItems = append(textItems, it)
		}
	}
	if len(imgItems) != 1 || imgItems[0].Image == nil || imgItems[0].Image.OriginalPath != orig0 {
		t.Fatalf("imgItems = %#v, want 1 image with OriginalPath=%q", imgItems, orig0)
	}
	if len(textItems) != 1 {
		t.Fatalf("textItems = %#v, want 1 metadata text item", textItems)
	}
	// Navigation excerpt counts the inline image once and emits no stray preview text.
	positions := UserInputPositions(items)
	if len(positions) != 1 || positions[0].Preview != "" || positions[0].Attachments != 1 {
		t.Fatalf("UserInputPositions = %+v, want 1 image-only entry with Preview=\"\" Attachments=1", positions)
	}
	// Subsequent real text sets Meta.FirstUser cleanly.
	_ = ParseLine(2, followUpLine, &meta)
	if meta.FirstUser != "please forward this" {
		t.Fatalf("Meta.FirstUser = %q, want %q", meta.FirstUser, "please forward this")
	}
}

func TestCodexRolloutImageOnlySameSavedAndOriginalPathDoesNotDoubleCount(t *testing.T) {
	saved := "/example/.persona/uploads/2026-12-30/deadbeef.png"
	line := `{"timestamp":"2026-12-30T10:00:00Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"m-img-only","content":[{"type":"text","text":"<attached_images>\noriginal[0]:` + saved + `\n</attached_images>"},{"type":"local_image","path":"` + saved + `"}]}}}`
	var meta Meta
	items := ParseLine(1, []byte(line), &meta)
	if len(items) != 1 {
		t.Fatalf("got %d items, want 1", len(items))
	}
	want := "<attached_images>\n" + saved + "\noriginal[0]:" + saved + "\n</attached_images>"
	if items[0].Text != want {
		t.Fatalf("codex item text = %q, want %q", items[0].Text, want)
	}
	clean, count := inputIndexBody(items[0].Text)
	if clean != "" || count != 1 {
		t.Fatalf("inputIndexBody = (%q, %d), want (\"\", 1)", clean, count)
	}
	positions := UserInputPositions(items)
	if len(positions) != 1 || positions[0].Preview != "" || positions[0].Attachments != 1 {
		t.Fatalf("UserInputPositions = %+v, want 1 image-only entry with Attachments=1", positions)
	}
}

func TestIsOriginalImageNotesOnlyRegressionExamples(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want bool
	}{
		{
			name: "single valid original line",
			in:   "<attached_images>\noriginal[0]:/example/.persona/uploads/2026-12-30/a.png\n</attached_images>",
			want: true,
		},
		{
			name: "multiple valid blocks with surrounding whitespace",
			in:   " \n<attached_images>\noriginal[0]:/a.png\n\n</attached_images>\n\t\n<attached_images>\noriginal[1]:~/b.jpg\n</attached_images>\n ",
			want: true,
		},
		{
			name: "empty attached_images block",
			in:   "<attached_images>\n\n</attached_images>",
			want: false,
		},
		{
			name: "prose before metadata block",
			in:   "look at this\n\n<attached_images>\noriginal[0]:/a.png\n</attached_images>",
			want: false,
		},
		{
			name: "bare model path alongside original metadata",
			in:   "<attached_images>\n/example/model.jpg\noriginal[0]:/example/full.png\n</attached_images>",
			want: false,
		},
		{
			name: "path-prefixed line alongside original metadata",
			in:   "<attached_images>\npath:/example/model.jpg\noriginal[0]:/example/full.png\n</attached_images>",
			want: false,
		},
		{
			name: "malformed original line with relative path",
			in:   "<attached_images>\noriginal[0]:relative/a.png\n</attached_images>",
			want: false,
		},
		{
			name: "malformed original line with negative index",
			in:   "<attached_images>\noriginal[-1]:/a.png\n</attached_images>",
			want: false,
		},
		{
			name: "valid block plus second block containing bare path",
			in:   "<attached_images>\noriginal[0]:/a.png\n</attached_images>\n<attached_images>\n/b.png\n</attached_images>",
			want: false,
		},
		{
			name: "unclosed attached_images tag",
			in:   "<attached_images>\noriginal[0]:/a.png",
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isOriginalImageNotesOnly(tc.in); got != tc.want {
				t.Fatalf("isOriginalImageNotesOnly(%q) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestIsOriginalImageNotesOnlyProperty(t *testing.T) {
	wsGen := rapid.StringMatching(`[ \t\r\n]{0,4}`)
	safePathGen := rapid.Custom(func(t *rapid.T) string {
		prefix := rapid.SampledFrom([]string{"/", "~/"}).Draw(t, "prefix")
		seg := rapid.StringMatching(`[A-Za-z0-9._-]{1,12}`).Draw(t, "seg")
		ext := rapid.SampledFrom([]string{".png", ".jpg", ".webp"}).Draw(t, "ext")
		return prefix + "uploads/" + seg + ext
	})
	validLineGen := rapid.Custom(func(t *rapid.T) string {
		idx := rapid.IntRange(0, 15).Draw(t, "idx")
		p := safePathGen.Draw(t, "path")
		return fmt.Sprintf("original[%d]:%s", idx, p)
	})
	nonOriginalLineGen := rapid.OneOf(
		safePathGen,
		rapid.Map(safePathGen, func(p string) string { return "path:" + p }),
		rapid.SampledFrom([]string{
			"hello world",
			"original[-1]:/a.png",
			"original[0]:relative.png",
			"original[0]:",
			"original[abc]:/a.png",
			"original[0]:/bad/\x00ctrl.png",
		}),
	)

	rapid.Check(t, func(t *rapid.T) {
		numBlocks := rapid.IntRange(1, 3).Draw(t, "numBlocks")
		hasProse := rapid.Bool().Draw(t, "hasProse")
		var b strings.Builder
		if hasProse {
			prose := rapid.StringMatching(`[A-Za-z0-9]{1,16}`).Draw(t, "prose")
			b.WriteString(prose)
			b.WriteString("\n")
		} else {
			b.WriteString(wsGen.Draw(t, "leadWS"))
		}

		allBlocksMetadataOnly := !hasProse
		foundAnyOriginal := false
		for i := range numBlocks {
			if i > 0 {
				if rapid.Bool().Draw(t, fmt.Sprintf("interProse_%d", i)) {
					b.WriteString("between")
					allBlocksMetadataOnly = false
				} else {
					b.WriteString(wsGen.Draw(t, fmt.Sprintf("interWS_%d", i)))
				}
			}
			lineCount := rapid.IntRange(0, 4).Draw(t, fmt.Sprintf("lines_%d", i))
			b.WriteString(attachedImagesOpen + "\n")
			for j := range lineCount {
				kind := rapid.IntRange(0, 3).Draw(t, fmt.Sprintf("kind_%d_%d", i, j))
				switch kind {
				case 0, 1:
					b.WriteString(validLineGen.Draw(t, fmt.Sprintf("valid_%d_%d", i, j)))
					b.WriteByte('\n')
					foundAnyOriginal = true
				case 2:
					b.WriteString("   \n")
				default:
					b.WriteString(nonOriginalLineGen.Draw(t, fmt.Sprintf("nonOrig_%d_%d", i, j)))
					b.WriteByte('\n')
					allBlocksMetadataOnly = false
				}
			}
			b.WriteString(attachedImagesClose)
		}
		if rapid.Bool().Draw(t, "tailProse") {
			b.WriteString("\ntail")
			allBlocksMetadataOnly = false
		} else {
			b.WriteString(wsGen.Draw(t, "tailWS"))
		}

		want := allBlocksMetadataOnly && foundAnyOriginal
		got := isOriginalImageNotesOnly(b.String())
		if got != want {
			t.Fatalf("isOriginalImageNotesOnly(%q) = %v, want %v", b.String(), got, want)
		}
	})
}
