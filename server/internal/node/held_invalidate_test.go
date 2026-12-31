package node

import (
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/dialogwire"
)

// Node-level reconciliation wires the transcript needle predicate to peer.Seen past the send offset: a queue
// operation carrying the message after the offset prunes the record.
func TestReconcileHeldSendsUsesTranscriptTake(t *testing.T) {
	n, home := testNode(t)
	const id = "0d000000-0000-4000-8000-000000000014"
	text := "Pause the migration and wait for my backup confirmation."
	p := writeTranscript(t, home, home, id, time.Now(),
		`{"type":"system","content":"Held peer message — from Release lead (peer claims name: Persona); review"}`)
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	offset := st.Size()
	appendLines(t, p, `{"type":"queue-operation","operation":"enqueue","timestamp":"2026-12-09T02:30:00Z","content":"`+text+`"}`)
	n.heldSends.Add(id, text, dialogwire.HeldSend{From: "Release lead"}, dialogwire.HeldNoMode, true, time.Now(), offset)

	n.heldSends.Reconcile(id, n.transcriptPath(id), "busy", time.Now())
	if _, _, ok := n.heldSends.Card(id, time.Now()); ok {
		t.Fatal("Reconcile must drop the record once the transcript shows it taken")
	}
}

// Handler-level regression for the ARK scenario: the pane-less screen fallback projects the confirmed held record
// while the dialog is open (status waiting), and stops projecting it after the computer answers (status idle and
// the armed episode ends) — the node stops emitting the stale payload, so the hub card withdraws on its next sync.
func TestSessionScreenDropsHeldAfterEpisodeEnds(t *testing.T) {
	n, home := testNode(t)
	noPaneEnv(t)
	const id = "0d000000-0000-4000-8000-000000000015"
	from := dialogwire.HeldSend{From: "Release lead", FromRuntime: "Antigravity", FromSession: "agy-lead"}
	text := "A stale card must not reappear after the computer handles the message."
	writeOutsideClaude(t, home, id, "claude-desktop-3p", "waiting", nil, nil)
	n.heldSends.Add(id, text, from, dialogwire.HeldNoMode, true, time.Now(), 0)

	screen := func() map[string]any {
		res, err := request(t, n, "session.screen", map[string]any{"session_id": id, "lines": 60, "dialog": true})
		if err != nil {
			t.Fatalf("session.screen: %v", err)
		}
		return res
	}
	if _, ok := screen()["held"]; !ok {
		t.Fatal("the open waiting episode must still project the read-only held payload")
	}
	// Owner answers on the computer: the dialog closes and the process status returns to idle.
	writeOutsideClaude(t, home, id, "claude-desktop-3p", "idle", nil, nil)
	if res := screen(); func() bool { _, ok := res["held"]; return ok }() {
		t.Fatalf("stale held payload projected after the episode ended: %+v", res)
	}
}
