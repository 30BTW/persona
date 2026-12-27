package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"

	"time"
)

const coverageTool = "immich_album_coverage"

var errCoverage = errors.New("choose two different Immich albums and a valid local date range")

type coverageQuery struct {
	Section   string `json:"section,omitempty"`
	Offset    int    `json:"offset,omitempty"`
	Revision  string `json:"revision,omitempty"`
	Source    string `json:"source_album"`
	Selection string `json:"selection_album"`
	Zone      string `json:"time_zone,omitempty"`
	From      string `json:"from,omitempty"`
	Through   string `json:"through,omitempty"`
}

type membership struct {
	SourceOnly    int `json:"source_only"`
	Shared        int `json:"shared"`
	SelectionOnly int `json:"selection_only"`
}

type coverageDay struct {
	Date string `json:"date"`
	membership
}

type coverageSummary struct {
	DatesComplete bool `json:"dates_complete"`
	membership
	Unrepresented int `json:"unrepresented_days"`
	SourceDays    int `json:"source_days"`
	SelectedDays  int `json:"represented_source_days"`
	Undated       int `json:"undated"`
	Outside       int `json:"outside_dates"`
	Excluded      int `json:"excluded"`
}

type coverageReport struct {
	Section   string            `json:"section"`
	From      string            `json:"from,omitempty"`
	Through   string            `json:"through,omitempty"`
	Matches   int               `json:"matches"`
	Revision  string            `json:"revision,omitempty"`
	Next      int               `json:"next_offset,omitempty"`
	Source    coverageScan      `json:"source"`
	Selection coverageScan      `json:"selection"`
	Items     []assetDifference `json:"items,omitempty"`
	TimeZone  string            `json:"time_zone"`
	Verified  bool              `json:"verified"`
	Summary   *coverageSummary  `json:"summary,omitempty"`
	Days      []coverageDay     `json:"days,omitempty"`
}

type membershipSide string

const (
	onlySource    membershipSide = "source_only"
	inBoth        membershipSide = "shared"
	onlySelection membershipSide = "selection_only"
)

func (m *membership) include(side membershipSide) {
	switch side {
	case onlySource:
		m.SourceOnly++
	case inBoth:
		m.Shared++
	case onlySelection:
		m.SelectionOnly++
	}
}

func samePhoto(x, y timelineMedia) bool {
	return x.Kind == y.Kind && x.Visibility == y.Visibility && x.Captured == y.Captured && *x.Trashed == *y.Trashed && *x.Favorite == *y.Favorite
}

type coverageItem struct {
	media timelineMedia
	side  membershipSide
}

func pairAlbums(first, second timelineData) ([]coverageItem, error) {
	items := make([]coverageItem, 0, len(first.items)+len(second.items))
	positions := map[string]int{}
	for _, row := range first.items {
		positions[row.ID] = len(items)
		items = append(items, coverageItem{row, onlySource})
	}
	for _, row := range second.items {
		if i, ok := positions[row.ID]; ok {
			if !samePhoto(items[i].media, row) {
				return nil, errTimelineMoved
			}
			items[i].side = inBoth
		} else {
			items = append(items, coverageItem{row, onlySelection})
		}
	}
	return items, nil
}

func (a *app) coverage(ctx context.Context, c *client, q coverageQuery) (string, error) {
	loc, dates, err := timelineDates(timelineQuery{Zone: q.Zone, From: q.From, Through: q.Through})
	if err != nil {
		return "", errCoverage
	}
	first, second, err := a.readCoverageAlbums(ctx, c, q)
	if readErr := a.recordAlbumRead(ctx, c, err); readErr != nil {
		return "", readErr
	}
	report, err := compareAlbums(ctx, q, loc, dates, first, second)
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(report)
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if current, _, _ := a.snapshot(); current != c {
		return "", errTimelineMoved
	}
	return string(body), nil
}

func compareAlbums(ctx context.Context, q coverageQuery, loc *time.Location, dates []string, source, selected timelineData) (coverageReport, error) {
	r := coverageReport{TimeZone: q.Zone, Section: q.Section, From: q.From, Through: q.Through, Source: source.coverage(), Selection: selected.coverage()}
	if !r.Source.Complete || !r.Selection.Complete {
		if q.Offset != 0 || q.Revision != "" {
			return coverageReport{}, errTimelineMoved
		}
		return r, nil
	}
	rows, err := pairAlbums(source, selected)
	if err != nil {
		return coverageReport{}, err
	}
	r.Verified = true
	count := &coverageSummary{}
	r.Summary = count
	byDate := map[string]*coverageDay{}
	for _, date := range dates {
		byDate[date] = &coverageDay{Date: date}
	}
	for _, item := range rows {
		if err := ctx.Err(); err != nil {
			return coverageReport{}, err
		}
		m := item.media
		if *m.Trashed || m.Visibility != "timeline" || m.Kind != "IMAGE" && m.Kind != "VIDEO" {
			count.Excluded++
			continue
		}
		instant, err := time.Parse(time.RFC3339Nano, m.Captured)
		if err != nil || instant.IsZero() {
			count.Undated++
			continue
		}
		day := instant.In(loc).Format(time.DateOnly)
		if q.From != "" && (day < q.From || day > q.Through) {
			count.Outside++
			continue
		}
		if byDate[day] == nil {
			byDate[day] = &coverageDay{Date: day}
		}
		byDate[day].include(item.side)
		count.include(item.side)
		if string(item.side) == q.Section {
			r.Items = append(r.Items, assetDifference{ID: m.ID, Date: day, Kind: m.Kind, Favorite: *m.Favorite})
		}
	}
	for _, day := range byDate {
		if day.Shared+day.SourceOnly > 0 {
			count.SourceDays++
			if day.Shared == 0 {
				count.Unrepresented++
			} else {
				count.SelectedDays++
			}
		}
		r.Days = append(r.Days, *day)
	}
	slices.SortFunc(r.Days, func(a, b coverageDay) int { return cmp.Compare(a.Date, b.Date) })
	count.DatesComplete = count.Undated == 0 && count.Excluded == 0
	if err := r.page(q, source, selected); err != nil {
		return coverageReport{}, err
	}
	return r, nil
}

// Record one terminal status for the two scans and source recheck.
// A later page failure must not look like an earlier success.
func (a *app) readCoverageAlbums(ctx context.Context, c *client, q coverageQuery) (timelineData, timelineData, error) {
	first, err := a.timelineData(ctx, c, q.Source)
	if err != nil {
		return timelineData{}, timelineData{}, err
	}
	second, err := a.timelineData(ctx, c, q.Selection)
	if err != nil {
		return timelineData{}, timelineData{}, err
	}
	// The source can change while the selection's pages are being read.
	latest, err := a.timelineVersion(ctx, c, q.Source)
	if err != nil {
		return timelineData{}, timelineData{}, err
	}
	if first.version.Updated != latest.Updated || *first.version.Size != *latest.Size {
		return timelineData{}, timelineData{}, errTimelineMoved
	}
	return first, second, nil
}
