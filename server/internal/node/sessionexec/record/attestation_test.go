package record

import (
	"testing"
	"time"
)

func TestFillAttestedStartOnlyWhenEmpty(t *testing.T) {
	now := time.Date(2026, 12, 29, 1, 2, 3, 0, time.UTC)
	var launcher, cwd string
	var started time.Time
	// A zero start time is filled even when the token carries no launcher/cwd facts.
	if !FillAttestedStart(&launcher, &cwd, &started, "", "", now) {
		t.Fatal("zero start time was not filled")
	}
	if launcher != "" || cwd != "" || !started.Equal(now) {
		t.Fatalf("empty facts changed launcher/cwd: %q %q %v", launcher, cwd, started)
	}
	if !FillAttestedStart(&launcher, &cwd, &started, "agy", "/tmp/assistant", now) {
		t.Fatal("missing facts were not filled")
	}
	if launcher != "agy" || cwd != "/tmp/assistant" || !started.Equal(now) {
		t.Fatalf("filled = %q %q %v", launcher, cwd, started)
	}
	if FillAttestedStart(&launcher, &cwd, &started, "other", "/other", now.Add(time.Hour)) {
		t.Fatal("filled start time changed again")
	}
}

func TestInboxAttestationExcluded(t *testing.T) {
	// Guest tools and a non-empty kind reject before the room/extension probes run.
	for _, tc := range []struct {
		name      string
		guest     []string
		guestKind string
	}{
		{"guest tools", []string{"a"}, ""},
		{"guest kind", nil, "meeting"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probed := false
			excluded := InboxAttestationExcluded(tc.guest, tc.guestKind, func() bool {
				probed = true
				return false
			})
			if !excluded {
				t.Fatal("guest row accepted")
			}
			if probed {
				t.Fatal("directory probe ran before the guest/kind rejection")
			}
		})
	}

	// With no guest or kind, the room/extension probe decides.
	probed := false
	if InboxAttestationExcluded(nil, "", func() bool {
		probed = true
		return false
	}) {
		t.Fatal("clean row rejected when the room/extension probe was false")
	}
	if !probed {
		t.Fatal("room/extension probe not evaluated")
	}
	if !InboxAttestationExcluded(nil, "", func() bool { return true }) {
		t.Fatal("room/extension probe was ignored")
	}
}

func TestGuestRenewalExcluded(t *testing.T) {
	t.Run("visitor token needs a marked row", func(t *testing.T) {
		if !GuestRenewalExcluded(true, false, nil, "", func() bool { return false }) {
			t.Fatal("unmarked row accepted as visitor")
		}
	})
	t.Run("ordinary guest needs a room when it has no tools or kind", func(t *testing.T) {
		probed := false
		if !GuestRenewalExcluded(false, false, nil, "", func() bool {
			probed = true
			return false
		}) {
			t.Fatal("guest without tools/kind/room accepted")
		}
		if !probed {
			t.Fatal("room probe not evaluated")
		}
	})
	t.Run("ordinary guest in a room is accepted", func(t *testing.T) {
		if GuestRenewalExcluded(false, false, nil, "", func() bool { return true }) {
			t.Fatal("guest in a room excluded")
		}
	})
	t.Run("empty tools slice is rejected", func(t *testing.T) {
		if !GuestRenewalExcluded(false, false, []string{}, "meeting", func() bool {
			t.Fatal("room probe ran for an empty tools slice")
			return false
		}) {
			t.Fatal("empty guest tools accepted")
		}
	})
	t.Run("marked visitor is accepted", func(t *testing.T) {
		if GuestRenewalExcluded(true, true, nil, "", func() bool { return false }) {
			t.Fatal("marked visitor excluded")
		}
	})
	t.Run("guest tools are accepted", func(t *testing.T) {
		if GuestRenewalExcluded(false, false, []string{"tool"}, "meeting", func() bool {
			t.Fatal("room probe ran for a guest with tools and kind")
			return false
		}) {
			t.Fatal("guest with tools and kind excluded")
		}
	})
}
