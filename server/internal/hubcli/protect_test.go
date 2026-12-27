package hubcli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/memguard"
)

func TestRunHubProtectDryRunAndUndo(t *testing.T) {
	applied := false
	fakeBuild := func(_ context.Context, undo bool) (memguard.ProtectPlan, error) {
		return memguard.BuildProtectPlanForTest(undo, memguard.CgroupModeV2, 255, 1000, t.TempDir())
	}
	fakeApply := func(_ context.Context, _ memguard.ProtectPlan, _ func(context.Context, string) error) error {
		applied = true
		return nil
	}

	var out, errOut bytes.Buffer
	if err := runHubProtectWith(context.Background(), []string{"--dry-run"}, strings.NewReader(""), &out, &errOut, fakeBuild, fakeApply); err != nil {
		t.Fatalf("dry-run err: %v", err)
	}
	if applied || !strings.Contains(out.String(), "Delegate=cpu cpuset io memory pids") {
		t.Fatalf("dry-run applied=%v out:\n%s", applied, out.String())
	}

	out.Reset()
	if err := runHubProtectWith(context.Background(), []string{"--yes", "--undo"}, strings.NewReader(""), &out, &errOut, fakeBuild, fakeApply); err != nil {
		t.Fatalf("undo err: %v", err)
	}
	if !applied || !strings.Contains(out.String(), "Removed Persona systemd memory protection") {
		t.Fatalf("undo applied=%v out:\n%s", applied, out.String())
	}
}
