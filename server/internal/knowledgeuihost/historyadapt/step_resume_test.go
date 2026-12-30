package historyadapt

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func runProgram(t *testing.T) *pairProgram {
	t.Helper()
	program, err := startProgram()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(program.kill)
	return program
}

type failedArchive struct {
	assistantwire.KBHistoryAssets
	writes  int
	failure error
	noStop  bool
}

func (a *failedArchive) CommitPage(ctx context.Context, p assistantwire.KBHistoryCommit) error {
	if len(p.Messages) > 0 {
		a.writes++
		if a.writes == 2 {
			return a.failure
		}
	}
	return a.KBHistoryAssets.CommitPage(ctx, p)
}
func (a *failedArchive) WriteStop(stop history.KBHistoryStop) error {
	if a.noStop {
		return os.ErrPermission
	}
	return a.KBHistoryAssets.WriteStop(stop)
}

type resumeFeed struct {
	*pairSource
	notices int
	images  []string
	times   []time.Time
	busy    int
	after   func()
}

func (h *resumeFeed) setLocalPageInterval(seconds float64) {
	src := &h.config.Sources[0]
	src.Profile = "local"
	src.IntervalSeconds = &history.KBRange{seconds, seconds}
}

func (h *resumeFeed) Notify(context.Context, string, string) { h.notices++ }
func (h *resumeFeed) Archives(ctx context.Context) ([]history.ArchiveSource, error) {
	a, err := h.pairSource.Archives(ctx)
	a[0].Media = true
	a[0].HistoryFill = "local"
	return a, err
}
func (h *resumeFeed) ArchiveMedia(_ context.Context, _, ref string) (history.Media, error) {
	h.images = append(h.images, ref)
	h.times = append(h.times, time.Now())
	if h.after != nil {
		h.after()
	}
	if len(h.images) == h.busy {
		return history.Media{}, connectorFailure("busy", false)
	}
	return history.Media{Mime: "image/png", Data: []byte("png")}, nil
}
