package assistant

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadMachineAliases(t *testing.T) {
	dir := t.TempDir()

	withAlias := filepath.Join(dir, "manager.json")
	if err := os.WriteFile(withAlias, []byte(`{"machines":[{"id":"mini3"}],"machine_aliases":{"MacMiniWork1":"mini3"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got := loadMachineAliases(withAlias, nil)
	if len(got) != 1 || got["MacMiniWork1"] != "mini3" {
		t.Fatalf("loadMachineAliases = %#v, want {MacMiniWork1:mini3}", got)
	}

	// A missing file is the normal case for a manager without the section: nil, no error.
	if got := loadMachineAliases(filepath.Join(dir, "missing.json"), nil); got != nil {
		t.Fatalf("missing file aliases = %#v, want nil", got)
	}

	// A manager.json without the section yields nil.
	plain := filepath.Join(dir, "plain.json")
	if err := os.WriteFile(plain, []byte(`{"machines":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := loadMachineAliases(plain, nil); got != nil {
		t.Fatalf("section-less aliases = %#v, want nil", got)
	}

	// A malformed value (non-string target) is ignored rather than failing manager startup.
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte(`{"machine_aliases":{"MacMiniWork1":42}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := loadMachineAliases(bad, nil); got != nil {
		t.Fatalf("malformed aliases = %#v, want nil", got)
	}

	// Empty config path (tests / embedded callers) is a no-op.
	if got := loadMachineAliases("", nil); got != nil {
		t.Fatalf("empty path aliases = %#v, want nil", got)
	}
}
