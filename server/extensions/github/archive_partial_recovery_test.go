package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/github/internal/wire"
)

func TestArchiveRecoversFromGonePartialThread(t *testing.T) {
	t0 := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Minute)

	for _, tc := range []struct {
		name        string
		partialCode int
		partialBody string
		partialErr  error
		wantErr     bool
	}{
		{
			name:        "404 deleted thread clears partial and resumes",
			partialCode: http.StatusNotFound,
			partialErr:  fmt.Errorf("GitHub GET: 404 Not Found"),
			wantErr:     false,
		},
		{
			name:        "410 gone thread clears partial and resumes",
			partialCode: http.StatusGone,
			partialErr:  fmt.Errorf("GitHub GET: 410 Gone"),
			wantErr:     false,
		},
		{
			name:        "moved thread clears partial and resumes",
			partialCode: http.StatusOK,
			partialBody: `{"number":99,"title":"Moved","state":"open","repository_url":"https://api.github.com/repos/other-org/other-repo","updated_at":"2026-11-01T10:00:00Z"}`,
			wantErr:     false,
		},
		{
			name:        "500 transient error keeps partial for retry",
			partialCode: http.StatusInternalServerError,
			partialErr:  fmt.Errorf("GitHub GET: 500 Internal Server Error"),
			wantErr:     true,
		},
		{
			name:        "429 rate limit keeps partial for retry",
			partialCode: http.StatusTooManyRequests,
			partialErr:  fmt.Errorf("GitHub GET: 429 Too Many Requests"),
			wantErr:     true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := Request(func(_ context.Context, _, path string, _ http.Header, out any) (int, http.Header, error) {
				switch {
				case path == "/repos/example-org/example-repo/issues/7":
					if tc.partialErr != nil {
						return tc.partialCode, http.Header{}, tc.partialErr
					}
					_ = json.Unmarshal([]byte(tc.partialBody), out)
					return tc.partialCode, http.Header{}, nil
				case strings.HasPrefix(path, "/search/issues?"):
					body := fmt.Sprintf(`{"total_count":1,"items":[{"number":8,"title":"Next issue","state":"open","user":{"login":"alice"},"body":"hello","repository_url":"https://api.github.com/repos/example-org/example-repo","created_at":%q,"updated_at":%q}]}`,
						t1.Format(time.RFC3339), t1.Format(time.RFC3339))
					_ = json.Unmarshal([]byte(body), out)
					return http.StatusOK, http.Header{}, nil
				case strings.HasPrefix(path, "/repos/example-org/example-repo/issues/8/comments"):
					_ = json.Unmarshal([]byte(`[]`), out)
					return http.StatusOK, http.Header{}, nil
				default:
					return http.StatusNotFound, http.Header{}, fmt.Errorf("unexpected path %s", path)
				}
			})

			// pages=0 must normalize to the bounded page count instead of reading nothing.
			reader := NewArchive(req, func() bool { return false }, func() bool { return false }, 0, ArchiveForget)
			if reader.listPages != ArchiveListPages {
				t.Fatalf("listPages = %d, want %d", reader.listPages, ArchiveListPages)
			}

			initial, _ := json.Marshal(ArchiveCursor{
				Since:   t0,
				Partial: &wire.ArchivePartial{Repo: "example-org/example-repo", Number: 7, At: t0},
			})
			batches, next, _, err := reader.Changes(context.Background(), string(initial), 10, "me")
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil (next=%s)", next)
				}
				if next != string(initial) {
					t.Fatalf("transient error modified cursor: got %s, want %s", next, initial)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(batches) != 1 || batches[0].Chat.ID != "example-org-example-repo-8" {
				t.Fatalf("expected archive to resume with issue #8, got %+v", batches)
			}
			var saved ArchiveCursor
			if err := json.Unmarshal([]byte(next), &saved); err != nil {
				t.Fatalf("decode next cursor: %v", err)
			}
			if saved.Partial != nil {
				t.Fatalf("gone partial thread remained in cursor: %+v", saved.Partial)
			}
		})
	}
}

func TestValidArchiveRepoRejectsQueryAndFragment(t *testing.T) {
	for _, bad := range []string{
		"",
		"only-owner",
		"owner/repo/extra",
		"../repo",
		"owner/..",
		"./repo",
		"owner/.",
		"owner/repo?per_page=1",
		"owner/repo#frag",
		"owner/repo%2fother",
		"owner/repo with space",
	} {
		if validArchiveRepo(bad) {
			t.Errorf("validArchiveRepo(%q) = true, want false", bad)
		}
	}
	for _, good := range []string{
		"example-org/example-repo",
		"org_1/repo.go-2",
	} {
		if !validArchiveRepo(good) {
			t.Errorf("validArchiveRepo(%q) = false, want true", good)
		}
	}
}
