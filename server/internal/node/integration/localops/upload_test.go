package localops_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func uploadCall(t *testing.T, h *harness, method string, params map[string]any) any {
	t.Helper()
	out, err := h.call(method, params)
	if err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	var v any
	if err := json.Unmarshal(out, &v); err != nil {
		t.Fatalf("%s: decode %s: %v", method, out, err)
	}
	return v
}

func uploadBegin(t *testing.T, h *harness, name string, size int, dest string, extra map[string]any) map[string]any {
	t.Helper()
	p := map[string]any{"name": name, "size": size, "dest": dest}
	for k, v := range extra {
		p[k] = v
	}
	return uploadCall(t, h, "file.upload.begin", p).(map[string]any)
}

func uploadChunk(t *testing.T, h *harness, id string, data []byte) {
	t.Helper()
	uploadCall(t, h, "file.upload.chunk", map[string]any{"upload_id": id, "offset": 0, "data": data})
}

func uploadEnd(t *testing.T, h *harness, id string) proto.UploadedFile {
	t.Helper()
	out := uploadCall(t, h, "file.upload.end", map[string]any{"upload_id": id})
	raw, _ := json.Marshal(out)
	var f proto.UploadedFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("decode end: %v", err)
	}
	return f
}

func callAttachment(t *testing.T, h *harness, name string, data []byte) (proto.UploadedFile, map[string]any) {
	t.Helper()
	begin := uploadBegin(t, h, name, len(data), proto.UploadDestAttachment, nil)
	uploadChunk(t, h, begin["upload_id"].(string), data)
	return uploadEnd(t, h, begin["upload_id"].(string)), begin
}

func callInbox(t *testing.T, h *harness, dir, name string, data []byte) (proto.UploadedFile, map[string]any, error) {
	t.Helper()
	begin, err := h.call("file.upload.begin", map[string]any{
		"name": name, "size": len(data), "dest": proto.UploadDestInbox, "dir": dir,
	})
	if err != nil {
		return proto.UploadedFile{}, nil, err
	}
	var beginMap map[string]any
	_ = json.Unmarshal(begin, &beginMap)
	if _, err := h.call("file.upload.chunk", map[string]any{
		"upload_id": beginMap["upload_id"], "offset": 0, "data": data,
	}); err != nil {
		return proto.UploadedFile{}, beginMap, err
	}
	end, err := h.call("file.upload.end", map[string]any{"upload_id": beginMap["upload_id"]})
	if err != nil {
		return proto.UploadedFile{}, beginMap, err
	}
	var out proto.UploadedFile
	_ = json.Unmarshal(end, &out)
	return out, beginMap, nil
}

