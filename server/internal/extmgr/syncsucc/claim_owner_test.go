package syncsucc_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/syncsucc"
)

// The reserved channel gate requires the exact plugin id saved on the row and
// rejects an installation that only attaches an external program.
func TestMayRegisterRequiresSavedPluginAndLocalInstall(t *testing.T) {
	store := openStore(t)
	reg := extension.NewRegistry(t.TempDir(), store, plain{}, 202612280000)
	rule := syncsucc.NewRule("lark",
		map[string]string{"channel": channel.Feishu},
		map[string]string{"channel": "lark.bot"})

	manifest := `{"manifest_version":1,"id":"lark","name":"Lark","version":"0.1.0",
"engines":{"extension_protocol":1},
"runtime":{"command":{"linux-amd64":"lark"},"rpc":"stdio"},
"activation_events":["on_startup"],
"contributes":{"channel":[{"id":"feishu","name":"Chat","kind":"im","connector":"","bind":"","capabilities":{}}]}}`
	m, err := extension.Parse([]byte(manifest))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(manifest), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := reg.AddBuiltin(m, dir, true); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	held, err := store.ChangeCapabilityOwner(ctx, "lark.bot", capabilitywire.FirstTenure(),
		capabilitywire.OwnerExtension, capabilitywire.SuccessorID("lark"),
		func(pgx.Tx) error { return nil })
	if err != nil {
		t.Fatal(err)
	}

	if !rule.MayRegister("channel", channel.Feishu, "lark", held, reg) {
		t.Fatal("the saved, verified local successor may claim the channel")
	}

	other := held
	other.Extension = "other"
	if rule.MayRegister("channel", channel.Feishu, "lark", other, reg) {
		t.Fatal("a row naming another plugin must not authorize this caller")
	}

	p := reg.GetExact("lark")
	if p == nil {
		t.Fatal("builtin record missing")
	}
	p.Record.Remote = &extension.Remote{RPCSocket: "/socket/external"}
	if rule.MayRegister("channel", channel.Feishu, "lark", held, reg) {
		t.Fatal("a Remote external-program install must not be recognized")
	}
}
