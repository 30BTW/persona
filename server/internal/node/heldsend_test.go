package node

import (
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/dialogwire"
)

// A screen card's read of a held-message dialog gets the message the node sent that the dialog shows (#25941): the
// newest kept one whose first words are in its message rows. Another session's, one whose words are not on the screen,
// an expired one and a screen without the dialog get nothing.
func TestHeldSendOnScreen(t *testing.T) {
	raw, err := os.ReadFile("../screen/testdata/claude-2.1.337-held-message-120.txt")
	if err != nil {
		t.Fatal(err)
	}
	screenText := string(raw)
	const id = "0d000000-0000-4000-8000-00000000000a"
	from := dialogwire.HeldSend{From: "Release lead", FromRuntime: "Antigravity", FromSession: "agy-lead"}
	var l heldSendLog
	if _, ok := l.on(id, screenText); ok {
		t.Fatal("nothing kept, something found")
	}
	now := time.Now()
	l.add(id, "Drop the staging database tonight", from, now)
	if _, ok := l.on(id, screenText); ok {
		t.Fatal("a message the dialog does not show was taken for it")
	}
	const text = "Pause the database migration you are running now and wait until I confirm the backup is done (about 20 more minutes).\n\nThen paste the rollback script."
	l.add(id, text, from, now)
	l.add("another-session", text, dialogwire.HeldSend{From: "Someone else"}, now)
	got, ok := l.on(id, screenText)
	if !ok || got.Text != text || got.From != "Release lead" || got.FromRuntime != "Antigravity" || got.FromSession != "agy-lead" {
		t.Fatalf("on: %+v %v", got, ok)
	}
	if _, ok := l.on(id, "⏺ Done.\n\n❯ "); ok {
		t.Fatal("a screen without the dialog")
	}
	var old heldSendLog
	old.add(id, text, from, now.Add(-heldSendKeep-time.Minute))
	if _, ok := old.on(id, screenText); ok {
		t.Fatal("an expired message")
	}
}
