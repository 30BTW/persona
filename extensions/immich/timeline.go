package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
)

const (
	timelineTool      = "immich_timeline"
	maxTimelinePages  = 12
	maxTimelineDays   = 366
	maxTimelineCursor = 4096
)

var (
	errTimelineArgs  = errors.New("check the album, time zone and local dates for the timeline")
	errTimelineData  = errors.New("Immich returned incomplete album metadata")
	errTimelineMoved = errors.New("the album or connection changed, start a new timeline")
)

type timelineQuery struct {
	Shortlist int    `json:"shortlist,omitempty"`
	Section   string `json:"section,omitempty"`
	Offset    int    `json:"offset,omitempty"`
	Revision  string `json:"revision,omitempty"`
	Album     string `json:"album_id"`
	Zone      string `json:"time_zone,omitempty"`
	From      string `json:"from,omitempty"`
	Through   string `json:"through,omitempty"`
	Gap       int    `json:"gap_minutes,omitempty"`
}

type albumVersion struct {
	ID      string `json:"id"`
	Size    *int   `json:"assetCount"`
	Updated string `json:"updatedAt"`
}

// Limit the projection at the transport boundary. Location, EXIF, people,
// filenames, descriptions and paths are never used to select or rank media.
type timelineMedia struct {
	ID         string `json:"id"`
	Kind       string `json:"type"`
	Captured   string `json:"fileCreatedAt"`
	Favorite   *bool  `json:"isFavorite"`
	Trashed    *bool  `json:"isTrashed"`
	Visibility string `json:"visibility"`
}

type timelineResponse struct {
	Assets struct {
		Items timelineBatch `json:"items"`
		Next  *string       `json:"nextCursor"`
	} `json:"assets"`
}

type timelineData struct {
	version    albumVersion
	items      []timelineMedia
	duplicates int
	limited    bool
	pages      int
}

func (a *app) timelineVersion(ctx context.Context, c *client, id string) (albumVersion, error) {
	if live, _, _ := a.snapshot(); live != c {
		return albumVersion{}, errTimelineMoved
	}
	var v albumVersion
	if err := c.do(ctx, http.MethodGet, "/albums/"+id, nil, &v); err != nil {
		return albumVersion{}, err
	}
	if live, _, _ := a.snapshot(); live != c {
		return albumVersion{}, errTimelineMoved
	}
	if !strings.EqualFold(v.ID, id) || v.Size == nil || *v.Size < 0 || len(v.Updated) > 64 {
		return albumVersion{}, errTimelineData
	}
	return v, nil
}

func (a *app) timelineData(ctx context.Context, c *client, id string) (timelineData, error) {
	v, err := a.timelineVersion(ctx, c, id)
	if err != nil {
		return timelineData{}, err
	}
	data := timelineData{version: v}
	next := ""
	seen := map[string]timelineMedia{}
	cursors := map[string]bool{}
	for page := 0; page < maxTimelinePages; page++ {
		body := albumSearchBody(id, albumAssetsMost, next)
		var batch timelineResponse
		if err := c.do(ctx, http.MethodPost, "/search/metadata", body, &batch); err != nil {
			return timelineData{}, err
		}
		if live, _, _ := a.snapshot(); live != c {
			return timelineData{}, errTimelineMoved
		}
		rows := batch.Assets.Items
		if rows == nil || len(rows) > albumAssetsMost {
			return timelineData{}, errTimelineData
		}
		data.pages++
		for _, m := range rows {
			if !validTimelineItem(m) {
				return timelineData{}, errTimelineData
			}
			m.ID = strings.ToLower(m.ID)
			if old, ok := seen[m.ID]; ok {
				if !samePhoto(old, m) {
					return timelineData{}, errTimelineMoved
				}
				data.duplicates++
				continue
			}
			seen[m.ID] = m
			data.items = append(data.items, m)
		}
		cursor := batch.Assets.Next
		if cursor == nil || *cursor == "" {
			break
		}
		if len(*cursor) > maxTimelineCursor || len(rows) == 0 || cursors[*cursor] {
			return timelineData{}, errTimelineData
		}
		cursors[*cursor] = true
		if page+1 == maxTimelinePages {
			data.limited = true
		}
		next = *cursor
	}
	latest, err := a.timelineVersion(ctx, c, id)
	if err != nil {
		return timelineData{}, err
	}
	if *latest.Size != *v.Size || latest.Updated != v.Updated {
		return timelineData{}, errTimelineMoved
	}
	return data, nil
}

