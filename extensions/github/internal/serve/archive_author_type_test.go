package serve

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/github/internal/connector"
	"github.com/nwverse/persona-extensions/extensions/github/internal/kb"
)

type archiveProtocolFake struct {
	manifest connector.Manifest
	batches  []connector.ChatBatch
}

func (f *archiveProtocolFake) ID() string   { return "github" }
func (f *archiveProtocolFake) Name() string { return "GitHub" }
func (f *archiveProtocolFake) Manifest() connector.Manifest {
	return f.manifest
}
func (f *archiveProtocolFake) Changes(context.Context, string, int) ([]connector.ChatBatch, string, bool, error) {
	return f.batches, "next-cursor", false, nil
}

// The archive.changes payload is the plugin protocol the hub decodes into ConnectorArchiveMessage.
// author_type must reach that JSON from the connector's copied kb message, and stay omitted when unknown.
func TestArchiveChangesCarriesAuthorTypeOverProtocol(t *testing.T) {
	c := &archiveProtocolFake{
		manifest: connector.Manifest{Capabilities: []connector.Capability{connector.CapArchive}},
		batches: []connector.ChatBatch{{
			Chat: kb.SourceChat{ID: "example-org-example-repo-1", Name: "Example", Kind: "issue"},
			Messages: []kb.SourceMessage{
				{ID: "c1", SenderID: "alice", SenderName: "alice", AuthorType: "human", Text: "human"},
				{ID: "c2", SenderID: "ci-bot[bot]", SenderName: "ci-bot[bot] (bot)", AuthorType: "bot", Text: "bot"},
				{ID: "c3", SenderID: "release-app", SenderName: "release-app", AuthorType: "app", Text: "app"},
				{ID: "c4", SenderID: "ghost", SenderName: "(deleted user)", Text: "unknown"},
			},
		}},
	}
	s := &server{c: c}
	got, err := call(t, s, MChanges, `{"cursor":"","limit":10}`)
	if err != nil {
		t.Fatalf("archive.changes: %v", err)
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Next    string `json:"next"`
		Batches []struct {
			Messages []map[string]any `json:"messages"`
		} `json:"batches"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatalf("protocol JSON: %v (%s)", err, raw)
	}
	if wire.Next != "next-cursor" || len(wire.Batches) != 1 {
		t.Fatalf("unexpected result: %s", raw)
	}
	msgs := wire.Batches[0].Messages
	want := map[string]string{"c1": "human", "c2": "bot", "c3": "app"}
	if len(msgs) != 4 {
		t.Fatalf("got %d messages: %s", len(msgs), raw)
	}
	for _, m := range msgs {
		id, _ := m["id"].(string)
		author, _ := m["author_type"].(string)
		if wantType, ok := want[id]; ok {
			if author != wantType {
				t.Errorf("%s author_type=%q, want %q (raw %s)", id, author, wantType, raw)
			}
		} else if id == "c4" {
			if author != "" {
				t.Errorf("unknown author emitted %q: %s", author, raw)
			}
			if _, present := m["author_type"]; present {
				t.Errorf("empty author_type must be omitted, got %s", raw)
			}
		}
	}
}
