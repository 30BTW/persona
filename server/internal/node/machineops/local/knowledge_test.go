package local

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/devicewire"
)

type knowledgeTestHost struct{ home string }

func (h knowledgeTestHost) ResolveDir(path, cwd string) (string, string, error) {
	path = ExpandExactPath(path, h.home, cwd)
	if path == "" {
		return "", "", os.ErrNotExist
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		real = path
	}
	return path, real, nil
}

func (h knowledgeTestHost) Home() string { return h.home }
func (h knowledgeTestHost) RealPath(p string) (string, error) {
	if strings.HasPrefix(p, "~") {
		p = filepath.Join(h.home, strings.TrimPrefix(p, "~"))
	}
	return filepath.Abs(p)
}
func (knowledgeTestHost) OffLimitsResolved(string) error { return nil }
func (knowledgeTestHost) IsOffLimits(error) bool         { return false }
func (knowledgeTestHost) OpenNoBlockInRoot(root *os.Root, name string) (*os.File, error) {
	return root.OpenFile(name, os.O_RDONLY, 0)
}
func (knowledgeTestHost) StatSafe(string) (string, os.FileInfo, error) { return "", nil, nil }
func (knowledgeTestHost) ExplainDenied(string, error) error            { return nil }
func (knowledgeTestHost) FileChangedError() error                      { return nil }
func (knowledgeTestHost) PathKind(os.FileInfo) string                  { return "other" }
func (knowledgeTestHost) ReadMissing(error) error                      { return nil }
func (knowledgeTestHost) MarkIgnored(string, []DirEntry)               {}
func (knowledgeTestHost) IsLinkLoop(error) bool                        { return false }
func (knowledgeTestHost) InsideVisible(string, []string) bool          { return true }
func (knowledgeTestHost) FileRevision(os.FileInfo) string              { return "" }
func (knowledgeTestHost) FileMime(string, []byte) string               { return "" }
func (knowledgeTestHost) MimeAt(string, string) string                 { return "" }
func (knowledgeTestHost) ReadHead(*os.File) []byte                     { return nil }
func (knowledgeTestHost) DirSignature(string, string) string           { return "" }
func (knowledgeTestHost) GitSignature(context.Context, string) string  { return "" }

func TestKnowledgeFolderBounds(t *testing.T) {
	home := t.TempDir()
	files := NewFiles(knowledgeTestHost{home: home}, knowledgeTestHost{home: home}, knowledgeTestHost{home: home}, knowledgeTestHost{home: home})
	folder := devicewire.KnowledgeFolder{Path: home}
	longText := strings.Repeat("a", knowledgeFileBytes-1) + "界"
	if err := os.WriteFile(filepath.Join(home, "one.txt"), []byte(longText), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "two.txt"), []byte("sample"), 0600); err != nil {
		t.Fatal(err)
	}
	read, err := files.ReadKnowledge(devicewire.KnowledgeReadRequest{KnowledgeFolder: folder, Path: "one.txt"})
	if err != nil || !read.Truncated || len(read.Text) != knowledgeFileBytes-1 || !utf8.ValidString(read.Text) {
		t.Fatalf("bounded read = %d bytes, truncated=%v, err=%v", len(read.Text), read.Truncated, err)
	}
	hits, err := files.SearchKnowledge(context.Background(), devicewire.KnowledgeSearchRequest{KnowledgeFolder: folder, Query: "a", Limit: 1})
	if err != errKnowledgeIncomplete || hits.Truncated || hits.Paths != nil {
		t.Fatalf("bounded search = %+v, err=%v", hits, err)
	}
	folder.ExcludeDirs = []string{"notes/../private"}
	if _, err := files.ReadKnowledge(devicewire.KnowledgeReadRequest{KnowledgeFolder: folder, Path: "one.txt"}); err == nil {
		t.Fatal("malformed exclusion allowed reads")
	}
}

func TestKnowledgeFolderStopReasons(t *testing.T) {
	h := knowledgeTestHost{home: t.TempDir()}
	f := NewFiles(h, h, h, h)
	for _, name := range []string{"a.md", "b.md"} {
		if err := os.WriteFile(filepath.Join(h.home, name), []byte("match"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name                  string
		entries, bytes, limit int
		cancel, success       bool
	}{
		{"full output page", 1, 5, 1, false, true},
		{"entry budget after hit", 1, 10, 2, false, false},
		{"byte budget after hit", 2, 9, 2, false, false},
		{"complete page", 2, 10, 2, false, true},
		{"canceled", 2, 10, 2, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancel {
				cancel()
			}
			p := devicewire.KnowledgeSearchRequest{KnowledgeFolder: devicewire.KnowledgeFolder{Path: h.home}, Query: "match", Limit: tc.limit}
			got, err := f.searchKnowledge(ctx, p, tc.entries, tc.bytes)
			if tc.success {
				if err != nil || len(got.Paths) != tc.limit || got.Truncated {
					t.Fatalf("page=%v err=%v", got, err)
				}
			} else if err != errKnowledgeIncomplete || got.Paths != nil || got.Truncated {
				t.Fatalf("interruption=%v err=%v", got, err)
			}
		})
	}
}
