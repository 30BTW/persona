package bookmarks_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/bookmarks"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

func TestBookmarkPreviewRefusesIncompleteOrUnboundedInput(t *testing.T) {
	b, sp := reading(t, false)
	prior := encoded(t, b)
	samples := []string{
		"", "<html><a href='https://example.com'>Fake</a></html>", netscape,
		netscape + "<dl><a href='https://example.org'>Broken</dl>",
		netscape + "<dl><h3>Only heading</h3></dl>",
		netscape + "<dl><dl></dl>", export("<h3></h3>"),
		export("<a href='https://example.org'>One<a>Two</a></a>"),
		export("a\x00b"), export(string([]byte{0xff})), export("<dl/>"),
		export(strings.Repeat("<dl>", bookmarks.MaxDepth+1) + strings.Repeat("</dl>", bookmarks.MaxDepth+1)),
		strings.Repeat("x", bookmarks.MaxBytes+1),
		export(strings.Repeat(link("https://example.com/read", "Label"), bookmarks.MaxRows+1)),
	}
	for i, source := range samples {
		if _, err := bookmarks.Preview(b, sp.ID, source, "", 0); err == nil {
			t.Errorf("accepted invalid fixture %d", i)
		}
	}
	if prior != encoded(t, b) {
		t.Fatal("an invalid preview mutated the library")
	}
}

func TestBookmarkPreviewIgnoresInertMarkupAndExtraAttributes(t *testing.T) {
	b, sp := reading(t, false)
	source := "\ufeff" + export(`
        <SCRIPT><A HREF="https://example.com/never">Do not follow</A></SCRIPT>
        <TEMPLATE><A HREF="https://example.org/ignore">Do not keep</A></TEMPLATE>
        <!-- <A HREF="https://example.org/ignore">Comment</A> -->
        <dt><h3 ADD_DATE="100">Articles</h3>
        <dl><p>
          <dt><a href="https://example.org/?secret=1" ICON_URI="https://example.org/icon">https://example.org/?secret=1</a>
          <dd>Private annotation that must not become a clip
          <dt><a href="https://example.com/b">Two<br>lines</a>
        </dl><p>`)
	p, err := bookmarks.Preview(b, sp.ID, source, "", 0)
	if err != nil || p.Total != 2 || p.Rows[0].Title != "example.org" || p.Rows[1].Title != "Two lines" ||
		strings.Contains(encoded(t, p), "secret") || strings.Contains(encoded(t, p), "annotation") {
		t.Fatal(p, err)
	}
	if _, err := bookmarks.Apply(b, sp.ID, source, p.Revision, []int{2}, at); err != nil {
		t.Fatal(err)
	}
	if len(sp.Entities) != 1 || sp.Entities[0].Values["source"] != "Articles" || sp.Entities[0].Values["gist"] != nil {
		t.Fatal(sp.Entities)
	}
}

func TestBookmarkImportPreservesExistingReadStatusNotesAndEarlierClips(t *testing.T) {
	b, sp := reading(t, true)
	var clip *kernel.Entity
	for _, e := range sp.Entities {
		if e.Type == "clip" {
			clip = e
			break
		}
	}
	if clip == nil {
		t.Fatal("reading template has no sample clip")
	}
	e, err := sp.PutEntity(b, kernel.EntityInput{ID: clip.ID, Values: map[string]any{"read": true, "gist": "original summary"}}, at)
	if err != nil {
		t.Fatal(err)
	}
	old := encoded(t, sp.Entities)
	count := len(sp.Entities)
	source := export(link(e.Values["url"].(string), "Renamed") + link("https://example.org/new", "Unread"))
	p, err := bookmarks.Preview(b, sp.ID, source, "", 0)
	if err != nil || p.Existing != 1 || p.New != 1 {
		t.Fatal(p, err)
	}
	if _, err := bookmarks.Apply(b, sp.ID, source, p.Revision, []int{1}, at); err == nil {
		t.Fatal("overwrote existing clip")
	}
	if _, err := bookmarks.Apply(b, sp.ID, source, p.Revision, []int{2}, at); err != nil {
		t.Fatal(err)
	}
	if len(sp.Entities) != count+1 || encoded(t, sp.Entities[:count]) != old {
		t.Fatal("changed existing reading records")
	}
}

func TestBookmarkImportRefusesEditedOrUnrelatedSchemas(t *testing.T) {
	b, sp := reading(t, false)
	html := export(link("https://example.com", "Read"))
	if _, err := bookmarks.Preview(b, "", html, "", 0); err == nil {
		t.Fatal("implicit destination")
	}
	for _, typ := range sp.Types {
		if typ.Key == "clip" {
			for i, p := range typ.Props {
				if p.Key == "url" {
					typ.Props[i].Kind = kernel.KindText
				}
			}
		}
	}
	if _, err := bookmarks.Preview(b, sp.ID, html, "", 0); err == nil {
		t.Fatal("accepted incompatible URL field")
	}
}

func TestBookmarkAttributeNamesAndValuesAreNotInterchangeable(t *testing.T) {
	b, sp := reading(t, false)
	html := export(`
        <DT><A TITLE="literal href='test'" HREF="https://example.org/a">Quoted</A>
        <DT><a HREF=https://example.org/b?href=inner data-href="ignored">Bare</a>
        <DT><a href='https://example.org/c' TITLE='a > b' HreF="https://example.org/d">Ambiguous</a>
        <DT><a href="https://example.org/e" href>Duplicate empty</a>
        <DT><a data-label="&quot; href=&quot;" href = "https://example.org/f">Entity</a>
        <DT><a href='https://example.org/g' HREF='https://example.org/g'>Repeated</a>`)
	p, err := bookmarks.Preview(b, sp.ID, html, "", 0)
	if err != nil || p.Total != 6 || p.New != 3 || p.Rejected != 3 {
		t.Fatal(p, err)
	}
	for i, row := range p.Rows {
		switch i + 1 {
		case 1, 2, 5:
			if row.Result != bookmarks.New {
				t.Fatal(row)
			}
		default:
			if row.Result != bookmarks.Rejected || row.Reason != "invalid_link" || row.Title != "" {
				t.Fatal(row)
			}
		}
	}
	if _, err := bookmarks.Apply(b, sp.ID, html, p.Revision, []int{1, 3}, at); err == nil || len(sp.Entities) != 0 {
		t.Fatal("ambiguous anchor accepted")
	}
}
