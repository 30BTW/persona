//go:build linux || darwin

package osproc

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// A confirmation belongs to a single publication, even if a candidate
// publishes twice from the same PID. Check detach after every prefix.
func TestLocalTransferPublicationModel(t *testing.T) {
	from, to := localProcess(os.Getpid()), localProcess(os.Getppid())
	events := rapid.SampledFrom([]string{"confirm", "wrong holder", "withdraw", "replace", "expire", "activate", "lose successor"})
	rapid.Check(t, func(rt *rapid.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "run"), 0700); err != nil {
			rt.Fatal(err)
		}
		exit := OwnLocalSlot(dir)
		release := localSlotRelease(dir, from)
		var offer localOffer
		epoch := time.Now()
		var generation, confirmed int
		var withdrawn, expired, lost, activated bool
		publish := func() {
			generation++
			withdrawn, expired, lost = false, false, false
			offer = localOffer{2, dir, from, to, epoch.Add(-time.Duration(generation) * time.Second)}
		}
		write := func() {
			if !localWrite(dir, "slot-offer", offer) || (!withdrawn && !localWrite(dir, offer.proof(), offer)) {
				rt.Fatal("publish")
			}
		}
		publish()
		write()
		for _, event := range rapid.SliceOfN(events, 1, 16).Draw(rt, "events") {
			switch event {
			case "confirm":
				if !activated {
					ConfirmLocalTransfer(dir, from.PID)
					if !withdrawn && !expired && !lost {
						confirmed = generation
					}
				}
			case "wrong holder":
				ConfirmLocalTransfer(dir, to.PID)
			case "activate":
				exit()
				if !localWrite(dir, "slot-active", to) {
					rt.Fatal("activate")
				}
				activated = true
			case "replace":
				publish()
				write()
			case "withdraw":
				if !withdrawn {
					if err := os.Remove(filepath.Join(dir, "run", offer.proof())); err != nil {
						rt.Fatal(err)
					}
					withdrawn = true
				}
			case "expire", "lose successor":
				// Change all copies together so rejection cannot be explained
				// by a mismatched proof or a different publication.
				if event == "expire" {
					expired = true
					offer.At = offer.At.Add(-time.Minute)
				} else {
					lost = true
					offer.To.Start = ""
				}
				write()
				if confirmed == generation && !localWrite(dir, "slot-release", offer) {
					rt.Fatal("update confirmation")
				}
			}
			want := confirmed == generation && !withdrawn && !expired && !lost
			if got := release(); got != want || localSlotRelease(dir, to)() {
				rt.Fatalf("after %s: release=%v want=%v generation=%d confirmed=%d", event, got, want, generation, confirmed)
			}
		}
	})
}
