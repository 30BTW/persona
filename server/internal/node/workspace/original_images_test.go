package workspace

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestOriginalImageValidatorBounds(t *testing.T) {
	t.Setenv("PERSONA_HOME", "")
	home := t.TempDir()
	nodeDir := filepath.Join(home, ".persona")
	uploadsDay := filepath.Join(nodeDir, "uploads", "2026-12-27")
	healthReports := filepath.Join(home, ".persona", "health", "reports")
	altHealthReports := filepath.Join(home, ".persona", "health-m-1a2b", "reports")
	fakeHealthReports := filepath.Join(home, ".persona", "health-evil", "reports")
	outsideDir := filepath.Join(home, "Documents")
	sshDir := filepath.Join(home, ".ssh")
	for _, d := range []string{uploadsDay, healthReports, altHealthReports, fakeHealthReports, outsideDir, sshDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	validUpload := filepath.Join(uploadsDay, "Screenshot 1.png")
	validHealth := filepath.Join(healthReports, "lab.png")
	validAltHealth := filepath.Join(altHealthReports, "scan.png")
	invalidHealth := filepath.Join(fakeHealthReports, "nope.png")
	outsideFile := filepath.Join(outsideDir, "secret.png")
	sshKey := filepath.Join(sshDir, "id_rsa")
	for _, f := range []string{validUpload, validHealth, validAltHealth, invalidHealth, outsideFile, sshKey} {
		if err := os.WriteFile(f, []byte("png"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	escapeLink := filepath.Join(uploadsDay, "escape.png")
	if err := os.Symlink(outsideFile, escapeLink); err != nil {
		t.Fatal(err)
	}

	v := NewOriginalImageValidator(nodeDir, home, func(p, _ string) string { return p }, filepath.EvalSymlinks)

	images := []proto.Image{
		{Mime: "image/jpeg", Data: "AAAA", OriginalPath: validUpload},
		{Mime: "image/jpeg", Data: "AAAA", OriginalPath: validHealth},
		{Mime: "image/jpeg", Data: "AAAA", OriginalPath: validAltHealth},
		{Mime: "image/jpeg", Data: "AAAA", OriginalPath: invalidHealth},
		{Mime: "image/jpeg", Data: "AAAA", OriginalPath: outsideFile},
		{Mime: "image/jpeg", Data: "AAAA", OriginalPath: sshKey},
		{Mime: "image/jpeg", Data: "AAAA", OriginalPath: escapeLink},
		{Mime: "image/jpeg", Data: "AAAA", OriginalPath: uploadsDay}, // directory, not regular file
		{Mime: "image/jpeg", Data: "AAAA", OriginalPath: filepath.Join(uploadsDay, "missing.png")},
		{Mime: "image/jpeg", Data: "AAAA", OriginalPath: validUpload + "\n/evil"},
	}

	got := v.ValidatedOriginalPaths(images)
	if len(got) != 3 {
		t.Fatalf("ValidatedOriginalPaths = %#v, want exactly 3 valid entries", got)
	}
	if got[0] != filepath.Clean(validUpload) {
		t.Fatalf("got[0] = %q, want %q", got[0], filepath.Clean(validUpload))
	}
	if got[1] != filepath.Clean(validHealth) {
		t.Fatalf("got[1] = %q, want %q", got[1], filepath.Clean(validHealth))
	}
	if got[2] != filepath.Clean(validAltHealth) {
		t.Fatalf("got[2] = %q, want %q", got[2], filepath.Clean(validAltHealth))
	}
}

func TestOriginalImageValidatorCustomNodeDirAndPersonaHome(t *testing.T) {
	home := t.TempDir()
	customNodeDir := filepath.Join(t.TempDir(), "node-state")
	customPersonaHome := filepath.Join(t.TempDir(), "persona-home")
	t.Setenv("PERSONA_HOME", customPersonaHome)

	nodeUploads := filepath.Join(customNodeDir, "uploads", "2026-12-27")
	nodeHealth := filepath.Join(customNodeDir, "health", "reports")
	nodeAltHealth := filepath.Join(customNodeDir, "health-m-beef", "reports")
	envHealth := filepath.Join(customPersonaHome, "health", "reports")
	envAltHealth := filepath.Join(customPersonaHome, "health-m-cafe", "reports")
	defaultHealth := filepath.Join(home, ".persona", "health", "reports")
	outside := filepath.Join(customNodeDir, "health-evil", "reports")
	for _, d := range []string{nodeUploads, nodeHealth, nodeAltHealth, envHealth, envAltHealth, defaultHealth, outside} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	fNodeUpload := filepath.Join(nodeUploads, "shot.png")
	fNodeHealth := filepath.Join(nodeHealth, "node-lab.png")
	fNodeAlt := filepath.Join(nodeAltHealth, "node-scan.png")
	fEnvHealth := filepath.Join(envHealth, "env-lab.png")
	fEnvAlt := filepath.Join(envAltHealth, "env-scan.png")
	fDefaultHealth := filepath.Join(defaultHealth, "stale.png")
	fOutside := filepath.Join(outside, "bad.png")
	for _, f := range []string{fNodeUpload, fNodeHealth, fNodeAlt, fEnvHealth, fEnvAlt, fDefaultHealth, fOutside} {
		if err := os.WriteFile(f, []byte("png"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	v := NewOriginalImageValidator(customNodeDir, home, func(p, _ string) string { return p }, filepath.EvalSymlinks)

	images := []proto.Image{
		{Mime: "image/jpeg", Data: "AA", OriginalPath: fNodeUpload},
		{Mime: "image/jpeg", Data: "AA", OriginalPath: fNodeHealth},
		{Mime: "image/jpeg", Data: "AA", OriginalPath: fNodeAlt},
		{Mime: "image/jpeg", Data: "AA", OriginalPath: fEnvHealth},
		{Mime: "image/jpeg", Data: "AA", OriginalPath: fEnvAlt},
		{Mime: "image/jpeg", Data: "AA", OriginalPath: fDefaultHealth},
		{Mime: "image/jpeg", Data: "AA", OriginalPath: fOutside},
	}

	got := v.ValidatedOriginalPaths(images)
	if len(got) != 5 {
		t.Fatalf("ValidatedOriginalPaths = %#v, want 5 valid entries under custom NodeDir and PERSONA_HOME", got)
	}
	for idx, want := range []string{fNodeUpload, fNodeHealth, fNodeAlt, fEnvHealth, fEnvAlt} {
		if got[idx] != filepath.Clean(want) {
			t.Fatalf("got[%d] = %q, want %q", idx, got[idx], filepath.Clean(want))
		}
	}
}

func TestKeepImagePathsPreservesOriginalMetadataLines(t *testing.T) {
	home := t.TempDir()
	nodeDir := filepath.Join(home, ".persona")
	uploadsDay := filepath.Join(nodeDir, "uploads", "2026-12-27")
	if err := os.MkdirAll(uploadsDay, 0o700); err != nil {
		t.Fatal(err)
	}
	orig := filepath.Join(uploadsDay, "full.png")
	model := filepath.Join(uploadsDay, "model.jpg")
	for _, p := range []string{orig, model} {
		if err := os.WriteFile(p, []byte("img"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	v := NewOriginalImageValidator(nodeDir, home, func(p, _ string) string { return p }, filepath.EvalSymlinks)
	attached := v.AttachSavedImages("check this", []string{model}, []proto.Image{{Mime: "image/jpeg", Data: "AA", OriginalPath: orig}})
	kept := KeepImagePaths(attached, "path:")

	wantModelLine := model + "\npath:" + model + "\n"
	wantOrigLine := "original[0]:" + filepath.Clean(orig) + "\n"
	if !strings.Contains(kept, wantModelLine) {
		t.Fatalf("KeepImagePaths did not preserve model path line:\n%s", kept)
	}
	if !strings.Contains(kept, wantOrigLine) {
		t.Fatalf("KeepImagePaths did not preserve original metadata line:\n%s", kept)
	}
	if strings.Contains(kept, "path:original[0]:") {
		t.Fatalf("KeepImagePaths must not prefix original metadata line with path::\n%s", kept)
	}
}

func TestEnsureOriginalImagePathsPersistsMissingAndReusesValid(t *testing.T) {
	home := t.TempDir()
	nodeDir := filepath.Join(home, ".persona")
	uploadsDay := filepath.Join(nodeDir, "uploads", "2026-12-30")
	outsideDir := filepath.Join(home, "outside")
	for _, d := range []string{uploadsDay, outsideDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	existingOrig := filepath.Join(uploadsDay, "existing-full.png")
	outsideFile := filepath.Join(outsideDir, "secret.png")
	for _, f := range []string{existingOrig, outsideFile} {
		if err := os.WriteFile(f, []byte("existing"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	v := NewOriginalImageValidator(nodeDir, home, func(p, _ string) string { return p }, filepath.EvalSymlinks)
	pngBytes := []byte("small-png-bytes")
	jpgBytes := []byte("small-jpg-bytes")
	now := time.Date(2026, 12, 30, 14, 0, 0, 0, time.UTC)
	seq := 0
	newID := func() string {
		seq++
		return fmt.Sprintf("abcd%04d-rest", seq)
	}

	images := []proto.Image{
		// 0: small image with no OriginalPath -> saved to uploads/2026-12-30/
		{Mime: "image/png", Data: base64.StdEncoding.EncodeToString(pngBytes)},
		// 1: valid controlled OriginalPath -> reused without writing a second file
		{Mime: "image/jpeg", Data: base64.StdEncoding.EncodeToString(jpgBytes), OriginalPath: existingOrig},
		// 2: out-of-bounds OriginalPath + valid base64 -> untrusted path rejected, inline image saved to uploads/
		{Mime: "image/jpeg", Data: base64.StdEncoding.EncodeToString(jpgBytes), OriginalPath: outsideFile},
		// 3: invalid base64 + no OriginalPath -> safely skipped without erroring
		{Mime: "image/png", Data: "%%%not-base64%%%"},
	}

	got := v.EnsureOriginalImagePaths(now, newID, images)
	if len(got) != 3 {
		t.Fatalf("EnsureOriginalImagePaths = %#v, want 3 entries", got)
	}
	if seq != 2 {
		t.Fatalf("newID called %d times, want 2 (reused valid OriginalPath must not write a duplicate file)", seq)
	}
	if got[1] != filepath.Clean(existingOrig) {
		t.Fatalf("got[1] = %q, want %q", got[1], filepath.Clean(existingOrig))
	}
	if !strings.HasPrefix(got[0], uploadsDay+string(filepath.Separator)) || !strings.HasSuffix(got[0], ".png") {
		t.Fatalf("got[0] = %q, want file under %q with .png ext", got[0], uploadsDay)
	}
	if b, err := os.ReadFile(got[0]); err != nil || string(b) != string(pngBytes) {
		t.Fatalf("saved got[0] = (%q, %v), want %q", string(b), err, string(pngBytes))
	}
	if st, err := os.Stat(got[0]); err != nil || (runtime.GOOS != "windows" && st.Mode().Perm() != 0o600) {
		t.Fatalf("got[0] mode = (%v, %v), want 0600", st, err)
	}
	if !strings.HasPrefix(got[2], uploadsDay+string(filepath.Separator)) || !strings.HasSuffix(got[2], ".jpg") {
		t.Fatalf("got[2] = %q, want file under %q with .jpg ext", got[2], uploadsDay)
	}
	if got[2] == outsideFile {
		t.Fatalf("got[2] leaked untrusted outside path %q", outsideFile)
	}
	if _, exists := got[3]; exists {
		t.Fatalf("invalid base64 image should be omitted, got %q", got[3])
	}

	// Idempotent: re-running with the ensured paths populated writes zero new files.
	images[0].OriginalPath = got[0]
	images[2].OriginalPath = got[2]
	gotAgain := v.EnsureOriginalImagePaths(now, newID, images[:3])
	if seq != 2 {
		t.Fatalf("re-run wrote duplicate files: newID called %d times, want 2", seq)
	}
	if gotAgain[0] != got[0] || gotAgain[1] != got[1] || gotAgain[2] != got[2] {
		t.Fatalf("re-run paths = %#v, want %#v", gotAgain, got)
	}
}

func TestAttachSavedOriginalImageNotesReusesSavedPathsWithoutDuplicating(t *testing.T) {
	home := t.TempDir()
	nodeDir := filepath.Join(home, ".persona")
	uploadsDay := filepath.Join(nodeDir, "uploads", "2026-12-30")
	outsideDir := filepath.Join(home, "outside")
	for _, d := range []string{uploadsDay, outsideDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	saved0 := filepath.Join(uploadsDay, "saved0.png")
	saved1 := filepath.Join(uploadsDay, "saved1.jpg")
	orig1 := filepath.Join(uploadsDay, "orig1.png")
	outside := filepath.Join(outsideDir, "secret.png")
	for _, f := range []string{saved0, saved1, orig1, outside} {
		if err := os.WriteFile(f, []byte("img"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	v := NewOriginalImageValidator(nodeDir, home, func(p, _ string) string { return p }, filepath.EvalSymlinks)
	images := []proto.Image{
		{Mime: "image/png", Data: "AA"},
		{Mime: "image/jpeg", Data: "BB", OriginalPath: orig1},
		{Mime: "image/png", Data: "CC", OriginalPath: outside},
	}
	savedPaths := []string{saved0, saved1, outside}

	got := v.AttachSavedOriginalImageNotes("", savedPaths, images, true)
	want := "<attached_images>\noriginal[0]:" + filepath.Clean(saved0) + "\noriginal[1]:" + filepath.Clean(orig1) + "\n</attached_images>"
	if got != want {
		t.Fatalf("AttachSavedOriginalImageNotes(allowFallback=true) =\n%q\nwant:\n%q", got, want)
	}

	gotRestricted := v.AttachSavedOriginalImageNotes("", savedPaths, images, false)
	wantRestricted := "<attached_images>\noriginal[1]:" + filepath.Clean(orig1) + "\n</attached_images>"
	if gotRestricted != wantRestricted {
		t.Fatalf("AttachSavedOriginalImageNotes(allowFallback=false) =\n%q\nwant:\n%q", gotRestricted, wantRestricted)
	}
}
