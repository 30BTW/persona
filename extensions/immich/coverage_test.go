package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

const selectionID = "323e4567-e89b-42d3-a456-426614174000"

type albumRead func(sequence int, album string, cursor string, metadata bool) any

func coverageFixture(t *testing.T, reply albumRead) (*app, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(calls.Add(1))
		var id, cursor string
		details := false
		if r.Header.Get("x-api-key") != testToken {
			t.Error("unexpected connection")
			w.WriteHeader(403)
			return
		}
		switch {
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/api/albums/"):
			id = strings.TrimPrefix(r.URL.Path, "/api/albums/")
			details = true
		case r.Method == "POST" && r.URL.Path == "/api/search/metadata":
			var in struct {
				Filter struct {
					Albums struct {
						Any []string `json:"any"`
					} `json:"albumIds"`
				} `json:"filter"`
				Cursor string `json:"cursor"`
				Size   int    `json:"size"`
				People bool   `json:"withPeople"`
				Exif   bool   `json:"withExif"`
			}
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil || len(in.Filter.Albums.Any) != 1 || in.People || in.Exif || in.Size != albumAssetsMost {
				t.Error("unexpected search", err)
				w.WriteHeader(400)
				return
			}
			id, cursor = in.Filter.Albums.Any[0], in.Cursor
		default:
			t.Errorf("unexpected endpoint %s %s", r.Method, r.URL.Path)
			w.WriteHeader(500)
			return
		}
		if id != albumID && id != selectionID {
			t.Error("invalid album request")
			w.WriteHeader(400)
			return
		}
		data := reply(n, id, cursor, details)
		if code, ok := data.(int); ok {
			w.WriteHeader(code)
			fmt.Fprint(w, `{"message":"private provider detail"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(data)
	}))
	t.Cleanup(server.Close)
	return &app{client: newClient(server.URL, testToken), receipts: newWriteStore("")}, &calls
}

func coverageArgs(options string) json.RawMessage {
	return json.RawMessage(`{"source_album":"` + albumID + `","selection_album":"` + selectionID + `"` + options + `}`)
}

func coverageData(sources, selected []map[string]any) albumRead {
	return func(_ int, id, cursor string, details bool) any {
		rows := sources
		if id == selectionID {
			rows = selected
		}
		if details {
			data := albumFixture(len(rows))
			data["id"] = id
			return data
		}
		return metadataPage(rows, "")
	}
}

func TestCoverageMatchesIDsAndUsesOneCalendar(t *testing.T) {
	source := []map[string]any{
		photo(1, "2028-02-28T14:59:00Z", false),
		photo(2, "2028-02-28T15:01:00Z", true),
		photo(3, "2028-02-29T12:00:00Z", false),
		photo(4, "2028-02-29T16:01:00Z", false),
	}
	source[2]["type"] = "VIDEO"
	picked := []map[string]any{source[2], source[1], photo(5, "2028-02-28T14:59:00Z", false)}
	a, calls := coverageFixture(t, coverageData(source, picked))
	text, err := a.callTool(t.Context(), "immich_album_coverage", coverageArgs(`,"time_zone":"Asia/Tokyo"`))
	if err != nil {
		t.Fatal(err)
	}
	if n := calls.Load(); n < 7 || n > 8 {
		t.Fatal("expected a second read of the first album after comparing", n)
	}
	for _, secret := range []string{albumID, selectionID, "123e4567", "private", "47.234", testToken, ".jpg"} {
		if strings.Contains(text, secret) {
			t.Fatal("private data in summary")
		}
	}
	var r struct {
		Verified bool
		Summary  struct {
			SourceOnly    int `json:"source_only"`
			Shared        int
			SelectionOnly int `json:"selection_only"`
			Unrepresented int `json:"unrepresented_days"`
		}
		Days []struct {
			Date          string
			Shared        int
			SourceOnly    int `json:"source_only"`
			SelectionOnly int `json:"selection_only"`
		}
	}
	if err := json.Unmarshal([]byte(text), &r); err != nil || !r.Verified || r.Summary.SourceOnly != 2 || r.Summary.Shared != 2 || r.Summary.SelectionOnly != 1 || r.Summary.Unrepresented != 2 {
		t.Fatal(text, err)
	}
	if len(r.Days) != 3 || r.Days[0].SourceOnly != 1 || r.Days[0].SelectionOnly != 1 || r.Days[1].Date != "2028-02-29" || r.Days[1].Shared != 2 || r.Days[2].Date != "2028-03-01" {
		t.Fatal(r.Days)
	}
}
