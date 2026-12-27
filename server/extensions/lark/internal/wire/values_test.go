package wire

import (
	"encoding/json"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// An account's last error is kept as the same JSON as when it was a plain string, whatever it says, and reads back as the
// same code and words.
func TestFailureIsKeptAsItsWords(t *testing.T) {
	type before struct {
		Health    string `json:"health,omitempty"`
		LastError string `json:"last_error,omitempty"`
		Failures  int    `json:"failures,omitempty"`
	}
	word := rapid.SampledFrom([]string{"scope", "auth:", "invalid_grant:", "drive", "im:oc_1", "other", "code", "scopes", "\u98de\u4e66", "<a>", "\"", ":"})
	rapid.Check(t, func(t *rapid.T) {
		text := rapid.OneOf(rapid.Just(""), rapid.String(), rapid.Custom(func(t *rapid.T) string {
			return word.Draw(t, "first") + " " + word.Draw(t, "second") + " " + word.Draw(t, "third")
		})).Draw(t, "text")
		// The hub's settings escape <, > and &, the extension's records do not.
		escape := rapid.Bool().Draw(t, "escape")
		encode := func(v any) string {
			var b strings.Builder
			e := json.NewEncoder(&b)
			e.SetEscapeHTML(escape)
			if err := e.Encode(v); err != nil {
				t.Fatal(err)
			}
			return b.String()
		}
		old := before{Health: "failing", LastError: text, Failures: rapid.IntRange(0, 2).Draw(t, "failures")}
		want := encode(old)
		if got := encode(State{Health: old.Health, LastError: NewFailure(text), Failures: old.Failures}); got != want {
			t.Fatalf("%s, before %s", got, want)
		}
		var read State
		if err := json.Unmarshal([]byte(want), &read); err != nil {
			t.Fatal(err)
		}
		if again := encode(read); again != want || (text == "") != (read.LastError == Failure{}) {
			t.Fatalf("read %+v, written again %s", read.LastError, again)
		}
		if text != "" && !read.LastError.Code.Valid() {
			t.Fatalf("%q has the code %q", text, read.LastError.Code)
		}
	})
}

// The code is found where a run writes it, and never guessed from the platform's words.
func TestFailureKnowsItsCode(t *testing.T) {
	for text, want := range map[string]ErrorKind{
		"":                                       "",
		"invalid_grant: gone (code 20073)":       ErrKindInvalidGrant,
		"drive scope lark list: scope no access": ErrKindScope,
		"im:oc_1 rate_limited":                   ErrKindRateLimited,
		"auth no token":                          ErrKindAuth,
		"authorization ended":                    ErrKindOther,
		"context canceled":                       ErrKindOther,
		"Access denied. One of the scope is needed": ErrKindOther,
	} {
		if got := NewFailure(text); got.Code != want || got.Detail != text {
			t.Errorf("%q: %+v, want the code %q", text, got, want)
		}
	}
}
