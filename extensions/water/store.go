package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit"
)

const (
	recordIDMost  = 128
	seenMost      = 512
	maxStateBytes = 4 << 20
)

type record struct {
	ID string    `json:"id"`
	At time.Time `json:"at"`
	ML int       `json:"ml"`
}
type pending struct {
	At       time.Time `json:"at"`
	Notice   notice    `json:"notice"`
	Attempts int       `json:"attempts"`
	RetryAt  time.Time `json:"retry_at"`
}
type state struct {
	HubZone      string               `json:"-"`
	Zone         string               `json:"zone,omitempty"`
	Records      []record             `json:"records"`
	Sequence     uint64               `json:"sequence"`
	LastReminder time.Time            `json:"last_reminder,omitzero"`
	Snooze       time.Time            `json:"snooze,omitzero"`
	Pending      *pending             `json:"pending,omitempty"`
	Reason       string               `json:"reason,omitempty"`
	Seen         map[string]time.Time `json:"seen,omitempty"`
}

func (s state) clone() state {
	s.Records = slices.Clone(s.Records)
	seen := map[string]time.Time{}
	for k, v := range s.Seen {
		seen[k] = v
	}
	s.Seen = seen
	if s.Pending != nil {
		p := *s.Pending
		s.Pending = &p
	}
	return s
}

func (s *state) prune(now time.Time) {
	l := s.location()
	cut := at(now.In(l), 0).AddDate(0, 0, -399)
	s.Records = slices.DeleteFunc(s.Records, func(r record) bool { return r.At.Before(cut) })
	for k, t := range s.Seen {
		if !t.After(now.Add(-24 * time.Hour)) {
			delete(s.Seen, k)
		}
	}
	if len(s.Seen) > seenMost {
		type entry struct {
			k string
			t time.Time
		}
		entries := make([]entry, 0, len(s.Seen))
		for k, t := range s.Seen {
			entries = append(entries, entry{k: k, t: t})
		}
		slices.SortFunc(entries, func(a, b entry) int {
			if a.t.Before(b.t) {
				return -1
			}
			if a.t.After(b.t) {
				return 1
			}
			return strings.Compare(a.k, b.k)
		})
		for _, e := range entries[:len(entries)-seenMost] {
			delete(s.Seen, e.k)
		}
	}
}

func load(path string, now time.Time, hubZone ...string) (state, error) {
	var fallback string
	if len(hubZone) > 0 {
		fallback = hubZone[0]
	}
	s := state{HubZone: fallback}
	linfo, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
		return state{}, errors.New("water state path must be a regular file")
	}

	var b []byte
	if linfo.Size() > maxStateBytes {
		err = errors.New("water state file exceeds maximum size")
	} else {
		f, oerr := os.Open(path)
		if oerr != nil {
			return s, oerr
		}
		finfo, serr := f.Stat()
		if serr != nil {
			_ = f.Close()
			return s, serr
		}
		if !finfo.Mode().IsRegular() || !os.SameFile(linfo, finfo) {
			_ = f.Close()
			return state{}, errors.New("water state path must be a regular file")
		}
		b, err = io.ReadAll(io.LimitReader(f, maxStateBytes+1))
		_ = f.Close()
		if err != nil {
			return s, err
		}
		if len(b) > maxStateBytes {
			err = errors.New("water state file exceeds maximum size")
		}
	}
	if err == nil {
		err = json.Unmarshal(b, &s)
	}
	if err == nil {
		seenIDs := make(map[string]struct{}, len(s.Records))
		for _, r := range s.Records {
			if r.ID == "" || len(r.ID) > recordIDMost || r.At.IsZero() || r.ML < 1 || r.ML > 3000 {
				err = errors.New("invalid record")
				break
			}
			if _, dup := seenIDs[r.ID]; dup {
				err = errors.New("duplicate record id")
				break
			}
			seenIDs[r.ID] = struct{}{}
			if numStr, ok := strings.CutPrefix(r.ID, "d"); ok {
				if n, perr := strconv.ParseUint(numStr, 10, 64); perr == nil && n > s.Sequence {
					s.Sequence = n
				}
			}
		}
		if err == nil {
			if p := s.Pending; p != nil && (p.At.IsZero() || p.RetryAt.IsZero() || p.Attempts < 1 || p.Attempts > 3 || p.Notice.UI != "water" || p.Notice.ID != "water-reminder") {
				err = errors.New("invalid pending reminder")
			}
		}
	}
	if err != nil {
		if err := os.Chmod(path, 0600); err != nil {
			return state{}, err
		}
		if err := os.Rename(path, fmt.Sprintf("%s.corrupt-%d", path, now.UnixNano())); err != nil {
			return state{}, err
		}
		return state{HubZone: fallback}, nil
	}
	s.prune(now)
	return s, nil
}

// save replaces a private file atomically; a failed write leaves the prior state intact.
func save(path string, s state) error {
	dir := filepath.Dir(path)
	if info, err := os.Lstat(dir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return errors.New("water state directory must be a real directory")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return errors.New("water state path must be a regular file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return pluginkit.WriteFileAtomic(path, b, 0o600)
}
