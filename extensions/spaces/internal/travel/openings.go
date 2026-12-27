package travel

import (
	"cmp"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

const (
	MaxOpeningDays     = 14
	MaxActivityMinutes = 24 * 60
	maxReviewExamples  = 12
)

var ErrActivity = errors.New("choose up to 14 trip dates, a valid zone and a duration from 1 to 1440 minutes, with a title for saving")

// ActivitySearch describes one local time window repeated on each selected
// date. Minutes is elapsed time, including any offset transition along the way.
type ActivitySearch struct {
	From      string `json:"from"`
	Through   string `json:"through,omitempty"`
	Zone      string `json:"zone,omitempty"`
	Earliest  string `json:"earliest,omitempty"`
	Latest    string `json:"latest,omitempty"`
	Preferred string `json:"preferred,omitempty"`
	Minutes   int    `json:"minutes"`
	Title     string `json:"title,omitempty"`
	Place     string `json:"place,omitempty"`
}

type OpeningDay struct {
	Date           string  `json:"date"`
	Problem        Problem `json:"problem,omitempty"`
	AllDay         int     `json:"all_day_blocks"`
	FreeMinutes    int     `json:"free_minutes"`
	LongestMinutes int     `json:"longest_minutes"`
	Matches        int     `json:"matches"`
}

type Opening struct {
	Date     string    `json:"date"`
	Opens    time.Time `json:"opens"`
	Closes   time.Time `json:"closes"`
	Start    time.Time `json:"start"`
	End      time.Time `json:"end"`
	Distance int       `json:"minutes_from_preference"`
	AfterID  string    `json:"after_plan_id,omitempty"`
	BeforeID string    `json:"before_plan_id,omitempty"`
	Preview  string    `json:"preview,omitempty"`
}

type OpeningReport struct {
	TripID     string         `json:"trip_id"`
	Search     ActivitySearch `json:"search"`
	Buffer     int            `json:"connection_min"`
	Parallel   int            `json:"parallel_plans"`
	Unresolved int            `json:"unresolved_plans"`
	ReviewIDs  []string       `json:"review_plan_ids,omitempty"`
	Days       []OpeningDay   `json:"days"`
	Matches    int            `json:"matches"`
	Options    []Opening      `json:"options"`
	Revision   string         `json:"revision"`
}

type ActivityReceipt struct {
	ID     string    `json:"plan_id"`
	TripID string    `json:"trip_id"`
	Title  string    `json:"title"`
	Start  time.Time `json:"start"`
	End    time.Time `json:"end"`
	Zone   string    `json:"zone"`
}

func validActivityLabel(s string, limit int) bool {
	return strings.TrimSpace(s) == s && utf8.ValidString(s) && utf8.RuneCountInString(s) <= limit &&
		strings.IndexFunc(s, unicode.IsControl) < 0
}

func (q *ActivitySearch) prepare(r Report) (time.Time, int, *time.Location, error) {
	q.Through = cmp.Or(q.Through, q.From)
	q.Earliest = cmp.Or(q.Earliest, "09:00")
	q.Latest = cmp.Or(q.Latest, "18:00")
	q.Zone = cmp.Or(q.Zone, r.Zone)
	loc, validZone := zone(q.Zone)
	first, a := civil(q.From)
	last, b := civil(q.Through)
	_, startOK := civil(r.Start)
	_, endOK := civil(r.End)
	if !validZone || !a || !b || !startOK || !endOK || q.From < r.Start || q.Through > r.End ||
		last.Before(first) || !last.Before(first.AddDate(0, 0, MaxOpeningDays)) ||
		q.Minutes < 1 || q.Minutes > MaxActivityMinutes || len(r.Warnings) != 0 ||
		!validActivityLabel(q.Title, kernel.MaxTitle) || !validActivityLabel(q.Place, kernel.MaxText) ||
		(q.Place != "" && q.Title == "") {
		return time.Time{}, 0, nil, ErrActivity
	}
	return first, int((last.Unix()-first.Unix())/86400) + 1, loc, nil
}

// Openings uses the same resolved instants and parallel-plan policy as the
// itinerary. A missing interval can span dates, so it blocks any promise of
// availability until the traveler repairs it or marks it as parallel.
func (t *Trip) Openings(q ActivitySearch) (OpeningReport, error) {
	if !t.Enabled() {
		return OpeningReport{}, ErrDisabled
	}
	r := t.Report()
	first, count, loc, err := q.prepare(r)
	if err != nil {
		return OpeningReport{}, err
	}
	if q.Place != "" {
		prop, ok := lookup(t.types["plan"], "place")
		if !ok || prop.Kind != kernel.KindText {
			return OpeningReport{}, ErrShape
		}
	}
	version := t.Revision()
	if version == "" {
		return OpeningReport{}, ErrStale
	}
	result := OpeningReport{TripID: r.ID, Search: q, Buffer: r.Buffer, Days: []OpeningDay{}, Options: []Opening{},
		Revision: digest("trip-openings-v1", version, q)}
	var occupied []occupiedPeriod
	dayBlocks := make([]int, count)
	padding := time.Duration(r.Buffer) * time.Minute
	for _, p := range r.Plans {
		switch {
		case p.AllowOverlap:
			result.Parallel++
		case p.TimeProblem != "":
			result.Unresolved++
			if len(result.ReviewIDs) < maxReviewExamples {
				result.ReviewIDs = append(result.ReviewIDs, p.ID)
			}
		case p.Timed():
			occupied = append(occupied, occupiedPeriod{start: p.Start.Add(-padding), end: p.End.Add(padding), first: p.ID, last: p.ID})
		default:
			// Calendar imports store both endpoints as inclusive dates.
			for i := range dayBlocks {
				day := first.AddDate(0, 0, i).Format(time.DateOnly)
				if day >= p.Date && day <= cmp.Or(p.EndDate, p.Date) {
					dayBlocks[i]++
				}
			}
		}
	}
	if result.Unresolved != 0 {
		return result, nil
	}
	occupied = combineOccupied(occupied)
	z := zones{q.Zone: loc}
	for i, blocks := range dayBlocks {
		day := OpeningDay{Date: first.AddDate(0, 0, i).Format(time.DateOnly), AllDay: blocks}
		if blocks == 0 {
			options := day.find(q, z, occupied)
			result.Options = append(result.Options, options...)
		}
		result.Days = append(result.Days, day)
	}
	slices.SortFunc(result.Options, func(a, b Opening) int {
		return cmp.Or(cmp.Compare(a.Distance, b.Distance), a.Start.Compare(b.Start), cmp.Compare(a.Date, b.Date))
	})
	result.Matches = len(result.Options)
	// Also bind page continuations to the actual resolved openings. A
	// timezone database update can change them without editing any plan.
	result.Revision = digest(result.Revision, result.Days, result.Options)
	for i := range result.Options {
		o := &result.Options[i]
		if q.Title != "" {
			o.Preview = digest("trip-activity-v1", result.Revision, *o)
		}
	}
	return result, nil
}

// AddActivity is called inside Storage.Update. Reopen from the supplied
// base even when this handle predates a write. The trip revision changes
// after insertion, so retrying an old proposal cannot add a duplicate.
func (t *Trip) AddActivity(b *kernel.Base, now time.Time, q ActivitySearch, preview string) (ActivityReceipt, error) {
	if preview == "" || q.Title == "" {
		return ActivityReceipt{}, errors.New("choose one titled opening and use its preview before saving")
	}
	sp, e, err := b.Find(t.record.ID)
	if err != nil || sp.ID != t.space.ID || e.Type != "trip" {
		return ActivityReceipt{}, ErrStale
	}
	current, err := Open(sp, e.ID)
	if err != nil {
		return ActivityReceipt{}, err
	}
	fresh, err := current.Openings(q)
	if err != nil {
		return ActivityReceipt{}, err
	}
	i := slices.IndexFunc(fresh.Options, func(o Opening) bool { return o.Preview == preview })
	if i < 0 {
		return ActivityReceipt{}, ErrStale
	}
	choice := fresh.Options[i]
	values, err := activityFields(choice, fresh.Search, e.ID)
	if err != nil {
		return ActivityReceipt{}, err
	}
	saved, err := sp.PutEntity(b, kernel.EntityInput{Type: "plan", Title: &q.Title, Values: values}, now)
	if err != nil {
		return ActivityReceipt{}, err
	}
	return ActivityReceipt{ID: saved.ID, TripID: e.ID, Title: saved.Title, Start: choice.Start, End: choice.End, Zone: fresh.Search.Zone}, nil
}
