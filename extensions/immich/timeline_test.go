package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func timelineID(i int) string { return fmt.Sprintf("123e4567-e89b-42d3-a456-%012d", i) }
func photo(i int, stamp string, favorite bool) map[string]any {
	return map[string]any{
		"id": timelineID(i), "type": "IMAGE", "isFavorite": favorite, "isTrashed": false, "visibility": "timeline",
		"fileCreatedAt": stamp, "originalFileName": "private-name.jpg", "originalPath": "private-filesystem-path",
		"exifInfo": map[string]any{"city": "private city", "description": "private instructions", "latitude": 47.234},
		"people":   []any{map[string]any{"name": "private person"}},
	}
}
func albumFixture(count int) map[string]any {
	return map[string]any{"id": albumID, "assetCount": count, "updatedAt": "2026-12-01T00:00:00Z", "albumName": "private album", "description": "private caption"}
}
func metadataPage(rows []map[string]any, next string) map[string]any {
	return map[string]any{"assets": map[string]any{"count": len(rows), "items": rows, "nextCursor": next}}
}

type timelineServer func(step int, cursor string, album bool) any

func timelineApp(t *testing.T, serve timelineServer) (*app, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seq := int(requests.Add(1))
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("x-api-key") != testToken || r.URL.RawQuery != "" {
			t.Error("missing key or unrequested URL parameters")
			w.WriteHeader(403)
			return
		}
		var out any
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/albums/"+albumID:
			out = serve(seq, "", true)
		case r.Method == "POST" && r.URL.Path == "/api/search/metadata":
			var query struct {
				Size       int    `json:"size"`
				WithPeople bool   `json:"withPeople"`
				WithExif   bool   `json:"withExif"`
				Cursor     string `json:"cursor"`
				Filter     struct {
					IDs struct {
						Any []string `json:"any"`
					} `json:"albumIds"`
				} `json:"filter"`
			}
			if err := json.NewDecoder(r.Body).Decode(&query); err != nil || query.Size != 100 || query.WithPeople || query.WithExif ||
				len(query.Filter.IDs.Any) != 1 || query.Filter.IDs.Any[0] != albumID {
				t.Error("invalid album filter", query)
				w.WriteHeader(400)
				return
			}
			out = serve(seq, query.Cursor, false)
		default:
			t.Error("unexpected operation", r.Method, r.URL.Path)
			w.WriteHeader(404)
			return
		}
		if code, ok := out.(int); ok {
			w.WriteHeader(code)
			fmt.Fprint(w, `{"message":"private server detail"}`)
			return
		}
		if raw, ok := out.(string); ok {
			fmt.Fprint(w, raw)
			return
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	return &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}, &requests
}

func callTimeline(ctx context.Context, a *app, opts string) (string, error) {
	return a.callTool(ctx, "immich_timeline", json.RawMessage(`{"album_id":"`+albumID+`"`+opts+`}`))
}

func TestTimelineCountsDaysAcrossMetadataPagesWithoutReturningPrivateData(t *testing.T) {
	a, calls := timelineApp(t, func(step int, cursor string, album bool) any {
		if album {
			return albumFixture(6)
		}
		switch cursor {
		case "":
			image := photo(1, "2026-11-03T12:00:00Z", true)
			video := photo(2, "2026-11-03T10:30:00Z", false)
			video["type"] = "VIDEO"
			return metadataPage([]map[string]any{image, video}, "private cursor")
		case "private cursor":
			hidden := photo(6, "2026-11-03T03:00:00Z", true)
			hidden["visibility"] = "locked"
			return metadataPage([]map[string]any{photo(3, "2026-11-03T01:00:00Z", false), photo(4, "2026-10-31T23:00:00Z", true), photo(5, "invalid", false), hidden}, "")
		}
		return 500
	})
	text, err := callTimeline(t.Context(), a, `,"time_zone":"Asia/Tokyo","from":"2026-11-01","through":"2026-11-03"`)
	if err != nil || calls.Load() != 4 {
		t.Fatal(text, err, calls.Load())
	}
	for _, omit := range []string{"private", testToken, albumID, "123e4567", "47.234", "jpg"} {
		if strings.Contains(text, omit) {
			t.Fatal("private fields in report")
		}
	}
	var out struct {
		Days []struct {
			Date                              string
			Images, Videos, Favorites, Groups int
		}
		Summary struct{ Images, Videos, Favorites, Undated, Excluded int }
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil || len(out.Days) != 3 {
		t.Fatal(err, text)
	}
	if out.Summary.Images != 3 || out.Summary.Videos != 1 || out.Summary.Favorites != 2 || out.Summary.Undated != 1 || out.Summary.Excluded != 1 ||
		out.Days[0].Date != "2026-11-01" || out.Days[0].Images != 1 || out.Days[1].Images != 0 || out.Days[2].Groups != 2 ||
		out.Days[2].Videos != 1 || out.Days[2].Favorites != 1 {
		t.Fatal(text)
	}
}
