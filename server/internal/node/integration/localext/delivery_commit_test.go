//go:build !windows

package localext_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/rpc"
)

const testDeliverySHA = "0123456789abcdef0123456789abcdef01234567"

func commitExists(t *testing.T, peer *rpc.Peer, claim repositorywire.DeliveryEvidenceParams) (repositorywire.DeliveryCommitExistsResult, error) {
	t.Helper()
	return call[repositorywire.DeliveryCommitExistsResult](t, peer, "delivery.commit_exists", claim)
}

func TestDeliveryCommitExistsNamesEachCheckoutRefusal(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is unavailable")
	}
	home := t.TempDir()
	peer := startNode(t, home, privateDir(t))
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	plain := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(plain)) // a temporary folder inside a checkout stays outside it
	sentences := map[string]bool{}
	for cwd, want := range map[string]string{
		"relative-checkout":            repositorywire.DeliveryCheckoutNotAbsolute,
		filepath.Join(home, "missing"): proto.CodeNoFolder,
		filepath.Join(home, ".ssh"):    repositorywire.DeliveryCheckoutOffLimits,
		plain:                          proto.CodeNotGit,
	} {
		_, err := commitExists(t, peer, repositorywire.DeliveryEvidenceParams{
			Commit: repositorywire.CommitOID(testDeliverySHA), Cwd: cwd,
		})
		refusal, ok := errors.AsType[*rpc.Error](err)
		if !ok || refusal.Code != want || refusal.Message == "" || sentences[refusal.Message] {
			t.Fatalf("checkout %q refused with %v, want code %s and a sentence of its own", cwd, err, want)
		}
		sentences[refusal.Message] = true
	}
}

func TestDeliveryCommitExistsRealCheckoutAndPathGuard(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is unavailable")
	}
	dir := t.TempDir()
	git(t, dir, "init", "-q")
	git(t, dir, "config", "user.email", "agent@example.com")
	git(t, dir, "config", "user.name", "Agent")
	if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("change\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", "tracked.txt")
	git(t, dir, "commit", "-qm", "initial")
	sha := git(t, dir, "rev-parse", "HEAD")
	home := t.TempDir()
	peer := startNode(t, home, privateDir(t))
	result, err := commitExists(t, peer, repositorywire.DeliveryEvidenceParams{
		Repository: "example/project", Commit: repositorywire.CommitOID(sha), Cwd: dir,
	})
	if err != nil || !result.Exists || string(result.FullSHA) != sha || result.Origin != "" {
		t.Fatalf("existing commit = %+v, %v", result, err)
	}
	short, err := commitExists(t, peer, repositorywire.DeliveryEvidenceParams{
		Commit: repositorywire.CommitOID(sha[:10]), Cwd: dir,
	})
	if err != nil || !short.Exists || string(short.FullSHA) != sha {
		t.Fatalf("short commit = %+v, %v", short, err)
	}
	missing, err := commitExists(t, peer, repositorywire.DeliveryEvidenceParams{
		Commit: repositorywire.CommitOID(strings.Repeat("1", 40)), Cwd: dir,
	})
	if err != nil || missing.Exists {
		t.Fatalf("missing commit = %+v, %v", missing, err)
	}
	if _, err := commitExists(t, peer, repositorywire.DeliveryEvidenceParams{
		Commit: repositorywire.CommitOID(sha), Cwd: "relative-checkout",
	}); err == nil {
		t.Fatal("relative checkout path was accepted")
	}
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := commitExists(t, peer, repositorywire.DeliveryEvidenceParams{
		Commit: repositorywire.CommitOID(sha), Cwd: filepath.Join(home, ".ssh"),
	}); err == nil {
		t.Fatal("sensitive checkout path was accepted")
	}
	homeRepo := startNode(t, dir, privateDir(t))
	tildeResult, err := commitExists(t, homeRepo, repositorywire.DeliveryEvidenceParams{
		Commit: repositorywire.CommitOID(sha), Cwd: "~",
	})
	if err != nil || !tildeResult.Exists || string(tildeResult.FullSHA) != sha {
		t.Fatalf("tilde home checkout = %+v, %v", tildeResult, err)
	}
}