func (a *app) timeline(ctx context.Context, c *client, in timelineQuery) (string, error) {
	loc, dates, err := timelineDates(in)
	if err != nil {
		return "", err
	}
	data, err := a.timelineData(ctx, c, in.Album)
	a.record(c, err)
	if err != nil {
		return "", err
	}
	report, err := buildTimeline(ctx, data, in, loc, dates)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(report)
	if err != nil {
		return "", err
	}
	if live, _, _ := a.snapshot(); live != c {
		return "", errTimelineMoved
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return string(raw), nil
}

type timelineCounts struct {
	Images    int `json:"images"`
	Videos    int `json:"videos"`
	Favorites int `json:"favorites"`
	Groups    int `json:"groups"`
}

type timelineSummary struct {
	Reported     int  `json:"album_size"`
	Unique       int  `json:"unique_metadata_records"`
	Duplicates   int  `json:"duplicates"`
	Pages        int  `json:"metadata_pages"`
	Limited      bool `json:"page_limit_reached"`
	Complete     bool `json:"complete"`
	GapsReliable bool `json:"gaps_reliable"`
	EmptyDays    int  `json:"empty_days"`
	timelineCounts
	Undated  int `json:"undated"`
	Excluded int `json:"excluded"`
	Outside  int `json:"outside_dates"`
}

type timelineDay struct {
	timelineCounts
	Date  string `json:"date"`
	First string `json:"first,omitempty"`
	Last  string `json:"last,omitempty"`
}

type timelineReport struct {
	Picks    []reviewPick    `json:"shortlist,omitempty"`
	Groups   []timeGroup     `json:"groups,omitempty"`
	Matches  int             `json:"matches"`
	Revision string          `json:"revision"`
	Next     int             `json:"next_offset,omitempty"`
	Section  string          `json:"section"`
	From     string          `json:"from,omitempty"`
	Through  string          `json:"through,omitempty"`
	TimeZone string          `json:"time_zone"`
	Gap      int             `json:"gap_minutes"`
	Summary  timelineSummary `json:"summary"`
	Days     []timelineDay   `json:"days,omitempty"`
}

type capture struct {
	id, kind string
	at       time.Time
	favorite bool
}

func buildTimeline(ctx context.Context, data timelineData, q timelineQuery, loc *time.Location, dates []string) (timelineReport, error) {
	result := timelineReport{TimeZone: q.Zone, Gap: q.Gap, Days: []timelineDay{}}
	scan := data.coverage()
	result.Summary = timelineSummary{Reported: scan.Reported, Unique: scan.Unique, Pages: scan.Pages, Duplicates: scan.Duplicates, Limited: data.limited, Complete: scan.Complete}
	byDate := map[string][]capture{}
	for _, day := range dates {
		byDate[day] = nil
	}
	for _, m := range data.items {
		if err := ctx.Err(); err != nil {
			return timelineReport{}, err
		}
		if !validAssetID(m.ID) || m.Favorite == nil || m.Trashed == nil {
			return timelineReport{}, errTimelineData
		}
		if *m.Trashed || m.Visibility != "timeline" || m.Kind != "IMAGE" && m.Kind != "VIDEO" {
			result.Summary.Excluded++
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, m.Captured)
		if err != nil || at.IsZero() {
			result.Summary.Undated++
			continue
		}
		local := at.In(loc)
		day := local.Format(time.DateOnly)
		if q.From != "" && (day < q.From || day > q.Through) {
			result.Summary.Outside++
			continue
		}
		byDate[day] = append(byDate[day], capture{m.ID, m.Kind, local, *m.Favorite})
	}
	var keys []string
	for day := range byDate {
		keys = append(keys, day)
	}
	slices.Sort(keys)
	var candidates [][]candidateGroup
	for _, date := range keys {
		day := timelineDay{Date: date}
		rows := byDate[date]
		slices.SortFunc(rows, func(a, b capture) int { return cmp.Or(a.at.Compare(b.at), cmp.Compare(a.id, b.id)) })
		groups := timeGroups(date, rows, q.Gap)
		if len(groups) > 0 {
			day.First = groups[0].group.First
			day.Last = groups[len(groups)-1].group.Last
			candidates = append(candidates, groups)
		}
		day.Groups = len(groups)
		for _, entry := range groups {
			g := entry.group
			day.Images += g.Images
			day.Videos += g.Videos
			day.Favorites += g.Favorites
			result.Groups = append(result.Groups, g)
		}
		result.Summary.Images += day.Images
		result.Summary.Videos += day.Videos
		result.Summary.Favorites += day.Favorites
		result.Summary.Groups += day.Groups
		if len(rows) == 0 {
			result.Summary.EmptyDays++
		}
		result.Days = append(result.Days, day)
	}
	result.Summary.GapsReliable = q.From != "" && result.Summary.Complete && result.Summary.Undated == 0 && result.Summary.Excluded == 0
	result.Picks = selectTimeline(candidates, q.Shortlist)
	if err := result.page(data, q); err != nil {
		return timelineReport{}, err
	}
	return result, nil
}

// The existing client bounds the response bytes. Reject ambiguous nested
// keys before decoding the narrow timeline projection.
func (r *timelineResponse) UnmarshalJSON(raw []byte) error {
	if checkStrictJSONObject(raw, maxResponseBytes, true, false) != nil {
		return errTimelineData
	}
	type wire timelineResponse
	return json.Unmarshal(raw, (*wire)(r))
}

func (v *albumVersion) UnmarshalJSON(raw []byte) error {
	if checkStrictJSONObject(raw, maxResponseBytes, true, false) != nil {
		return errTimelineData
	}
	type wire albumVersion
	return json.Unmarshal(raw, (*wire)(v))
}

// Bound the number of structs before allocating them. The transport's
// byte limit alone can still admit many thousands of tiny JSON objects.
type timelineBatch []timelineMedia

func (b *timelineBatch) UnmarshalJSON(raw []byte) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	if first, err := d.Token(); err != nil || first != json.Delim('[') {
		return errTimelineData
	}
	items := make(timelineBatch, 0, albumAssetsMost)
	for d.More() {
		if len(items) >= albumAssetsMost {
			return errTimelineData
		}
		var row timelineMedia
		if err := d.Decode(&row); err != nil {
			return errTimelineData
		}
		items = append(items, row)
	}
	if end, err := d.Token(); err != nil || end != json.Delim(']') {
		return errTimelineData
	}
	*b = items
	return nil
}

func validTimelineItem(m timelineMedia) bool {
	return validAssetID(m.ID) && m.Favorite != nil && m.Trashed != nil && len(m.Visibility) <= 64 && len(m.Kind) <= 32 && len(m.Captured) <= 64
}

func albumSearchBody(id string, size int, cursor string) map[string]any {
	body := map[string]any{"size": size, "withPeople": false, "withExif": false,
		"orderBy": map[string]string{"field": "fileCreatedAt", "direction": "desc"},
		"filter":  map[string]any{"albumIds": map[string][]string{"any": {id}}}}
	if cursor != "" {
		body["cursor"] = cursor
	}
	return body
}
