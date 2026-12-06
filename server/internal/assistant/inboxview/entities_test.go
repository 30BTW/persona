package inboxview_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/externalbinding/externalbindingadapt"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestLarkRefReleaseChat(t *testing.T) {
	ref := inboxview.LarkRef("", 1, connector.InboxThing{Thread: "larkcli:chat:oc_example:release:abc"})
	if ref.Container != inboxview.ExternalNode("chat", "oc_example") || ref.Item.ID != "" {
		t.Fatalf("release external reference = %+v", ref)
	}
}

func TestLarkReplayMessageReleaseFromDifferentChat(t *testing.T) {
	if message := inboxview.LarkReplayMessage("larkcli:chat:oc_example", "larkcli:chat:oc_example_other:release:abc", "om_target:release:abc"); message != "" {
		t.Fatalf("replay matched a release in another chat: %q", message)
	}
}

func TestBindableExternalEntities(t *testing.T) {
	for _, tc := range []struct {
		name, label string
		ref         w.ExternalRef
		kind        w.ExternalRefKind
		code        bool
	}{
		{"GitHub pull request", "Pull request #17", inboxview.GitHubRef(connector.InboxThing{URL: "https://github.com/example/project/pull/17"}), "pull_request", true},
		{"GitHub issue", "Issue #17", inboxview.GitHubRef(connector.InboxThing{URL: "https://github.com/example/project/issues/17"}), "issue", true},
		{"GitLab merge request", "Merge request !17", inboxview.GitLabRef(connector.InboxThing{URL: "https://gitlab.example.org/example/nested/project/-/merge_requests/17#note_42"}), "pull_request", true},
		{"GitLab issue", "Issue #17", inboxview.GitLabRef(connector.InboxThing{URL: "https://gitlab.com/example/project/-/issues/17"}), "issue", true},
		{"Mail thread", "Email thread", w.ExternalRef{Provider: "mail", Channel: "work", Container: w.ExternalRefNode{Kind: "mailbox", ID: "inbox"}, Item: w.ExternalRefNode{Kind: "thread", ID: "example"}}, "thread", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, err := externalbindingadapt.Path(tc.ref)
			if err != nil {
				t.Fatal(err)
			}
			hints := inboxview.Hints{"one": inboxview.NewItem(path, "", "")}
			projected, err := inboxview.Project(t.Context(), i18n.En, []string{"one"}, hints,
				func(context.Context, []string) ([]db.InboxTodoLink, error) { return nil, nil }, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			options := projected["one"].ExternalEntities
			route := w.InboxEntitySupervisorFirst
			if tc.code {
				route = w.InboxEntityAgentIfLive
			}
			if len(options) != 1 || options[0] != (w.InboxExternalEntity{Ref: path[0], Kind: tc.kind, Label: tc.label, DefaultBind: tc.code, DeliveryRoute: route}) {
				t.Fatalf("binding options: %+v", options)
			}
			var decoded struct {
				DefaultBind *bool `json:"default_bind"`
			}
			encoded, err := json.Marshal(options[0])
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(encoded, &decoded); err != nil || decoded.DefaultBind == nil || *decoded.DefaultBind != tc.code {
				t.Fatalf("default_bind must travel as an explicit boolean: %s, %v", encoded, err)
			}
		})
	}
}
