package updateprogram

import (
	"context"
	"errors"
	"net/http"
	"runtime"
	"time"

	"github.com/nwverse/persona/server/internal/update"
)

// Stage is the coarse progress of checking a candidate Hub program.
type Stage struct{ name string }

func Resolving() Stage   { return Stage{"resolving"} }
func Downloading() Stage { return Stage{"downloading"} }
func Verifying() Stage   { return Stage{"verifying"} }
func Preflight() Stage   { return Stage{"preflight"} }

func (s Stage) String() string               { return s.name }
func (s Stage) MarshalText() ([]byte, error) { return []byte(s.name), nil }

// transientDownloadError marks a retryable network, timeout, upstream 5xx/429/408, truncated transfer, or
// moving-release failure during candidate staging so callers distinguish it from a blocking config error.
type transientDownloadError struct{ err error }

func (e transientDownloadError) Error() string { return e.err.Error() }
func (e transientDownloadError) Unwrap() error { return e.err }

// IsTransientDownloadError reports whether err is a retryable candidate-staging download failure.
func IsTransientDownloadError(err error) bool {
	var transient transientDownloadError
	return errors.As(err, &transient)
}

func candidateArtifactFile(m *update.Manifest, split bool) update.File {
	if m == nil {
		return update.File{}
	}
	platform := runtime.GOOS + "-" + runtime.GOARCH
	if split {
		return m.Programs["persona-hub"][platform]
	}
	return m.Files[platform]
}

// StageCandidate downloads and verifies the program without consuming the preflight time budget.
func StageCandidate(ctx context.Context, client *http.Client, r *update.Published, split bool, dir string, limit time.Duration,
	source func() (string, error), progress func(Stage), logf func(string, ...any)) (string, error) {
	if progress == nil {
		progress = func(Stage) {}
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	version, started := r.Manifest.Version, time.Now()
	progress(Downloading())
	file := candidateArtifactFile(r.Manifest, split)
	if file.Name == "" {
		err := errors.New("release has no candidate Hub program for this installation")
		LogStage(logf, version, Downloading(), started, err)
		return "", err
	}
	downloadCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	var bin string
	var err error
	var fromDownload bool
	if r.Source != "" {
		fromDownload = true
		bin, err = update.Download(downloadCtx, client, r.Source, file, dir)
	} else if source != nil {
		var base string
		if base, err = source(); err == nil {
			fromDownload = true
			bin, err = update.DownloadRelease(downloadCtx, client, base, r.Manifest, file, dir)
		}
	} else {
		err = errors.New("no release install source configured")
	}
	if downloadCtx.Err() != nil {
		err = downloadCtx.Err()
	}
	if err != nil {
		LogStage(logf, version, Downloading(), started, err)
		if (fromDownload && update.IsTransientDownloadError(err)) || ctx.Err() != nil {
			return "", transientDownloadError{err: err}
		}
		return "", err
	}
	progress(Verifying())
	started = time.Now()
	verifyCtx, stopVerify := context.WithTimeout(ctx, 20*time.Second)
	defer stopVerify()
	err = update.CheckBinary(verifyCtx, bin, r.Manifest)
	if verifyCtx.Err() != nil {
		err = verifyCtx.Err()
	}
	if err != nil {
		LogStage(logf, version, Verifying(), started, err)
		if ctx.Err() != nil {
			return "", transientDownloadError{err: err}
		}
	}
	return bin, err
}

// LogStage excludes error text because a fetch error can contain a private or signed URL.
func LogStage(logf func(string, ...any), version string, stage Stage, started time.Time, err error) {
	outcome := "blocked"
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		outcome = "timed out"
	case errors.Is(err, context.Canceled):
		outcome = "cancelled"
	case err != nil:
		outcome = "failed"
	}
	logf("update: candidate %q stage %s %s (elapsed %s)", version, stage, outcome, time.Since(started).Round(time.Millisecond))
}

// QuickReply is the extra wait allowed for a check that can answer in the first request.
const QuickReply = 150 * time.Millisecond

func WaitForReply(ctx context.Context, done <-chan struct{}) bool {
	timer := time.NewTimer(QuickReply)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	case <-ctx.Done():
		return false
	}
	return true
}

// BackgroundCheckContext bounds a detached check and stops it when the Hub stops.
func BackgroundCheckContext(ctx, life context.Context) (context.Context, func()) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Minute)
	if life == nil {
		return ctx, cancel
	}
	stop := context.AfterFunc(life, cancel)
	return ctx, func() { stop(); cancel() }
}
