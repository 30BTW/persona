package sessionexec

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// Property checks for Directory:
//   - Directory.Begin never leaks the input / order / writes placeholders when
//     the ready hook or the admission check fails.
//
// The per-key queue property checks live in the keyqueue package.

// TestRapidBeginFailureReleasesAllPlaceholders draws the failure point
// (ready hook vs admission check vs stale connection) and proves no input,
// order or writes reservation survives, so a later Begin can proceed.
func TestRapidBeginFailureReleasesAllPlaceholders(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		for attempt := 0; attempt < rapid.IntRange(1, 12).Draw(t, "attempts"); attempt++ {
			var d Directory
			id := rapid.SampledFrom([]string{"s", "other"}).Draw(t, "id")
			failure := rapid.IntRange(0, 2).Draw(t, "failure")

			// Publish a route fence so an epoch admission can go stale.
			route := proto.SessionRouteRef{Kind: proto.SessionRouteTerminal, ID: "pane"}
			d.Routes().Advance(id, route, "p:5")

			var adm Admission
			var ready func() error
			switch failure {
			case 0: // ready hook fails.
				adm = Admission{routes: d.Routes(), session: id, route: route, epoch: "p:5"}
				ready = func() error { return errors.New("startup failed") }
			case 1: // admission epoch is behind the fence.
				adm = Admission{routes: d.Routes(), session: id, route: route, epoch: "p:2"}
				ready = nil
			case 2: // connection generation was replaced.
				old := d.Connect(context.Background())
				d.Connect(context.Background())
				adm = Admission{connection: old, routes: d.Routes(), session: id}
				ready = nil
			}

			release, err := d.Begin(context.Background(), id, adm, ready)
			if err == nil {
				if release != nil {
					release()
				}
				t.Fatalf("attempt %d failure=%d: Begin unexpectedly succeeded", attempt, failure)
			}
			if release != nil {
				t.Fatal("Begin returned a release alongside an error")
			}

			if pending := d.Input().Pending(id); pending != 0 {
				t.Fatalf("input placeholder leaked: pending=%d", pending)
			}
			if ch := d.order.Tail(id); ch != nil {
				t.Fatal("order tail placeholder leaked after failed Begin")
			}
			if ch := d.writes.Tail(id); ch != nil {
				t.Fatal("writes tail placeholder leaked after failed Begin")
			}

			// The same session must be usable again immediately.
			okAdm := Admission{routes: d.Routes(), session: id, route: route, epoch: "p:6"}
			finish, err := d.Begin(context.Background(), id, okAdm, nil)
			if err != nil {
				t.Fatalf("recovery Begin after failure=%d: %v", failure, err)
			}
			if d.Input().Pending(id) != 1 {
				t.Fatal("successful Begin did not register the input arrival")
			}
			finish()
			if d.Input().Pending(id) != 0 {
				t.Fatal("successful Begin release did not clear input")
			}
			if ch := d.order.Tail(id); ch != nil {
				t.Fatal("order tail leaked after successful Begin")
			}
			if ch := d.writes.Tail(id); ch != nil {
				t.Fatal("writes tail leaked after successful Begin")
			}
		}
	})
}
func TestDirectoryCompactHeldIsolated(t *testing.T) {
	d := NewDirectory()
	relWrite, ok := d.Writes().TryTake("s1")
	if !ok {
		t.Fatal("Writes TryTake failed")
	}
	defer relWrite()
	relHeld, ok := d.Held().TryTake("s1")
	if !ok {
		t.Fatal("Held TryTake failed")
	}
	defer relHeld()

	wait, release := d.CompactHeld().Reserve("s1")
	if !d.CompactHeld().Pending("s1") {
		t.Fatal("CompactHeld should report pending while reserved")
	}
	if err := wait(context.Background()); err != nil {
		t.Fatalf("CompactHeld wait blocked on Writes/Held: %v", err)
	}
	release()
	if d.CompactHeld().Pending("s1") {
		t.Fatal("CompactHeld should clear pending after release")
	}
}
