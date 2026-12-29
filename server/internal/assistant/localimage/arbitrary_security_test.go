package localimage

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"
)

func TestReadArbitraryRejectsSymlinkedHomeSensitivePaths(t *testing.T) {
	base := t.TempDir()
	realHome := filepath.Join(base, "real-home")
	homeLink := filepath.Join(base, "home-link")
	if err := os.MkdirAll(realHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realHome, homeLink); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	keyringDir := filepath.Join(realHome, ".local", "share", "keyrings")
	codexDir := filepath.Join(realHome, ".codex")
	claudeDir := filepath.Join(realHome, ".claude")
	for _, dir := range []string{keyringDir, codexDir, claudeDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	// Put valid PNG bytes at sensitive home locations so rejection must come from SensitivePath.
	keyringPNG := writeArbitraryPNG(t, keyringDir, "secret.png")
	codexAuth := writeArbitraryPNG(t, codexDir, "auth.json")
	claudeCred := writeArbitraryPNG(t, claudeDir, ".credentials.json")
	netrc := writeArbitraryPNG(t, realHome, ".netrc")

	// Also test an ancestor directory symlink pointing to the physical keyring directory:
	// the leaf file itself is regular, so only real-path home matching blocks it.
	aliasDir := filepath.Join(base, "public-view")
	if err := os.Symlink(keyringDir, aliasDir); err != nil {
		t.Fatal(err)
	}
	viaAlias := filepath.Join(aliasDir, "secret.png")

	for _, tc := range []struct {
		name string
		path string
	}{
		{"physical_keyring", keyringPNG},
		{"physical_codex_auth", codexAuth},
		{"physical_claude_credentials", claudeCred},
		{"physical_netrc", netrc},
		{"ancestor_symlink_into_keyring", viaAlias},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, code, err := ReadArbitrary(tc.path, homeLink, nil); err == nil || code != CodeSensitivePath {
				t.Fatalf("ReadArbitrary(%q, home=%q) = code %q err %v, want %q", tc.path, homeLink, code, err, CodeSensitivePath)
			}
		})
	}
}

