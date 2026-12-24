package textfmt_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/textfmt"
)

func TestUnwrapSingleCodeFence(t *testing.T) {
	if got, err := textfmt.UnwrapSingleCodeFence(`{"action":"continue"}`); err != nil || got != `{"action":"continue"}` {
		t.Fatalf("plain JSON changed: %q %v", got, err)
	}
	if got, err := textfmt.UnwrapSingleCodeFence("```json\n{\"action\":\"continue\"}\n```"); err != nil || got != `{"action":"continue"}` {
		t.Fatalf("json fence = %q %v", got, err)
	}
	for _, bad := range []string{
		"```\nunclosed",
		"```yaml\nx: 1\n```",
		"```json\n```\n```json\n```",
	} {
		if _, err := textfmt.UnwrapSingleCodeFence(bad); err == nil {
			t.Fatalf("malformed fence accepted: %q", bad)
		}
	}
}
