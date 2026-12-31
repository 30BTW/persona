package source

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	// configFlightTimeout bounds a detached shared inbox config fetch so cancelling one
	// caller never aborts sibling waiters and never leaks an unbounded RPC.
	configFlightTimeout = 15 * time.Second
	// configErrLogInterval throttles repeated identical read-failure logs during reconnect bursts.
	configErrLogInterval = 30 * time.Second
)

type configErrLogState struct {
	key        string
	lastAt     time.Time
	suppressed int
}

type configFlightResult struct {
	cfg    assistantwire.InboxConfig
	logged atomic.Bool
}

// ConfigReader coalesces concurrent inbox configuration fetches per mode (cached vs fresh)
// and rate-limits repeated identical failure logs without ever substituting cached policy
// for a failed fresh read. The zero value is ready for use; do not copy after first use.
type ConfigReader struct {
	flights singleflight.Group

	logMu   sync.Mutex
	errLogs map[bool]configErrLogState
}

// Do executes or joins an in-flight inbox configuration fetch keyed by (cached, epoch).
// The shared fetch runs on a detached context bounded by configFlightTimeout so one
// caller cancelling its context does not abort the RPC for other concurrent waiters.
// Already-cancelled callers return ctx.Err() without launching a detached fetch.
func (r *ConfigReader) Do(
	ctx context.Context,
	cached bool,
	epoch uint64,
	fetch func(context.Context, assistantwire.InboxConfigParams) (assistantwire.InboxConfig, error),
	logf func(string, ...any),
) (assistantwire.InboxConfig, error) {
	if err := ctx.Err(); err != nil {
		if !cached || !errors.Is(err, context.Canceled) {
			r.noteFailure(cached, err, logf)
		}
		return assistantwire.InboxConfig{}, err
	}
	key := configFlightKey(cached, epoch)
	ch := r.flights.DoChan(key, func() (any, error) {
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), configFlightTimeout)
		defer cancel()
		cfg, err := fetch(fctx, assistantwire.InboxConfigParams{Cached: cached})
		if err == nil {
			r.noteSuccess(cached)
		}
		return &configFlightResult{cfg: cfg}, err
	})
	select {
	case res := <-ch:
		flight, _ := res.Val.(*configFlightResult)
		if res.Err != nil {
			if (!cached || !errors.Is(ctx.Err(), context.Canceled)) &&
				(flight == nil || flight.logged.CompareAndSwap(false, true)) {
				r.noteFailure(cached, res.Err, logf)
			}
			return assistantwire.InboxConfig{}, res.Err
		}
		if flight == nil {
			return assistantwire.InboxConfig{}, nil
		}
		return flight.cfg, nil
	case <-ctx.Done():
		err := ctx.Err()
		if !cached || !errors.Is(err, context.Canceled) {
			r.noteFailure(cached, err, logf)
		}
		return assistantwire.InboxConfig{}, err
	}
}

func configFlightKey(cached bool, epoch uint64) string {
	if cached {
		return "c:" + strconv.FormatUint(epoch, 10)
	}
	return "f:" + strconv.FormatUint(epoch, 10)
}

func (r *ConfigReader) noteSuccess(cached bool) {
	r.logMu.Lock()
	delete(r.errLogs, cached)
	r.logMu.Unlock()
}

func (r *ConfigReader) noteFailure(cached bool, err error, logf func(string, ...any)) {
	if logf == nil {
		return
	}
	now := time.Now()
	sig := err.Error()

	r.logMu.Lock()
	if r.errLogs == nil {
		r.errLogs = make(map[bool]configErrLogState, 2)
	}
	st := r.errLogs[cached]
	if st.key == sig && !st.lastAt.IsZero() && now.Sub(st.lastAt) < configErrLogInterval {
		st.suppressed++
		r.errLogs[cached] = st
		r.logMu.Unlock()
		return
	}
	suppressed := 0
	if st.key == sig {
		suppressed = st.suppressed
	}
	r.errLogs[cached] = configErrLogState{key: sig, lastAt: now}
	r.logMu.Unlock()

	if suppressed > 0 {
		logf("inbox: configuration read failed (fresh=%t, suppressed=%d): %v", !cached, suppressed, err)
		return
	}
	logf("inbox: configuration read failed (fresh=%t): %v", !cached, err)
}
