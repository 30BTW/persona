package historyadapt

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/sdk/go/textfmt"
	"github.com/nwverse/persona/server/internal/localpath"
)

// The existing anchors-<source>.json holds a snapshot and year replacements.
// Read both unsplit years and their exact periods. Never derive a new range
// from the calendar: the installed program supplies both endpoints.
type searchPeriod struct {
	Since      time.Time `json:"since,omitzero"`
	Until      time.Time `json:"until,omitzero"`
	Local      bool      `json:"local,omitempty"`
	Cursor     string    `json:"cursor,omitempty"`
	Done       bool      `json:"done,omitempty"`
	Partial    bool      `json:"partial,omitempty"`
	Order      string    `json:"order,omitempty"`
	Descending bool      `json:"descending,omitempty"`
	Hits       int       `json:"hits,omitempty"`
	Pages      int       `json:"pages,omitempty"`
	CursorPeak int       `json:"cursor_peak,omitempty"`
	MinSeenAt  time.Time `json:"min_seen_at,omitzero"`
	MaxSeenAt  time.Time `json:"max_seen_at,omitzero"`
	ref        string
}

type searchYear struct {
	searchPeriod
	Year    int            `json:"year"`
	Split   bool           `json:"split,omitempty"`
	Periods []searchPeriod `json:"periods,omitempty"`
}

type searchRecord struct {
	Format    int                     `json:"format,omitempty"`
	V         int                     `json:"v,omitempty"`
	Source    string                  `json:"source,omitempty"`
	Years     []searchYear            `json:"years,omitempty"`
	LocalSeed *searchPeriod           `json:"local_seed,omitempty"`
	Since     time.Time               `json:"since,omitzero"`
	Done      bool                    `json:"done,omitempty"`
	UpdatedAt time.Time               `json:"updated_at"`
	Anchors   []history.HistoryAnchor `json:"anchors,omitempty"`
}

type searchProgress struct {
	path   string
	stamp  os.FileInfo
	years  map[int]searchYear
	seed   *searchPeriod
	since  time.Time
	legacy *[]history.HistoryAnchor
	valid  int64
}

