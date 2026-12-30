package panes

import "time"

const (
	pollFailBackoffFirst = 2 * time.Second
	pollFailBackoffMax   = 30 * time.Second
)

// HostFailBackoff throttles repeated snapshot attempts for a host that is failing to answer (for example herdr on a
// computer where it is not installed or not running). A watcher kick or a successful snapshot resets the host at once.
type HostFailBackoff struct {
	gap     map[string]time.Duration
	retryAt map[string]time.Time
}

func NewHostFailBackoff() *HostFailBackoff {
	return &HostFailBackoff{gap: map[string]time.Duration{}, retryAt: map[string]time.Time{}}
}

func (b *HostFailBackoff) Skip(kind string, now time.Time, kicked bool) bool {
	if kicked {
		delete(b.gap, kind)
		delete(b.retryAt, kind)
		return false
	}
	until, ok := b.retryAt[kind]
	return ok && now.Before(until)
}

func (b *HostFailBackoff) Record(kind string, failed bool, now time.Time) {
	if !failed {
		delete(b.gap, kind)
		delete(b.retryAt, kind)
		return
	}
	next := min(max(2*b.gap[kind], pollFailBackoffFirst), pollFailBackoffMax)
	b.gap[kind] = next
	b.retryAt[kind] = now.Add(next)
}
