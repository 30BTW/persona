//go:build !assistant_shard || assistant_channels_ext

package integration

import (
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

// An agent started in a thread, across a restart of the manager: its answer still comes back once, the thread still
// goes to it, and the command delivered again starts nothing.
func TestPluginStartInAThreadSurvivesARestartPostgres(t *testing.T) {
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	dsn, drop, err := dbtest.Own(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)
	open := func() *db.DB {
		t.Helper()
		store, err := db.Open(t.Context(), dsn, db.ManagerSet)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(store.Close)
		return store
	}
	h, store := newCommandHub(), open()
	before := commandsOn(t, h, store)
	before.say(t, "/list 1")
	before.sayIn(t, "topic", "/start fix the build")
	before.called(t, assistantwire.DeviceSessionStart)
	// A notice whose sending is not recorded yet goes again after a restart, under the ref the channel takes once.
	if !eventually(t, 10*time.Second, func() bool {
		left, err := store.ChannelAdmissionNotices(t.Context())
		return err == nil && len(left) == 0
	}) {
		t.Fatal("the command's own answer is still to be sent")
	}
	before.Close()
	store.Close()

	after := commandsOn(t, h, open())
	after.n = before.n
	go after.Run(t.Context()) // its sweep takes the runs up again
	h.add(input("", "fix the build"), says("The build is fixed."))
	if said := after.ends(t, "m2", 2); said[1] != "The build is fixed." {
		t.Fatalf("/start was answered with %q", said)
	}
	after.receive(t, "m2", "topic", "/start fix the build")
	if got := after.goesTo(t, "topic"); got != "started" {
		t.Fatalf("the thread's next message went to %q", got)
	}
	if got := after.goesTo(t, ""); got != session {
		t.Fatalf("the channel's next message went to %q", got)
	}
	after.idle(t)
	if _, sent := h.seen(); len(sent["m2"]) != 2 {
		t.Fatalf("sent %v", sent)
	}
}