func (s *boundSource) loadSearch(data string) error {
	j := &s.progress
	j.path = filepath.Join(data, "history", "anchors-"+textfmt.SafeID(s.config.Name)+".json")
	j.years = make(map[int]searchYear)
	file, err := os.Open(j.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()
	j.stamp, err = file.Stat()
	if err != nil {
		return err
	}
	d := json.NewDecoder(file)
	old := issuedSearch{source: s, positions: make(map[*boundChat]*history.PositionState)}
	for {
		var record searchRecord
		err := d.Decode(&record)
		if j.valid > 0 && (err == io.EOF || err == io.ErrUnexpectedEOF) {
			break
		}
		if err != nil {
			return err
		}
		if j.valid == 0 {
			if record.Source != s.config.Name || record.Format < 0 || record.Format > 1 {
				return errStep
			}
			if record.Format == 0 {
				// Preserve existing hits when upgrading the old whole-file snapshot.
				j.legacy = &record.Anchors
			}
		} else if record.V != 1 {
			return errStep
		}
		j.valid = d.InputOffset()
		if record.LocalSeed != nil {
			j.seed = record.LocalSeed
			j.seed.Local = true
		}
		if !record.Since.IsZero() {
			j.since = record.Since
		}
		for _, year := range record.Years {
			if len(year.Periods) == 0 {
				year.Periods = []searchPeriod{year.searchPeriod}
			}
			j.years[year.Year] = year
		}
		// Older drivers could persist a hit before updating that chat's
		// positions. Project it through the current listing before use.
		for _, hit := range record.Anchors {
			if _, err := old.observe(hit); err != nil {
				return err
			}
		}
	}
	old.remember()
	for c, ps := range old.positions {
		c.view.Positions = c.projectPositions(ps)
	}
	s.projectSearch()
	return nil
}

// A restored period keeps its file's year even after a time zone change.
func (j *searchProgress) find(since, until time.Time, local bool) (int, *searchPeriod) {
	if local && since.IsZero() {
		return 0, j.seed
	}
	for n, y := range j.years {
		for i := range y.Periods {
			p := &y.Periods[i]
			if p.Local == local && p.Since.Equal(since) && p.Until.Equal(until) {
				return n, p
			}
		}
	}
	return 0, nil
}

func (s *boundSource) projectSearch() {
	j := &s.progress
	s.view.Search = nil
	add := func(w *searchPeriod) {
		// Skip planned legacy periods until the source has been queried.
		if w.Cursor == "" && !w.Done && !w.Partial && w.Pages == 0 {
			return
		}
		v := stepSearch{Since: w.Since, Until: w.Until, Local: w.Local, Done: w.Done, Partial: w.Partial}
		if w.Descending {
			v.Order = "desc"
		} else if w.Order == "desc" || w.Order == "asc" {
			v.Order = w.Order
		}
		if !w.Done && !w.Partial && w.Cursor != "" {
			if w.ref == "" {
				w.ref = rand.Text()
			}
			v.Next = w.ref
		}
		s.view.Search = append(s.view.Search, v)
	}
	if j.seed != nil {
		add(j.seed)
	}
	for _, y := range j.years {
		for i := range y.Periods {
			add(&y.Periods[i])
		}
	}
	slices.SortFunc(s.view.Search, func(a, b stepSearch) int {
		if n := a.Since.Compare(b.Since); n != 0 {
			return n
		}
		return a.Until.Compare(b.Until)
	})
}

// The same writer lock that guards chat checkpoints guards this file.
// A second round must re-open after another writer advances the cursor.
func (j *searchProgress) check() error {
	stat, err := os.Stat(j.path)
	if errors.Is(err, os.ErrNotExist) && j.stamp == nil {
		return nil
	}
	if err != nil || j.stamp == nil || !os.SameFile(stat, j.stamp) || stat.Size() != j.stamp.Size() || !stat.ModTime().Equal(j.stamp.ModTime()) {
		return history.ErrHistoryNotApproved
	}
	return nil
}

func (s *boundSource) saveSearch(w searchPeriod, ref string, now time.Time, hits []history.HistoryAnchor) error {
	j := &s.progress
	w.ref = ref
	w.Descending = w.Order == "desc"
	record := searchRecord{V: 1, UpdatedAt: now}
	if w.Local && w.Since.IsZero() {
		j.seed = &w
	} else {
		n, old := j.find(w.Since, w.Until, w.Local)
		if old == nil {
			n = w.Since.In(s.zone).Year()
		}
		y := j.years[n]
		y.Year = n
		if old == nil {
			y.Periods = append(y.Periods, w)
		} else {
			old.Cursor, old.ref, old.Done, old.Partial = w.Cursor, w.ref, w.Done, w.Partial
			old.Order, old.Descending = w.Order, w.Descending
			old.Pages += w.Pages
		}
		if y.Since.IsZero() || w.Since.Before(y.Since) {
			y.Since = w.Since
		}
		if w.Until.After(y.Until) {
			y.Until = w.Until
		}
		y.Cursor, y.Done, y.Partial = "", true, false
		for _, p := range y.Periods {
			y.Done = y.Done && p.Done
			y.Partial = y.Partial || p.Partial
		}
		j.years[n] = y
		record.Years = []searchYear{y}
		if !w.Local && (j.since.IsZero() || w.Since.Before(j.since)) {
			j.since = w.Since
		}
	}
	record.Since, record.LocalSeed = j.since, j.seed
	if j.stamp == nil || j.legacy != nil {
		record.Format, record.V, record.Source = 1, 0, s.config.Name
		record.Years = nil
		for _, y := range j.years {
			record.Years = append(record.Years, y)
		}
		if j.legacy != nil {
			record.Anchors = *j.legacy
		}
	}
	record.Anchors = append(record.Anchors, hits...)
	if err := j.write(record); err != nil {
		return err
	}
	j.legacy = nil
	s.projectSearch()
	return nil
}

func (j *searchProgress) write(record searchRecord) error {
	b, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if record.Format == 1 {
		err = localpath.WriteAtomic(j.path, bytes.NewReader(append(b, '\n')))
	} else {
		f, e := os.OpenFile(j.path, os.O_WRONLY, 0600)
		if e != nil {
			return e
		}
		// Replace only the incomplete tail beyond the last decoded record.
		b = append(append([]byte{'\n'}, b...), '\n')
		if _, err = f.WriteAt(b, j.valid); err == nil {
			if end := j.valid + int64(len(b)); end < j.stamp.Size() {
				err = f.Truncate(end)
			}
		}
		if err == nil {
			err = f.Sync()
		}
		if e = f.Close(); err == nil {
			err = e
		}
	}
	if err != nil {
		return err
	}
	j.stamp, err = os.Stat(j.path)
	if err == nil {
		j.valid = j.stamp.Size() - 1
	}
	return err
}
