package bookmarks_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/bookmarks"
	"github.com/nwverse/persona-extensions/extensions/spaces/internal/templates"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

const netscape = `<!DOCTYPE NETSCAPE-Bookmark-file-1>
<META HTTP-EQUIV="Content-Type" CONTENT="text/html; charset=UTF-8">
<TITLE>Bookmarks</TITLE><H1>Bookmarks</H1>`

func export(content string) string { return netscape + "<DL><p>" + content + "</DL><p>" }
func link(address, title string) string {
	return `<DT><A HREF="` + address + `" ADD_DATE="123" ICON="data:image/png;base64,omitted">` + title + "</A>\n"
}

var at = time.Date(2028, 2, 29, 10, 15, 0, 0, time.UTC)

func reading(t *testing.T, samples bool) (*kernel.Base, *kernel.Space) {
	t.Helper()
	b := &kernel.Base{Format: 1}
	sp, err := templates.Apply(b, "reading", "Articles", samples, at)
	if err != nil {
		t.Fatal(err)
	}
	return b, sp
}

func encoded(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestBookmarksPreviewAndSelectedSave(t *testing.T) {
	b, sp := reading(t, false)
	source := export(`<DT><H3>Articles &amp; notes</H3><DL><p>
        <DT><H3>Travel</H3><DL><p>` +
		link("https://Example.com:443/hidden/path?q=private&amp;lang=ja#section", "A <b>short</b> &amp; useful guide") +
		link("https://example.com/hidden/path?q=private&amp;lang=ja#section", "Another label") +
		`</DL><p>` + link("https://example.com/next", "Later") + `</DL><p>` +
		link("https://example.org", "Outside"))
	before := encoded(t, b)
	p, err := bookmarks.Preview(b, sp.ID, source, "", 0)
	if err != nil || p.Total != 4 || p.New != 3 || p.Duplicates != 1 || len(p.Rows) != 4 || len(p.Revision) != 64 {
		t.Fatal(p, err)
	}
	if p.Rows[0].Title != "A short & useful guide" || p.Rows[0].Folder != "Articles & notes / Travel" ||
		p.Rows[1].SameAs != 1 || p.Rows[2].Folder != "Articles & notes" || p.Rows[3].Folder != "" {
		t.Fatal(p.Rows)
	}
	for _, private := range []string{"hidden/path", "private", "section", "image/png", "omitted"} {
		if strings.Contains(encoded(t, p), private) {
			t.Fatal("preview disclosed address or metadata", private)
		}
	}
	if before != encoded(t, b) {
		t.Fatal("preview modified the library")
	}
	out, err := bookmarks.Apply(b, sp.ID, source, p.Revision, []int{1, 4}, at)
	if err != nil || len(out.Added) != 2 || len(sp.Entities) != 2 {
		t.Fatal(out, err)
	}
	clip := sp.Entities[0]
	if clip.Title != "A short & useful guide" || clip.Values["source"] != "Articles & notes / Travel" ||
		clip.Values["url"] != "https://Example.com:443/hidden/path?q=private&lang=ja#section" || clip.Values["read"] != false {
		t.Fatal(clip)
	}
	if strings.Contains(encoded(t, out), "private") {
		t.Fatal("receipt exposed the URL")
	}
	saved := encoded(t, b)
	if _, err := bookmarks.Apply(b, sp.ID, source, p.Revision, []int{1}, at); err == nil || saved != encoded(t, b) {
		t.Fatal("replayed a stale save")
	}
	again, err := bookmarks.Preview(b, sp.ID, source, "", 0)
	if err != nil || again.Existing != 2 || again.New != 1 || again.Duplicates != 1 {
		t.Fatal(again, err)
	}
}

func TestBookmarkMatchingPreservesDistinctFragmentsAndQueries(t *testing.T) {
	b, sp := reading(t, false)
	urls := []string{
		"https://example.com", "https://EXAMPLE.COM:443/", "http://example.com/", "http://EXAMPLE.com:80/",
		"https://example.com/#one", "https://example.com/#two", "https://example.com/?a=1&amp;b=2",
		"https://example.com/?b=2&amp;a=1", "https://example.com/a%2Fb", "https://example.com/a/b",
		"https://example.com:8443/", "https://example.com/Read", "https://example.com/read",
	}
	var body strings.Builder
	for _, item := range urls {
		body.WriteString(link(item, "Sample"))
	}
	got, err := bookmarks.Preview(b, sp.ID, export(body.String()), "", 0)
	if err != nil || got.Duplicates != 2 || got.New != len(urls)-2 {
		t.Fatal(got, err)
	}
}

func TestUnsafeOrUnusableLinksRemainUnselectable(t *testing.T) {
	b, sp := reading(t, false)
	var body strings.Builder
	for _, v := range []string{"javascript:void(0)", "file:///private/file", "data:text/plain,private", "mailto:me@example.com", "//example.com/private", "https://secret@example.com/document", "https://example.com:70000", "https://example.com/a b", "https://example.com/\u202eprivate", "https://example.com/%zz"} {
		body.WriteString(link(v, "private title"))
	}
	body.WriteString(`<DT><A HREF="https://example.com/a" href="https://example.com/b">private title</A>`)
	body.WriteString(link("https://example.org/ok", ""))
	source := export(body.String())
	p, err := bookmarks.Preview(b, sp.ID, source, "", 0)
	if err != nil || p.New != 1 || p.Rejected != 11 || p.Total != 12 || strings.Contains(encoded(t, p), "private") {
		t.Fatal(p, err)
	}
	if _, err := bookmarks.Apply(b, sp.ID, source, p.Revision, []int{12, 1}, at); err == nil || len(sp.Entities) != 0 {
		t.Fatal("partially saved a rejected selection")
	}
	if _, err := bookmarks.Apply(b, sp.ID, source, p.Revision, []int{12}, at); err != nil || sp.Entities[0].Title != "example.org" {
		t.Fatal(err)
	}
}

func TestBookmarkPagesPinExportAndReadingSpace(t *testing.T) {
	b, sp := reading(t, false)
	var body strings.Builder
	for i := range 24 {
		body.WriteString(link(fmt.Sprintf("https://example.org/article/%d", i), "Read later"))
	}
	source := export(body.String())
	first, err := bookmarks.Preview(b, sp.ID, source, "", 0)
	if err != nil || first.Next < 1 || len(first.Rows) != first.Next {
		t.Fatal(first, err)
	}
	second, err := bookmarks.Preview(b, sp.ID, source, first.Revision, first.Next)
	if err != nil || second.Rows[0].Number != first.Next+1 || len(second.Rows)+first.Next != 24 || second.New != first.New {
		t.Fatal(second, err)
	}
	for _, offset := range []int{-1, 1, 2400} {
		if _, err := bookmarks.Preview(b, sp.ID, source, first.Revision, offset); err == nil {
			t.Fatal(offset)
		}
	}
	if _, err := bookmarks.Preview(b, sp.ID, source, "", first.Next); err == nil {
		t.Fatal("page did not require revision")
	}
	if _, err := bookmarks.Preview(b, sp.ID, source+" ", first.Revision, first.Next); err == nil {
		t.Fatal("accepted different file")
	}
	other, err := templates.Apply(b, "reading", "Other", false, at)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bookmarks.Apply(b, other.ID, source, first.Revision, []int{1}, at); err == nil {
		t.Fatal("accepted cross-space token")
	}
	for _, choices := range [][]int{nil, {0}, {1, 1}, {25}, {1, 2, 0}} {
		if _, err := bookmarks.Apply(b, sp.ID, source, first.Revision, choices, at); err == nil {
			t.Fatalf("accepted %v", choices)
		}
	}
	if len(sp.Entities) != 0 || len(other.Entities) != 0 {
		t.Fatal("selection refusal changed the board")
	}
}
