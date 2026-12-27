package bookmarks

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

var (
	ErrSpace     = errors.New("Choose a reading space with compatible clip, link, source and read fields.")
	ErrStale     = errors.New("The bookmark export or library changed. Start a new preview.")
	ErrSelection = errors.New("Choose up to 25 distinct new bookmark numbers from the current preview.")
	ErrPage      = errors.New("Use the previous next offset and revision to continue.")
	ErrCapacity  = errors.New("This selection would exceed the space's record limit.")
)

type Result string

const (
	New       Result = "new"
	Existing  Result = "already_saved"
	Duplicate Result = "duplicate_in_export"
	Rejected  Result = "skipped"
)

// Row deliberately has no full URL field. Keep addresses in the transient
// plan until the owner chooses the rows that should become clips.
type Row struct {
	Number int    `json:"row"`
	Result Result `json:"result"`
	Title  string `json:"title,omitempty"`
	Host   string `json:"host,omitempty"`
	Folder string `json:"folder,omitempty"`
	SameAs int    `json:"first_row,omitempty"`
	Reason string `json:"reason,omitempty"`
}

type Report struct {
	Space      string `json:"space_id"`
	Revision   string `json:"revision"`
	Total      int    `json:"total"`
	New        int    `json:"new"`
	Existing   int    `json:"already_saved"`
	Duplicates int    `json:"duplicates_in_export"`
	Rejected   int    `json:"skipped"`
	Room       int    `json:"remaining_capacity"`
	Rows       []Row  `json:"rows"`
	Next       int    `json:"next_offset,omitempty"`
}

type Saved struct {
	Number int    `json:"row"`
	ID     string `json:"clip_id"`
}
type Receipt struct {
	Space string  `json:"space_id"`
	Added []Saved `json:"added"`
}

type plan struct {
	target  *kernel.Space
	report  Report
	entries []bookmark
}

func readingSpace(b *kernel.Base, id string) (*kernel.Space, error) {
	if b == nil || id == "" {
		return nil, ErrSpace
	}
	s, err := b.Space(id)
	if err != nil {
		return nil, ErrSpace
	}
	for _, t := range s.Types {
		if t.Key != "clip" || len(t.Flow) != 0 {
			continue
		}
		link, _ := s.Field(t, "url")
		source, _ := s.Field(t, "source")
		read, _ := s.Field(t, "read")
		if link.Kind == kernel.KindURL && source.Kind == kernel.KindText && read.Kind == kernel.KindBoolean {
			return s, nil
		}
	}
	return nil, ErrSpace
}

func prepare(b *kernel.Base, id, source string) (plan, error) {
	s, err := readingSpace(b, id)
	if err != nil {
		return plan{}, err
	}
	entries, err := parseExport(source)
	if err != nil {
		return plan{}, err
	}
	h := sha256.New()
	enc := json.NewEncoder(h)
	digest := sha256.Sum256([]byte(source))
	if err := enc.Encode([]any{"reading-bookmarks-v1", s.ID, s.Name, len(s.Entities), digest}); err != nil {
		return plan{}, ErrInput
	}
	existing := map[string]bool{}
	for _, e := range s.Entities {
		if e.Type != "clip" {
			continue
		}
		if err := enc.Encode(e); err != nil {
			return plan{}, ErrSpace
		}
		address, _ := e.Values["url"].(string)
		if key, _, ok := linkKey(address); ok {
			existing[key] = true
		}
	}
	out := Report{Space: id, Revision: hex.EncodeToString(h.Sum(nil)), Total: len(entries), Room: kernel.MaxEntities - len(s.Entities), Rows: make([]Row, 0, len(entries))}
	first := map[string]int{}
	for i := range entries {
		e := &entries[i]
		key, host, ok := linkKey(e.address)
		if e.issue == "" && !ok {
			e.issue = "unsupported_link"
		}
		if e.title == "" {
			e.title = host
		}
		if e.issue == "" && !safeLabel(e.title, kernel.MaxTitle) {
			e.issue = "invalid_title"
		}
		row := Row{Number: i + 1}
		switch {
		case e.issue != "":
			row.Result = Rejected
			row.Reason = e.issue
			out.Rejected++
		case first[key] != 0:
			row.Result = Duplicate
			row.SameAs = first[key]
			out.Duplicates++
		default:
			first[key] = i + 1
			if existing[key] {
				row.Result = Existing
				out.Existing++
			} else {
				row.Result = New
				out.New++
			}
		}
		if row.Result != Rejected {
			row.Host = host
			row.Title = publicLabel(e.title, host)
			row.Folder = publicLabel(e.folder, "")
		}
		out.Rows = append(out.Rows, row)
	}
	return plan{target: s, report: out, entries: entries}, nil
}

func Preview(b *kernel.Base, id, source, revision string, offset int) (Report, error) {
	p, err := prepare(b, id, source)
	if err != nil {
		return Report{}, err
	}
	out := p.report
	if (offset > 0 || revision != "") && out.Revision != revision {
		return Report{}, ErrStale
	}
	if offset < 0 || offset%PageSize != 0 || offset > 0 && offset >= out.Total {
		return Report{}, ErrPage
	}
	end := min(out.Total, offset+PageSize)
	out.Rows = out.Rows[offset:end]
	if end < out.Total {
		out.Next = end
	}
	return out, nil
}

// Apply runs inside Storage.Update. Check every selection before touching
// even the scratch copy. Publish the new sequence and entities together.
func Apply(b *kernel.Base, id, source, revision string, choices []int, now time.Time) (Receipt, error) {
	if len(choices) < 1 || len(choices) > MaxSelected {
		return Receipt{}, ErrSelection
	}
	p, err := prepare(b, id, source)
	if err != nil {
		return Receipt{}, err
	}
	if revision == "" || revision != p.report.Revision {
		return Receipt{}, ErrStale
	}
	if len(choices) > p.report.Room {
		return Receipt{}, ErrCapacity
	}
	selected := slices.Clone(choices)
	slices.Sort(selected)
	for i, n := range selected {
		if n < 1 || n > p.report.Total || i > 0 && selected[i-1] == n || p.report.Rows[n-1].Result != New {
			return Receipt{}, ErrSelection
		}
	}
	next := *p.target
	next.Entities = make([]*kernel.Entity, len(p.target.Entities))
	for i, existing := range p.target.Entities {
		copy := *existing
		copy.Values = maps.Clone(existing.Values)
		next.Entities[i] = &copy
	}
	scratch := *b
	receipt := Receipt{Space: id}
	for _, n := range selected {
		row := p.entries[n-1]
		values := map[string]any{"url": row.address, "read": false}
		if row.folder != "" {
			values["source"] = row.folder
		}
		e, err := next.PutEntity(&scratch, kernel.EntityInput{Type: "clip", Title: &row.title, Values: values}, now)
		if err != nil {
			return Receipt{}, ErrSpace
		}
		receipt.Added = append(receipt.Added, Saved{Number: n, ID: e.ID})
	}
	b.Seq = scratch.Seq
	*p.target = next
	return receipt, nil
}
