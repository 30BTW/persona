package catalogsupport_test

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/catalogsupport"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

func script(ctx context.Context, text string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", text)
	osproc.KillGroupOnCancel(cmd)
	return cmd
}

func detail(parts ...string) string { return strings.TrimSpace(strings.Join(parts, " | ")) }

// A CLI that is asked and fails says why: what it printed, that it could not start, or that it never answered.
func TestDialogSaysWhyThereIsNoList(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh")
	}
	readLine := func(_ io.Writer, r io.Reader) ([]proto.AgentModel, error) {
		return nil, catalogsupport.JSONLines(r, func([]byte) (bool, error) { return true, errors.New("refused") })
	}
	_, err := catalogsupport.Dialog(t.Context(), "mine", script(t.Context(), `echo "  not logged in  " >&2; echo '{}'; sleep 60`), detail, readLine)
	if err == nil || !strings.HasPrefix(err.Error(), "mine 没有给出模型列表：refused") {
		t.Fatalf("a refusal while the CLI still runs: %v", err)
	}
	_, err = catalogsupport.Dialog(t.Context(), "mine", script(t.Context(), `echo "  not logged in  " >&2`), detail, func(_ io.Writer, r io.Reader) ([]proto.AgentModel, error) {
		_, _ = io.ReadAll(r)
		time.Sleep(50 * time.Millisecond) // sleep-ok: stderr is copied by the command's own goroutine
		return nil, io.ErrUnexpectedEOF
	})
	if err == nil || err.Error() != "mine 没有给出模型列表：unexpected EOF（not logged in）" {
		t.Fatalf("an exit: %v", err)
	}
	if _, err = catalogsupport.Dialog(t.Context(), "mine", exec.CommandContext(t.Context(), "/no/such/cli"), detail, readLine); err == nil || !strings.HasPrefix(err.Error(), "start mine: ") {
		t.Fatalf("no such program: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err = catalogsupport.Dialog(ctx, "mine", script(ctx, "sleep 60"), detail, readLine); !errors.Is(err, agentexec.ErrCatalogSilent) {
		t.Fatalf("no answer in time: %v", err)
	}
}

func TestFramedKeepsStartupOutputOut(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh")
	}
	out, err := catalogsupport.Framed(t.Context(), "mine", script(t.Context(), `echo banner; printf '\036list'`), detail)
	if err != nil || string(out) != "list" {
		t.Fatalf("got %q, %v", out, err)
	}
	_, err = catalogsupport.Framed(t.Context(), "mine", script(t.Context(), `printf 'banner\036out'; echo err >&2; exit 3`), detail)
	if err == nil || err.Error() != "mine models failed: exit status 3 (err\n | out)" {
		t.Fatalf("a failed run: %v", err)
	}
}
