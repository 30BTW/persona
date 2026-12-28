package sandboxmedia

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestTextIsLocalizedForEveryCode(t *testing.T) {
	codes := []string{
		"invalid_path", "system_dir", "secret", "not_found", "symlink", "unreadable",
		"not_regular", "empty", "too_large", "bad_image", "relay_unavailable",
		"commitment_missing", "file_changed", "staged_missing", "staged_changed",
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		for _, code := range codes {
			text := Text(lang, code)
			if text == "connector-gate.media_"+code || text == "" {
				t.Fatalf("%s: missing localized text for %s", lang, code)
			}
		}
		if text := Text(lang, "unknown-code"); text == "" ||
			text == "connector-gate.media_unknown-code" {
			t.Fatalf("%s: unknown code must fall back to generic text", lang)
		}
	}
}

func TestCommitmentSurvivesDurableApprovalRoundTrip(t *testing.T) {
	dataDir := t.TempDir()
	source := filepath.Join(t.TempDir(), "does-not-exist.png")
	id := strings.Repeat("a", 24)
	args, _ := json.Marshal(map[string]any{
		"chat":  "c",
		"image": filepath.Join(dataDir, RelayDir, id, "shot.png"),
		metaKey: map[string]any{
			"image": map[string]any{
				"source": source, "sha256": "deadbeef", "size": 108, "kind": "image",
				"data_dir": dataDir, "dir": filepath.Join(dataDir, RelayDir, id),
			},
		},
	})
	d, err := approval.NewDurable(approval.FamilyExtConnector, "larkx_send", args)
	if err != nil {
		t.Fatalf("relay args must pass the credential scan and persist: %v", err)
	}
	canonical := d.CanonicalArgs()
	var fields map[string]any
	if err := json.Unmarshal(canonical, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields[metaKey]; !ok {
		t.Fatalf("commitment lost after durable canonicalization: %s", canonical)
	}
	// Verification must still decode the structurally valid commitment; the
	// host source does not exist here, so expect a host-not-found refusal, not
	// a parse or commitment error.
	err = VerifyLocalized(i18n.En, canonical)
	if err == nil || !strings.Contains(err.Error(), "hub machine") {
		t.Fatalf("expected host-not-found refusal for missing source, got %v", err)
	}
}
