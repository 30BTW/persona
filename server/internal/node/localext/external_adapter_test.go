package localext

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// launchers is the directory as the last load left it: a cold read starts a load and does not wait for it, and a failed
// refresh keeps the previous entries.
func (r *ExternalAdapters) launchers(ctx context.Context, refresh bool) []proto.Launcher {
	_ = r.refresh(ctx, refresh)
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.launchersLocked(r.now())
}

func TestExternalAdapterDisabled(t *testing.T) {
	t.Setenv(externalAdapterConfigEnv, "")
	t.Setenv("PATH", "")
	r, err := LoadExternalAdapters()
	if err != nil || r != nil {
		t.Fatalf("disabled registration = %v, %v", r, err)
	}
	r.SetOnChange(func() { t.Error("disabled adapter notified") })
	r.Close()
	if got, err := r.Launchers(context.Background(), true); got != nil || err != nil {
		t.Fatalf("disabled launchers = %#v, %v", got, err)
	}
	if _, ok := r.Lookup(proto.ExternalLauncherName("local", "target")); ok {
		t.Fatal("disabled adapter resolved a target")
	}
	_, err = r.Models(context.Background(), "missing", true)
	externalRulesTestCode(t, err, "adapter_target_not_found")
	if _, err := r.Command("missing", nil, "", "", nil, nil); err == nil {
		t.Fatal("disabled adapter prepared a process")
	}
}

func TestExternalAdapterOutputBufferIsBounded(t *testing.T) {
	canceled := 0
	b := &externalAdapterBuffer{limit: 4, cancel: func() { canceled++ }}
	for _, value := range []string{"abc", "def", strings.Repeat("secret-stderr", 1<<10)} {
		if n, err := b.Write([]byte(value)); err != nil || n != len(value) {
			t.Fatalf("write = %d, %v", n, err)
		}
	}
	if string(b.data) != "abcd" || !b.overflow || canceled != 1 {
		t.Fatalf("bounded output = %q, overflow %v, canceled %d", b.data, b.overflow, canceled)
	}
	stderr := &externalAdapterBuffer{limit: externalAdapterStderrLimit}
	_, _ = stderr.Write([]byte(strings.Repeat("secret-stderr", externalAdapterStderrLimit)))
	if len(stderr.data) != externalAdapterStderrLimit || !stderr.overflow {
		t.Fatal("stderr grew beyond its bound")
	}
	if !slices.Equal(stderr.data[:6], []byte("secret")) {
		t.Fatal("fixture did not exercise stderr contents")
	}
}
