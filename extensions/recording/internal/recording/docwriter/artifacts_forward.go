package docwriter

import (
	"context"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/materialalgo"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// ArtifactsForRoom is what was shared in recording id's meeting whose latest version its room was not given, oldest
// first. One updated soon after it was given says when it may go (materialalgo.RoomArtifacts).
func (s *Service) ArtifactsForRoom(ctx context.Context, id string) ([]materialalgo.RoomArtifact, error) {
	did, err := domainID(id)
	if err != nil {
		return nil, ErrNotFound
	}
	cur, err := s.store.ReadBook(ctx, did, kbdoc.BookArtifacts)
	if err != nil && !isNotFound(err) {
		return nil, err
	}
	b := materialalgo.ArtifactBook{}
	if err := decodeBook(cur.Data, &b); err != nil {
		return nil, err
	}
	return materialalgo.RoomArtifacts(b, nil, materialalgo.RoomCoalesceWindow), nil
}

// ArtifactForwarded notes that the room was given version of artifact n. A version that came meanwhile stays queued.
func (s *Service) ArtifactForwarded(ctx context.Context, id string, n, version int) error {
	did, err := domainID(id)
	if err != nil {
		return ErrNotFound
	}
	_, _, err = s.updateBookWithRetry(ctx, did, kbdoc.BookArtifacts, func(cur kbdoc.BookPatch) ([]byte, bool, error) {
		b := materialalgo.ArtifactBook{}
		if err := decodeBook(cur.Data, &b); err != nil {
			return nil, false, err
		}
		if !materialalgo.ApplyArtifactForwarded(&b, n, version, s.clock()) {
			return nil, true, nil
		}
		raw, err := encodeBook(&b)
		return raw, false, err
	})
	return err
}

// ArtifactImage is the stored picture of artifact a, empty without one.
func (s *Service) ArtifactImage(ctx context.Context, id string, a materialalgo.Artifact) (string, []byte, error) {
	did, err := domainID(id)
	if err != nil {
		return "", nil, ErrNotFound
	}
	if !a.HasImage {
		return "", nil, nil
	}
	chunk, err := s.store.GetAsset(ctx, did, artifactAssetID(a.ID), 0, maxPhotoAssetRead)
	if isNotFound(err) {
		return "", nil, nil
	}
	return string(a.Mime), chunk.Data, err
}
