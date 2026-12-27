package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const checkAlbum = `{"album_id":"` + albumID + `"}`

// The probe must not use the richer album or timeline displays. Verify
// the exact endpoints and request budget on both the success and error paths.
func probeFixture(t *testing.T, reply func(int, string) any) (*app, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		step := int(calls.Add(1))
		if r.Header.Get("x-api-key") != testToken || r.URL.RawQuery != "" {
			t.Error("unscoped request")
			w.WriteHeader(401)
			return
		}
		var operation string
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/albums":
			operation = "list_albums"
		case r.Method == "GET" && r.URL.Path == "/api/albums/"+albumID:
			operation = "read_album"
		case r.Method == "POST" && r.URL.Path == "/api/search/metadata":
			operation = "search_metadata"
			var payload struct {
				Size   int   `json:"size"`
				People *bool `json:"withPeople"`
				EXIF   *bool `json:"withExif"`
				Filter struct {
					Albums struct {
						Any []string `json:"any"`
					} `json:"albumIds"`
				} `json:"filter"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload.Size != 1 ||
				payload.People == nil || *payload.People || payload.EXIF == nil || *payload.EXIF ||
				!slices.Equal(payload.Filter.Albums.Any, []string{albumID}) {
				t.Error("probe requested too many fields or assets")
				w.WriteHeader(400)
				return
			}
		default:
			t.Error("unexpected media access or write", r.Method, r.URL.Path)
			w.WriteHeader(404)
			return
		}
		data := reply(step, operation)
		if code, ok := data.(int); ok {
			w.WriteHeader(code)
			fmt.Fprint(w, `{"message":"private server detail"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if raw, ok := data.(string); ok {
			fmt.Fprint(w, raw)
			return
		}
		_ = json.NewEncoder(w).Encode(data)
	}))
	t.Cleanup(srv.Close)
	return &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}, &calls
}

func connectionResult(t *testing.T, a *app, args string) accessReport {
	t.Helper()
	text, err := a.callTool(t.Context(), connectionTool, json.RawMessage(args))
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{testToken, albumID, assetID, "private", "example.com", "jpeg", "http://", "123e4567"} {
		if strings.Contains(text, private) {
			t.Fatal("private data in connection report")
		}
	}
	var result accessReport
	if err := json.Unmarshal([]byte(text), &result); err != nil || len(result.Steps) == 0 || len(result.Steps) > 4 {
		t.Fatal(text, err)
	}
	return result
}

func TestCheckAlbumListAccessIsIndependentOfWhetherAlbumsExist(t *testing.T) {
	for _, tc := range []struct {
		name  string
		data  any
		want  accessResult
		state string
	}{
		{"empty", []any{}, accessEmpty, "ok"},
		{"visible", []any{albumFixture(5)}, accessOK, "ok"},
		{"denied", 403, accessDenied, "not_signed_in"},
		{"limited", 429, accessRateLimited, "rate_limited"},
		{"missing", 404, accessNotFound, "error"},
		{"invalid row", []any{map[string]string{"id": "private"}}, accessInvalid, "error"},
		{"duplicate key", `[{"id":"` + albumID + `","id":"` + assetID + `"}]`, accessInvalid, "error"},
		{"wrong type", `{"albums":[]}`, accessInvalid, "error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, calls := probeFixture(t, func(_ int, op string) any {
				if op != "list_albums" {
					t.Error(op)
				}
				return tc.data
			})
			result := connectionResult(t, a, "{}")
			if result.Result != tc.want || result.Scope != "album_list" || len(result.Steps) != 2 || result.Steps[1].Operation != "list_albums" ||
				calls.Load() != 1 || a.status()["state"] != tc.state {
				t.Fatal(result, a.status(), calls.Load())
			}
		})
	}
}

