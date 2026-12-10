package uiplacements_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements"
	"github.com/nwverse/persona/server/internal/domainkit/domaintest"
)

// someKey is a valid key.
func someKey(t *testing.T) uiplacements.Key {
	t.Helper()
	return domaintest.Ok(t, uiplacements.ParseKey("core/conversation.tasks"))
}

func TestParseKeyNeverMakesTheZeroKey(t *testing.T) {
	var zero uiplacements.Key
	if someKey(t) == zero {
		t.Error("ParseKey made the zero Key")
	}
}

func TestParseKeyRefusesInvalidInput(t *testing.T) {
	got := domaintest.Fails(t, uiplacements.ParseKey(" "))
	if want := "invalid invalid_operation key"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
