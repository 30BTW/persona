package db

import (
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestMemoryPurgeDurableIntentAndArtifactErasure(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	id := assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindMemoryFile, "default", "note.md")
	for _, content := range []string{"earlier confidential payload", "later confidential payload"} {
		if _, err := d.AppendArtifactProvenanceVersion(ctx, ArtifactProvenanceAppend{
			ArtifactID: id, ArtifactKind: assistantwire.ArtifactKindMemoryFile, Scope: "default", Name: "note.md",
			Source: assistantwire.ProvenanceSourceOwnerManual, ContentText: content,
		}); err != nil {
			t.Fatal(err)
		}
	}
	i, err := memorypurge.Accept(ctx, d, "forget-note", assistantwire.PurgeSelector{
		Artifact: &assistantwire.PurgeArtifact{ID: id, Scope: "default", Name: "note.md"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// A different database handle observes the same persisted fence.
	reopened := connectTestDB(t)
	l, err := memorypurge.Load(ctx, reopened)
	if err != nil || !memorypurge.ArtifactPending(l, id) || l.Epoch != i.Tombstone.Epoch {
		t.Fatalf("persisted intent: %+v %v", l, err)
	}
	if err := reopened.EraseArtifactHistory(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.GetArtifactProvenanceVersion(ctx, id, 1); !errors.Is(err, ErrArtifactProvenanceNotFound) {
		t.Fatalf("old version remains recoverable: %v", err)
	}
	v, err := reopened.LatestArtifactProvenanceVersion(ctx, id)
	if err != nil || v.ContentText != "" || v.PrevDigest != "" || v.ContentBytes != 0 || v.Version != 2 {
		t.Fatalf("erased history: %+v %v", v, err)
	}
	if _, err := memorypurge.ArtifactDone(ctx, reopened, i.Tombstone); err != nil {
		t.Fatal(err)
	}
	l, err = memorypurge.Load(ctx, d)
	if err != nil || l.Intents["forget-note"].Phase != assistantwire.PurgeComplete || !memorypurge.ArtifactRevoked(l, id) {
		t.Fatalf("durable tombstone: %+v %v", l, err)
	}
}
