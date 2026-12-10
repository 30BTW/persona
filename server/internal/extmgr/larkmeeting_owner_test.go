package extmgr

import (
	"context"
	"testing"
)

// The meeting service finds the owner's grant on its host by these methods (meetingbot ownerGrantHost): a host that
// lost one would quietly ask as the app only.
func TestLarkMeetingHostOffersTheOwnersGrant(t *testing.T) {
	var h any = &larkMeetingHost{}
	if _, ok := h.(interface {
		OwnerMeetingToken(ctx context.Context, refused string) (string, bool, error)
		AskOwnerMeetingGrant(ctx context.Context, done func()) (string, error)
		AwaitOwnerMeetingGrant(ctx context.Context, done func()) bool
	}); !ok {
		t.Fatal("larkMeetingHost no longer offers the owner's meeting grant")
	}
	// Without the Lark user sync (no store, a member hub) there is no grant and no ask.
	m := &Manager{}
	host := larkMeetingHost{m}
	if tok, ok, err := host.OwnerMeetingToken(t.Context(), ""); tok != "" || ok || err != nil {
		t.Fatalf("OwnerMeetingToken without a sync = %q %v %v", tok, ok, err)
	}
	if link, err := host.AskOwnerMeetingGrant(t.Context(), nil); link != "" || err == nil {
		t.Fatalf("AskOwnerMeetingGrant without a sync = %q %v", link, err)
	}
	if host.AwaitOwnerMeetingGrant(t.Context(), nil) {
		t.Fatal("AwaitOwnerMeetingGrant without a sync joined something")
	}
}
