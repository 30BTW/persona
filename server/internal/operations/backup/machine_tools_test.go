package backup

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Host-tool symlinks under extensions/machine-tools/ (and built-in manager
// extensions/machine-tools/ or plugins/machine-tools/) are host-local, rebuilt
// on launch, and excluded from whole-install backup bundles while regular files
// and versions metadata under extensions/tools/ stay included.
func TestCreateExcludesExtensionMachineToolsSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		skip(t, "host-tool links use POSIX symlinks")
	}
	fixture := newBackupFixture(t, "persona_manager")
	hostBin := filepath.Join(t.TempDir(), "ffmpeg")
	writeFixtureFile(t, hostBin, []byte("#!/bin/sh\necho ffmpeg\n"))

	linkPaths := []string{
		filepath.Join(fixture.home, "extensions", "machine-tools", "openxhs", "ffmpeg", "bin", "ffmpeg"),
		filepath.Join(fixture.home, "managers", "assistant", "extensions", "machine-tools", "openxhs", "ffmpeg", "bin", "ffmpeg"),
		filepath.Join(fixture.home, "managers", "assistant", "plugins", "machine-tools", "openxhs", "ffmpeg", "bin", "ffmpeg"),
	}
	for _, link := range linkPaths {
		if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
			fatal(t, err)
		}
		if err := os.Symlink(hostBin, link); err != nil {
			fatal(t, err)
		}
	}

	kept := map[string][]byte{
		filepath.Join("extensions", "tools", "openxhs", "versions", "1.0.0.json"):                      []byte(`[{"name":"ffmpeg","reused":true}]`),
		filepath.Join("extensions", "tools", "demo", "machine-vision-0123456789ab", "pkg", "bin", "v"): []byte("downloaded tool binary"),
	}
	for rel, body := range kept {
		writeFixtureFile(t, filepath.Join(fixture.home, rel), body)
	}

	operator := fixture.operator()
	if _, err := operator.Create(context.Background(), fixture.options()); err != nil {
		fatal(t, err)
	}
	manifest, _, err := readBundleManifest(fixture.output)
	if err != nil {
		fatal(t, err)
	}
	for _, member := range listArchiveMembers(t, fixture.output) {
		if strings.Contains(member, "/machine-tools/") || strings.HasSuffix(member, "/machine-tools") {
			errorf(t, "bundle archive contains excluded machine-tools entry %s", member)
		}
	}
	for rel := range kept {
		member := "runtime/" + filepath.ToSlash(rel)
		if !hasMember(manifest, member) {
			errorf(t, "manifest omitted kept extension tool member %s", member)
		}
	}

	fixture.mutate(t)
	if _, err := operator.Restore(context.Background(), Options{
		Home:           fixture.home,
		Bundle:         fixture.output,
		WritesQuiesced: true,
	}); err != nil {
		fatal(t, err)
	}
	for rel, body := range kept {
		assertFile(t, filepath.Join(fixture.home, rel), body)
	}
	for _, link := range linkPaths {
		if _, err := os.Lstat(link); !os.IsNotExist(err) {
			errorf(t, "restored install unexpectedly contains %s (err=%v)", link, err)
		}
	}
}
