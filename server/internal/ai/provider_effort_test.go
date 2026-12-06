package ai

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestProviderModelMaxOutputTokens(t *testing.T) {
	models := []proto.ProviderModel{
		{ID: "model-small", MaxOutputTokens: 4096},
		{ID: "model-large", MaxOutputTokens: 32768},
		{ID: "model-zero", MaxOutputTokens: 0},
		{ID: "model-neg", MaxOutputTokens: -100},
	}
	for _, tc := range []struct {
		model string
		want  int
	}{
		{"model-small", 4096},
		{"model-large", 32768},
		{"model-zero", 0},
		{"model-neg", 0},
		{"unlisted", 0},
		{"", 0},
	} {
		if got := ProviderModelMaxOutputTokens(models, tc.model); got != tc.want {
			t.Errorf("ProviderModelMaxOutputTokens(%q) = %d, want %d", tc.model, got, tc.want)
		}
	}
	if got := ProviderModelMaxOutputTokens(nil, "model-small"); got != 0 {
		t.Errorf("nil catalog = %d, want 0", got)
	}
}
