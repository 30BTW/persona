package larkcli

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWindowsLookupFallbackUsesPowerShellApplication(t *testing.T) {
	t.Setenv("PATH", "")
	r := New(Config{Bin: "pwsh.exe", Timeout: 5 * time.Second})
	path, err := r.Binary(t.Context())
	if err != nil || !filepath.IsAbs(path) || !strings.EqualFold(filepath.Base(path), "pwsh.exe") {
		t.Fatal(path, err)
	}
}