func TestSensitivePathAllowedPrefixOnlyExemptsStateDir(t *testing.T) {
	home := t.TempDir()
	scratch := filepath.Join(home, ".persona", "assistant", ".scratch")
	if err := os.MkdirAll(filepath.Join(scratch, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(scratch, ".aws"), 0o700); err != nil {
		t.Fatal(err)
	}

	// Ordinary image in scratch under .persona stays allowed.
	okPNG := writeArbitraryPNG(t, scratch, "shot.png")
	if _, _, code, err := ReadArbitrary(okPNG, home, []string{scratch}); err != nil || code != "" {
		t.Fatalf("ordinary scratch PNG rejected: code=%q err=%v", code, err)
	}

	// Credential files and directories inside an allowed prefix must still be denied.
	denied := []string{
		writeArbitraryPNG(t, scratch, ".env"),
		writeArbitraryPNG(t, scratch, "server.pem"),
		writeArbitraryPNG(t, scratch, "tls.key"),
		writeArbitraryPNG(t, filepath.Join(scratch, ".ssh"), "id_ed25519"),
		writeArbitraryPNG(t, filepath.Join(scratch, ".aws"), "credentials"),
	}
	for _, p := range denied {
		if !SensitivePath(p, home, scratch) {
			t.Errorf("SensitivePath(%q, home, scratch) = false, want true", p)
		}
		if _, _, code, err := ReadArbitrary(p, home, []string{scratch}); err == nil || code != CodeSensitivePath {
			t.Errorf("ReadArbitrary(%q, home, scratch) = code %q err %v, want %q", p, code, err, CodeSensitivePath)
		}
	}
}

func TestReadArbitraryHubAllowsSymlinkedArtifactRoot(t *testing.T) {
	base := t.TempDir()
	realHome := filepath.Join(base, "real-home")
	homeLink := filepath.Join(base, "home-link")
	artifactRoot := filepath.Join(homeLink, ".persona", "artifacts")
	if err := os.MkdirAll(filepath.Join(realHome, ".persona", "artifacts"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realHome, homeLink); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	t.Setenv("HOME", homeLink)

	img := writeArbitraryPNG(t, filepath.Join(realHome, ".persona", "artifacts"), "evidence.png")
	linkPath := filepath.Join(artifactRoot, "evidence.png")
	name, data, code, err := ReadArbitraryHub(linkPath, "", artifactRoot)
	if err != nil || code != "" || name != "evidence.png" || len(data) == 0 {
		t.Fatalf("ReadArbitraryHub(symlinked artifactRoot) = name=%q len=%d code=%q err=%v (real=%q)", name, len(data), code, err, img)
	}
}

func TestOpenArbitraryResolvedRefusesAncestorAndLeafSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("openat O_NOFOLLOW walk is unix-specific")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	realDir := filepath.Join(base, "real")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := writeArbitraryPNG(t, realDir, "target.png")
	link := filepath.Join(realDir, "link.png")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	f, err := openArbitraryResolved(link)
	if err == nil {
		_ = f.Close()
		t.Fatal("openArbitraryResolved followed a leaf symlink; expected O_NOFOLLOW rejection")
	}
	if !isSymlinkOpenError(err) {
		t.Fatalf("openArbitraryResolved(%q) returned %v, want symlink open error", link, err)
	}

	aliasDir := filepath.Join(base, "alias")
	if err := os.Symlink(realDir, aliasDir); err != nil {
		t.Fatal(err)
	}
	viaAlias := filepath.Join(aliasDir, "target.png")
	f, err = openArbitraryResolved(viaAlias)
	if err == nil {
		_ = f.Close()
		t.Fatal("openArbitraryResolved followed an ancestor symlink; expected path-changed rejection")
	}
	if !isArbitraryPathChangedError(err) {
		t.Fatalf("openArbitraryResolved(%q) returned %v, want arbitraryPathChangedError", viaAlias, err)
	}

	if !SensitivePath("/", base) {
		t.Fatal("SensitivePath(\"/\") = false, want true")
	}
}

func TestValidateOpenedArbitraryFileBindsPolicyToOpenedFD(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	sshDir := filepath.Join(home, ".ssh")
	benignDir := filepath.Join(base, "benign")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(benignDir, 0o700); err != nil {
		t.Fatal(err)
	}

	t.Run("sensitive_fd_rejected_even_when_benign_target_is_replaced_with_symlink_to_fd", func(t *testing.T) {
		// Reproduces the post-open swap attack: f points to a denied file in .ssh, while the
		// benign target path is replaced with a symlink to that same denied file so a naive
		// os.Stat(real)+os.SameFile check would have approved it.
		secretPNG := writeArbitraryPNG(t, sshDir, "secret.png")
		benignLink := filepath.Join(benignDir, "shot.png")
		if err := os.Symlink(secretPNG, benignLink); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		f, err := os.Open(secretPNG)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()

		_, code, err := validateOpenedArbitraryFile(f, benignLink, home, nil)
		if err == nil || code != CodeSensitivePath {
			t.Fatalf("validateOpenedArbitraryFile(sensitive fd, benignLink) = code %q err %v, want %q", code, err, CodeSensitivePath)
		}
	})

	t.Run("opened_dir_renamed_into_sensitive_location_rejected", func(t *testing.T) {
		subDir := filepath.Join(benignDir, "moving")
		if err := os.MkdirAll(subDir, 0o700); err != nil {
			t.Fatal(err)
		}
		origPath := writeArbitraryPNG(t, subDir, "shot.png")
		f, err := openArbitraryResolved(origPath)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()

		movedDir := filepath.Join(sshDir, "moved")
		if err := os.Rename(subDir, movedDir); err != nil {
			t.Fatal(err)
		}
		_, code, err := validateOpenedArbitraryFile(f, origPath, home, nil)
		if err == nil || code != CodeSensitivePath {
			t.Fatalf("validateOpenedArbitraryFile(moved-to-.ssh fd) = code %q err %v, want %q", code, err, CodeSensitivePath)
		}
	})

	t.Run("opened_file_unlinked_rejected_on_linux", func(t *testing.T) {
		if runtime.GOOS != "linux" {
			t.Skip("linux /proc/self/fd deleted detection")
		}
		p := writeArbitraryPNG(t, benignDir, "ephemeral.png")
		f, err := openArbitraryResolved(p)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		_, code, err := validateOpenedArbitraryFile(f, p, home, nil)
		if err == nil || code != CodeInvalidPath {
			t.Fatalf("validateOpenedArbitraryFile(unlinked fd) = code %q err %v, want %q", code, err, CodeInvalidPath)
		}
	})

	t.Run("concurrent_ancestor_symlink_swap_never_returns_sensitive_bytes", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("unix atomic symlink rename test")
		}
		writeMarkedPNG := func(dir, name, marker string) {
			t.Helper()
			png := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, []byte(marker)...)
			if err := os.WriteFile(filepath.Join(dir, name), png, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		writeMarkedPNG(benignDir, "race.png", "BENIGN_MARKER_OK")
		writeMarkedPNG(sshDir, "race.png", "SECRET_SSH_BYTES")

		swapLink := filepath.Join(base, "swap")
		if err := os.Symlink(benignDir, swapLink); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		var stop atomic.Bool
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			tmpLink := filepath.Join(base, "swap.tmp")
			for i := 0; !stop.Load(); i++ {
				target := sshDir
				if i%2 == 0 {
					target = benignDir
				}
				_ = os.Remove(tmpLink)
				if err := os.Symlink(target, tmpLink); err == nil {
					_ = os.Rename(tmpLink, swapLink)
				}
			}
		}()

		racePath := filepath.Join(swapLink, "race.png")
		for range 200 {
			_, data, _, err := ReadArbitrary(racePath, home, nil)
			if err == nil && bytes.Contains(data, []byte("SECRET_SSH_BYTES")) {
				stop.Store(true)
				wg.Wait()
				t.Fatal("ReadArbitrary leaked bytes from .ssh during concurrent ancestor symlink swap")
			}
		}
		stop.Store(true)
		wg.Wait()
	})
}

