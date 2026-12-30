//go:build !windows

package larkgate

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestTrustedPATHResolvesSymlinkedHomeAndCLIBinDir(t *testing.T) {
	root := t.TempDir()
	realHome := filepath.Join(root, "real", "home", "u")
	binDir := filepath.Join(realHome, ".nvm", "versions", "node", "v22.0.0", "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	linkHome := filepath.Join(root, "home", "u")
	if err := os.MkdirAll(filepath.Dir(linkHome), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realHome, linkHome); err != nil {
		t.Fatal(err)
	}
	cliBin := filepath.Join(binDir, "lark-cli")
	if err := os.WriteFile(cliBin, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", linkHome)
	t.Setenv("PATH", "/usr/bin:/bin")

	n := (&CLI{loginPATH: []string{"/usr/bin"}, loginAt: time.Now()}).Through(nil)
	cfg := proto.AssistantLark{CLI: &proto.LarkCLI{Bin: cliBin}}
	// Command uses symlinked /home/u/... path while cfg.CLI.Bin uses real /real/home/u/... path.
	symlinkVal := filepath.Join(linkHome, ".nvm", "versions", "node", "v22.0.0", "bin") + ":$PATH"
	if !TrustedPATH(symlinkVal, n.TrustedPATH(cfg)) {
		t.Fatalf("symlinked lark-cli bin dir %q was not trusted against %q", symlinkVal, cliBin)
	}
	// Untrusted directory outside PATH / login PATH / lark-cli bin dir must still be rejected.
	if TrustedPATH(filepath.Join(root, "evil", "bin")+":$PATH", n.TrustedPATH(cfg)) {
		t.Fatal("untrusted directory was accepted")
	}
}
