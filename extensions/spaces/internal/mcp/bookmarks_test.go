package mcp

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
)

func TestBookmarkToolsCheckDestinationAndRestart(t *testing.T) {
	dir := t.TempDir()
	first := start(t, store.Open(dir))
	defer first.finish()
	dest := first.done("space_write", `{"template":"reading","name":"Articles"}`)
	space := get(t, dest, "id")
	file := `<!DOCTYPE NETSCAPE-Bookmark-file-1><DL><p>
        <DT><A HREF="https://example.org/hidden?private=1">A</A>
        <DT><A HREF="https://example.org/b">B</A>
    </DL><p>`
	input := map[string]any{"space_id": space, "html": file}
	initial := first.done("bookmark_preview", rawArgs(t, input))
	if get(t, initial, "new") != 2.0 || strings.Contains(rawArgs(t, asMap(t, initial)), "private") {
		t.Fatal(initial)
	}
	token := get(t, initial, "revision")
	second := start(t, store.Open(dir))
	defer second.finish()
	first.done("entity_write", `{"type":"clip","title":"Already here","values":{"url":"https://example.org/b","read":true}}`)
	input["revision"] = token
	input["rows"] = []int{1}
	second.failed("bookmark_apply", rawArgs(t, input))
	delete(input, "revision")
	delete(input, "rows")
	fresh := second.done("bookmark_preview", rawArgs(t, input))
	if get(t, fresh, "already_saved") != 1.0 {
		t.Fatal(fresh)
	}
	input["revision"] = get(t, fresh, "revision")
	input["rows"] = []int{1, 2}
	second.failed("bookmark_apply", rawArgs(t, input))
	input["rows"] = []int{1}
	receipt := second.done("bookmark_apply", rawArgs(t, input))
	if get(t, receipt, "added", 0, "row") != 1.0 || strings.Contains(rawArgs(t, asMap(t, receipt)), "private") {
		t.Fatal(receipt)
	}
	first.failed("bookmark_apply", rawArgs(t, input))
	read := first.done("query", `{"type":"clip","where":[{"field":"read","op":"eq","value":true}]}`)
	if get(t, read, "total") != 1.0 {
		t.Fatal(read)
	}
	for _, extra := range []string{`"rows":[1]`, `"html":"other"`, `"Space_id":"other"`, `"offset":null`, `"offset":1`} {
		first.failed("bookmark_preview", fmt.Sprintf(`{"space_id":%q,"html":%q,%s}`, space, file, extra))
	}
}