func TestRapidOpenedFilePolicyBinding(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix openat and /proc or F_GETPATH binding test")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	scratch := filepath.Join(home, ".persona", "assistant", ".scratch")
	benignA := filepath.Join(base, "benign-a")
	benignB := filepath.Join(base, "benign-b")
	sensitiveDirs := []string{
		filepath.Join(home, ".ssh"),
		filepath.Join(home, ".aws"),
		filepath.Join(home, ".persona", "tls"),
		filepath.Join(home, ".local", "share", "keyrings"),
	}
	for _, d := range append([]string{scratch, benignA, benignB}, sensitiveDirs...) {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	benignFileA := writeArbitraryPNG(t, benignA, "img.png")
	benignFileB := writeArbitraryPNG(t, benignB, "img.png")
	scratchFile := writeArbitraryPNG(t, scratch, "img.png")
	sensitiveFiles := make([]string, len(sensitiveDirs))
	for i, d := range sensitiveDirs {
		sensitiveFiles[i] = writeArbitraryPNG(t, d, "img.png")
	}
	aliasBenign := filepath.Join(base, "alias-benign")
	if err := os.Symlink(benignA, aliasBenign); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	leafLink := filepath.Join(benignA, "leaf-link.png")
	if err := os.Symlink(benignFileA, leafLink); err != nil {
		t.Fatal(err)
	}
	swapTargetLink := filepath.Join(base, "swap-target.png")

	rapid.Check(t, func(rt *rapid.T) {
		op := rapid.IntRange(0, 3).Draw(rt, "op")
		switch op {
		case 0:
			// Ancestor symlink in path passed to openArbitraryResolved must always be rejected.
			f, err := openArbitraryResolved(filepath.Join(aliasBenign, "img.png"))
			if err == nil {
				_ = f.Close()
				rt.Fatal("openArbitraryResolved followed ancestor symlink")
			}
			if !isArbitraryPathChangedError(err) {
				rt.Fatalf("ancestor symlink err = %v, want arbitraryPathChangedError", err)
			}
		case 1:
			// Leaf symlink passed to openArbitraryResolved must always be rejected.
			f, err := openArbitraryResolved(leafLink)
			if err == nil {
				_ = f.Close()
				rt.Fatal("openArbitraryResolved followed leaf symlink")
			}
			if !isSymlinkOpenError(err) {
				rt.Fatalf("leaf symlink err = %v, want symlink error", err)
			}
		case 2:
			// Sensitive opened descriptor must always fail with CodeSensitivePath regardless of
			// claimed target path (including a benign symlink pointing directly at the opened file).
			secPath := rapid.SampledFrom(sensitiveFiles).Draw(rt, "secPath")
			targetMode := rapid.IntRange(0, 2).Draw(rt, "targetMode")
			var claimedTarget string
			switch targetMode {
			case 0:
				claimedTarget = benignFileA
			case 1:
				claimedTarget = scratchFile
			default:
				_ = os.Remove(swapTargetLink)
				if err := os.Symlink(secPath, swapTargetLink); err != nil {
					rt.Fatal(err)
				}
				claimedTarget = swapTargetLink
			}
			f, err := openArbitraryResolved(secPath)
			if err != nil {
				rt.Fatalf("openArbitraryResolved(%q): %v", secPath, err)
			}
			defer f.Close()
			_, code, err := validateOpenedArbitraryFile(f, claimedTarget, home, []string{scratch})
			if err == nil || code != CodeSensitivePath {
				rt.Fatalf("sensitive fd %q with claimed target %q: code=%q err=%v, want %q", secPath, claimedTarget, code, err, CodeSensitivePath)
			}
		case 3:
			// Non-sensitive opened descriptor (benign or allowed scratch): passes when target
			// matches; on Linux rejects with CodeInvalidPath when target differs.
			src := rapid.SampledFrom([]string{benignFileA, benignFileB, scratchFile}).Draw(rt, "src")
			claimed := rapid.SampledFrom([]string{benignFileA, benignFileB, scratchFile}).Draw(rt, "claimed")
			f, err := openArbitraryResolved(src)
			if err != nil {
				rt.Fatalf("openArbitraryResolved(%q): %v", src, err)
			}
			defer f.Close()
			_, code, err := validateOpenedArbitraryFile(f, claimed, home, []string{scratch})
			if src == claimed {
				if err != nil || code != "" {
					rt.Fatalf("matching fd %q failed validation: code=%q err=%v", src, code, err)
				}
			} else if runtime.GOOS == "linux" {
				if err == nil || code != CodeInvalidPath {
					rt.Fatalf("mismatched fd %q vs claimed %q on linux: code=%q err=%v, want %q", src, claimed, code, err, CodeInvalidPath)
				}
			}
		}
	})
}

func TestRapidSensitivePathInvariants(t *testing.T) {
	base := t.TempDir()
	realHome := filepath.Join(base, "real-home")
	homeLink := filepath.Join(base, "home-link")
	if err := os.MkdirAll(filepath.Join(realHome, ".persona", "assistant", ".scratch"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realHome, homeLink); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	scratch := filepath.Join(homeLink, ".persona", "assistant", ".scratch")
	realScratch := filepath.Join(realHome, ".persona", "assistant", ".scratch")

	rapid.Check(t, func(rt *rapid.T) {
		seg := rapid.StringMatching(`[a-z0-9]{1,8}`).Draw(rt, "seg")
		kind := rapid.IntRange(0, 4).Draw(rt, "kind")
		switch kind {
		case 0:
			// Sensitive home dirs/files accessed via realHome while home is homeLink must always be denied.
			rel := rapid.SampledFrom([]string{
				".local/share/keyrings/" + seg + ".png",
				".netrc",
				".git-credentials",
				".claude/.credentials.json",
				".codex/auth.json",
				".claude.json",
			}).Draw(rt, "home_rel")
			p := filepath.Join(realHome, rel)
			if !SensitivePath(p, homeLink, scratch, realScratch) {
				rt.Fatalf("physical home credential %q bypassed SensitivePath(home=%q)", p, homeLink)
			}
		case 1:
			// Credential basenames inside allowed scratch prefixes must always be denied.
			name := rapid.SampledFrom([]string{
				".env", ".env." + seg, seg + ".pem", seg + ".key", seg + ".p12", "id_ed25519", "id_rsa",
			}).Draw(rt, "cred_name")
			p := filepath.Join(scratch, seg, name)
			if !SensitivePath(p, homeLink, scratch, realScratch) {
				rt.Fatalf("credential basename %q under allowed prefix bypassed SensitivePath", p)
			}
		case 2:
			// Sensitive directories nested inside allowed scratch prefixes must always be denied.
			dir := rapid.SampledFrom([]string{".ssh", ".aws", ".gnupg", ".kube", ".docker", ".config/gh"}).Draw(rt, "cred_dir")
			p := filepath.Join(scratch, dir, seg+".png")
			if !SensitivePath(p, homeLink, scratch, realScratch) {
				rt.Fatalf("credential dir %q under allowed prefix bypassed SensitivePath", p)
			}
		case 3:
			// State-dir files outside allowed prefixes must always be denied.
			p := filepath.Join(realHome, ".persona", seg, "shot.png")
			if !SensitivePath(p, homeLink, scratch, realScratch) {
				rt.Fatalf("state-dir path %q outside allowed prefix bypassed SensitivePath", p)
			}
		case 4:
			// Ordinary images inside allowed scratch prefixes (via symlinked or physical path) must be accepted.
			root := rapid.SampledFrom([]string{scratch, realScratch}).Draw(rt, "root")
			p := filepath.Join(root, seg, "shot.png")
			if SensitivePath(p, homeLink, scratch, realScratch) {
				rt.Fatalf("ordinary scratch image %q was rejected by SensitivePath", p)
			}
		}
	})
}
