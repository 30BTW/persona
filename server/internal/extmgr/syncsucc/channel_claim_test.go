package syncsucc_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/syncsucc"
)

// The reserved channel follows the same registry claim path as the connector: preview and plan both
// run conflictsCandidates, and a same-id package from an unverified source is refused before install.
func TestReservedChannelClaimGoesThroughRegistry(t *testing.T) {
	store := openStore(t)
	reg := extension.NewRegistry(t.TempDir(), store, plain{}, 202612280000)
	rule := syncsucc.NewRule("lark",
		map[string]string{"channel": channel.Feishu},
		map[string]string{"channel": "lark.bot"})
	reg.Reserve("channel", channel.Reserved...)
	reg.HostClaim = rule.HostClaim(nil)

	preview := func(t *testing.T, id, channelID string) error {
		t.Helper()
		files := packageFiles(t, id, "0.1.0", `"activation_events":["on_startup"],"contributes":{"channel":[{"id":`+
			`"`+channelID+`","name":"Chat","kind":"im","capabilities":{}}]}`)
		dir := t.TempDir()
		for name, body := range files {
			path := filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		_, err := reg.Preview(context.Background(), "dir:"+dir, "")
		return err
	}

	if err := preview(t, "lark", channel.Feishu); err == nil || !strings.Contains(err.Error(), channel.Feishu) {
		t.Fatalf("an unverified local directory package must not claim feishu: %v", err)
	}
	if err := preview(t, "other", channel.Feishu); err == nil {
		t.Fatal("another extension id must not claim feishu even from a directory package")
	}
	if err := preview(t, "lark", "examplechat"); err != nil {
		t.Fatalf("an ordinary channel must preview as before: %v", err)
	}
}
