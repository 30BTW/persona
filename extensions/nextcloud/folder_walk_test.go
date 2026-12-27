package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
)

type reviewTransport func(*http.Request) (*http.Response, error)

func (f reviewTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func reviewClient(t *testing.T, answer func(string) (int, string)) *app {
	t.Helper()
	a := newApp()
	cl := listingClient()
	cl.http.Transport = reviewTransport(func(r *http.Request) (*http.Response, error) {
		username, password, ok := r.BasicAuth()
		if !ok || username != testUsername || password != testPassword || r.Method != "PROPFIND" || r.Header.Get("Depth") != "1" ||
			r.URL.Scheme != "https" || r.URL.Host != "cloud.example.com" || r.URL.RawQuery != "" || !strings.HasPrefix(r.URL.Path, listingBase) ||
			!strings.HasSuffix(r.URL.Path, "/") || r.Header.Get("If-None-Match") != "" {
			t.Fatal("unexpected folder request")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != folderProperties {
			t.Fatal(err, string(body))
		}
		code, raw := answer(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, listingBase), "/"))
		return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(raw))}, nil
	})
	a.client = cl
	return a
}

const reviewRoots = `{"source":"Original","target":"Target"}`

func TestFolderReviewOverConnectorKeepsNamesOutOfSummaryAndRechecksBothSides(t *testing.T) {
	calls := []string{}
	sum := "sha256:" + strings.Repeat("1", 64)
	files := map[string]string{
		"Original":            listingXML(listingItem("Original/", 1, 0), listingItem("Original/Images 50%/", 2, 0), listingItem("Original/extra.bin", 3, 77)),
		"Original/Images 50%": listingXML(listingItem("Original/Images 50%/", 2, 0), listingItem("Original/Images 50%/旅行.jpg", 4, 90, sum), listingItem("Original/Images 50%/deep/", 5, 0)),
		"Target":              listingXML(listingItem("Target/", 11, 0), listingItem("Target/Images 50%/", 12, 0)),
		"Target/Images 50%":   listingXML(listingItem("Target/Images 50%/", 12, 0), listingItem("Target/Images 50%/旅行.jpg", 14, 90, sum), listingItem("Target/Images 50%/deep/", 15, 0)),
	}
	a := reviewClient(t, func(name string) (int, string) {
		calls = append(calls, name)
		if files[name] == "" {
			t.Fatal("listed outside the selected scope", name)
		}
		return 207, files[name]
	})
	for _, name := range []string{"tools.list", "actions.list"} {
		result, err := a.connector(t.Context(), name, []byte("{}"))
		if err != nil {
			t.Fatal(err)
		}
		found := slices.ContainsFunc(result.(connectorToolsResponse).Tools, func(item tool) bool { return item.Name == folderTool })
		if found != (name == "tools.list") {
			t.Fatal(name, found)
		}
	}
	args := fmt.Sprintf(`{"name":%q,"args":{"source":"Original","target":"Target","levels":2}}`, folderTool)
	result, err := a.connector(t.Context(), "tools.call", []byte(args))
	if err != nil {
		t.Fatal(err)
	}
	summary := result.(connectorTextResponse).Text
	var r folderReport
	if json.Unmarshal([]byte(summary), &r) != nil || !r.HasDeeperFolders || !r.MetadataOnly || r.Counts.SourceOnly != 1 ||
		r.Counts.MissingBytes != 77 || r.Counts.Directories != 2 || r.Counts.ReportedMatch != 1 || r.Source.Listed != 2 ||
		r.Target.Pending != 1 || r.Source.Files != 2 || r.Source.Bytes != 167 || r.Target.Bytes != 90 {
		t.Fatal(summary)
	}
	first := []string{"Original", "Original/Images 50%", "Target", "Target/Images 50%"}
	if !slices.Equal(calls, append(first, first...)) {
		t.Fatal(calls)
	}
	for _, hidden := range []string{"Original", "Target", "extra.bin", "Images", "旅行", testUsername, testPassword, "marker", listingBase, sum} {
		if strings.Contains(summary, hidden) {
			t.Error("private summary", hidden)
		}
	}
	more := fmt.Sprintf(`{"source":"Original","target":"Target","levels":2,"section":"all","revision":%q}`, r.Revision)
	text, err := a.callTool(t.Context(), folderTool, []byte(more))
	if err != nil || !strings.Contains(text, "Images 50%/旅行.jpg") || strings.Contains(text, sum) || strings.Contains(text, "marker") || strings.Contains(text, listingBase) {
		t.Fatal(text, err)
	}
	files["Target/Images 50%"] = strings.Replace(files["Target/Images 50%"], "marker14", "changed", 1)
	if text, err := a.callTool(t.Context(), folderTool, []byte(more)); err == nil || text != "" {
		t.Fatal("stale continuation accepted")
	}
	if a.status()["state"] != "ok" || a.status()["last_sync"] == nil {
		t.Fatal(a.status())
	}
}

