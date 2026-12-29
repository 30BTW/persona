package archive

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona-extensions/extensions/github/internal/ghwire"
)

// propComment is one GitHub issue comment as the fake REST API serves it.
type propComment struct {
	id      int64
	created time.Time
	updated time.Time
	body    string
}

type propAPI struct {
	comments []propComment
	clock    time.Time
	issueAt  time.Time
}

func (a *propAPI) issueJSON() string {
	return fmt.Sprintf(`{"number":7,"title":"Property issue","state":"open","user":{"login":"alice","type":"User"},"body":"desc",
"repository_url":"https://api.github.com/repos/example-org/example-repo","created_at":%q,"updated_at":%q}`,
		basePropTime.Format(time.RFC3339), a.issueAt.Format(time.RFC3339))
}

var basePropTime = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// propReceipt is the one archive record the knowledge store keeps per receipt ID.
type propReceipt struct {
	text string
	at   time.Time
}

// TestArchiveEditsCommentsDeletesAndRetriesStayExactlyOnce drives the archive reader with random
// interleavings of comment creation, editing and deletion across capped pages, plus ingestion retries
// (the cursor is not committed). Receipts are deduplicated like the knowledge store: every revision
// observable after the baseline is archived under one stable receipt, and replay never changes it.
func TestArchiveEditsCommentsDeletesAndRetriesStayExactlyOnce(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		start := basePropTime.Add(time.Hour)
		api := &propAPI{clock: start.Add(300 * time.Second), issueAt: start.Add(300 * time.Second)}

		n := rapid.IntRange(101, 130).Draw(rt, "comments")
		for i := range n {
			c := propComment{
				id:      int64(i + 1),
				created: start.Add(-time.Hour + time.Duration(i)*5*time.Second),
				body:    fmt.Sprintf("initial %d", i),
			}
			if rapid.Bool().Draw(rt, "edited-before-first-read") {
				c.updated = start.Add(time.Duration(100+i) * time.Second)
				c.body = fmt.Sprintf("edited initial %d", i)
			} else {
				c.updated = c.created
			}
			api.comments = append(api.comments, c)
		}
		sort.Slice(api.comments, func(i, j int) bool { return api.comments[i].created.Before(api.comments[j].created) })

		arch := NewArchive(func(_ context.Context, _, path string, _ http.Header, out any) (int, http.Header, error) {
			u, err := url.Parse(path)
			if err != nil {
				return http.StatusBadRequest, nil, err
			}
			switch u.Path {
			case "/search/issues":
				_ = json.Unmarshal([]byte(`{"total_count":1,"items":[`+api.issueJSON()+`]}`), out)
				return http.StatusOK, nil, nil
			case "/repos/example-org/example-repo/issues/7":
				_ = json.Unmarshal([]byte(api.issueJSON()), out)
				return http.StatusOK, nil, nil
			case "/repos/example-org/example-repo/issues/7/comments":
				page := 1
				if p := u.Query().Get("page"); p != "" {
					fmt.Sscanf(p, "%d", &page)
				}
				const perPage = 100
				startIdx := (page - 1) * perPage
				var lines []string
				for i := startIdx; i < len(api.comments) && i < startIdx+perPage; i++ {
					c := api.comments[i]
					lines = append(lines, fmt.Sprintf(`{"id":%d,"user":{"login":"alice","type":"User"},"body":%q,"created_at":%q,"updated_at":%q}`,
						c.id, c.body, c.created.Format(time.RFC3339), c.updated.Format(time.RFC3339)))
				}
				_ = json.Unmarshal([]byte("["+joinStrings(lines, ",")+"]"), out)
				return http.StatusOK, nil, nil
			default:
				return http.StatusNotFound, nil, fmt.Errorf("unexpected path %s", path)
			}
		}, func() bool { return false }, func() bool { return false }, 1, ArchiveForget)

		after := start
		partial := &ghwire.ArchivePartial{}
		records := map[string]propReceipt{}
		ops := rapid.IntRange(1, 25).Draw(rt, "ops")

		commit := func(msgs []ghwire.ArchiveMessage) {
			for _, m := range msgs {
				id := string(m.ID)
				if got, ok := records[id]; ok && (got.text != m.Text || !got.at.Equal(m.At)) {
					rt.Fatalf("receipt %s changed: %+v vs %q @ %s", id, got, m.Text, m.At)
				}
				records[id] = propReceipt{text: m.Text, at: m.At}
			}
		}
		snapshotPartial := func() ghwire.ArchivePartial {
			return *partial
		}

		drain := func() {
			for call := 0; call < 2000; call++ {
				savedAfter := after
				savedPartial := snapshotPartial()
				issue := propIssue(api)
				msgs, upTo, whole, err := arch.threadMessages(context.Background(), issue, after, "me", partial)
				if err != nil {
					rt.Fatalf("read: %v", err)
				}
				// An ingestion failure retries with the same cursor and checkpoint.
				if rapid.Bool().Draw(rt, "retry-before-commit") {
					retryPartial := savedPartial
					retryMsgs, retryUpTo, retryWhole, retryErr := arch.threadMessages(context.Background(), issue, savedAfter, "me", &retryPartial)
					if retryErr != nil || retryWhole != whole || retryUpTo != upTo || !sameMessageIDs(msgs, retryMsgs) {
						rt.Fatalf("retry changed the result: first=%d/%v %v, retry=%d/%v %v",
							len(msgs), whole, upTo, len(retryMsgs), retryWhole, retryUpTo)
					}
					msgs, upTo, whole = retryMsgs, retryUpTo, retryWhole
					*partial = retryPartial
				}
				ids := map[string]bool{}
				for _, m := range msgs {
					id := string(m.ID)
					if ids[id] {
						rt.Fatalf("duplicate receipt %s within one read", id)
					}
					ids[id] = true
				}
				commit(msgs)
				if !upTo.IsZero() {
					after = upTo
				}
				if whole {
					partial = &ghwire.ArchivePartial{}
					return
				}
				if !upTo.After(savedAfter) && partial.CommentPages == savedPartial.CommentPages && partial.CommentTail == savedPartial.CommentTail {
					rt.Fatalf("partial read made no progress: after=%s pages=%d tail=%d", after, partial.CommentPages, partial.CommentTail)
				}
			}
			rt.Fatal("archive never finished the thread window")
		}

		for op := 0; op < ops; op++ {
			choice := rapid.IntRange(0, 3).Draw(rt, "op-kind")
			switch choice {
			case 0: // add a comment
				api.clock = api.clock.Add(time.Second)
				api.comments = append(api.comments, propComment{
					id:      int64(1000 + op),
					created: api.clock,
					updated: api.clock,
					body:    fmt.Sprintf("new %d", op),
				})
				api.issueAt = api.clock
			case 1: // edit a comment
				if len(api.comments) > 0 {
					c := &api.comments[rapid.IntRange(0, len(api.comments)-1).Draw(rt, "edit-target")]
					api.clock = api.clock.Add(time.Second)
					c.updated = api.clock
					c.body = c.body + " edited"
					api.issueAt = api.clock
				}
			case 2: // delete a comment, keeping enough to keep paging if possible
				if len(api.comments) > 101 {
					i := rapid.IntRange(0, len(api.comments)-1).Draw(rt, "delete-target")
					api.comments = append(api.comments[:i], api.comments[i+1:]...)
					api.clock = api.clock.Add(time.Second)
					api.issueAt = api.clock
				}
			default: // retry without any server change: drain itself retries, so just clock activity
				api.clock = api.clock.Add(time.Second)
				api.issueAt = api.clock
			}
			drain()
		}
		// A final quiescent drain must cover every comment still present and observable after the baseline.
		drain()
		for _, c := range api.comments {
			effective := c.created
			id := fmt.Sprint("c", c.id)
			if c.updated.After(c.created) {
				effective = c.updated
				id = revisionID(id, c.updated)
			}
			if !effective.After(start) {
				continue // pre-baseline comments are not replayed
			}
			if _, ok := records[id]; !ok {
				rt.Fatalf("surviving comment %d (effective %s) missing receipt %s; have %d records", c.id, effective, id, len(records))
			}
		}
	})
}

func propIssue(a *propAPI) Issue {
	return Issue{
		Number:    7,
		Title:     "Property issue",
		State:     "open",
		User:      User{Login: "alice", Type: "User"},
		Body:      "desc",
		RepoURL:   "https://api.github.com/repos/example-org/example-repo",
		CreatedAt: basePropTime,
		UpdatedAt: a.issueAt,
	}
}

func sameMessageIDs(a, b []ghwire.ArchiveMessage) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID || !a[i].At.Equal(b[i].At) {
			return false
		}
	}
	return true
}

func joinStrings(xs []string, sep string) string {
	out := ""
	for i, x := range xs {
		if i > 0 {
			out += sep
		}
		out += x
	}
	return out
}
