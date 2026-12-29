//go:build windows

package nodecmd

import (
	"bytes"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/sessionhost"
	"github.com/nwverse/persona/server/internal/sessionhost/handover"
)

func TestWindowsResidentStartupPreparesDACLDirsAndDetectsHandover(t *testing.T) {
	home, err := os.MkdirTemp("", "nr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("PERSONA_HOME", home)

	tr, err := node.OpenResidentTransport(t.Context(), node.DefaultLocalConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tr.Close)
	if err := nodekit.VerifyPrivateDirDACL(node.PrivateSocketDir(home)); err != nil {
		t.Fatalf("VerifyPrivateDirDACL(sock): %v", err)
	}
	if err := nodekit.VerifyPrivateDirDACL(node.WindowsHandoverDir(home)); err != nil {
		t.Fatalf("VerifyPrivateDirDACL(handover): %v", err)
	}

	handoverDir := node.WindowsHandoverDir(home)
	store := handover.NewStore(handoverDir)
	if _, err := store.Write(sessionhost.Snapshot{
		Update:     "win-startup-test",
		Generation: 1,
		CreatedAt:  time.Now().UTC(),
		Entries: []sessionhost.Hosted{
			{
				Conv: "conv-1", Runtime: "codex", HostImpl: sessionhost.ImplNodeRunner,
				HostPID: 10, HostStart: "s10", ChildPID: 11, ChildStart: "s11", Phase: sessionhost.PhaseRunning,
			},
		},
	}); err != nil {
		t.Fatalf("store.Write: %v", err)
	}
	wantPipe := `\\.\pipe\persona-runtime-0123456789abcdef`
	if err := agy.SaveRuntimePipeHandover(handoverDir, wantPipe, nodekit.EnsurePrivateDir); err != nil {
		t.Fatalf("SaveRuntimePipeHandover: %v", err)
	}

	var buf bytes.Buffer
	logger := log.New(&buf, "", 0)
	gotPipe := adoptWindowsHandoverStartup(home, logger)
	if gotPipe != wantPipe {
		t.Fatalf("adoptWindowsHandoverStartup pipe = %q, want %q", gotPipe, wantPipe)
	}
	if !strings.Contains(buf.String(), "windows handover snapshot ready: generation=1") {
		t.Fatalf("startup log missing handover snapshot notice:\n%s", buf.String())
	}
}

func TestWindowsResidentStartupReclaimsCompanionPipeWithoutPipeHandoverFile(t *testing.T) {
	home, err := os.MkdirTemp("", "nrp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("PERSONA_HOME", home)

	if err := node.PrepareWindowsSocketDirs(home); err != nil {
		t.Fatal(err)
	}
	handoverDir := node.WindowsHandoverDir(home)
	store := handover.NewStore(handoverDir)

	compPipe := `\\.\pipe\persona-runtime-fedcba9876543210`
	blob, err := agy.CompanionState{Instance: "builtin-agy-1", Socket: compPipe, AgyBin: `C:\agy.exe`}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Write(sessionhost.Snapshot{
		Generation: 1,
		CreatedAt:  time.Now().UTC(),
		Companions: []sessionhost.Hosted{
			{
				Conv: "agyc-11223344", Runtime: agy.CompanionRuntime, HostImpl: sessionhost.ImplNodeRunner,
				HostPID: 10, HostStart: "s10", ChildPID: 11, ChildStart: "s11", Phase: sessionhost.PhaseRunning,
				Companion: true, AdapterBlob: blob,
			},
		},
	}); err != nil {
		t.Fatalf("store.Write: %v", err)
	}

	var buf bytes.Buffer
	logger := log.New(&buf, "", 0)
	// No runtime-pipe.json written (simulating crash / non-Spawn restart): falls back to companion state pipe.
	if got := adoptWindowsHandoverStartup(home, logger); got != compPipe {
		t.Fatalf("adoptWindowsHandoverStartup = %q, want %q", got, compPipe)
	}

	// When runtime-pipe.json is present, it takes precedence over the companion snapshot pipe.
	explicitPipe := `\\.\pipe\persona-runtime-0123456789abcdef`
	if err := agy.SaveRuntimePipeHandover(handoverDir, explicitPipe, nodekit.EnsurePrivateDir); err != nil {
		t.Fatal(err)
	}
	if got := adoptWindowsHandoverStartup(home, logger); got != explicitPipe {
		t.Fatalf("adoptWindowsHandoverStartup with runtime-pipe.json = %q, want %q", got, explicitPipe)
	}
}
