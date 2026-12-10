package models

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A recent native START refusal whose words classify as a sign-in / auth-refresh failure (no explicit
// sign-in check and no coded not-logged-in refusal) is recorded in ExecDecl.channelNotLoggedIn for the trust
// window. The existing channelReadyOnMachine / validatePairOnMachine machinery then excludes the channel from
// ProjectCatalog, auto-switches implicit dispatch to a healthy same-machine pair, and refuses an explicit dead
// combo with launch.channel.not_logged_in plus healthy alternatives. The #24277 picker contract
// (LauncherHealth.SignedOut only from an explicit check or a coded refusal) is untouched, and this auth evidence
// must not enter the recoverable unhealthyPairs path that lets usage_limit / timeout explicit pairs proceed to
// the downstream recovery state machines.
func TestFoldNativeStartAuthFailure(t *testing.T) {
	now := time.Now().UTC()
	startAuth := LauncherHealth{
		Machine:     "test-host-a",
		State:       HealthNotLoggedIn,
		Kind:        ErrKindNotLoggedIn,
		ChannelKind: proto.ChannelNative,
		Channel:     proto.NativeChannel("agy"),
		Agent:       "agy",
		Source:      HealthSourceStart,
		CheckedAt:   now,
		Error:       "Native Antigravity authentication refresh failed. Sign in with the CLI before retrying.",
	}

	d := &ExecDecl{}
	foldNativeStartAuthFailure(d, startAuth, now)
	if !d.channelNotLoggedIn["test-host-a"][proto.NativeChannel("agy")] {
		t.Fatalf("the native:agy start auth failure must mark channelNotLoggedIn, got %+v", d.channelNotLoggedIn)
	}
	if pairs := d.unhealthyPairs["test-host-a"]; len(pairs) != 0 {
		t.Fatalf("Authentication-failure evidence must use channelNotLoggedIn, not the recoverable unhealthyPairs path: %+v", pairs)
	}

	// A check-shell word-only record is not folded: words alone wait for an explicit sign-in check (#24277).
	checkWords := startAuth
	checkWords.Machine = "test-host-b"
	checkWords.Channel = proto.NativeChannel("claude")
	checkWords.Agent = "claude"
	checkWords.Source = HealthSourceCheck
	d2 := &ExecDecl{}
	foldNativeStartAuthFailure(d2, checkWords, now)
	if d2.channelNotLoggedIn["test-host-b"][proto.NativeChannel("claude")] {
		t.Fatalf("a check-shell word-only record must not mark channelNotLoggedIn: %+v", d2.channelNotLoggedIn)
	}
	if len(d2.unhealthyPairs) != 0 {
		t.Fatalf("a check-shell word-only record must not fold into unhealthy pairs: %+v", d2.unhealthyPairs)
	}

	// An explicitly signed-out record is already owned by the caller's SignedOut channelNotLoggedIn block; the
	// fold must not write it again (and must not touch SignedOutAt itself).
	explicit := startAuth
	explicit.SignedOutAt = now
	d3 := &ExecDecl{}
	foldNativeStartAuthFailure(d3, explicit, now)
	if len(d3.channelNotLoggedIn) != 0 {
		t.Fatalf("an explicitly signed-out record must not be double-folded: %+v", d3.channelNotLoggedIn)
	}
	if len(d3.unhealthyPairs) != 0 {
		t.Fatalf("an explicitly signed-out record must not be folded into unhealthy pairs: %+v", d3.unhealthyPairs)
	}

	// A stale start failure past the trust window is not folded.
	stale := startAuth
	stale.CheckedAt = now.Add(-HealthSignedOutTrust - time.Minute)
	d4 := &ExecDecl{}
	foldNativeStartAuthFailure(d4, stale, now)
	if len(d4.channelNotLoggedIn) != 0 {
		t.Fatalf("a stale start failure must not mark channelNotLoggedIn: %+v", d4.channelNotLoggedIn)
	}
	if len(d4.unhealthyPairs) != 0 {
		t.Fatalf("a stale start failure must not fold into unhealthy pairs: %+v", d4.unhealthyPairs)
	}

	// A non-native (external shell) channel is outside the neutral native not-logged-in contract.
	shellAuth := startAuth
	shellAuth.Machine = "test-host-c"
	shellAuth.ChannelKind = proto.ChannelExternalShell
	shellAuth.Channel = "shell:my-agy"
	d5 := &ExecDecl{}
	foldNativeStartAuthFailure(d5, shellAuth, now)
	if len(d5.channelNotLoggedIn) != 0 {
		t.Fatalf("an external shell channel must not be marked native not-logged-in: %+v", d5.channelNotLoggedIn)
	}
}
