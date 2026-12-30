package secretref_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/secretref"
)

func TestRedactSecretsInHelperCalls(t *testing.T) {
	api := "sk-test-" + strings.Repeat("a1", 16)
	bearer := "test-bearer-" + strings.Repeat("b2", 16)
	vendor := "plat_" + strings.Repeat("c3", 24)
	got := secretref.MaskFreeText("_claude_proxy https://gw.example.com " + api + ` "model-alpha" 786432 "on"
_claude_proxy https://gw.example.com "Bearer ` + bearer + `" model-beta "on"
_claude_proxy https://gw.example.com ` + vendor + ` model-gamma 700000 "on"
unset CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR ANTHROPIC_AUTH_TOKEN`)
	for _, secret := range []string{api, bearer, vendor, api[:12], bearer[len(bearer)-12:], vendor[:12]} {
		if strings.Contains(got, secret) {
			t.Errorf("a synthetic secret or excerpt remains in the redacted helper output")
		}
	}
	for _, kept := range []string{"https://gw.example.com", "model-alpha", "model-beta", "model-gamma", "786432", "700000", "CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR", "ANTHROPIC_AUTH_TOKEN"} {
		if !strings.Contains(got, kept) {
			t.Errorf("a non-secret helper option or environment-variable name was removed: %s", kept)
		}
	}
}

// Masking keeps paths and names that only look like a key's prefix, and finds a key in escaped JSON.
func TestMaskingKeepsPaths(t *testing.T) {
	for _, kept := range []string{"/Users/me/.claude/settings.ak-prod.json", "/Users/me/work/sk-tools-repository"} {
		if got := secretref.MaskLauncherValue(kept); got != kept {
			t.Errorf("%q masked: %q", kept, got)
		}
	}
	if got := secretref.MaskLauncherValue("sk-ant-api03-0123456789"); strings.Contains(got, "0123456789") {
		t.Errorf("a key kept: %q", got)
	}
	if got := secretref.MaskFreeText(`--settings "{\"env\":{\"ANTHROPIC_AUTH_TOKEN\":\"abc123short\"}}"`); strings.Contains(got, "abc123short") {
		t.Errorf("escaped JSON: %q", got)
	}
}
