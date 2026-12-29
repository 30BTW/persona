package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/bookmarks"
	"github.com/nwverse/persona-extensions/extensions/spaces/internal/templates"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
)

const bookmarkFixture = `<!DOCTYPE NETSCAPE-Bookmark-file-1>
<DL><p>
    <DT><A HREF="https://example.org/first">First</A>
    <DT><H3>Reference</H3>
    <DL><p><DT><A HREF="https://example.com/secret?private=1">Second</A></DL><p>
</DL><p>`

func TestBookmarksLocalCommandAndLostReceipt(t *testing.T) {
	dir := t.TempDir()
	var id string
	err := store.Open(dir).Update(func(b *kernel.Base, now time.Time) error {
		sp, err := templates.Apply(b, "reading", "Inbox", false, now)
		if err != nil {
			return err
		}
		id = sp.ID
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	call := func(mode string, out io.Writer, options ...string) error {
		t.Helper()
		args := append([]string{"bookmarks", mode, "--data", dir, "--space", id}, options...)
		handled, err := dispatch(args, strings.NewReader(bookmarkFixture), out)
		if !handled {
			t.Fatal("unexpected command dispatch")
		}
		return err
	}
	disk := func() []byte {
		data, err := os.ReadFile(filepath.Join(dir, "spaces.json"))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	original := disk()
	var out bytes.Buffer
	if err := call("preview", &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "private") || !bytes.Equal(original, disk()) {
		t.Fatal("unexpected preview side effect")
	}
	var preview bookmarks.Report
	if err := json.Unmarshal(out.Bytes(), &preview); err != nil || preview.New != 2 {
		t.Fatal(preview, err)
	}
	args := []string{"--revision", preview.Revision, "--select", "2"}
	if err := call("apply", bookmarkBrokenWriter{}, args...); err == nil {
		t.Fatal("did not report lost reply")
	}
	applied := disk()
	if bytes.Equal(original, applied) {
		t.Fatal("save never reached the store")
	}
	if err := call("apply", io.Discard, args...); err == nil || !bytes.Equal(applied, disk()) {
		t.Fatal("duplicate after retry")
	}
	if err := store.Open(dir).View(func(b *kernel.Base) error {
		sp, err := b.Space(id)
		if err != nil {
			return err
		}
		if len(sp.Entities) != 1 || sp.Entities[0].Title != "Second" || sp.Entities[0].Values["source"] != "Reference" {
			t.Fatal(sp.Entities)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

type bookmarkBrokenWriter struct{}

func (bookmarkBrokenWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestBookmarksLocalArgumentsAndSizeLimit(t *testing.T) {
	for _, args := range [][]string{
		{"send"}, {"apply", "--space", "s1"}, {"apply", "--revision", "r", "--space", "s1", "--select", "one"},
		{"apply", "--revision", "r", "--space", "s1", "--select", "1,0"},
		{"apply", "--revision", "r", "--space", "s1", "--select", "1,1"},
		{"preview", "--space", "   "},
		{"preview", "--space", "s1", "--revision", "   "},
		{"preview", "--space", "s1", "--data", "   "},
		{"preview", "--space", "s1", "--select", "1"}, {"preview", "--space", "s1", "--space", "s2"},
		{"preview", "--space", "s1", "--offset", "12"}, {"preview", "--space", "s1", "extra"},
	} {
		var out bytes.Buffer
		if err := runBookmarks(args, strings.NewReader(bookmarkFixture), &out); err == nil || out.Len() != 0 {
			t.Fatal(args)
		}
	}
	input := strings.NewReader(strings.Repeat("x", bookmarks.MaxBytes+1))
	if err := runBookmarks([]string{"preview", "--space", "s1", "--data", t.TempDir()}, input, io.Discard); err != bookmarks.ErrLimit {
		t.Fatal(err)
	}
	var help strings.Builder
	if err := runBookmarks([]string{"help"}, strings.NewReader(""), &help); err != nil || !strings.Contains(help.String(), "--select") {
		t.Fatal(err)
	}
}