// A chat attachment is kept beside the day's pictures in the node's uploads/<date>/ under its own name, the folder
// private to the user; the same name again is numbered, never written over; the hub is told the destination was
// understood; no part file is left; the temp directory gets nothing.
func TestAttachmentUploadKeptUnderItsOwnName(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	h := newHarness(t)
	personaHome := os.Getenv("PERSONA_HOME")
	out, begin := callAttachment(t, h, "Q3 report.pdf", []byte("one"))
	if begin["dest"] != proto.UploadDestAttachment {
		t.Fatalf("begin did not echo dest: %v", begin)
	}
	day := filepath.Dir(out.Path)
	if filepath.Dir(day) != filepath.Join(personaHome, "uploads") || !regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`).MatchString(filepath.Base(day)) {
		t.Fatalf("kept in %s, want %s/<date>", day, filepath.Join(personaHome, "uploads"))
	}
	if out.Name != "Q3 report.pdf" || filepath.Base(out.Path) != "Q3 report.pdf" || out.Size != 3 {
		t.Fatalf("got %+v", out)
	}
	if st, err := os.Stat(day); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("folder %v %v", st, err)
	}
	again, _ := callAttachment(t, h, "Q3 report.pdf", []byte("two"))
	if again.Path != filepath.Join(day, "Q3 report 2.pdf") {
		t.Fatalf("second: %s", again.Path)
	}
	if b, _ := os.ReadFile(out.Path); !bytes.Equal(b, []byte("one")) {
		t.Fatalf("first file was changed: %q", b)
	}
	odd, _ := callAttachment(t, h, "../../escape.txt", []byte("x"))
	if filepath.Dir(odd.Path) != day {
		t.Fatalf("a name left the folder: %s", odd.Path)
	}
	if ents, _ := os.ReadDir(day); len(ents) != 3 {
		t.Fatalf("folder has %v", ents)
	}
	if ents, _ := os.ReadDir(tmp); len(ents) != 0 {
		t.Fatalf("temp directory has %v", ents)
	}
}

// Over the chat's limit it is refused before anything is written.
func TestAttachmentUploadLimit(t *testing.T) {
	h := newHarness(t)
	_, err := h.call("file.upload.begin", map[string]any{
		"name": "big.mov", "size": proto.MaxUploadBytes + 1, "dest": proto.UploadDestAttachment,
	})
	if err == nil {
		t.Fatal("over the limit was accepted")
	}
}

// A file sent to keep lands in ~/Downloads/Persona (made when missing) under its own name; the same name again is
// kept beside it as "name 2.ext", never over it; the hub is told the destination was understood.
func TestInboxUploadKeepsItsNameInTheDefaultFolder(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	h := newHarness(t)
	home := os.Getenv("HOME")
	out, begin, err := callInbox(t, h, "", "Quarterly report.pdf", []byte("one"))
	if err != nil {
		t.Fatal(err)
	}
	if begin["dest"] != proto.UploadDestInbox {
		t.Fatalf("begin did not echo dest: %v", begin)
	}
	want := filepath.Join(home, "Downloads", "Persona", "Quarterly report.pdf")
	if out.Path != want || out.Name != "Quarterly report.pdf" || out.Size != 3 {
		t.Fatalf("got %+v, want %s", out, want)
	}
	again, _, err := callInbox(t, h, "", "Quarterly report.pdf", []byte("two"))
	if err != nil {
		t.Fatal(err)
	}
	if again.Path != filepath.Join(home, "Downloads", "Persona", "Quarterly report 2.pdf") {
		t.Fatalf("second: %s", again.Path)
	}
	if b, _ := os.ReadFile(want); !bytes.Equal(b, []byte("one")) {
		t.Fatalf("first file was changed: %q", b)
	}
	if st, _ := os.Stat(want); st.Mode().Perm() != 0o644 {
		t.Fatalf("mode %v", st.Mode())
	}
	ents, _ := os.ReadDir(filepath.Dir(want))
	if len(ents) != 2 { // no part file left beside them
		t.Fatalf("folder has %v", ents)
	}
}

// The receive folder the config names is used, "~/" in the home or absolute; a name that tries to leave it is
// flattened into it.
func TestInboxUploadConfiguredFolder(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	h := newHarness(t)
	home := os.Getenv("HOME")
	out, _, err := callInbox(t, h, "~/Inbox/from phone", "../../escape.txt", []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, "Inbox", "from phone", ".._.._escape.txt"); out.Path != want {
		t.Fatalf("path %s, want %s", out.Path, want)
	}
	abs := filepath.Join(home, "proj", "in")
	out, _, err = callInbox(t, h, abs, "a.txt", []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	if out.Path != filepath.Join(abs, "a.txt") {
		t.Fatalf("absolute: %+v", out)
	}
}

// A receive folder outside what the phone may write to is refused before anything is made there: outside the home,
// ../ above it, Persona's own folder, a secret one, a link out of the home, a relative path.
func TestInboxUploadFolderCannotEscape(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	h := newHarness(t)
	home := os.Getenv("HOME")
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(home, "out")); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{
		filepath.Join(outside, "in"),
		"~/../elsewhere",
		"~/.persona/inbox",
		"~/.ssh/in",
		"~/out/in",
		"Downloads",
	} {
		if _, _, err := callInbox(t, h, dir, "a.txt", []byte("x")); err == nil {
			t.Errorf("%q: accepted", dir)
		}
	}
	if ents, _ := os.ReadDir(outside); len(ents) != 0 {
		t.Fatalf("made %v outside the home", ents)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(home), "elsewhere")); err == nil {
		t.Fatal("made a folder beside the home")
	}
	if _, err := os.Stat(filepath.Join(home, ".persona", "inbox")); err == nil {
		t.Fatal("made a folder in Persona's folder")
	}
}

// The inbox takes files over the chat's 200 MB, up to its own limit.
func TestInboxUploadSizeLimit(t *testing.T) {
	h := newHarness(t)
	_, err := h.call("file.upload.begin", map[string]any{
		"name": "big.iso", "size": proto.MaxInboxUploadBytes + 1, "dest": proto.UploadDestInbox,
	})
	if err == nil {
		t.Fatal("over the limit was accepted")
	}
	res, err := h.call("file.upload.begin", map[string]any{
		"name": "big.iso", "size": proto.MaxUploadBytes + 1, "dest": proto.UploadDestInbox,
	})
	if err != nil {
		t.Fatal(err)
	}
	var begin map[string]any
	if err := json.Unmarshal(res, &begin); err != nil {
		t.Fatal(err)
	}
	_, _ = h.call("file.upload.abort", map[string]any{"upload_id": begin["upload_id"]})
}
