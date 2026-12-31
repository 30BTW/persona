package nodebrowser

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// browserDownloadTestDir points the module's home at a fresh fake home and creates its managed download directory.
// The old tests went through the node root's pluginCall harness; the routing itself is covered in the node root, so
// here the module's own download entry points are called directly.
func browserDownloadTestDir(t *testing.T) string {
	t.Helper()
	home := fakeEgoHome(t, false, false, false, "")
	dir := filepath.Join(home, ".persona", "browser-downloads")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func downloadInfo(t *testing.T, filename string) proto.BrowserDownloadInfo {
	t.Helper()
	info, err := browserDownloadInfo(mustJSON(map[string]any{"filename": filename}))
	if err != nil {
		t.Fatalf("browserDownloadInfo(%q): %v", filename, err)
	}
	return info
}

func downloadChunk(t *testing.T, filename string, offset, length int) proto.BrowserDownloadChunk {
	t.Helper()
	chunk, err := browserDownloadChunk(mustJSON(map[string]any{"filename": filename, "offset": offset, "length": length}))
	if err != nil {
		t.Fatalf("browserDownloadChunk(%q): %v", filename, err)
	}
	return chunk
}

func mustJSON(v any) []byte {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return raw
}

func TestBrowserDownloadDirectoryResolvesSymlink(t *testing.T) {
	fakeEgoHome(t, false, false, false, "")
	dir, target := browserDownloadsDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, dir); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unavailable: %v", err)
		}
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(target)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := ensureBrowserDownloadsDir(); err != nil || got != want {
		t.Fatalf("managed download directory = %q, want %q: %v", got, want, err)
	}
	const name = "report.txt"
	if err := os.WriteFile(filepath.Join(target, name), []byte("report"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, _, err := resolveBrowserDownload(name); err != nil || got != filepath.Join(want, name) {
		t.Fatalf("resolve browser download = %q: %v", got, err)
	}
	if err := os.Rename(target, target+"-moved"); err != nil {
		t.Fatal(err)
	}
	if got, err := ensureBrowserDownloadsDir(); err == nil {
		t.Fatalf("accepted dangling download directory symlink: %q", got)
	}
}

func TestBrowserDownloadDirectoryRequiresAbsoluteHome(t *testing.T) {
	for _, home := range []string{"", "relative"} {
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		if got, err := ensureBrowserDownloadsDir(); err == nil {
			t.Errorf("accepted home %q as download directory %q", home, got)
		}
	}
}

func TestBrowserDownloadScriptConfiguresInitialAndNewPages(t *testing.T) {
	const dir = "/tmp/dl"
	run := browserScript("persona-1", "return 1;", false, false, false, "", dir, "", nil)
	for _, want := range []string{
		"const page = task.page(\"p1\");\nconst __dlDir = \"/tmp/dl\";",
		`task.cdp("Target.getTargets", {})`,
		`task.cdp("Browser.setDownloadBehavior", params)`,
		`p.cdp("Page.setDownloadBehavior", { behavior: "allow", downloadPath: __dlDir })`,
		"await __bindDl(page);",
		"task.newPage.bind(task)",
		"task.newPage = async",
		"task.getPage.bind(task)",
		"task.getPage = async",
		"await __bindDl(p);",
	} {
		if !strings.Contains(run, want) {
			t.Errorf("missing %q from browser script:\n%s", want, run)
		}
	}
	look := browserScript("persona-1", "", true, false, false, "", dir, "", nil)
	for _, forbid := range []string{"Browser.setDownloadBehavior", "Page.setDownloadBehavior", "__bindDl", "task.getPage"} {
		if strings.Contains(look, forbid) {
			t.Fatalf("look script contains %q:\n%s", forbid, look)
		}
	}
}

// runBrowserRefsScript runs a wrapped call in testdata/browser_page_refs.mjs, which forgets a page's snapshot refs on
// every page.cdp call as ego does, and returns the call's result and the debugging-protocol calls it made.
func runBrowserRefsScript(t *testing.T, scenario, script, policy string, sites []string) (map[string]any, browserRefsCalls) {
	t.Helper()
	node, err := osexec.LookPath("node")
	if err != nil {
		t.Skip("node is needed for the browser refs harness")
	}
	harness, err := filepath.Abs(filepath.Join("testdata", "browser_page_refs.mjs"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "wrapped.js")
	if err := os.WriteFile(path, []byte(browserScript("refs-test", script, false, false, false, "", "/tmp/dl", policy, sites)), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := osexec.Command(node, harness, path)
	cmd.Env = append(os.Environ(), "PERSONA_BROWSER_REFS_SCENARIO="+scenario)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node harness: %v\n%s", err, out)
	}
	text, calls, ok := strings.Cut(string(out), "@@calls@@")
	if !ok {
		t.Fatalf("no calls line:\n%s", out)
	}
	_, result := splitBrowserOutput(text)
	if result == nil {
		t.Fatalf("no result line:\n%s", out)
	}
	var c browserRefsCalls
	if err := json.Unmarshal([]byte(strings.TrimSpace(calls)), &c); err != nil {
		t.Fatalf("calls %q: %v", calls, err)
	}
	return result, c
}

type browserRefsCall struct {
	Target string         `json:"target"`
	Method string         `json:"method"`
	Params map[string]any `json:"params"`
}

type browserRefsCalls struct {
	Page []browserRefsCall `json:"page"`
	Task []browserRefsCall `json:"task"`
}

func (c browserRefsCalls) pageMethods() []string {
	var out []string
	for _, call := range c.Page {
		out = append(out, call.Method)
	}
	return out
}

// TestBrowserRunKeepsRefsFromAnEarlierCall: a call right after browser_look clicks a ref from that look. The wrapper
// binds downloads through task.cdp, so it sends nothing through page.cdp and the ref is still good (#30247); a page
// opened in the call is bound too, and a browser context is bound once per call.
func TestBrowserRunKeepsRefsFromAnEarlierCall(t *testing.T) {
	result, calls := runBrowserRefsScript(t, "target", `await page.click("@3"); await task.newPage(); return "ok";`, "", nil)
	if result["error"] != nil || result["value"] != "ok" {
		t.Fatalf("result %v, page calls %v", result, calls.pageMethods())
	}
	if len(calls.Page) != 0 {
		t.Fatalf("wrapper sent page.cdp %v", calls.pageMethods())
	}
	binds := 0
	for _, call := range calls.Task {
		if call.Method != "Browser.setDownloadBehavior" {
			continue
		}
		binds++
		if call.Params["downloadPath"] != "/tmp/dl" || call.Params["browserContextId"] != "C1" || call.Params["behavior"] != "allow" {
			t.Errorf("download binding %v", call.Params)
		}
	}
	if binds != 1 {
		t.Fatalf("%d download bindings for one browser context, task calls %v", binds, calls.Task)
	}
}

// TestBrowserRunBindsEveryCall: each call is its own ego-browser process, so a second call binds downloads again
// rather than trusting an earlier call's binding, and still sends nothing through the page.
func TestBrowserRunBindsEveryCall(t *testing.T) {
	for i := 0; i < 2; i++ {
		_, calls := runBrowserRefsScript(t, "target", `await page.click("@1");`, "", nil)
		if len(calls.Page) != 0 || len(calls.Task) != 2 || calls.Task[1].Method != "Browser.setDownloadBehavior" {
			t.Fatalf("call %d: page %v, task %v", i, calls.pageMethods(), calls.Task)
		}
	}
}

// TestBrowserRunFallsBackToPageDownloadBinding: when the page does not say its target, or the browser session refuses
// the binding, downloads are still bound, through the page as before.
func TestBrowserRunFallsBackToPageDownloadBinding(t *testing.T) {
	for _, scenario := range []string{"no-target", "task-cdp-fails"} {
		_, calls := runBrowserRefsScript(t, scenario, `return 1;`, "", nil)
		if got := strings.Join(calls.pageMethods(), ","); got != "Browser.setDownloadBehavior,Page.setDownloadBehavior" {
			t.Errorf("%s: page calls %s", scenario, got)
		}
	}
}

// TestBrowserRunSiteGuardSkipsFrameTree: with a site allowlist the guard still intercepts document loads through
// Fetch on the page, but takes the main frame from the page's target instead of one more page.cdp call.
func TestBrowserRunSiteGuardSkipsFrameTree(t *testing.T) {
	result, calls := runBrowserRefsScript(t, "target", `return 1;`, "allowlist", []string{"https://allowed.example"})
	if result["error"] != nil {
		t.Fatalf("result %v", result)
	}
	if got := strings.Join(calls.pageMethods(), ","); got != "Fetch.enable,Fetch.disable" {
		t.Fatalf("page calls %s", got)
	}
	_, calls = runBrowserRefsScript(t, "no-target", `return 1;`, "allowlist", []string{"https://allowed.example"})
	if got := calls.pageMethods(); len(got) < 2 || got[0] != "Page.getFrameTree" || got[1] != "Fetch.enable" {
		t.Fatalf("without a target id, page calls %v", got)
	}
}

func TestBrowserDownloadInfoAndChunks(t *testing.T) {
	dir := browserDownloadTestDir(t)
	const name = "browser report.bin"
	data := bytes.Repeat([]byte{0, 0xff, 0x7e, 0x0a}, proto.FileDownloadChunkBytes/4+2)
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	info := downloadInfo(t, name)
	realPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Name != name || info.Path != realPath || info.Size != int64(len(data)) || info.SHA256 != fmt.Sprintf("%x", sha256.Sum256(data)) {
		t.Fatalf("download info: %+v", info)
	}
	for _, tc := range []struct {
		offset, length, count int
		eof                   bool
	}{
		{0, 0, proto.FileDownloadChunkBytes, false},
		{0, 2 * proto.FileDownloadChunkBytes, proto.FileDownloadChunkBytes, false},
		{1, 7, 7, false},
		{proto.FileDownloadChunkBytes, 100, 8, true},
		{len(data), 10, 0, true},
	} {
		chunk := downloadChunk(t, name, tc.offset, tc.length)
		if chunk.Name != name || chunk.Offset != int64(tc.offset) || chunk.Size != info.Size || chunk.EOF != tc.eof ||
			!bytes.Equal(chunk.Data, data[tc.offset:tc.offset+tc.count]) {
			t.Errorf("range %+v: name=%q offset=%d size=%d eof=%t bytes=%d", tc, chunk.Name, chunk.Offset, chunk.Size, chunk.EOF, len(chunk.Data))
		}
	}
}

func TestBrowserDownloadRejectsInvalidFilesAndRanges(t *testing.T) {
	dir := browserDownloadTestDir(t)
	if err := os.Mkdir(filepath.Join(dir, "folder"), 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "large.bin")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	err = f.Truncate(proto.MaxTerminalUploadBytes + 1)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "empty.bin"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", ".", "..", "nul\x00.bin", "/download.bin", "sub/download.bin", `sub\download.bin`, "missing.bin", "folder", "large.bin"} {
		t.Run(fmt.Sprintf("%q", name), func(t *testing.T) {
			if _, err := browserDownloadInfo(mustJSON(map[string]any{"filename": name})); err == nil || strings.Contains(err.Error(), "unknown method") {
				t.Errorf("download_info should reject %q with a download error: %v", name, err)
			}
			if _, err := browserDownloadChunk(mustJSON(map[string]any{"filename": name})); err == nil || strings.Contains(err.Error(), "unknown method") {
				t.Errorf("download_chunk should reject %q with a download error: %v", name, err)
			}
		})
	}
	t.Run("symlink", func(t *testing.T) {
		if err := os.Symlink(filepath.Join(dir, "empty.bin"), filepath.Join(dir, "link.bin")); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("symlink unavailable: %v", err)
			}
			t.Fatal(err)
		}
		if _, err := browserDownloadInfo(mustJSON(map[string]any{"filename": "link.bin"})); err == nil || !strings.Contains(err.Error(), "regular file") {
			t.Errorf("download_info allowed a symlink: %v", err)
		}
		if _, err := browserDownloadChunk(mustJSON(map[string]any{"filename": "link.bin"})); err == nil || !strings.Contains(err.Error(), "regular file") {
			t.Errorf("download_chunk allowed a symlink: %v", err)
		}
	})
	for _, offset := range []int{-1, 1} {
		if _, err := browserDownloadChunk(mustJSON(map[string]any{"filename": "empty.bin", "offset": offset})); err == nil ||
			!strings.Contains(err.Error(), "offset") {
			t.Errorf("offset %d should be refused: %v", offset, err)
		}
	}
}

