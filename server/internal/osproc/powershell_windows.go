package osproc

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var powerShellVersions sync.Map

// PowerShell resolves one validated PowerShell 7 installation. The caller owns
// its configuration source; this low-level package never imports the node.
// An explicit invalid environment or configured candidate is an error.
func PowerShell(configured string) (string, error) {
	if path := os.Getenv("PERSONA_PWSH"); path != "" {
		return CheckPowerShell(path)
	}
	if configured != "" {
		return CheckPowerShell(configured)
	}
	if path, err := exec.LookPath("pwsh.exe"); err == nil {
		return CheckPowerShell(path)
	}
	for _, base := range []string{os.Getenv("ProgramW6432"), os.Getenv("ProgramFiles"), filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft")} {
		if base == "" || !filepath.IsAbs(base) {
			continue
		}
		path := filepath.Join(base, "PowerShell", "7", "pwsh.exe")
		if _, err := os.Stat(path); err == nil {
			return CheckPowerShell(path)
		}
	}
	return "", fmt.Errorf("PowerShell 7 (pwsh.exe) is required on Windows; install it or set PERSONA_PWSH to its executable")
}

// CheckPowerShell returns an absolute pwsh path only after checking its version.
// This short, fixed version probe is the resolver's bootstrap, not a CLI launch.
func CheckPowerShell(path string) (string, error) {
	name := strings.ToLower(filepath.Base(path))
	if name != "pwsh.exe" && name != "pwsh" {
		return "", fmt.Errorf("PowerShell 7 must name pwsh.exe")
	}
	resolved, err := exec.LookPath(path)
	if err != nil {
		return "", fmt.Errorf("PowerShell 7 executable is unavailable: %w", err)
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(resolved)
	if err != nil || !st.Mode().IsRegular() {
		return "", fmt.Errorf("PowerShell 7 executable is unavailable: %s", resolved)
	}
	key := fmt.Sprintf("%s:%d:%d", strings.ToLower(resolved), st.Size(), st.ModTime().UnixNano())
	if _, ok := powerShellVersions.Load(key); !ok {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, resolved, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", "if ($PSVersionTable.PSVersion.Major -lt 7) { exit 1 }")
		if err := cmd.Run(); err != nil {
			return "", fmt.Errorf("PowerShell 7 verification failed: %w", err)
		}
		powerShellVersions.Store(key, true)
	}
	return resolved, nil
}

// PowerShellEnvironment pins descendants to the installation selected by their
// parent. It returns a copy and preserves every unrelated environment value.
func PowerShellEnvironment(path string, env []string) []string {
	if env == nil {
		env = os.Environ()
	}
	out := make([]string, 0, len(env)+2)
	search := ""
	for _, entry := range env {
		name, value, _ := strings.Cut(entry, "=")
		switch {
		case strings.EqualFold(name, "PERSONA_PWSH"):
		case strings.EqualFold(name, "PATH"):
			search = value
		default:
			out = append(out, entry)
		}
	}
	dir := filepath.Dir(path)
	if first, _, _ := strings.Cut(search, string(os.PathListSeparator)); !strings.EqualFold(filepath.Clean(first), filepath.Clean(dir)) {
		if search == "" {
			search = dir
		} else {
			search = dir + string(os.PathListSeparator) + search
		}
	}
	return append(out, "PERSONA_PWSH="+path, "PATH="+search)
}