func TestFolderScopeValidationBeforeHTTP(t *testing.T) {
	a := reviewClient(t, func(string) (int, string) { t.Fatal("invalid scope reached the server"); return 500, "" })
	for _, pair := range [][2]string{{"", "a"}, {"a", "a"}, {"a", "a/b"}, {"a/b", "a"}, {"/a", "b"}, {"a", "b/"}, {"a/../c", "b"},
		{"a", "b\\other"}, {"a%2fb", "c"}, {"a?query", "b"}, {"a", "#name"}, {"a", "https://cloud.example.com"}, {"a", " b"}} {
		raw, _ := json.Marshal(folderArgs{Source: pair[0], Target: pair[1]})
		if text, err := a.callTool(t.Context(), folderTool, raw); err == nil || text != "" {
			t.Error(pair, text)
		}
	}
	for _, extra := range []string{`"target":"C"`, `"Levels":2`, `"user":"other"`, `"levels":0`, `"levels":null`, `"levels":5`,
		`"section":"invalid"`, `"section":"all","offset":1`, `"section":"all","offset":14`, `"offset":-1`, `"revision":"partial"`, `"revision":null`} {
		raw := reviewRoots[:len(reviewRoots)-1] + "," + extra + "}"
		if text, err := a.callTool(t.Context(), folderTool, []byte(raw)); err == nil || text != "" {
			t.Error(raw, text)
		}
	}
	if got, err := parseFolderArgs([]byte(`{"source":"Trip","target":"Trips"}`)); err != nil || got.Levels != 1 || got.Section != "summary" {
		t.Fatal(got, err)
	}
}

func TestReviewRejectsChangesOrFailuresAtEachListingBoundary(t *testing.T) {
	for _, mode := range []string{"original", "target", "alias", "conflicting_id", "replaced", "canceled", "throttled", "forbidden", "redirect", "partial"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			var a *app
			a = reviewClient(t, func(name string) (int, string) {
				calls++
				id := 1
				if name == "Target" && mode != "alias" {
					id = 2
				}
				if calls == 1 {
					if mode == "replaced" {
						a.mu.Lock()
						a.client = newClient("", "", "")
						a.mu.Unlock()
					}
					if mode == "canceled" {
						cancel()
					}
				}
				if calls == 3 {
					switch mode {
					case "throttled":
						return 429, "sensitive text"
					case "forbidden":
						return 403, "sensitive text"
					case "redirect":
						return 302, "sensitive text"
					case "partial":
						return 200, listingXML(listingItem(name+"/", id, 0))
					}
				}
				entryID := id + 2
				if mode == "conflicting_id" {
					entryID = 9
				}
				raw := listingXML(listingItem(name+"/", id, 0), listingItem(name+"/item", entryID, int64(id)))
				if mode == "original" && calls == 3 || mode == "target" && calls == 4 {
					raw = strings.Replace(raw, "marker", "modified", 1)
				}
				return 207, raw
			})
			text, err := a.callTool(ctx, folderTool, []byte(reviewRoots))
			if err == nil || text != "" || strings.Contains(err.Error(), "sensitive text") || a.status()["last_sync"] != nil {
				t.Fatal(text, err, a.status())
			}
			switch mode {
			case "replaced":
				if calls != 1 || a.status()["state"] != "not_configured" {
					t.Fatal(calls, a.status())
				}
			case "canceled":
				if calls != 1 || !errors.Is(err, context.Canceled) {
					t.Fatal(calls, err)
				}
			case "throttled":
				if a.status()["state"] != "rate_limited" {
					t.Fatal(a.status())
				}
			case "forbidden":
				if a.status()["state"] != "not_signed_in" {
					t.Fatal(a.status())
				}
			}
		})
	}
}

func TestDepthBudgetAndParentIdentity(t *testing.T) {
	for _, mode := range []string{"folders", "alias", "parent", "entries"} {
		t.Run(mode, func(t *testing.T) {
			calls := 0
			a := reviewClient(t, func(name string) (int, string) {
				calls++
				if name == "Original" {
					items := []string{listingItem("Original/", 1, 0)}
					if mode == "folders" {
						for i := range maxFolderListings {
							items = append(items, listingItem("Original/folder"+strconv.Itoa(i)+"/", i+2, 0))
						}
					} else if mode == "alias" {
						items = append(items, listingItem("Original/child/", 1, 0))
					} else {
						items = append(items, listingItem("Original/child/", 2, 0))
					}
					if mode == "entries" {
						for i := range 310 {
							items = append(items, listingItem(name+"/file"+strconv.Itoa(i), i+3, 1))
						}
					}
					return 207, listingXML(items...)
				}
				if name != "Original/child" {
					t.Fatal("walk exceeded expected boundary", name)
				}
				if mode == "parent" {
					return 207, listingXML(listingItem(name+"/", 3, 0))
				}
				items := []string{listingItem(name+"/", 2, 0)}
				for i := range 300 {
					items = append(items, listingItem(name+"/more"+strconv.Itoa(i), i+400, 1))
				}
				return 207, listingXML(items...)
			})
			text, err := a.callTool(t.Context(), folderTool, []byte(`{"source":"Original","target":"Target","levels":2}`))
			if err == nil || text != "" {
				t.Fatal(err, text)
			}
			if mode == "folders" || mode == "entries" {
				if err.Error() != textsFor("en").folderLimit {
					t.Fatal(err)
				}
			}
			if (mode == "folders" || mode == "alias") && calls != 1 {
				t.Fatal(calls)
			}
		})
	}
}
