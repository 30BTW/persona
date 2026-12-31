package claude

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/dialogwire"
)

// A screen card's read of a held-message dialog gets the message the node sent that the dialog shows (#25941): the
// newest kept one whose first words are in its message rows. Another session's, one whose words are not on the screen,
// an expired one and a screen without the dialog get nothing.
func TestHeldSendOnScreen(t *testing.T) {
	raw, err := os.ReadFile("../../../screen/testdata/claude-2.1.337-held-message-120.txt")
	if err != nil {
		t.Fatal(err)
	}
	screenText := string(raw)
	const id = "0d000000-0000-4000-8000-00000000000a"
	from := dialogwire.HeldSend{From: "Release lead", FromRuntime: "Antigravity", FromSession: "agy-lead"}
	var l HeldSends
	if _, ok := l.On(id, screenText); ok {
		t.Fatal("nothing kept, something found")
	}
	now := time.Now()
	l.Add(id, "Drop the staging database tonight", from, "", false, now, 0)
	if _, ok := l.On(id, screenText); ok {
		t.Fatal("a message the dialog does not show was taken for it")
	}
	const text = "Pause the database migration you are running now and wait until I confirm the backup is done (about 20 more minutes).\n\nThen paste the rollback script."
	l.Add(id, text, from, dialogwire.HeldNoMode, true, now, 0)
	l.Add("another-session", text, dialogwire.HeldSend{From: "Someone else"}, "", false, now, 0)
	got, ok := l.On(id, screenText)
	if !ok || got.Text != text || got.From != "Release lead" || got.FromRuntime != "Antigravity" || got.FromSession != "agy-lead" {
		t.Fatalf("on: %+v %v", got, ok)
	}
	if _, ok := l.On(id, "⏺ Done.\n\n❯ "); ok {
		t.Fatal("a screen without the dialog")
	}
	var old HeldSends
	old.Add(id, text, from, "", false, now.Add(-heldSendKeep-time.Minute), 0)
	if _, ok := old.On(id, screenText); ok {
		t.Fatal("an expired message")
	}
}

// A Claude session Persona cannot read a terminal pane from (the desktop app or an IDE extension) never shows the
// held-message dialog on a screen read, so the screen-matched `on` path cannot feed its card (#25972). The node still
// keeps the message it sent with the sender and full text; `latest` hands the newest live one to the read-only card
// projection without requiring a dialog match. Expired entries and other sessions are not returned.
func TestHeldSendLatestForReadOnlyCard(t *testing.T) {
	const id = "0d000000-0000-4000-8000-00000000000b"
	from := dialogwire.HeldSend{From: "Release lead", FromRuntime: "Antigravity", FromSession: "agy-lead"}
	now := time.Now()

	var l HeldSends
	if _, ok := l.latest(id, now); ok {
		t.Fatal("empty log returned a held send")
	}

	l.Add(id, "older message", from, dialogwire.HeldMismatch, true, now.Add(-time.Hour), 0)
	newest := "Pause the migration and wait for my backup confirmation."
	l.Add(id, newest, from, dialogwire.HeldNoMode, true, now, 0)
	l.Add("other-session", "someone else's message", dialogwire.HeldSend{From: "Someone else"}, "", false, now, 0)

	got, ok := l.latest(id, now)
	if !ok {
		t.Fatal("latest live held send not found")
	}
	if got.send.Text != newest || got.send.From != "Release lead" || got.send.FromRuntime != "Antigravity" || got.send.FromSession != "agy-lead" {
		t.Fatalf("latest = %+v, want the newest full HeldSend", got)
	}
	if got.cause != dialogwire.HeldNoMode || !got.held {
		t.Fatalf("latest record lost cause/evidence: cause=%q held=%v", got.cause, got.held)
	}
	if rev := got.cardRev(); len(rev) != 16 || !strings.HasPrefix(rev, "ro") {
		t.Fatalf("cardRev = %q, want ro + 14 hex chars", rev)
	}
	// The same occurrence is stable across reads; a different text/time is a new revision.
	if got.cardRev() != got.cardRev() {
		t.Fatal("cardRev not stable for one record")
	}

	// The newest entry past the keep window is skipped; an older live one is still returned.
	var aged HeldSends
	aged.Add(id, "still live", from, "", true, now.Add(-time.Minute), 0)
	aged.Add(id, "expired newest", from, "", true, now.Add(-heldSendKeep-time.Minute), 0)
	got, ok = aged.latest(id, now)
	if !ok || got.send.Text != "still live" {
		t.Fatalf("latest should skip the expired newest and return the older live one: %+v %v", got, ok)
	}
}

// ARK review of merged #26464 (P2, follow-up issue #26490): the pane-less read-only held record lived for the full
// 24h keep window and was never invalidated once Claude delivered or denied the message on the computer, so a later
// unrelated block re-showed a stale card. The log reconciliation prunes records whose transcript shows the message
// taken and drops the newest projected record once its Held-message waiting episode ends.

