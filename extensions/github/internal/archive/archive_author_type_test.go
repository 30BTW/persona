package archive

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/github/internal/ghwire"
)

func TestArchiveThreadMessagesAuthorType(t *testing.T) {
	base := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)

	issuePayload := Issue{
		Number:    42,
		Title:     "Release checklist",
		State:     "open",
		User:      User{Login: "alice", Type: "User"},
		Body:      "Please verify all checks.",
		RepoURL:   "https://api.github.com/repos/example-org/example-repo",
		CreatedAt: base,
		UpdatedAt: base.Add(10 * time.Minute),
		PullRequest: &struct {
			MergedAt *time.Time `json:"merged_at"`
		}{},
	}

	commentsJSON := fmt.Sprintf(`[
		{"id":101,"user":{"login":"alice","type":"User"},"body":"Human comment text","created_at":%q,"updated_at":%q},
		{"id":102,"user":{"login":"ci-helper[bot]","type":"Bot"},"body":"Bot check passed","created_at":%q,"updated_at":%q},
		{"id":103,"user":{"login":"alice","type":"User"},"performed_via_github_app":{"id":99,"slug":"release-app","name":"Release App"},"body":"Posted via GitHub App","created_at":%q,"updated_at":%q},
		{"id":104,"user":{"login":"deploy-app","type":"App"},"body":"Direct app type","created_at":%q,"updated_at":%q},
		{"id":105,"user":{"login":"unknown-user"},"body":"Missing account type must stay omitted","created_at":%q,"updated_at":%q},
		{"id":106,"user":{"login":"looks-like[bot]"},"body":"Missing account type with [bot] login suffix must not guess","created_at":%q,"updated_at":%q},
		{"id":107,"user":{"login":"example-org","type":"Organization"},"body":"Organization account stays omitted","created_at":%q,"updated_at":%q},
		{"id":108,"user":{"login":"dependabot[bot]","type":"Bot"},"performed_via_github_app":{"id":29110,"slug":"dependabot","name":"Dependabot"},"body":"Bot via app stays bot","created_at":%q,"updated_at":%q},
		{"id":109,"user":null,"body":"Deleted ghost user stays omitted","created_at":%q,"updated_at":%q},
		{"id":110,"user":{"login":"   ","type":"User"},"body":"Whitespace-only login stays omitted","created_at":%q,"updated_at":%q},
		{"id":111,"user":{"login":"alice","type":"User"},"body":"Edited human comment","created_at":%q,"updated_at":%q}
	]`,
		base.Add(time.Minute).Format(time.RFC3339), base.Add(time.Minute).Format(time.RFC3339),
		base.Add(2*time.Minute).Format(time.RFC3339), base.Add(2*time.Minute).Format(time.RFC3339),
		base.Add(3*time.Minute).Format(time.RFC3339), base.Add(3*time.Minute).Format(time.RFC3339),
		base.Add(4*time.Minute).Format(time.RFC3339), base.Add(4*time.Minute).Format(time.RFC3339),
		base.Add(5*time.Minute).Format(time.RFC3339), base.Add(5*time.Minute).Format(time.RFC3339),
		base.Add(6*time.Minute).Format(time.RFC3339), base.Add(6*time.Minute).Format(time.RFC3339),
		base.Add(7*time.Minute).Format(time.RFC3339), base.Add(7*time.Minute).Format(time.RFC3339),
		base.Add(8*time.Minute).Format(time.RFC3339), base.Add(8*time.Minute).Format(time.RFC3339),
		base.Add(9*time.Minute).Format(time.RFC3339), base.Add(9*time.Minute).Format(time.RFC3339),
		base.Add(10*time.Minute).Format(time.RFC3339), base.Add(10*time.Minute).Format(time.RFC3339),
		base.Add(11*time.Minute).Format(time.RFC3339), base.Add(12*time.Minute).Format(time.RFC3339),
	)

	reviewsJSON := fmt.Sprintf(`[
		{"id":201,"user":{"login":"bob","type":"User"},"state":"APPROVED","body":"Looks good","submitted_at":%q},
		{"id":202,"user":{"login":"review-bot[bot]","type":"Bot"},"state":"COMMENTED","body":"Automated review","submitted_at":%q},
		{"id":203,"user":{"login":"bob","type":"User"},"performed_via_github_app":{"id":7,"slug":"review-app"},"state":"COMMENTED","body":"App-submitted review","submitted_at":%q},
		{"id":204,"user":{"login":"ghost","type":""},"state":"COMMENTED","body":"Unknown reviewer type","submitted_at":%q}
	]`,
		base.Add(8*time.Minute).Format(time.RFC3339),
		base.Add(9*time.Minute).Format(time.RFC3339),
		base.Add(10*time.Minute).Format(time.RFC3339),
		base.Add(11*time.Minute).Format(time.RFC3339),
	)

	inlineJSON := fmt.Sprintf(`[
		{"id":301,"user":{"login":"carol","type":"User"},"body":"Inline human comment","path":"main.go","line":12,"created_at":%q,"updated_at":%q},
		{"id":302,"user":{"login":"carol","type":"User"},"performed_via_github_app":{"id":8,"slug":"lint-app"},"body":"Inline app comment","path":"main.go","line":14,"created_at":%q,"updated_at":%q}
	]`,
		base.Add(12*time.Minute).Format(time.RFC3339), base.Add(12*time.Minute).Format(time.RFC3339),
		base.Add(13*time.Minute).Format(time.RFC3339), base.Add(13*time.Minute).Format(time.RFC3339),
	)

	arch := NewArchive(func(_ context.Context, _, path string, _ http.Header, out any) (int, http.Header, error) {
		switch {
		case strings.Contains(path, "/issues/42/comments"):
			return http.StatusOK, nil, json.Unmarshal([]byte(commentsJSON), out)
		case strings.Contains(path, "/pulls/42/reviews"):
			return http.StatusOK, nil, json.Unmarshal([]byte(reviewsJSON), out)
		case strings.Contains(path, "/pulls/42/comments"):
			return http.StatusOK, nil, json.Unmarshal([]byte(inlineJSON), out)
		default:
			return http.StatusNotFound, nil, fmt.Errorf("unexpected path %s", path)
		}
	}, func() bool { return false }, func() bool { return false }, 5, 30*24*time.Hour)

	msgs, _, whole, err := arch.threadMessages(context.Background(), issuePayload, time.Time{}, "alice", &ghwire.ArchivePartial{})
	if err != nil || !whole {
		t.Fatalf("threadMessages: whole=%v err=%v", whole, err)
	}

	got := map[ghwire.ArchiveMessageID]ghwire.ArchiveAuthorType{}
	for _, m := range msgs {
		got[m.ID] = m.AuthorType
		if string(m.AuthorType) == "agent_on_behalf" {
			t.Fatalf("message %s emitted agent_on_behalf from GitHub connector directly", m.ID)
		}
	}

	want := map[ghwire.ArchiveMessageID]ghwire.ArchiveAuthorType{
		"body": ghwire.ArchiveAuthorHuman,
		"c101": ghwire.ArchiveAuthorHuman,
		"c102": ghwire.ArchiveAuthorBot,
		"c103": ghwire.ArchiveAuthorApp,
		"c104": ghwire.ArchiveAuthorApp,
		"c105": "",
		"c106": "",
		"c107": "",
		"c108": ghwire.ArchiveAuthorBot,
		"c109": "",
		"c110": "",
		"r201": ghwire.ArchiveAuthorHuman,
		"r202": ghwire.ArchiveAuthorBot,
		"r203": ghwire.ArchiveAuthorApp,
		"r204": "",
		"i301": ghwire.ArchiveAuthorHuman,
		"i302": ghwire.ArchiveAuthorApp,
	}
	editedCommentID := ghwire.ArchiveMessageID(revisionID("c111", base.Add(12*time.Minute)))
	want[editedCommentID] = ghwire.ArchiveAuthorHuman

	for id, wantType := range want {
		if got[id] != wantType {
			t.Errorf("message %s author_type = %q, want %q", id, got[id], wantType)
		}
	}

	// Issue description edit carries structured author_type (Bot wins over performed_via_github_app, empty user stays omitted).
	marks := bodyMarks{}
	botIssue := issuePayload
	botIssue.User = User{Login: "release-bot[bot]", Type: "Bot"}
	botIssue.PerformedViaGitHubApp = &ghwire.GitHubApp{ID: 1, Slug: "release-app"}
	if _, changed := marks.changed(botIssue, "alice", base); changed {
		t.Fatal("baseline observation must not emit edit")
	}
	botIssue.Body = "Updated checklist body."
	botIssue.UpdatedAt = base.Add(20 * time.Minute)
	editedBody, changed := marks.changed(botIssue, "alice", base)
	if !changed || editedBody.AuthorType != ghwire.ArchiveAuthorBot {
		t.Fatalf("edited bot issue = (%v, %+v), want changed with bot author_type", changed, editedBody)
	}
	ghostIssue := botIssue
	ghostIssue.User = User{}
	ghostIssue.PerformedViaGitHubApp = nil
	ghostIssue.Body = "Edited by deleted user."
	ghostIssue.UpdatedAt = base.Add(25 * time.Minute)
	editedGhost, changed := marks.changed(ghostIssue, "alice", base)
	if !changed || editedGhost.AuthorType != "" {
		t.Fatalf("edited ghost issue = (%v, %+v), want changed with empty author_type", changed, editedGhost)
	}
}
