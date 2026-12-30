package sessionops_test

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func countNodeUploadFiles(t *testing.T, nodeDir string) int {
	t.Helper()
	uploadsRoot := filepath.Join(nodeDir, "uploads")
	count := 0
	err := filepath.WalkDir(uploadsRoot, func(_ string, d os.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if !d.IsDir() {
			count++
		}
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return count
}

func readClaudeUserMessages(t *testing.T, stdinPath string) [][]map[string]any {
	t.Helper()
	raw, err := os.ReadFile(stdinPath)
	if err != nil {
		return nil
	}
	var msgs [][]map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var env struct {
			Type    string `json:"type"`
			Message struct {
				Content []map[string]any `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(line), &env) == nil && env.Type == "user" {
			msgs = append(msgs, env.Message.Content)
		}
	}
	return msgs
}

// TestClaudeAssistantPersistsInlineImagesAndExposesOriginalPaths verifies that
// headless Claude assistant sends persist inline images lacking a valid
// OriginalPath under <nodeDir>/uploads/YYYY-MM-DD/ (mode 0600), reuse existing
// validated OriginalPath entries without writing duplicate files, keep mixed
// indices aligned, and work cleanly for image-only messages (text == "").
func TestClaudeAssistantPersistsInlineImagesAndExposesOriginalPaths(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	installStartClaude(t, startClaudeScript)

	home := os.Getenv("HOME")
	nodeDir := filepath.Join(home, ".persona")
	uploadsDay := filepath.Join(nodeDir, "uploads", "2026-12-30")
	if err := os.MkdirAll(uploadsDay, 0o700); err != nil {
		t.Fatal(err)
	}
	preExistingOrig := filepath.Join(uploadsDay, "existing-original.png")
	if err := os.WriteFile(preExistingOrig, []byte("preexisting-full"), 0o600); err != nil {
		t.Fatal(err)
	}

	smallPNG := []byte("small-inline-png")
	smallJPG := []byte("small-inline-jpg")
	imgs := []proto.Image{
		// 0: small image without OriginalPath (e.g. Web originalPreserved: true or mobile inline-only)
		{Mime: "image/png", Data: base64.StdEncoding.EncodeToString(smallPNG)},
		// 1: image with valid OriginalPath -> must reuse without saving a duplicate file
		{Mime: "image/jpeg", Data: base64.StdEncoding.EncodeToString(smallJPG), OriginalPath: preExistingOrig},
		// 2: another image without OriginalPath -> index 2 must stay aligned
		{Mime: "image/jpeg", Data: base64.StdEncoding.EncodeToString(smallJPG)},
	}

	dir := startAssistantDir()
	got := n.call("assistant.send", map[string]any{
		"launcher": "claude", "cwd": dir, "text": "forward these images",
		"images": imgs, "client_msg_id": "img-m-1",
	})
	out := startAssistantReplyOf(t, got)
	stdinPath := filepath.Join(home, "stdin")
	n.until("first user message with images written to Claude stdin", func() bool {
		return len(readClaudeUserMessages(t, stdinPath)) == 1
	})

	content := readClaudeUserMessages(t, stdinPath)[0]
	var imageBlocks int
	var lastText string
	for _, blk := range content {
		switch blk["type"] {
		case "image":
			imageBlocks++
		case "text":
			if s, _ := blk["text"].(string); s != "" {
				lastText = s
			}
		}
	}
	if imageBlocks != 3 {
		t.Fatalf("claude user message had %d image blocks, want 3", imageBlocks)
	}
	if !strings.HasPrefix(lastText, "forward these images\n\n<attached_images>\n") {
		t.Fatalf("unexpected wire text:\n%s", lastText)
	}
	originals := transcript.ParseAttachedImageOriginals(lastText)
	if len(originals) != 3 {
		t.Fatalf("parsed originals = %#v, want 3 entries", originals)
	}
	if originals[1] != filepath.Clean(preExistingOrig) {
		t.Fatalf("originals[1] = %q, want %q", originals[1], filepath.Clean(preExistingOrig))
	}
	for idx, wantBytes := range map[int][]byte{0: smallPNG, 2: smallJPG} {
		p := originals[idx]
		if !strings.HasPrefix(p, filepath.Join(nodeDir, "uploads")+string(filepath.Separator)) {
			t.Fatalf("originals[%d] = %q, want path under %q", idx, p, filepath.Join(nodeDir, "uploads"))
		}
		gotBytes, err := os.ReadFile(p)
		if err != nil || string(gotBytes) != string(wantBytes) {
			t.Fatalf("ReadFile(originals[%d]) = (%q, %v), want %q", idx, string(gotBytes), err, string(wantBytes))
		}
		if st, err := os.Stat(p); err != nil || (runtime.GOOS != "windows" && st.Mode().Perm() != 0o600) {
			t.Fatalf("Stat(originals[%d]).Mode = (%v, %v), want 0600", idx, st, err)
		}
	}
	// Total upload files = 1 pre-existing + 2 newly saved (image 1 was reused, not duplicated).
	if count := countNodeUploadFiles(t, nodeDir); count != 3 {
		t.Fatalf("upload file count = %d, want 3", count)
	}

	// Image-only message (text == "") must also persist and emit <attached_images> with original[0]:<path>.
	second := n.call("assistant.send", map[string]any{
		"session_id": out.SessionID, "launcher": "claude", "cwd": dir, "text": "",
		"images":        []proto.Image{{Mime: "image/png", Data: base64.StdEncoding.EncodeToString(smallPNG)}},
		"client_msg_id": "img-m-2",
	})
	_ = startAssistantReplyOf(t, second)
	n.until("image-only user message written to Claude stdin", func() bool {
		return len(readClaudeUserMessages(t, stdinPath)) == 2
	})

	contentOnly := readClaudeUserMessages(t, stdinPath)[1]
	var onlyImgBlocks int
	var onlyText string
	for _, blk := range contentOnly {
		switch blk["type"] {
		case "image":
			onlyImgBlocks++
		case "text":
			if s, _ := blk["text"].(string); s != "" {
				onlyText = s
			}
		}
	}
	if onlyImgBlocks != 1 {
		t.Fatalf("image-only claude user message had %d image blocks, want 1", onlyImgBlocks)
	}
	onlyOriginals := transcript.ParseAttachedImageOriginals(onlyText)
	if len(onlyOriginals) != 1 {
		t.Fatalf("image-only parsed originals = %#v (wireText=%q), want 1", onlyOriginals, onlyText)
	}
	if _, err := os.Stat(onlyOriginals[0]); err != nil {
		t.Fatalf("image-only saved original path missing: %v", err)
	}
}

// TestCodexAssistantExposesSavedPathAsOriginalWithoutDuplicating verifies that
// headless Codex assistant sends reuse the localImage path saved by saveImages
// as original[i]:<path> when img.OriginalPath is absent, keep a validated
// img.OriginalPath when present, avoid writing duplicate files, and handle
// image-only messages cleanly.
func TestCodexAssistantExposesSavedPathAsOriginalWithoutDuplicating(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	id, ctl, _ := startHostedCodex(t, n, true)

	home := os.Getenv("HOME")
	nodeDir := filepath.Join(home, ".persona")
	uploadsDay := filepath.Join(nodeDir, "uploads", "2026-12-30")
	if err := os.MkdirAll(uploadsDay, 0o700); err != nil {
		t.Fatal(err)
	}
	preExistingOrig := filepath.Join(uploadsDay, "existing-codex-orig.png")
	if err := os.WriteFile(preExistingOrig, []byte("full-res"), 0o600); err != nil {
		t.Fatal(err)
	}

	smallPNG := base64.StdEncoding.EncodeToString([]byte("codex-png-0"))
	smallJPG := base64.StdEncoding.EncodeToString([]byte("codex-jpg-1"))
	images := []proto.Image{
		// 0: no OriginalPath -> must reuse localImage saved path as original[0]
		{Mime: "image/png", Data: smallPNG},
		// 1: has valid OriginalPath -> must keep validated OriginalPath as original[1]
		{Mime: "image/jpeg", Data: smallJPG, OriginalPath: preExistingOrig},
	}

	dir := startAssistantDir()
	got := n.call("assistant.send", map[string]any{
		"session_id": id, "launcher": "codex", "cwd": dir,
		"text": "check codex images", "images": images, "client_msg_id": "codex-img-1",
	})
	_ = startAssistantReplyOf(t, got)
	turnStartsPath := filepath.Join(ctl, "turnstarts")
	n.until("second Codex turn/start recorded", func() bool {
		return len(readLines(t, turnStartsPath)) >= 2
	})

	lines := readLines(t, turnStartsPath)
	var params struct {
		Input []struct {
			Type string `json:"type"`
			Text string `json:"text"`
			Path string `json:"path"`
		} `json:"input"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &params); err != nil {
		t.Fatal(err)
	}
	var wireText string
	var localPaths []string
	for _, item := range params.Input {
		switch item.Type {
		case "text":
			wireText = item.Text
		case "localImage":
			localPaths = append(localPaths, item.Path)
		}
	}
	if len(localPaths) != 2 {
		t.Fatalf("localImage paths = %v, want 2", localPaths)
	}
	originals := transcript.ParseAttachedImageOriginals(wireText)
	if len(originals) != 2 {
		t.Fatalf("codex wireText originals = %#v (wireText=%q), want 2", originals, wireText)
	}
	if originals[0] != filepath.Clean(localPaths[0]) {
		t.Fatalf("originals[0] = %q, want saved localImage path %q", originals[0], filepath.Clean(localPaths[0]))
	}
	if originals[1] != filepath.Clean(preExistingOrig) {
		t.Fatalf("originals[1] = %q, want existing original %q", originals[1], filepath.Clean(preExistingOrig))
	}
	// Total upload files = 1 pre-existing + 2 from saveImages (zero extra duplicate files).
	if count := countNodeUploadFiles(t, nodeDir); count != 3 {
		t.Fatalf("upload file count = %d, want 3 (must not write duplicate files)", count)
	}

	// Image-only message (text == "") must emit original[0] pointing at the saved localImage path.
	imgOnly := n.call("assistant.send", map[string]any{
		"session_id": id, "launcher": "codex", "cwd": dir,
		"text": "", "images": []proto.Image{{Mime: "image/png", Data: smallPNG}},
		"client_msg_id": "codex-img-2",
	})
	_ = startAssistantReplyOf(t, imgOnly)
	n.until("third Codex turn/start recorded", func() bool {
		return len(readLines(t, turnStartsPath)) >= 3
	})

	lines = readLines(t, turnStartsPath)
	params.Input = nil
	if err := json.Unmarshal([]byte(lines[2]), &params); err != nil {
		t.Fatal(err)
	}
	wireText = ""
	localPaths = nil
	for _, item := range params.Input {
		switch item.Type {
		case "text":
			wireText = item.Text
		case "localImage":
			localPaths = append(localPaths, item.Path)
		}
	}
	if len(localPaths) != 1 {
		t.Fatalf("image-only localPaths = %v, want 1", localPaths)
	}
	onlyOriginals := transcript.ParseAttachedImageOriginals(wireText)
	if len(onlyOriginals) != 1 || onlyOriginals[0] != filepath.Clean(localPaths[0]) {
		t.Fatalf("image-only codex originals = %#v (wireText=%q), want %q", onlyOriginals, wireText, filepath.Clean(localPaths[0]))
	}
}

// TestGuestClaudeAssistantDoesNotPersistInlineImages verifies that guest sessions
// keep their host-isolation boundary: sending an inline image without a validated
// OriginalPath neither writes files into <nodeDir>/uploads/ nor exposes a host
// original[0]:<path> note to the guest model.
func TestGuestClaudeAssistantDoesNotPersistInlineImages(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	installStartClaude(t, startClaudeScript)

	home := os.Getenv("HOME")
	nodeDir := filepath.Join(home, ".persona")
	n.must("assistant.guest_prepare", map[string]any{"dir": ".persona/guest", "claude_md": "# guest"})
	cwd := filepath.Join(home, ".persona/guest")

	smallPNG := base64.StdEncoding.EncodeToString([]byte("guest-inline-png"))
	got := n.call("assistant.send", map[string]any{
		"launcher": "claude", "cwd": cwd, "text": "guest image",
		"images": []proto.Image{{Mime: "image/png", Data: smallPNG}},
		"guest":  map[string]any{"tools": []string{"mail_search"}},
	})
	_ = startAssistantReplyOf(t, got)
	stdinPath := filepath.Join(home, "stdin")
	n.until("guest user message written to Claude stdin", func() bool {
		return len(readClaudeUserMessages(t, stdinPath)) == 1
	})

	content := readClaudeUserMessages(t, stdinPath)[0]
	for _, blk := range content {
		if blk["type"] == "text" {
			if s, _ := blk["text"].(string); strings.Contains(s, "original[0]:") {
				t.Fatalf("guest user message leaked original[0] path:\n%s", s)
			}
		}
	}
	if count := countNodeUploadFiles(t, nodeDir); count != 0 {
		t.Fatalf("guest send created %d upload files under %s, want 0", count, nodeDir)
	}
}

// TestPluginAssistantPersistsInlineImagesAndExposesOriginalPaths verifies that
// external runtime assistant sends persist missing inline OriginalPath images
// once, attach original[i]:<path> to text, and populate images[i].original_path.
func TestPluginAssistantPersistsInlineImagesAndExposesOriginalPaths(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	acme, id := n.answersLater("acme", func() (any, error) { return map[string]any{"ok": true}, nil })
	before := len(acme.asked(send))

	home := os.Getenv("HOME")
	nodeDir := filepath.Join(home, ".persona")
	smallPNG := []byte("plugin-inline-png")
	got := n.call("assistant.send", map[string]any{
		"session_id": id, "launcher": "acme", "cwd": startAssistantDir(),
		"text": "plugin image", "client_msg_id": "plugin-img-1",
		"images": []proto.Image{{Mime: "image/png", Data: base64.StdEncoding.EncodeToString(smallPNG)}},
	})
	_ = startAssistantReplyOf(t, got)

	asked := acme.asked(send)[before:]
	if len(asked) != 1 {
		t.Fatalf("plugin asked %d times, want 1", len(asked))
	}
	var payload struct {
		Text   string        `json:"text"`
		Images []proto.Image `json:"images"`
	}
	if err := json.Unmarshal([]byte(asked[0]), &payload); err != nil {
		t.Fatal(err)
	}
	originals := transcript.ParseAttachedImageOriginals(payload.Text)
	if len(originals) != 1 {
		t.Fatalf("plugin wire text originals = %#v (text=%q), want 1", originals, payload.Text)
	}
	if len(payload.Images) != 1 || payload.Images[0].OriginalPath != originals[0] {
		t.Fatalf("plugin images = %#v, want OriginalPath=%q", payload.Images, originals[0])
	}
	if b, err := os.ReadFile(originals[0]); err != nil || string(b) != string(smallPNG) {
		t.Fatalf("saved plugin image = (%q, %v), want %q", string(b), err, string(smallPNG))
	}
	if count := countNodeUploadFiles(t, nodeDir); count != 1 {
		t.Fatalf("plugin upload file count = %d, want 1", count)
	}
}
