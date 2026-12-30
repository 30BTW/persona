package programerr

import (
	"errors"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/rpc"
)

func TestMessageIsOnlyWhatAProgramSaysToPeople(t *testing.T) {
	const said = "The setting changed elsewhere."
	for code, forPeople := range map[string]bool{"permission_denied": true, "unavailable": true,
		"invalid": false, "invalid_params": false, "internal": false, "failed": false, "example_own_code": false,
		"": false, "unknown_method": false, "no_contribution": false, "not_initialized": false, "wrong_protocol": false,
		"no_capability": false, "timeout": false} {
		answer := &rpc.Error{Code: code, Message: said}
		marked, logged := Mark(answer)
		if want := code; logged != want && (want != "" || logged != uncoded) {
			t.Errorf("code %q is logged as %q", code, logged)
		}
		if marked.Error() != said || !errors.Is(marked, answer) {
			t.Errorf("code %q: marking changed the error: %v", code, marked)
		}
		want := ""
		if forPeople {
			want = said
		}
		if message, ok := Message(fmt.Errorf("wrapped: %w", marked)); !ok || message != want {
			t.Errorf("code %q: %q, %v, want %q", code, message, ok, want)
		}
	}
	bare, code := Mark(errors.New("dial tcp: refused"))
	if message, ok := Message(bare); !ok || message != "" || code != uncoded {
		t.Errorf("a bare error is no message for people: %q, %v, %q", message, ok, code)
	}
	empty, _ := Mark(&rpc.Error{Code: "unavailable", Message: " "})
	if message, ok := Message(empty); !ok || message != "" {
		t.Errorf("an empty message is a reason: %q, %v", message, ok)
	}
	if message, ok := Message(&rpc.Error{Code: "unavailable", Message: said}); ok || message != "" {
		t.Error("an error no program answered was taken for one")
	}
}
