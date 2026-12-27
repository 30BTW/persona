package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestTimelineCoverageConservesAlbumCountsAcrossCalendarAndFilters(t *testing.T) {
	rows := []map[string]any{
		photo(1, "2028-02-28T22:00:00Z", false),
		photo(2, "2028-02-29T00:30:00Z", true),
		photo(3, "2028-02-29T12:00:00Z", true),
		photo(4, "2028-03-01T00:00:00Z", false),
		photo(5, "", false), photo(6, "2028-02-29T08:00:00Z", true),
	}
	rows[5]["type"] = "AUDIO"
	a := albumTimelineFixture(t, rows)
	got := timelineRead(t, a, `,"from":"2028-02-29","through":"2028-02-29","shortlist":1`)
	s := got.Summary
	if s.Reported != 6 || s.Unique != 6 || s.Outside != 2 || s.Undated != 1 || s.Excluded != 1 || s.Images != 2 || s.Groups != 2 || len(got.Picks) != 1 || !got.Picks[0].Favorite {
		t.Fatal(got)
	}
	if s.Outside+s.Excluded+s.Undated+s.Images+s.Videos != s.Unique || s.GapsReliable {
		t.Fatal(s)
	}
	if got.TimeZone != "UTC" || got.Picks[0].At != "2028-02-29T00:30:00Z" {
		t.Fatal(got.Picks)
	}
}

func TestTimelineSelectionStaysBoundedAndDoesNotScorePictures(t *testing.T) {
	var rows []map[string]any
	for i := range 51 {
		when := time.Date(2028, 1, 1+i, 12, 0, 0, 0, time.UTC)
		rows = append(rows, photo(i+1, when.Format(time.RFC3339), i%2 == 1))
	}
	a := albumTimelineFixture(t, rows)
	report := timelineRead(t, a, `,"shortlist":24`)
	if len(report.Picks) != 24 || report.Picks[0].ID != timelineID(1) || report.Picks[23].ID != timelineID(51) {
		t.Fatal(report.Picks)
	}
	ids := map[string]bool{}
	for _, p := range report.Picks {
		if ids[p.ID] {
			t.Fatal("duplicate")
		}
		ids[p.ID] = true
	}
	single := timelineRead(t, a, `,"shortlist":1`)
	if len(single.Picks) != 1 || single.Picks[0].ID != timelineID(26) {
		t.Fatal(single)
	}
	request := fmt.Sprintf(`,"shortlist":24,"offset":%d,"revision":%q`, report.Next, report.Revision)
	page := timelineRead(t, a, request)
	if len(page.Picks) != len(report.Picks) || page.Picks[0] != report.Picks[0] || page.Summary != report.Summary {
		t.Fatal("page changed global selection")
	}
	text, _ := json.Marshal(report)
	if strings.Contains(string(text), "private") || len(text) > 16000 {
		t.Fatal("large or sensitive report")
	}
}

func TestTimelineDoesNotInventSkippedCivilDates(t *testing.T) {
	a := albumTimelineFixture(t, []map[string]any{photo(3, "2011-12-31T18:00:00+14:00", false)})
	r := timelineRead(t, a, `,"time_zone":"Pacific/Apia","from":"2011-12-29","through":"2011-12-31"`)
	if r.Summary.EmptyDays != 1 || len(r.Days) != 2 || r.Days[1].Date != "2011-12-31" {
		t.Fatal(r)
	}
}

func TestTimelineRejectsExcessElementsWhileDecoding(t *testing.T) {
	var page timelineResponse
	oversized := `{"assets":{"items":[` + strings.Repeat(`{},`, albumAssetsMost) + `{}]}}`
	if err := json.Unmarshal([]byte(oversized), &page); err == nil || len(page.Assets.Items) > albumAssetsMost {
		t.Fatal("oversized records were decoded into an unrestricted array")
	}
}

func TestTimelineMetadataFailureNeverExposesProviderDetails(t *testing.T) {
	for _, code := range []int{401, 403, 404, 429, 502} {
		a, _ := timelineApp(t, func(step int, cursor string, album bool) any {
			if album {
				return albumFixture(1)
			}
			return code
		})
		if out, err := callTimeline(t.Context(), a, ""); err == nil || out != "" || strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), albumID) {
			t.Fatal(code, err)
		}
	}
}

func TestTimelineDecodesOneMaximumBatchAndAnEmptyPage(t *testing.T) {
	for _, size := range []int{0, 1, albumAssetsMost} {
		media := make([]map[string]any, size)
		for i := range media {
			media[i] = photo(i+1, "2028-02-29T12:30:00Z", true)
		}
		current := timelineRead(t, albumTimelineFixture(t, media), `,"time_zone":"Asia/Shanghai"`)
		if current.Summary.Images != size || current.Summary.Favorites != size || current.Summary.Unique != size || !current.Summary.Complete {
			t.Fatal(current.Summary)
		}
	}
}
