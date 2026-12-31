//go:build windows

package localext

import "testing"

func TestExternalAdapterWindowsRefusesConfiguration(t *testing.T) {
	t.Setenv(externalAdapterConfigEnv, `C:\example\registry.json`)
	t.Setenv("PATH", "")
	r, err := LoadExternalAdapters()
	if r != nil {
		r.Close()
		t.Fatal("Windows enabled a local adapter")
	}
	externalRulesTestCode(t, err, "adapter_platform_unsupported")
}

func TestRepoAdapterWindowsRefusesConfiguration(t *testing.T) {
	home := t.TempDir()
	t.Setenv(repoAdapterConfigEnv, "")
	if reg, err := LoadRepoAdapters(home); reg != nil || err != nil {
		t.Fatalf("unconfigured registry = %v, %v", reg, err)
	}
	t.Setenv(repoAdapterConfigEnv, `C:\example\repo-adapters.json`)
	if reg, err := LoadRepoAdapters(home); reg != nil || err == nil {
		t.Fatalf("configured registry = %v, %v, want a platform refusal", reg, err)
	}
}
