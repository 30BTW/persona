package turnresume

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// ledgerOnly embeds the Ledger interface (nil) and overrides only the token
// edge DispatchValid calls, so it satisfies the interface without a full DB.
type ledgerOnly struct {
	Ledger
	check func(context.Context, string, string, string, string) (bool, error)
}

func (l *ledgerOnly) TurnResumeDispatchCurrent(ctx context.Context, _ db.TurnResumeFence, _ string) (bool, error) {
	return l.check(ctx, "", "", "", "")
}

func TestDispatchValidGuardsSegmentEpochAndToken(t *testing.T) {
	d := &Dispatch{fence: db.TurnResumeFence{SegmentID: "seg-2", Epoch: 7}, token: "tok"}
	if DispatchValid(context.Background(), nil, d, "seg-2", 7) {
		t.Fatal("nil store must be invalid")
	}
	l := &ledgerOnly{check: func(context.Context, string, string, string, string) (bool, error) { return true, nil }}
	if !DispatchValid(context.Background(), l, d, "seg-2", 7) {
		t.Fatal("matching segment/epoch with valid token must pass")
	}
	if DispatchValid(context.Background(), l, d, "seg-9", 7) {
		t.Fatal("wrong segment must fail")
	}
	if DispatchValid(context.Background(), l, d, "seg-2", 8) {
		t.Fatal("wrong epoch must fail")
	}
	if DispatchValid(context.Background(), l, nil, "seg-2", 7) {
		t.Fatal("nil dispatch must fail")
	}
}

func TestConfigFingerprintEmptyConversation(t *testing.T) {
	// A conversation with no active segment has no route to fingerprint; the
	// helper must return nil deterministically rather than panic.
	c := &db.LogicalConversation{}
	if fp := turnConfigFingerprint(c); fp != nil {
		t.Fatalf("expected nil fingerprint without an active segment, got %d bytes", len(fp))
	}
}

func TestDispatchAccessors(t *testing.T) {
	d := &Dispatch{fence: db.TurnResumeFence{ClientMsgID: "m1"}, token: "t"}
	if d.Fence().ClientMsgID != "m1" || d.Token() != "t" {
		t.Fatal("accessors did not return fence/token")
	}
	ctx := WithDispatch(context.Background(), d)
	if DispatchFrom(ctx) != d {
		t.Fatal("dispatch not carried by context")
	}
	if DispatchFrom(context.Background()) != nil {
		t.Fatal("missing dispatch must be nil")
	}
}

func TestResumeStallManualWaitsForLiveProcess(t *testing.T) {
	// A live or unclassifiable continuation must never be declared dead by the
	// 30s clock: the real incident marked a 16-minute model request manual at 30s.
	for _, state := range []string{
		proto.ExecutionRunning, proto.ExecutionStarting, proto.ExecutionUnknown, "",
	} {
		if resumeStallManual(state, 10*time.Minute) {
			t.Fatalf("state %q with a live/unknown process must not stall-manual", state)
		}
	}
	// A gone process still gets the grace window, then is handed to manual recovery.
	if resumeStallManual(proto.ExecutionStopped, 10*time.Second) {
		t.Fatal("stopped process inside the grace window must wait")
	}
	if !resumeStallManual(proto.ExecutionStopped, turnResumeStallAfterGone+time.Second) {
		t.Fatal("stopped process past the grace window must be manual")
	}
	if !resumeStallManual(proto.ExecutionOffline, turnResumeStallAfterGone+time.Second) {
		t.Fatal("offline process past the grace window must be manual")
	}
}
