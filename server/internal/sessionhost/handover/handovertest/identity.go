package handovertest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
)

func LegacyStartMarkForMCPTest(t *testing.T, canonical string) string {
	t.Helper()
	switch {
	case strings.HasPrefix(canonical, "linux:"):
		return "ticks:" + strings.TrimPrefix(canonical, "linux:")
	case strings.HasPrefix(canonical, "darwin:"):
		secStr, usecStr, ok := strings.Cut(strings.TrimPrefix(canonical, "darwin:"), ".")
		if !ok {
			t.Fatalf("unexpected darwin mark %q", canonical)
		}
		sec, err1 := strconv.ParseInt(secStr, 10, 64)
		usec, err2 := strconv.ParseInt(usecStr, 10, 64)
		if err1 != nil || err2 != nil {
			t.Fatalf("parse darwin mark %q: %v %v", canonical, err1, err2)
		}
		return "usec:" + strconv.FormatInt(sec*1_000_000+usec, 10)
	default:
		t.Skipf("no legacy start mark mapping for %q on %s", canonical, runtime.GOOS)
		return ""
	}
}

func RewriteRunnerChildStartTime(t *testing.T, dir, conv, childStart string) {
	t.Helper()
	path := filepath.Join(dir, "run", "runners", conv+".json")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m runnerproto.Metadata
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	m.ChildStartTime = childStart
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatal(err)
	}
}
