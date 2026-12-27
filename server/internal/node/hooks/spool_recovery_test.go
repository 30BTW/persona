package hooks

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"pgregory.net/rapid"
)

func TestSpoolOversizedCorruptLineDoesNotWedge(t *testing.T) {
	defer func(n, b int) { spoolMost, spoolBytesMost = n, b }(spoolMost, spoolBytesMost)
	spoolMost = 10
	spoolBytesMost = 512

	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	e1, err := json.Marshal(spoolEntry{ID: "e1", At: now, Kind: "notify"})
	if err != nil {
		t.Fatal(err)
	}
	e2, err := json.Marshal(spoolEntry{ID: "e2", At: now, Kind: "notify"})
	if err != nil {
		t.Fatal(err)
	}
	// Exceed both spoolBytesMost and bufio.Scanner's 64 KiB initial buffer so the
	// old scanner path hits bufio.ErrTooLong and wedges Load/Add/remove/failed.
	oversized := `{"id":"corrupt","kind":"notify","pad":"` + strings.Repeat("x", (64<<10)+256) + `"`

	makeCorruptFile := func(t *testing.T) (string, *Spool, *[]string) {
		t.Helper()
		path := filepath.Join(t.TempDir(), SpoolFile)
		content := string(e1) + "\n" + oversized + "\n" + string(e2) + "\n"
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		var logs []string
		sp := OpenSpool(path)
		sp.logf = func(format string, args ...any) {
			logs = append(logs, format)
		}
		return path, sp, &logs
	}

	t.Run("Load and Add self-heal past oversized corrupt line", func(t *testing.T) {
		path, sp, logs := makeCorruptFile(t)
		got := sp.Load()
		if len(got) != 2 || got[0].ID != "e1" || got[1].ID != "e2" {
			t.Fatalf("Load() = %+v, want [e1, e2]", got)
		}
		if len(*logs) == 0 {
			t.Fatal("expected oversized bad line to be logged")
		}
		if _, err := sp.Add(spoolEntry{ID: "e3", At: now, Kind: "notify"}); err != nil {
			t.Fatalf("Add() failed on spool with oversized corrupt line: %v", err)
		}
		after := sp.Load()
		if len(after) != 3 || after[0].ID != "e1" || after[1].ID != "e2" || after[2].ID != "e3" {
			t.Fatalf("after Add, Load() = %+v, want [e1, e2, e3]", after)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) > spoolBytesMost {
			t.Fatalf("rewritten spool size = %d, exceeds spoolBytesMost %d", len(raw), spoolBytesMost)
		}
	})

	t.Run("remove and failed recover past oversized corrupt line", func(t *testing.T) {
		_, sp, _ := makeCorruptFile(t)
		if err := sp.remove("e1"); err != nil {
			t.Fatalf("remove() failed on spool with oversized corrupt line: %v", err)
		}
		drop, err := sp.failed("e2")
		if err != nil || drop {
			t.Fatalf("failed(e2) = (drop=%v, err=%v), want (false, nil)", drop, err)
		}
		after := sp.Load()
		if len(after) != 1 || after[0].ID != "e2" || after[0].Tries != 1 {
			t.Fatalf("after remove+failed, Load() = %+v, want [e2 tries=1]", after)
		}
	})
}

func TestSpoolLine1UTF8BOMAndCRLF(t *testing.T) {
	path := filepath.Join(t.TempDir(), SpoolFile)
	content := "\xef\xbb\xbf" + `{"id":"bom1","kind":"hook"}` + "\r\n" + `{"id":"bom2","kind":"notify"}` + "\r\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	sp := OpenSpool(path)
	got := sp.Load()
	if len(got) != 2 || got[0].ID != "bom1" || got[1].ID != "bom2" {
		t.Fatalf("Load() = %+v, want [bom1, bom2]", got)
	}
	if err := sp.remove("bom1"); err != nil {
		t.Fatalf("remove(bom1): %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.HasPrefix(raw, []byte{0xef, 0xbb, 0xbf}) || bytes.Contains(raw, []byte{'\r'}) {
		t.Fatalf("rewritten spool still contains BOM or CR: %q", raw)
	}
	after := sp.Load()
	if len(after) != 1 || after[0].ID != "bom2" {
		t.Fatalf("after remove, Load() = %+v, want [bom2]", after)
	}
}

func TestSpoolFailedMissingIDDoesNotRewrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), SpoolFile)
	sp := OpenSpool(path)

	// Missing ID on an empty/absent spool must be a no-op.
	drop, err := sp.failed("absent")
	if err != nil || drop || sp.rewrites != 0 {
		t.Fatalf("failed on absent file = (drop=%v, err=%v, rewrites=%d), want (false, nil, 0)", drop, err, sp.rewrites)
	}

	if _, err := sp.Add(spoolEntry{ID: "present", At: time.Now(), Kind: "notify"}); err != nil {
		t.Fatal(err)
	}
	sp.rewrites = 0
	drop, err = sp.failed("other")
	if err != nil || drop {
		t.Fatalf("failed(other) = (drop=%v, err=%v), want (false, nil)", drop, err)
	}
	if sp.rewrites != 0 {
		t.Fatalf("failed(other) rewrote spool %d times, want 0", sp.rewrites)
	}
	got := sp.Load()
	if len(got) != 1 || got[0].ID != "present" || got[0].Tries != 0 {
		t.Fatalf("Load() = %+v, want untouched [present tries=0]", got)
	}
}

