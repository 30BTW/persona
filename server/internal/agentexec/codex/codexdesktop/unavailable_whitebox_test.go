package codexdesktop

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sessionexec"
)

// TestSendCodexDesktopUnavailableNeverHoldsSilently is the exact-name move of
// the node-root codex_desktop_queue_test.go case. The zero-Node assembly is
// replaced by the node-free Driver with no Host collaborators and no bus/CLI
// seam; the refusal code, delivered=none data, localized message and empty hold
// queue assertions are retained verbatim in intent.
func TestSendCodexDesktopUnavailableNeverHoldsSilently(t *testing.T) {
	// No follower bus socket and no native queue CLI: the probe must fail and
	// the driver must refuse instead of retaining the message as held.
	oldCLI := CodexDesktopQueueCLI
	CodexDesktopQueueCLI = func(string) string { return "" }
	t.Cleanup(func() { CodexDesktopQueueCLI = oldCLI })

	home := t.TempDir()
	thread := newUUID()
	src := NewSource(home, thread, "")
	lang := i18n.Lang("ja")
	ctx, queued := sessionexec.WithQueuedFlag(i18n.With(context.Background(), lang))

	d := NewDriver(NewDeps(nil, nil, home, nil, nil, nil, nil, nil, nil))
	err := d.SendOrHoldCodexDesktop(ctx, src, NewMessage("", "hello", nil, "", lang))
	if *queued {
		t.Fatalf("unavailable delivery silently held: queued=%t err=%v", *queued, err)
	}
	var re *rpc.Error
	if !errors.As(err, &re) {
		t.Fatalf("not a refusal: %v", err)
	}
	data := map[string]any{}
	_ = json.Unmarshal(re.Data, &data)
	if re.Code != "codex_read_only" || data["delivered"] != DeliveredNone {
		t.Fatalf("code=%q data=%v", re.Code, data)
	}
	if want := i18n.T(lang, codexDesktopUnavailableKey); err.Error() != want {
		t.Fatalf("delivery refusal = %q, want %q", err, want)
	}
	handle := DesktopQueue.ThreadFor(src)
	if len(handle.Held()) != 0 {
		t.Fatal("an unavailable delivery retained a message as accepted")
	}
}
