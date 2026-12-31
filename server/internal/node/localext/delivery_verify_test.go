//go:build !windows

package localext

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

const testDeliverySHA = "0123456789abcdef0123456789abcdef01234567"

func TestDeliveryVerifierRegistryPicksTheMatchingRepository(t *testing.T) {
	reg := &DeliveryVerifiers{verifiers: []deliveryVerifier{
		{repository: "example/project"},
		{repository: "git.example.com/team/other"},
	}}
	if got := reg.match("team/other", "https://git.example.com/team/other"); got == nil || got.repository != "git.example.com/team/other" {
		t.Fatalf("URL request did not match host-qualified verifier: %+v", got)
	}
	if got := reg.match("example/unrelated", ""); got != nil {
		t.Fatalf("unrelated repository matched: %+v", got)
	}
	var nilReg *DeliveryVerifiers
	if got := nilReg.match("example/project", ""); got != nil {
		t.Fatal("nil registry matched a repository")
	}
}

func TestDeliveryGateRequiresFullSHAAndConfiguration(t *testing.T) {
	var reg *DeliveryVerifiers // this computer has no verifier
	if _, err := reg.GateStatus(context.Background(), repositorywire.DeliveryEvidenceParams{
		Repository: "example/project", Commit: "abc123",
	}); err == nil || !strings.Contains(err.Error(), "40-character") {
		t.Fatalf("short SHA error = %v", err)
	}
	_, err := reg.GateStatus(context.Background(), repositorywire.DeliveryEvidenceParams{
		Repository: "example/project", Commit: repositorywire.CommitOID(testDeliverySHA),
	})
	if err == nil || !strings.Contains(err.Error(), "no delivery gate verifier") {
		t.Fatalf("unconfigured gate error = %v", err)
	}
}

func TestDeliveryCommitRequiresValidClaimAndCheckout(t *testing.T) {
	resolve := func(path string) (string, error) {
		t.Fatalf("an invalid claim reached the checkout %q", path)
		return "", nil
	}
	if _, err := DeliveryCommitExists(context.Background(), t.TempDir(), resolve, repositorywire.DeliveryEvidenceParams{
		Commit: "xyz", Cwd: "/tmp/checkout",
	}); err == nil {
		t.Fatal("invalid SHA was accepted")
	}
	if _, err := DeliveryCommitExists(context.Background(), t.TempDir(), resolve, repositorywire.DeliveryEvidenceParams{
		Commit: repositorywire.CommitOID(testDeliverySHA),
	}); err == nil || !strings.Contains(err.Error(), "checkout") {
		t.Fatalf("missing checkout error = %v", err)
	}
}

func TestDeliveryVerifierRunSuccessFailureAndTimeout(t *testing.T) {
	dir := t.TempDir()
	success := writeDeliveryScript(t, dir, "success", "#!/bin/sh\ncat >/dev/null\nprintf '%s' '{\"state\":\"passed\",\"summary\":\"ok\",\"output\":\"exit=0\",\"url\":\"https://ci.example/run\"}'\n")
	v := &deliveryVerifier{command: []string{success}, timeout: 5 * time.Second}
	result, err := v.run(context.Background(), dir, "example/project", testDeliverySHA)
	if err != nil || result.State != repositorywire.DeliveryGatePassed || result.Output != "exit=0" {
		t.Fatalf("successful run = %+v, %v", result, err)
	}
	failure := writeDeliveryScript(t, dir, "failure", "#!/bin/sh\nexit 7\n")
	v = &deliveryVerifier{command: []string{failure}, timeout: 5 * time.Second}
	if _, err := v.run(context.Background(), dir, "example/project", testDeliverySHA); err == nil {
		t.Fatal("nonzero verifier exit was treated as an observation")
	}
	slow := writeDeliveryScript(t, dir, "slow", "#!/bin/sh\nsleep 5\n")
	v = &deliveryVerifier{command: []string{slow}, timeout: time.Second}
	if _, err := v.run(context.Background(), dir, "example/project", testDeliverySHA); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("timeout error = %v", err)
	}
}

func TestDeliveryVerifierRejectsSymlinkRedirectionAndOverflow(t *testing.T) {
	dir := t.TempDir()
	target := writeDeliveryScript(t, dir, "target", "#!/bin/sh\nprintf '%s' '{\"state\":\"passed\"}'\n")
	link := filepath.Join(dir, "linked-verifier")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	v := &deliveryVerifier{command: []string{link}, timeout: 5 * time.Second}
	if _, err := v.run(context.Background(), dir, "example/project", testDeliverySHA); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("symlink redirection error = %v", err)
	}
	overflow := writeDeliveryScript(t, dir, "overflow", "#!/bin/sh\ndd if=/dev/zero bs=70000 count=1 2>/dev/null | tr '\\000' x\n")
	v = &deliveryVerifier{command: []string{overflow}, timeout: 5 * time.Second}
	if _, err := v.run(context.Background(), dir, "example/project", testDeliverySHA); err == nil || !strings.Contains(err.Error(), "too much output") {
		t.Fatalf("overflow error = %v", err)
	}
}

func writeDeliveryScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	_ = os.Chmod(dir, 0o700)
	path := filepath.Join(dir, name)
	if strings.HasPrefix(body, "#!") {
		return fakeexe.Write(t, path, body) // <name>.exe on Windows (#32726)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}