func TestSpoolWriteLockedCleansUpTempOnRenameFailure(t *testing.T) {
	// Making the destination path a directory guarantees os.Rename(tmp, s.path) fails on POSIX and Windows.
	targetDir := filepath.Join(t.TempDir(), SpoolFile)
	if err := os.Mkdir(targetDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sp := OpenSpool(targetDir)
	err := sp.writeLocked([][]byte{[]byte(`{"id":"x","kind":"hook"}`)})
	if err == nil {
		t.Fatal("expected writeLocked to fail when destination is a directory")
	}
	if _, statErr := os.Stat(targetDir + ".tmp"); !os.IsNotExist(statErr) {
		t.Fatalf("expected %s.tmp to be removed after failed rename, stat err = %v", targetDir, statErr)
	}
}

func TestSpoolNearCapEntryRetryGrowthDoesNotWedge(t *testing.T) {
	defer func(n, b int) { spoolMost, spoolBytesMost = n, b }(spoolMost, spoolBytesMost)
	spoolMost = 10
	spoolBytesMost = 70 << 10

	path := filepath.Join(t.TempDir(), SpoolFile)
	sp := OpenSpool(path)

	// Build a valid entry just under spoolBytesMost so adding ,"tries":1 in failed()
	// pushes its serialized length past spoolBytesMost+1 (where bufio.Scanner used to fail with ErrTooLong).
	base := spoolEntry{ID: "nearcap", Kind: "notify", Request: nodeclient.Request{Kind: "notify", Input: json.RawMessage(`""`)}}
	baseLine, err := json.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	padLen := spoolBytesMost - len(baseLine) - 2
	entry := spoolEntry{
		ID:      "nearcap",
		Kind:    "notify",
		Request: nodeclient.Request{Kind: "notify", Input: json.RawMessage(`"` + strings.Repeat("a", padLen) + `"`)},
	}
	if _, err := sp.Add(entry); err != nil {
		t.Fatalf("Add(nearcap): %v", err)
	}
	drop, err := sp.failed("nearcap")
	if err != nil || drop {
		t.Fatalf("failed(nearcap) = (drop=%v, err=%v), want (false, nil)", drop, err)
	}
	got := sp.Load()
	if len(got) != 1 || got[0].ID != "nearcap" || got[0].Tries != 1 {
		t.Fatalf("Load() after nearcap failed() = %+v, want [nearcap tries=1]", got)
	}
	if err := sp.remove("nearcap"); err != nil {
		t.Fatalf("remove(nearcap): %v", err)
	}
	if left := sp.Load(); len(left) != 0 {
		t.Fatalf("spool not empty after remove: %d", len(left))
	}
}

func TestRapidSpoolCorruptAndOversizedLineRecovery(tt *testing.T) {
	defer func(n, b int) { spoolMost, spoolBytesMost = n, b }(spoolMost, spoolBytesMost)
	spoolMost = 20
	spoolBytesMost = 1024

	rapid.Check(tt, func(t *rapid.T) {
		path := filepath.Join(tt.TempDir(), SpoolFile)
		withBOM := rapid.Bool().Draw(t, "bom")
		crlf := rapid.Bool().Draw(t, "crlf")
		lineEnding := "\n"
		if crlf {
			lineEnding = "\r\n"
		}

		var buf bytes.Buffer
		if withBOM {
			buf.Write([]byte{0xef, 0xbb, 0xbf})
		}
		var wantIDs []string
		n := rapid.IntRange(1, 15).Draw(t, "lines")
		for i := range n {
			kind := rapid.SampledFrom([]string{"valid", "truncated", "empty", "no_id", "oversized_corrupt"}).Draw(t, "kind")
			switch kind {
			case "valid":
				id := "id-" + string(rune('a'+i))
				b, _ := json.Marshal(spoolEntry{ID: id, Kind: "notify", Request: nodeclient.Request{Kind: "notify"}})
				buf.Write(b)
				buf.WriteString(lineEnding)
				wantIDs = append(wantIDs, id)
			case "truncated":
				buf.WriteString(`{"id":"bad", broken`)
				buf.WriteString(lineEnding)
			case "empty":
				buf.WriteString("   \t")
				buf.WriteString(lineEnding)
			case "no_id":
				buf.WriteString(`{"kind":"hook"}`)
				buf.WriteString(lineEnding)
			case "oversized_corrupt":
				// Exceeds bufio.Scanner's 64 KiB buffer and is invalid JSON (e.g. fused/truncated crash line).
				buf.WriteString(`{"id":"huge","pad":"`)
				buf.WriteString(strings.Repeat("z", (64<<10)+64))
				buf.WriteString(lineEnding)
			}
		}

		if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		sp := OpenSpool(path)
		got := sp.Load()
		if len(got) != len(wantIDs) {
			t.Fatalf("Load() got %d entries, want %d", len(got), len(wantIDs))
		}
		for i, want := range wantIDs {
			if got[i].ID != want {
				t.Fatalf("entry %d = %q, want %q", i, got[i].ID, want)
			}
		}
		if _, err := sp.Add(spoolEntry{ID: "new-entry", Kind: "notify"}); err != nil {
			t.Fatalf("Add after corrupt/oversized file failed: %v", err)
		}
		after := sp.Load()
		if len(after) == 0 || after[len(after)-1].ID != "new-entry" {
			t.Fatalf("after Add, last entry missing: %+v", after)
		}
	})
}
