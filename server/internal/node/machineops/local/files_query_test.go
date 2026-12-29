package local

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestFindFilesCacheOrder exercises the full FindFiles sequence: the cached
// slice cannot be mutated through the result, and after the TTL expires a new
// file is scanned.
func TestFindFilesCacheOrder(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "d")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "one.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	files := NewFiles(knowledgeTestHost{home: home}, knowledgeTestHost{home: home},
		knowledgeTestHost{home: home}, knowledgeTestHost{home: home})

	fileFindCache.Reset()
	wasTTL := fileFindCache.TTL
	fileFindCache.TTL = time.Hour
	t.Cleanup(func() { fileFindCache.TTL = wasTTL; fileFindCache.Reset() })

	first, err := files.FindFiles(context.Background(), dir, 0)
	if err != nil || len(first.Files) != 1 {
		t.Fatalf("first = %+v, %v", first, err)
	}
	first.Files[0] = "changed"

	// Add before the second lookup: inside the TTL the cached list must still show only one file.
	if err := os.WriteFile(filepath.Join(dir, "two.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	again, err := files.FindFiles(context.Background(), dir, 0)
	if err != nil || len(again.Files) != 1 || again.Files[0] != "one.txt" {
		t.Fatalf("cache mutated or reused with the new file: %+v %v", again, err)
	}

	fileFindCache.TTL = 0
	fresh, err := files.FindFiles(context.Background(), dir, 0)
	if err != nil || len(fresh.Files) != 2 {
		t.Fatalf("after expiry = %+v, %v", fresh, err)
	}
}
