package mcpcatalog

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
)

func TestOnlyTheOwnersConversationsKeepAnOpeningList(t *testing.T) {
	rows := recordtest.New(map[string]recordtest.Row{
		"owner": {Launcher: "claude"}, "visitor": {Visitor: true}, "guest": {Guest: []string{"kb_search"}}, "guest without tools": {Guest: []string{}},
	})
	for id, want := range map[string]bool{"owner": true, "unrecorded": true, "visitor": false, "guest": false, "guest without tools": false} {
		v, _ := rows.Get(id)
		if got := KeepsOpeningList(v); got != want {
			t.Errorf("%s keeps an opening list = %v, want %v", id, got, want)
		}
		if RecordsOpeningList(v, true) {
			t.Errorf("%s has no frozen opening record to put a list into", id)
		}
	}
}
