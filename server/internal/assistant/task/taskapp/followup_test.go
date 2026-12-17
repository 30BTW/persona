package taskapp_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

// watchChat is the chat every event and watch rule of these tests is about.
var watchChat = w.ExternalRef{Provider: "lark", Container: w.ExternalRefNode{Kind: "chat", ID: "oc_example"}}

// longMessage is one chat message whose link sits past the first 200 characters, where a connector's preview ends.
func longMessage(tail string) string {
	return strings.Repeat("status update, nothing to do yet. ", 8) + tail
}

func keywordWatch(keyword string) w.ExternalWatch {
	return w.ExternalWatch{ID: "watch_merge_requests", Status: w.ExternalWatchActive,
		ExternalWatchInput: w.ExternalWatchInput{ExternalRef: watchChat, PreFilter: w.ExternalPreFilter{Keywords: []string{keyword}}}}
}

func TestExternalWatchKeywordAfterThePreviewMatchesTheFullText(t *testing.T) {
	message := longMessage("Please review https://git.example.com/group/repo/-/merge_requests/1")
	if i := strings.Index(message, "merge_requests"); i < 200 {
		t.Fatalf("the keyword must sit past the preview, at %d", i)
	}
	ev := w.ExternalInboxEvent{Path: []w.ExternalRef{watchChat}, Title: "Ops chat", Summary: message[:200], Body: message}
	if strings.Contains(ev.Summary, "merge_requests") {
		t.Fatal("the preview must not hold the keyword")
	}
	if got := taskapp.SelectExternalWatches(ev, []w.ExternalWatch{keywordWatch("merge_requests")}); len(got) != 1 {
		t.Fatalf("a keyword in the newest message's full text selected %d watches, want 1", len(got))
	}
}

func TestExternalWatchWithoutFullTextMatchesThePreviewAsBefore(t *testing.T) {
	ev := w.ExternalInboxEvent{Path: []w.ExternalRef{watchChat}, Title: "Ops chat",
		Summary: "Please review https://git.example.com/group/repo/-/merge_requests/1"}
	if got := taskapp.SelectExternalWatches(ev, []w.ExternalWatch{keywordWatch("merge_requests")}); len(got) != 1 {
		t.Fatalf("a keyword in the preview of a source without full text selected %d watches, want 1", len(got))
	}
	ev.Body = " \t\n " // full text that is only whitespace counts as absent: the preview is matched
	if got := taskapp.SelectExternalWatches(ev, []w.ExternalWatch{keywordWatch("merge_requests")}); len(got) != 1 {
		t.Fatalf("a keyword in the preview with whitespace-only full text selected %d watches, want 1", len(got))
	}
	ev.Body = ""
	ev.Summary = longMessage("Please review https://git.example.com/group/repo/-/merge_requests/1")[:200]
	if got := taskapp.SelectExternalWatches(ev, []w.ExternalWatch{keywordWatch("merge_requests")}); len(got) != 0 {
		t.Fatalf("a keyword past the preview of a source without full text selected %d watches, want 0", len(got))
	}
}

func TestExternalWatchNeverMatchesOlderMessagesInThePayload(t *testing.T) {
	older := "Please review https://git.example.com/group/repo/-/merge_requests/1"
	newest := longMessage("Thanks, looks good to me.")
	ev := w.ExternalInboxEvent{Path: []w.ExternalRef{watchChat}, Title: "Ops chat", Summary: newest[:200], Body: newest,
		Payload: older + "\n" + newest}
	if taskapp.ExternalFilterMatches(&w.ExternalPreFilter{Keywords: []string{"merge_requests"}}, ev) {
		t.Fatal("a keyword only in an older message of the conversation matched the newest message's event")
	}
}

func TestExternalWatchMentionAfterThePreviewMatchesTheFullText(t *testing.T) {
	message := longMessage("@reviewer can you take this one?")
	if i := strings.Index(message, "@reviewer"); i < 200 {
		t.Fatalf("the mention must sit past the preview, at %d", i)
	}
	ev := w.ExternalInboxEvent{Path: []w.ExternalRef{watchChat}, Title: "Ops chat", Summary: message[:200], Body: message}
	if !taskapp.ExternalFilterMatches(&w.ExternalPreFilter{Mentions: []string{"@reviewer"}}, ev) {
		t.Fatal("an @ mention in the newest message's full text did not match")
	}
	ev.Body = ""
	if taskapp.ExternalFilterMatches(&w.ExternalPreFilter{Mentions: []string{"@reviewer"}}, ev) {
		t.Fatal("an @ mention past the preview matched without the full text")
	}
}

func TestExternalFilterKindsMatchExactlyCaseInsensitively(t *testing.T) {
	ev := w.ExternalInboxEvent{Path: []w.ExternalRef{watchChat}, Kind: w.ExternalEventKind("review_requested")}
	filter := &w.ExternalPreFilter{Kinds: []string{"review_requested"}}
	if !taskapp.ExternalFilterMatches(filter, ev) {
		t.Fatal("the exact kind did not match")
	}
	ev.Kind = "Review_Requested"
	if !taskapp.ExternalFilterMatches(filter, ev) {
		t.Fatal("kind matching must be case-insensitive")
	}
	for _, kind := range []w.ExternalEventKind{"comment", "mention", "review", ""} {
		ev.Kind = kind
		if taskapp.ExternalFilterMatches(filter, ev) {
			t.Fatalf("kind %q must not match review_requested", kind)
		}
	}
}

func TestExternalFilterKindsCombineWithOtherConditionsByAnd(t *testing.T) {
	ev := w.ExternalInboxEvent{
		Path:    []w.ExternalRef{watchChat},
		Kind:    "review_requested",
		Title:   "Review requested on the billing PR",
		Senders: []string{"alice@example.com"},
	}
	if !taskapp.ExternalFilterMatches(&w.ExternalPreFilter{
		Kinds: []string{"review_requested"}, Keywords: []string{"billing"}, Senders: []string{"alice@example.com"},
	}, ev) {
		t.Fatal("all conditions matched; the AND filter must admit the event")
	}
	cases := map[string]*w.ExternalPreFilter{
		"wrong kind":    {Kinds: []string{"comment"}, Keywords: []string{"billing"}},
		"wrong keyword": {Kinds: []string{"review_requested"}, Keywords: []string{"deploy"}},
		"wrong sender":  {Kinds: []string{"review_requested"}, Senders: []string{"bob@example.com"}},
	}
	for name, filter := range cases {
		if taskapp.ExternalFilterMatches(filter, ev) {
			t.Fatalf("%s: an AND condition failed but the event matched", name)
		}
	}
}

func TestExternalFilterWithoutKindsKeepsPriorBehavior(t *testing.T) {
	ev := w.ExternalInboxEvent{Path: []w.ExternalRef{watchChat}, Kind: "review_requested", Title: "Please review", Summary: "merge request"}
	if !taskapp.ExternalFilterMatches(&w.ExternalPreFilter{Keywords: []string{"review"}}, ev) {
		t.Fatal("an omitted kinds list must not change keyword matching")
	}
	if !taskapp.ExternalFilterMatches(nil, ev) {
		t.Fatal("a nil filter must match every event")
	}
}
