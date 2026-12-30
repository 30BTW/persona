package historyadapt

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const leaseStale = 10 * time.Minute

func historyDir(data string) string { return filepath.Join(data, "history") }

// ---- the lock ----

// historyLease is what run.lock says while an import holds it. No host name: the process and a random instance id.
type historyLease struct {
	PID      int    `json:"pid"`
	Instance string `json:"instance"`

	Source    string    `json:"source,omitempty"`
	StartedAt time.Time `json:"started_at"`
	Heartbeat time.Time `json:"heartbeat"`
}

var (
	errHistoryLocked = errors.New("another process holds the history import's lock")
	errHistoryLeased = errors.New("another process's lease on the history import is still fresh")
)

// historyLock is run.lock held: the file lock (flock) and the lease written in it.
type historyLock struct {
	f        *os.File
	lease    historyLease
	previous *historyLease
}

// lockHistory takes run.lock for instance: not while another process has the file locked, nor while another
// instance's lease is fresh (a file system without working locks); a stale lease can be taken over.
func lockHistory(data, instance string, now time.Time) (*historyLock, error) {
	path := filepath.Join(historyDir(data), "run.lock")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	ok, err := tryLockFile(f)
	if err != nil || !ok {
		f.Close()
		if err == nil {
			err = errHistoryLocked
		}
		return nil, err
	}
	var old historyLease
	if raw, _ := io.ReadAll(f); len(strings.TrimSpace(string(raw))) > 0 && json.Unmarshal(raw, &old) == nil &&
		old.Instance != "" && old.Instance != instance {
		if now.Sub(old.Heartbeat) < leaseStale {
			unlockFile(f)
			f.Close()
			return nil, errHistoryLeased
		}
	}
	l := &historyLock{f: f, lease: historyLease{PID: os.Getpid(), Instance: instance, StartedAt: now.UTC(), Heartbeat: now.UTC()}}
	if old.Instance != "" && old.Instance != instance {
		l.previous = &old
	}
	if err := l.write(); err != nil {
		l.release()
		return nil, err
	}
	return l, nil
}

func (l *historyLock) write() error {
	raw, _ := json.Marshal(l.lease)
	if err := l.f.Truncate(0); err != nil {
		return err
	}
	if _, err := l.f.WriteAt(append(raw, '\n'), 0); err != nil {
		return err
	}
	return l.f.Sync()
}

// beat renews the heartbeat.
func (l *historyLock) beat(now time.Time) error {
	l.lease.Heartbeat = now.UTC()
	return l.write()
}

// release empties the lease and lets the lock go.
func (l *historyLock) release() {
	_ = l.f.Truncate(0)
	unlockFile(l.f)
	l.f.Close()
}

// readLease is the lease in run.lock, for the status (false: none).
func readLease(data string) (historyLease, bool) {
	var l historyLease
	raw, err := os.ReadFile(filepath.Join(historyDir(data), "run.lock"))
	if err != nil || json.Unmarshal(raw, &l) != nil || l.Instance == "" {
		return historyLease{}, false
	}
	return l, true
}

// logLine is one line of log-YYYY-MM-DD.jsonl: a call (Method) or an event (Event). Never a message's text,
// a chat's name or its id: Chat is a keyed hash of the id.
type logLine struct {
	Track       string    `json:"track,omitempty"`
	At          time.Time `json:"at"`
	Source      string    `json:"source,omitempty"`
	Method      string    `json:"method,omitempty"`
	Chat        string    `json:"chat,omitempty"`
	MS          int64     `json:"ms,omitempty"`
	Result      string    `json:"result,omitempty"` // ok, paced, unreadable, or the error's code
	N           int       `json:"n,omitempty"`      // messages (or anchors) it answered
	New         int       `json:"new,omitempty"`
	Upgraded    int       `json:"upgraded,omitempty"`
	CursorBytes int       `json:"cursor_bytes,omitempty"`
	Pace        string    `json:"pace,omitempty"`  // retry_after=<ms>, stop
	Event       string    `json:"event,omitempty"` // start, backup, takeover, slow, rest, pause, stop, done, end, resume
	// The event's reason: its code and arguments, never its text (historyReason.logged).
	historyReason
}

// appendLog appends l to the log of its day (in zone).
func appendLog(data string, zone *time.Location, l logLine) error {
	if zone == nil {
		zone = time.UTC
	}
	l.At = l.At.UTC()
	l.historyReason = l.historyReason.logged()
	raw, err := json.Marshal(l)
	if err != nil {
		return err
	}
	dir := historyDir(data)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, "log-"+l.At.In(zone).Format("2006-01-02")+".jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(raw, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}
