package reader

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFakeSQLite(t *testing.T, body string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "sqlite3")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestSQLiteDBPathLeadingHyphenIsNeutralized(t *testing.T) {
	record := filepath.Join(t.TempDir(), "args.txt")
	bin := writeFakeSQLite(t, `printf '%s\n' "$@" > "`+record+`"
exit 0`)
	r := New(t.TempDir(), bin, "test", "")

	var rows []struct{ N int }
	if err := r.query(context.Background(), "-option-injection.db", "SELECT 1", &rows); err != nil {
		t.Fatalf("query: %v", err)
	}
	raw, err := os.ReadFile(record)
	if err != nil {
		t.Fatalf("fake sqlite was not invoked: %v", err)
	}
	args := strings.Split(strings.TrimSpace(string(raw)), "\n")
	db := args[len(args)-1]
	if !strings.HasPrefix(db, "./") {
		t.Fatalf("database argument %q starts with a hyphen and could be parsed as an option", db)
	}
}

func TestSQLiteDBPathNULRejectedBeforeExec(t *testing.T) {
	record := filepath.Join(t.TempDir(), "args.txt")
	bin := writeFakeSQLite(t, `printf '%s\n' "$@" > "`+record+`"
exit 0`)
	r := New(t.TempDir(), bin, "test", "")

	var rows []struct{ N int }
	if err := r.query(context.Background(), "bad\x00.db", "SELECT 1", &rows); err == nil {
		t.Fatal("NUL database path accepted")
	}
	if _, err := os.Stat(record); !os.IsNotExist(err) {
		t.Fatalf("sqlite3 invoked for an invalid path; record err=%v", err)
	}
}

func TestAttachmentNegativeSizeClamped(t *testing.T) {
	bin := writeFakeSQLite(t, `sql=$(cat)
case "$sql" in
  *total_bytes*) printf '%s' '[{"message":1,"name":"a.png","mime":"image/png","size":-5}]' ;;
  *) printf '[]' ;;
esac
exit 0`)
	r := New(t.TempDir(), bin, "test", "")

	attachments, err := r.attachments(context.Background(), []int64{1})
	if err != nil {
		t.Fatalf("attachments: %v", err)
	}
	got := attachments[1]
	if len(got) != 1 {
		t.Fatalf("attachments = %+v", attachments)
	}
	if got[0].Size < 0 {
		t.Fatalf("attachment size %d is negative; want clamped to >= 0", got[0].Size)
	}
}