func TestCheckSpecificAlbumReportsEachStepWithoutExtraReads(t *testing.T) {
	for _, tc := range []struct {
		mode     string
		expected accessResult
		calls    int
	}{
		{"ok", accessOK, 3}, {"empty", accessEmpty, 3}, {"empty_search", accessUnverified, 3},
		{"unknown_update", accessUnverified, 3}, {"cursor_on_empty", accessUnverified, 3},
		{"album_missing", accessNotFound, 1}, {"denied_metadata", accessDenied, 2}, {"changed", accessChanged, 3},
		{"throttled", accessRateLimited, 3}, {"invalid", accessInvalid, 2}, {"too_many", accessInvalid, 2},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			a, calls := probeFixture(t, func(step int, op string) any {
				if step == 2 {
					if op != "search_metadata" {
						t.Error(op)
					}
					data := photo(1, "2028-03-12T09:00:00Z", true)
					switch tc.mode {
					case "denied_metadata":
						return 401
					case "empty", "empty_search":
						return metadataPage([]map[string]any{}, "")
					case "cursor_on_empty":
						return metadataPage([]map[string]any{}, "private cursor")
					case "invalid":
						delete(data, "isFavorite")
					case "too_many":
						return metadataPage([]map[string]any{data, data}, "")
					}
					return metadataPage([]map[string]any{data}, "")
				}
				if op != "read_album" {
					t.Error(op)
				}
				meta := albumFixture(10)
				switch tc.mode {
				case "empty", "cursor_on_empty":
					meta["assetCount"] = 0
				case "album_missing":
					return 404
				case "changed":
					if step == 3 {
						meta["assetCount"] = 9
					}
				case "throttled":
					if step == 3 {
						return 429
					}
				case "unknown_update":
					delete(meta, "updatedAt")
				}
				return meta
			})
			r := connectionResult(t, a, checkAlbum)
			if r.Scope != "album" || r.Result != tc.expected || len(r.Steps) != tc.calls+1 || calls.Load() != int32(tc.calls) {
				t.Fatal(r, calls.Load())
			}
			if tc.mode == "throttled" && a.status()["state"] != "rate_limited" {
				t.Fatal(a.status())
			}
			if tc.mode == "denied_metadata" && a.status()["last_sync"] != nil {
				t.Fatal("intermediate step counted as success")
			}
		})
	}
}

func TestConnectionCheckRefusesMixedInputsAndWrites(t *testing.T) {
	a, calls := probeFixture(t, func(int, string) any { return 500 })
	for _, raw := range []string{`{"album_id":""}`, `{"album_id":null}`, `{"album_id":"bad"}`,
		`{"Album_ID":"` + albumID + `"}`, `{"album_id":"` + albumID + `","album_id":"` + albumID + `"}`,
		`{"url":"https://example.com"}`, `{"favorite":true}`, `{}{}`} {
		if out, err := a.callTool(t.Context(), connectionTool, json.RawMessage(raw)); err == nil || out != "" {
			t.Fatal("accepted invalid request")
		}
	}
	for _, method := range []string{"actions.describe", "actions.do"} {
		if _, err := a.connector(t.Context(), method, json.RawMessage(`{"name":"immich_connection_check","args":{},"request_id":"check"}`)); err == nil {
			t.Fatal("accepted a write", method)
		}
	}
	listed := func(items []tool) bool {
		return slices.ContainsFunc(items, func(v tool) bool { return v.Name == connectionTool })
	}
	if calls.Load() != 0 || !listed(readTools) || listed(actionTools) {
		t.Fatal("request or unexpected access")
	}
	result := connectionResult(t, newApp(), "{}")
	if result.Result != accessNotConfigured || len(result.Steps) != 1 {
		t.Fatal(result)
	}
}

func TestConnectionCheckHandlesInterruptionWithoutReportingOldData(t *testing.T) {
	for _, mode := range []string{"cancel", "replace"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var active *app
			a, calls := probeFixture(t, func(step int, op string) any {
				if step == 1 {
					return albumFixture(2)
				}
				if mode == "cancel" {
					cancel()
				} else {
					active.install(newClient("", ""), nil, nil)
				}
				return 403
			})
			active = a
			prior := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
			a.lastOK = prior
			out, err := a.callTool(ctx, connectionTool, json.RawMessage(checkAlbum))
			if err == nil || out != "" || calls.Load() != 2 {
				t.Fatal(out, err, calls.Load())
			}
			state := a.status()
			if mode == "cancel" && (!errors.Is(err, context.Canceled) || state["last_sync"] != prior || state["state"] != "ok") {
				t.Fatal(err, state)
			}
			if mode == "replace" && (state["state"] != "not_configured" || state["last_sync"] != nil) {
				t.Fatal(state)
			}
		})
	}
}