func TestBrowserDownloadPermissionError(t *testing.T) {
	if runtime.GOOS != "darwin" || os.Geteuid() == 0 {
		t.Skip("requires a non-root macOS filesystem permission check")
	}
	dir := browserDownloadTestDir(t)
	const name = "protected.bin"
	if err := os.WriteFile(filepath.Join(dir, name), nil, 0); err != nil {
		t.Fatal(err)
	}
	assertRefused := func() {
		t.Helper()
		if _, err := browserDownloadInfo(mustJSON(map[string]any{"filename": name})); !errors.Is(err, os.ErrPermission) ||
			!strings.Contains(err.Error(), "Persona browser downloads") {
			t.Errorf("download_info missing actionable permission error: %v", err)
		}
		if _, err := browserDownloadChunk(mustJSON(map[string]any{"filename": name})); !errors.Is(err, os.ErrPermission) ||
			!strings.Contains(err.Error(), "Persona browser downloads") {
			t.Errorf("download_chunk missing actionable permission error: %v", err)
		}
	}
	assertRefused()
	if err := os.Chmod(dir, 0o600); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	assertRefused()
}

func TestBrowserDownloadResolvesPercentEncodedAndDecodedNames(t *testing.T) {
	dir := browserDownloadTestDir(t)
	dirReal, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}

	readFullDownload := func(reqName, diskName string, wantBytes []byte) {
		t.Helper()
		info := downloadInfo(t, reqName)
		wantPath := filepath.Join(dirReal, diskName)
		wantSHA := fmt.Sprintf("%x", sha256.Sum256(wantBytes))
		if info.Name != reqName || info.Path != wantPath || info.Size != int64(len(wantBytes)) || info.SHA256 != wantSHA {
			t.Fatalf("download_info(%q) = %+v, want Name=%q Path=%q Size=%d SHA256=%s", reqName, info, reqName, wantPath, len(wantBytes), wantSHA)
		}
		chunk := downloadChunk(t, reqName, 0, len(wantBytes)+16)
		if chunk.Name != reqName || chunk.Size != int64(len(wantBytes)) || !chunk.EOF || !bytes.Equal(chunk.Data, wantBytes) {
			t.Fatalf("download_chunk(%q) mismatch: name=%q size=%d eof=%t bytes=%q", reqName, chunk.Name, chunk.Size, chunk.EOF, chunk.Data)
		}
	}

	t.Run("disk_encoded_request_decoded", func(t *testing.T) {
		payload := []byte("encoded-on-disk-payload")
		diskName := "%E5%9F%BA%E9%87%91_R07.zip"
		if err := os.WriteFile(filepath.Join(dir, diskName), payload, 0o600); err != nil {
			t.Fatal(err)
		}
		readFullDownload("基金_R07.zip", diskName, payload)
	})

	t.Run("disk_decoded_request_encoded", func(t *testing.T) {
		payload := []byte("decoded-on-disk-payload")
		diskName := "报告 01.zip"
		if err := os.WriteFile(filepath.Join(dir, diskName), payload, 0o600); err != nil {
			t.Fatal(err)
		}
		readFullDownload("%E6%8A%A5%E5%91%8A%2001.zip", diskName, payload)
	})

	t.Run("exact_match_takes_precedence", func(t *testing.T) {
		exactBytes := []byte("exact-match-bytes")
		escapedBytes := []byte("escaped-fallback-bytes")
		if err := os.WriteFile(filepath.Join(dir, "基金_精确.zip"), exactBytes, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "%E5%9F%BA%E9%87%91_%E7%B2%BE%E7%A1%AE.zip"), escapedBytes, 0o600); err != nil {
			t.Fatal(err)
		}
		readFullDownload("基金_精确.zip", "基金_精确.zip", exactBytes)
	})

	t.Run("rejects_percent_encoded_traversal_and_symlinks", func(t *testing.T) {
		if err := os.WriteFile(filepath.Join(filepath.Dir(dir), "secret.txt"), []byte("nope"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "sub", "file.bin"), []byte("sub"), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, bad := range []string{"..%2Fsecret.txt", "%2e%2e", "%2e", "sub%2Ffile.bin", "sub%5Cfile.bin", "nul%00.bin"} {
			for _, call := range []func() error{
				func() error { _, err := browserDownloadInfo(mustJSON(map[string]any{"filename": bad})); return err },
				func() error { _, err := browserDownloadChunk(mustJSON(map[string]any{"filename": bad})); return err },
			} {
				if err := call(); err == nil {
					t.Errorf("accepted unsafe encoded filename %q", bad)
				}
			}
		}
		if err := os.Symlink(filepath.Join(dir, "报告 01.zip"), filepath.Join(dir, "%E9%93%BE%E6%8E%A5.zip")); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("symlink unavailable: %v", err)
			}
			t.Fatal(err)
		}
		for _, call := range []func() error{
			func() error {
				_, err := browserDownloadInfo(mustJSON(map[string]any{"filename": "链接.zip"}))
				return err
			},
			func() error {
				_, err := browserDownloadChunk(mustJSON(map[string]any{"filename": "链接.zip"}))
				return err
			},
		} {
			if err := call(); err == nil || !strings.Contains(err.Error(), "regular file") {
				t.Errorf("allowed symlink via encoded fallback: %v", err)
			}
		}
	})
}
