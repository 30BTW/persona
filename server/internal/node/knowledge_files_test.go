package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/devicewire"
)

func TestKnowledgeFolderRPC(t *testing.T) {
	home := t.TempDir()
	n := &Node{home: home, state: newRecords()}
	for _, name := range []string{"notes/doc.md", "notes/sub/doc.txt", "notes/private/secret.md", "notes/scan.PDF", "notes/id_ed25519", "outside.md"} {
		file := filepath.Join(home, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("Unique SEARCH terms"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	linkErr := os.Symlink(filepath.Join(home, "notes", "private"), filepath.Join(home, "notes", "alias"))
	folder := devicewire.KnowledgeFolder{Path: "~/notes", ExcludeDirs: []string{"private"}, ExcludeExtensions: []string{".pdf"}}
	call := func(method string, params any) (any, error) {
		t.Helper()
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		return n.handle(context.Background(), method, raw)
	}
	out, err := call(devicewire.KnowledgeSearch, devicewire.KnowledgeSearchRequest{KnowledgeFolder: folder, Query: "search", Limit: 40})
	if err != nil {
		t.Fatal(err)
	}
	hits := out.(devicewire.KnowledgeSearchResult)
	if !slices.Equal(hits.Paths, []string{"doc.md", "sub/doc.txt"}) || hits.Truncated {
		t.Fatalf("search = %+v", hits)
	}
	out, err = call(devicewire.KnowledgeRead, devicewire.KnowledgeReadRequest{KnowledgeFolder: folder, Path: "sub/doc.txt"})
	if err != nil || out != (devicewire.KnowledgeReadResult{Text: "Unique SEARCH terms"}) {
		t.Fatalf("read = %+v, %v", out, err)
	}

	denied := []string{"private/secret.md", "../outside.md", "scan.PDF", "id_ed25519"}
	if linkErr == nil {
		denied = append(denied, "alias/secret.md")
	}
	for _, name := range denied {
		if _, err := call(devicewire.KnowledgeRead, devicewire.KnowledgeReadRequest{KnowledgeFolder: folder, Path: name}); err == nil {
			t.Errorf("allowed read of %q", name)
		}
	}
}
