package osproc

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPowerShellPreferenceResolver(t *testing.T) {
	path, err := PowerShell("")
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(path) || !strings.EqualFold(filepath.Base(path), "pwsh.exe") {
		t.Fatal(path)
	}
	env := PowerShellEnvironment(path, []string{"Path=other", "KEEP=value", "PERSONA_PWSH=old"})
	if len(env) != 3 || env[0] != "KEEP=value" || env[1] != "PERSONA_PWSH="+path || !strings.HasPrefix(env[2], "PATH="+filepath.Dir(path)+";") {
		t.Fatal(env)
	}
	t.Setenv("PERSONA_PWSH", "powershell.exe")
	if _, err := PowerShell(path); err == nil {
		t.Fatal("invalid explicit selector fell back")
	}
	_ = os.PathListSeparator
}