func heldInvRecord(text string, at time.Time) heldSend {
	return heldSend{
		send:   dialogwire.HeldSend{From: "Release lead", FromRuntime: "Antigravity", FromSession: "agy-lead", Text: text},
		cause:  dialogwire.HeldNoMode,
		held:   true,
		at:     at,
		offset: 1234,
	}
}

// A record whose transcript evidence shows the message taken is pruned.
func TestHeldSendReconcileDropsTakenRecord(t *testing.T) {
	const id = "0d000000-0000-4000-8000-00000000000f"
	now := time.Now()
	l := &HeldSends{sent: map[string][]heldSend{id: {heldInvRecord("Pause the migration and wait for my backup confirmation.", now)}}}

	l.reconcile(id, now, func(heldSend) bool { return true }, HeldEpisodeFromStatus(""))
	if _, ok := l.latest(id, now); ok {
		t.Fatal("a record whose message was taken must be reconciled away")
	}
	if l.HasConfirmed(id, now) {
		t.Fatal("hasConfirmed must be false after the taken record is pruned")
	}
}

// The waiting dialog arms the newest record; the first terminal status afterwards (Deliver -> busy turn,
// Deny/expire -> idle) drops that occurrence. A still-waiting status keeps it.
func TestHeldSendReconcileEpisodeLatch(t *testing.T) {
	const id = "0d000000-0000-4000-8000-000000000010"
	now := time.Now()
	l := &HeldSends{sent: map[string][]heldSend{id: {heldInvRecord("A message the owner answers on the computer.", now)}}}

	l.reconcile(id, now, nil, HeldEpisodeFromStatus("waiting"))
	got, ok := l.latest(id, now)
	if !ok || !got.armed {
		t.Fatalf("waiting poll must arm and keep the newest record: %+v ok=%v", got, ok)
	}
	l.reconcile(id, now.Add(time.Second), nil, HeldEpisodeFromStatus("waiting"))
	if _, ok := l.latest(id, now.Add(time.Second)); !ok {
		t.Fatal("record must survive while the dialog is open")
	}
	l.reconcile(id, now.Add(2*time.Second), nil, HeldEpisodeFromStatus("idle"))
	if _, ok := l.latest(id, now.Add(2*time.Second)); ok {
		t.Fatal("armed record must be dropped when the waiting episode ends")
	}
}

// A terminal status observed before any waiting observation must not drop a fresh record (send/status race): the
// dialog may not have been observed yet; the transcript-take predicate is the authoritative backstop.
func TestHeldSendReconcileTerminalWithoutArmKeepsRecord(t *testing.T) {
	const id = "0d000000-0000-4000-8000-000000000011"
	now := time.Now()
	l := &HeldSends{sent: map[string][]heldSend{id: {heldInvRecord("Fresh record, status read raced.", now)}}}
	l.reconcile(id, now, nil, HeldEpisodeFromStatus("idle"))
	if _, ok := l.latest(id, now); !ok {
		t.Fatal("an un-armed record must not be dropped on a single terminal read")
	}
}

// Episode invalidation targets only the newest (projected) record: an older queued hold survives the newest dialog
// ending and is armed only once it becomes newest and is observed waiting itself. Other sessions are untouched.
func TestHeldSendReconcileScopedToNewestAndSession(t *testing.T) {
	const id = "0d000000-0000-4000-8000-000000000012"
	const other = "0d000000-0000-4000-8000-000000000013"
	now := time.Now()
	l := &HeldSends{sent: map[string][]heldSend{
		id: {
			heldInvRecord("older queued hold", now.Add(-time.Hour)),
			heldInvRecord("newest dialog hold", now),
		},
		other: {heldInvRecord("other session hold", now)},
	}}
	l.reconcile(id, now, nil, HeldEpisodeFromStatus("waiting"))
	l.reconcile(id, now.Add(time.Second), nil, HeldEpisodeFromStatus("idle"))
	got, ok := l.latest(id, now.Add(time.Second))
	if !ok || got.send.Text != "older queued hold" {
		t.Fatalf("only the answered newest record should drop; latest=%+v ok=%v", got, ok)
	}
	if got.armed {
		t.Fatal("the older record must not inherit the newest's armed latch")
	}
	if _, ok := l.latest(other, now); !ok {
		t.Fatal("other session's record must survive")
	}
	l.reconcile(id, now.Add(2*time.Second), nil, HeldEpisodeFromStatus("waiting"))
	l.reconcile(id, now.Add(3*time.Second), nil, HeldEpisodeFromStatus("idle"))
	if _, ok := l.latest(id, now.Add(3*time.Second)); ok {
		t.Fatal("the older record should drop after its own episode ends")
	}
}
