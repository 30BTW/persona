package knowledge

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
)

// A panic inside one part of a knowledge-base round is recovered and logged with its value and stack, not dropped
// silently; a cancelled round does not run the part at all.
func TestKBGuardedLogsPanic(t *testing.T) {
	var mu sync.Mutex
	var lines []string
	logf := func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, fmt.Sprintf(format, args...))
	}
	c := kbServiceOn(t, newFakeHub(), nil, t.TempDir(), logf)
	c.guarded(context.Background(), func() { panic("malformed item") })
	mu.Lock()
	got := strings.Join(lines, "\n")
	mu.Unlock()
	if !strings.Contains(got, "kb: panic: malformed item") || !strings.Contains(got, "TestKBGuardedLogsPanic") {
		t.Fatalf("panic not logged with its value and stack: %q", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ran := false
	c.guarded(ctx, func() { ran = true })
	if ran {
		t.Fatal("guarded ran f on a cancelled context")
	}
}
