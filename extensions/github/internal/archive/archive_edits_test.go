package archive

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestArchiveRefreshesChangedTextWithoutReplayingOldMessages(t *testing.T) {
	created := time.Now().UTC().Truncate(time.Second).Add(-24 * time.Hour)
	updated, edited := created, created
	body, comment, inline := "Original description", "Initial comment", "Initial suggestion"
	req := func(_ context.Context, method, path string, _ http.Header, out any) (int, http.Header, error) {
		u, err := url.Parse(path)
		if err != nil || method != http.MethodGet {
			t.Fatalf("request %s %s", method, path)
		}
		var data string
		switch u.Path {
		case "/search/issues":
			data = fmt.Sprintf(`{"total_count":1,"items":[{"number":7,"repository_url":"https://api.github.com/repos/example/repo","title":"Plan","body":%q,"created_at":%q,"updated_at":%q,"pull_request":{},"state":"open"}]}`, body, created.Format(time.RFC3339), updated.Format(time.RFC3339))
		case "/repos/example/repo/issues/7/comments", "/repos/example/repo/pulls/7/comments":
			text := comment
			if strings.Contains(u.Path, "pulls") {
				text = inline
			}
			data = fmt.Sprintf(`[{"id":11,"user":{"login":"example"},"body":%q,"path":"notes","created_at":%q,"updated_at":%q}]`, text, created.Format(time.RFC3339), edited.Format(time.RFC3339))
		case "/repos/example/repo/pulls/7/reviews":
			data = "[]"
		default:
			t.Fatalf("unexpected path %s", path)
		}
		return http.StatusOK, nil, json.Unmarshal([]byte(data), out)
	}
	read := func(cursor string, want int) ([]string, string) {
		t.Helper()
		low := func() bool { return false }
		batches, next, more, err := NewArchive(req, low, low, ArchiveListPages, ArchiveForget).Changes(t.Context(), cursor, 20, "me")
		if err != nil || more {
			t.Fatalf("archive: %v more=%v", err, more)
		}
		var ids []string
		for _, b := range batches {
			for _, m := range b.Messages {
				ids = append(ids, string(m.ID))
				wantAt := edited
				if strings.HasPrefix(string(m.ID), "body-edit-") {
					wantAt = updated
				}
				if !m.At.Equal(wantAt) {
					t.Fatalf("wrong entry time: %s", m.At)
				}
				if !strings.Contains(m.Text, body) && !strings.Contains(m.Text, comment) && !strings.Contains(m.Text, inline) {
					t.Fatalf("stale entry: %q", m.Text)
				}
			}
		}
		if len(ids) != want {
			t.Fatalf("got %v, want %d messages", ids, want)
		}
		if strings.Contains(next, body) || strings.Contains(next, comment) {
			t.Fatal("stored raw text in the cursor")
		}
		return ids, next
	}
	originals, cursor := read("", 3)
	updated = created.Add(time.Hour)
	_, cursor = read(cursor, 0)
	updated = updated.Add(time.Hour)
	edited = updated
	body, comment, inline = "New description", "Amended answer", "Updated suggestion"
	edits, next := read(cursor, 3)
	updated = updated.Add(time.Minute) // more activity after ingestion but before the cursor was saved
	retried, _ := read(cursor, 3)
	unique := map[string]bool{}
	for _, id := range append(originals, edits...) {
		unique[id] = true
	}
	if len(unique) != 6 || strings.Join(edits, ",") != strings.Join(retried, ",") {
		t.Fatalf("unstable receipts: %v -> %v / %v", originals, edits, retried)
	}
	read(next, 0)
}

func TestArchiveFullWindowOfOldEditsKeepsEarlierUpdateOnNextPage(t *testing.T) {
	t.Run("stable", func(t *testing.T) { testArchiveEditWindow(t, false) })
	t.Run("deleted from previous page", func(t *testing.T) { testArchiveEditWindow(t, true) })
}

func testArchiveEditWindow(t *testing.T, shift bool) {
	deleted := false
	before := time.Now().UTC().Truncate(time.Second).Add(-3 * time.Hour)
	start := before.Format(time.RFC3339)
	old := before.Add(-time.Hour).Format(time.RFC3339)
	early := before.Add(time.Hour).Format(time.RFC3339)
	late := before.Add(2 * time.Hour).Format(time.RFC3339)
	cursor := fmt.Sprintf(`{"since":%q,"threads":{"example/repo#7":%q},"rechecked":true}`, start, start)
	req := func(_ context.Context, _, path string, _ http.Header, out any) (int, http.Header, error) {
		u, err := url.Parse(path)
		if err != nil {
			t.Fatal(err)
		}
		item := fmt.Sprintf(`{"number":7,"repository_url":"https://api.github.com/repos/example/repo","created_at":%q,"updated_at":%q,"state":"open"}`, old, late)
		var data string
		switch u.Path {
		case "/search/issues":
			data = `{"total_count":1,"items":[` + item + `]}`
		case "/repos/example/repo/issues/7":
			data = item
		case "/repos/example/repo/issues/7/comments":
			if u.Query().Get("since") != start {
				t.Fatalf("skipped past the original cursor: %s", path)
			}
			var lines []string
			switch u.Query().Get("page") {
			case "1":
				first := 1
				if deleted {
					first = 3
				}
				for i := first; i <= 100; i++ {
					lines = append(lines, fmt.Sprintf(`{"id":%d,"created_at":%q,"updated_at":%q,"body":"revised"}`, i, old, late))
				}
				if deleted {
					lines = append(lines, fmt.Sprintf(`{"id":101,"created_at":%q,"updated_at":%q,"body":"earlier change"}`, old, early))
				}
			case "2":
				if deleted {
					break
				}
				lines = append(lines, fmt.Sprintf(`{"id":101,"created_at":%q,"updated_at":%q,"body":"earlier change"}`, old, early))
			default:
				t.Fatal(path)
			}
			data = "[" + strings.Join(lines, ",") + "]"
		default:
			t.Fatal(path)
		}
		return http.StatusOK, nil, json.Unmarshal([]byte(data), out)
	}
	low := func() bool { return false }
	counts := []int{100, 1}
	if shift {
		counts[1] = 99
	}
	for i, n := range counts {
		deleted = shift && i == 1
		reader := NewArchive(req, low, low, 1, ArchiveForget)
		batches, next, more, err := reader.Changes(t.Context(), cursor, 10, "me")
		if err != nil || more != (i == 0) || len(batches) != 1 || len(batches[0].Messages) != n {
			t.Fatalf("call %d: batches=%d, more=%v err=%v", i, len(batches), more, err)
		}
		if i == 1 && !strings.Contains(batches[0].Messages[0].Text, "earlier change") {
			t.Fatal("missed the shifted comment")
		}
		cursor = next
	}
	var saved ArchiveCursor
	if json.Unmarshal([]byte(cursor), &saved) != nil || saved.Threads["example/repo#7"].Format(time.RFC3339) != late {
		t.Fatalf("lost high-water mark: %s", cursor)
	}
}
