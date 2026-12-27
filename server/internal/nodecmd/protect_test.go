package nodecmd

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/memguard"
)

func TestRunProtectCommandDryRunAndCancel(t *testing.T) {
	applied := false
	fakeBuild := func(_ context.Context, undo bool) (memguard.ProtectPlan, error) {
		return memguard.BuildProtectPlanForTest(undo, memguard.CgroupModeV1, 252, 1001, t.TempDir())
	}
	fakeApply := func(_ context.Context, _ memguard.ProtectPlan, _ func(context.Context, string) error) error {
		applied = true
		return nil
	}

	t.Run("dry-run previews without applying", func(t *testing.T) {
		applied = false
		var out, errOut bytes.Buffer
		err := runProtectCommand(context.Background(), []string{"--dry-run"}, strings.NewReader(""), &out, &errOut, fakeBuild, fakeApply)
		if err != nil {
			t.Fatalf("dry-run err: %v", err)
		}
		if applied {
			t.Fatal("dry-run must not apply")
		}
		if !strings.Contains(out.String(), "90-persona-protect.conf") || !strings.Contains(out.String(), "systemctl daemon-reload") {
			t.Fatalf("unexpected dry-run output:\n%s", out.String())
		}
	})

	t.Run("cancel on N", func(t *testing.T) {
		applied = false
		var out, errOut bytes.Buffer
		err := runProtectCommand(context.Background(), nil, strings.NewReader("n\n"), &out, &errOut, fakeBuild, fakeApply)
		if err != nil {
			t.Fatalf("cancel err: %v", err)
		}
		if applied || !strings.Contains(out.String(), "Cancelled") {
			t.Fatalf("expected cancellation, applied=%v out=%s", applied, out.String())
		}
	})

	t.Run("yes applies undo", func(t *testing.T) {
		applied = false
		var out, errOut bytes.Buffer
		err := runProtectCommand(context.Background(), []string{"--yes", "--undo"}, strings.NewReader(""), &out, &errOut, fakeBuild, fakeApply)
		if err != nil {
			t.Fatalf("undo err: %v", err)
		}
		if !applied || !strings.Contains(out.String(), "Removed Persona systemd memory protection") {
			t.Fatalf("expected undo apply, applied=%v out=%s", applied, out.String())
		}
	})
}
