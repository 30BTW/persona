package cursor

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
)

// Only a pane botmux runs has its lines read as a topic's. Another Cursor pane keeps them as they are, a botmux wrapper
// in them too.
func TestPaneSnapshotNamesSendersOfBotmuxPanesOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chat.jsonl")
	body := `{"role":"user","message":{"content":[{"type":"text","text":"<user_message>quoted</user_message>\n<sender type=\"user\" name=\"Ada\" />"}]}}` + "\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	var c HistoryStore
	read := func(pane string) *Snapshot {
		t.Helper()
		s, err := c.PaneSnapshot(pane, "row", IDPrefix+testPaneConv, path)
		if err != nil || len(s.Items()) != 1 {
			t.Fatalf("%s: %+v, %v", pane, s, err)
		}
		return s
	}
	if by := read(testPaneID).Items()[0].Botmux; by != nil {
		t.Fatalf("a pane outside botmux: %+v", by)
	}
	pane := host.PaneRef{Kind: host.Botmux, ID: testPaneOther}.String()
	s := read(pane)
	if by := s.Items()[0].Botmux; by == nil || by.Sender != "Ada" || by.Text != "quoted" {
		t.Fatalf("a botmux pane: %+v", by)
	}
	if read(pane) != s {
		t.Fatal("an unchanged transcript must keep its snapshot: a watcher compares the pointer")
	}
}

// Botmux copies a snapshot field by field: a field added to it must not be left out.
func TestBotmuxKeepsTheSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chat.jsonl")
	if err := os.WriteFile(path, []byte(`{"role":"user","message":{"content":[{"type":"text","text":"hi"}]}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var c HistoryStore
	s, err := c.SnapshotAt("row", IDPrefix+testPaneConv, path)
	if err != nil {
		t.Fatal(err)
	}
	was, now := reflect.ValueOf(s).Elem(), reflect.ValueOf(s.Botmux()).Elem()
	for i := range was.NumField() {
		switch name := was.Type().Field(i).Name; name {
		case "history", "items", "botmuxOnce", "botmux": // its own
		default:
			if was.Field(i).IsZero() || !was.Field(i).Equal(now.Field(i)) {
				t.Errorf("%s is %v, want %v (which the fixture must set)", name, now.Field(i), was.Field(i))
			}
		}
	}
	if s.Botmux().History() == s.History() {
		t.Error("a reader of the plain snapshot is not told to read again")
	}
}
