package cursor

import (
	"errors"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Only the bridge's own sign-in refusal says nothing was delivered. A failure that leaves it open, even one whose text
// speaks of signing in, still counts as a message that may have gone in.
func TestAssistantErrorClaimsNonDeliveryOnlyForTheRefusal(t *testing.T) {
	refused := AssistantError(t.Context(), mapCursorACPError(fmt.Errorf("%w: test", errCursorACPAuthRequired)))
	if !sessionexec.ConfirmedNotDelivered(refused) {
		t.Fatalf("sign-in refusal = %#v, want nothing delivered", refused)
	}
	for _, err := range []error{
		rpc.ErrDropped,
		errors.New("Authentication required"),
		&rpc.Error{Code: "timeout", Message: "no answer"},
	} {
		if got := sessionexec.Uncertain(AssistantError(t.Context(), err)); !sessionexec.MaybeDelivered(got) {
			t.Fatalf("%v became %#v, want it still in doubt", err, got)
		}
	}
}

// The language is for Cursor's notice alone: the context's own language, which other launchers' texts use, stays.
func TestNoticeLangIsNotTheContextsLanguage(t *testing.T) {
	ctx := WithNoticeLang(t.Context(), i18n.Ja)
	if got := i18n.From(ctx); got != "" {
		t.Fatalf("context language = %q, want none", got)
	}
	if got := AssistantSend(ctx, "s", "hi", "", nil, false, "", "", "").Lang; got != string(i18n.Ja) {
		t.Fatalf("bridge send language = %q", got)
	}
}
