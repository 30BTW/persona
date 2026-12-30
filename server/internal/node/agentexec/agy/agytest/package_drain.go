package agytest

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/runtimepkg"
)

// Clock is a deterministic thread-safe clock for companion drain tests.
type Clock struct {
	mu  sync.Mutex
	now time.Time
}

// NewClock returns a Clock anchored at a fixed UTC timestamp.
func NewClock() *Clock {
	return &Clock{now: time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)}
}

// Now returns the current synthetic time.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Advance moves the synthetic clock forward by d.
func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// WritePackage writes a minimal override package for persona-antigravity-runtime
// under a temporary directory, binds runtimepkg.OverrideEnv, and returns the
// package.json path and initial package hash.
func WritePackage(t *testing.T, pkgName, version string) (pkgJSONPath, hash string) {
	t.Helper()
	dir := t.TempDir()
	pkgJSONPath = filepath.Join(dir, pkgName, "antigravity", "package.json")
	if err := os.MkdirAll(filepath.Dir(pkgJSONPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pkgJSONPath, []byte(`{"type":"module","version":"`+version+`"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv(runtimepkg.OverrideEnv, dir)
	pkg, err := runtimepkg.Load(pkgName)
	if err != nil || pkg == nil || pkg.Hash == "" {
		t.Fatalf("runtimepkg.Load(%s) = (%v, %v)", pkgName, pkg, err)
	}
	return pkgJSONPath, pkg.Hash
}

// ShortHash12 returns the first 12 characters of a package hash.
func ShortHash12(hash string) string {
	if len(hash) > 12 {
		return hash[:12]
	}
	return hash
}

// WriteCommandFixture writes a synthetic runtime package tree and stub Node.js
// executable under dir, binding runtimepkg.OverrideEnv and PERSONA_NODEJS.
func WriteCommandFixture(t *testing.T, dir, pkgName string, files map[string]string) {
	t.Helper()
	pkgRoot := filepath.Join(dir, "pkgs", pkgName)
	for rel, body := range files {
		p := filepath.Join(pkgRoot, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fakeNode := filepath.Join(dir, "node-22")
	if err := os.WriteFile(fakeNode, []byte("#!/bin/sh\nprintf 22.19.0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(runtimepkg.OverrideEnv, filepath.Join(dir, "pkgs"))
	t.Setenv("PERSONA_NODEJS", fakeNode)
}
