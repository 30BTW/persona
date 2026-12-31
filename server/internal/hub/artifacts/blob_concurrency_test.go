package artifacts

import (
	"crypto/sha256"
	"encoding/hex"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestHandleArtifactsBlobPutConcurrentNoRace(t *testing.T) {
	h := newHub()
	h.cfg.dir = t.TempDir()
	h.cfg.PublicURL = "https://app.example.com"
	h.cfg.Artifacts = &ArtifactsConfig{PublicOrigin: "https://pages.example.com"}
	caller := artifactBusCaller{managerID: assistantwire.AssistantID}
	ctx := t.Context()

	payload := []byte("0123456789abcdef")
	sum := sha256.Sum256(payload)
	digest := hex.EncodeToString(sum[:])

	for i := 0; i < 200; i++ {
		res0, err := h.handleArtifactsBlobPut(ctx, caller, assistantwire.ArtifactBlobPutParams{
			SHA256:     digest,
			TotalBytes: int64(len(payload)),
			Offset:     0,
			Data:       payload[:4],
			Done:       false,
		})
		if err != nil || res0.SizeBytes != 4 || res0.Complete {
			t.Fatalf("iter %d chunk 0 = (%+v, %v), want SizeBytes=4 Complete=false", i, res0, err)
		}

		start := make(chan struct{})
		var g1Done atomic.Bool
		var wg sync.WaitGroup
		wg.Add(2)

		var res1, res2 assistantwire.ArtifactBlobPutResult
		var err1 error
		var got2 bool

		go func() {
			defer wg.Done()
			defer g1Done.Store(true)
			<-start
			res1, err1 = h.handleArtifactsBlobPut(ctx, caller, assistantwire.ArtifactBlobPutParams{
				SHA256:     digest,
				TotalBytes: int64(len(payload)),
				Offset:     4,
				Data:       payload[4:8],
				Done:       false,
			})
		}()

		go func() {
			defer wg.Done()
			<-start
			for {
				r, err := h.handleArtifactsBlobPut(ctx, caller, assistantwire.ArtifactBlobPutParams{
					SHA256:     digest,
					TotalBytes: int64(len(payload)),
					Offset:     8,
					Data:       payload[8:12],
					Done:       false,
				})
				if err == nil {
					res2 = r
					got2 = true
					return
				}
				if g1Done.Load() {
					return
				}
			}
		}()

		close(start)
		wg.Wait()

		if err1 != nil {
			t.Fatalf("iter %d chunk 1 err = %v", i, err1)
		}
		if res1.SizeBytes != 8 || res1.Complete {
			t.Fatalf("iter %d chunk 1 = %+v, want SizeBytes=8 Complete=false", i, res1)
		}
		if got2 && (res2.SizeBytes != 12 || res2.Complete) {
			t.Fatalf("iter %d chunk 2 = %+v, want SizeBytes=12 Complete=false", i, res2)
		}
	}
}
