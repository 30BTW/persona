package healthtell

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

func TestMain(m *testing.M) {
	os.Exit(dbtest.Main(m))
}

// openClaimedDB is a serving manager's database after its Health was handed to the extension: the guards are on, the
// writer lease is held and the old tables are closed. Opening it again is a restarted manager.
func openClaimedDB(t *testing.T, url string) *db.DB {
	t.Helper()
	database, err := db.Open(t.Context(), url, db.ManagerSet)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(database.Close)
	lease, err := database.TakeoverManagerWriterLease(t.Context(), "tell-claimed-test", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	database.SetWriterLease(lease)
	if err := database.EnableHealthAuthority(t.Context()); err != nil {
		t.Fatal(err)
	}
	a, err := database.HealthAuthoritySnapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if a.State == db.HealthAuthorityLegacy {
		if a, err = database.FreezeHealthAuthority(t.Context(), a.Epoch); err != nil {
			t.Fatal(err)
		}
		if a, err = database.ClaimHealthAuthority(t.Context(), db.HealthAuthorityClaim{ExpectedEpoch: a.Epoch,
			Target:   db.HealthAuthorityTarget{Extension: "health", StorageKey: "space", SpaceID: "space", InstallationGeneration: 7},
			Evidence: db.HealthAuthorityEvidence{Source: "confirmed", AuthorizationDigest: "sha256:owner"}}); err != nil {
			t.Fatal(err)
		}
	}
	if a.State != db.HealthAuthorityClaimed {
		t.Fatalf("authority = %+v", a)
	}
	return database
}

// TestDeliverOnAClaimedDatabase is the owner's case: Health belongs to the extension, and a sentence still reaches
// the conversation, once, through a lost answer, a moved pointer and restarts, with nothing written to health_tells.
func TestDeliverOnAClaimedDatabase(t *testing.T) {
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	// A database of its own: the claim cannot be taken back.
	url, err := dbtest.Clone(t.Context(), base, "", dbtest.Scratch(base))
	if err != nil {
		t.Fatal(err)
	}
	database := openClaimedDB(t, url)
	_, h, _ := newFake(t)
	h.SetStore(database)
	c := New(h)

	first, err := deliver(t, c, "tell-pg-1")
	if err != nil || !first.accepted || len(h.starts) != 1 {
		t.Fatalf("delivery = %+v err=%v starts=%d", first, err, len(h.starts))
	}
	h.open["mac/"+first.sessionID] = true
	h.sendErr = context.DeadlineExceeded
	if out, err := deliver(t, c, "tell-pg-2"); err != nil || !out.unknown || out.sessionID != first.sessionID {
		t.Fatalf("lost answer = %+v err=%v", out, err)
	}
	h.sendErr = nil
	// A manager stopped in the middle of a send leaves its claim.
	if state, err := database.ClaimSend(t.Context(), receiptID("health-tell:tell-pg-3"), "mac", first.sessionID); err != nil || state != "" {
		t.Fatalf("claim = %q %v", state, err)
	}

	database.SetWriterLease(nil)
	again := openClaimedDB(t, url)
	h.SetStore(again)
	c = New(h)
	openTrainingChat(t, c, h, "another-chat")
	starts, sent := len(h.starts), len(h.sent)
	for id, session := range map[string]string{"tell-pg-1": "", "tell-pg-2": first.sessionID, "tell-pg-3": first.sessionID} {
		accepted := id == "tell-pg-1" // a start, whose receipt names no conversation
		out, err := deliver(t, c, id)
		if err != nil || out.accepted != accepted || out.unknown == accepted || out.sessionID != session {
			t.Errorf("%s after the restart = %+v err=%v", id, out, err)
		}
		found, _, ok, at, err := c.ClaimedReceipt(t.Context(), "health-tell:"+id)
		if err != nil || !found || ok != accepted || time.Since(at) > time.Minute {
			t.Errorf("receipt of %s = found %v accepted %v at %v err=%v", id, found, ok, at, err)
		}
	}
	if len(h.starts) != starts || len(h.sent) != sent {
		t.Fatalf("a restart sent again: starts=%d sent=%v", len(h.starts), h.sent)
	}
	if out, err := deliver(t, c, "tell-pg-4"); err != nil || !out.accepted || out.sessionID != "another-chat" ||
		!strings.HasPrefix(h.sent[len(h.sent)-1], "mac/another-chat text of tell-pg-4 ") {
		t.Fatalf("a new sentence = %+v err=%v sent=%v", out, err, h.sent)
	}

	var rows int
	if err := again.QueryRow(t.Context(), `SELECT count(*) FROM health_tells`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("health_tells rows = %d err=%v", rows, err)
	}
	if ref := c.MainChat(t.Context()); ref != (assistantwire.SessionRef{}) {
		t.Fatalf("the ongoing chat is off but names %+v", ref)
	}
}
