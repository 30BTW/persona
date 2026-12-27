package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestItemsNextIndexStaysWithinHardCap(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/Users/Me":
			_ = json.NewEncoder(w).Encode(user{ID: userID})
		case "/UserItems/Resume":
			// Echo a start index at the cap and one item, then claim more.
			_ = json.NewEncoder(w).Encode(itemPage{
				Items:            []mediaItem{sampleItem()},
				StartIndex:       maxStartIndex,
				TotalRecordCount: maxStartIndex + 100,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	text, err := a.callTool(context.Background(), "jellyfin_items",
		json.RawMessage(`{"view":"resume","start_index":`+strconv.Itoa(maxStartIndex)+`}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text, "Next start index") {
		t.Fatalf("suggested next index exceeds the hard cap:\n%s", text)
	}
}
