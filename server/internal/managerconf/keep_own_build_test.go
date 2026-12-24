package managerconf

import (
	"os"
	"path/filepath"
	"testing"
)

func TestKeepOwnBuild(t *testing.T) {
	dir := t.TempDir()
	if keep, err := KeepOwnBuild(dir); keep || err != nil {
		t.Fatalf("no manager.json: %v, %v", keep, err)
	}
	for _, tc := range []struct {
		raw       string
		keep, bad bool
	}{
		{raw: `{}`},
		{raw: `{"keep_own_build":false}`},
		{raw: `{"keep_own_build":null}`},
		{raw: `{"id":"x","keep_own_build": true}`, keep: true},
		{raw: `{"keep_own_build":"true"}`, bad: true},
		{raw: `{"keep_own_build":1}`, bad: true},
		{raw: `not json`, bad: true},
	} {
		if err := os.WriteFile(filepath.Join(dir, ManagerFile), []byte(tc.raw), 0o600); err != nil {
			t.Fatal(err)
		}
		if keep, err := KeepOwnBuild(dir); keep != tc.keep || (err != nil) != tc.bad {
			t.Errorf("%s: %v, %v", tc.raw, keep, err)
		}
	}
}
