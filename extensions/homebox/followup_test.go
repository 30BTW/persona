package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestCreateItemNonEmptyObjectWithoutIDRejected(t *testing.T) {
	for _, body := range []string{`{}`, `{"name":"x"}`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(body))
		}))
		a := &app{client: newClient(srv.URL, testToken), receipts: mustOpenStore(t)}
		_, err := a.doAction(context.Background(), "missing-id-"+body, "homebox_create_item", []byte(redCreateArgs))
		srv.Close()
		if err == nil {
			t.Fatalf("non-empty object %q without id was accepted as a created item", body)
		}
	}
}

func TestCreateItemTrulyEmptyResponsesStillSucceed(t *testing.T) {
	for _, tc := range []struct {
		code int
		raw  string
	}{
		{http.StatusNoContent, ""},
		{http.StatusCreated, ""},
		{http.StatusCreated, "null"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(tc.code)
			_, _ = w.Write([]byte(tc.raw))
		}))
		a := &app{client: newClient(srv.URL, testToken), receipts: mustOpenStore(t)}
		id := "empty-response-" + tc.raw + "-" + string(rune('a'+tc.code%26))
		if _, err := a.doAction(context.Background(), id, "homebox_create_item", []byte(redCreateArgs)); err != nil {
			t.Fatalf("code=%d body=%q rejected: %v", tc.code, tc.raw, err)
		}
		srv.Close()
	}
}

func TestExactRowCapWithServerMoreHidesMoreAndTruncates(t *testing.T) {
	srv := r5Server(t, func(w http.ResponseWriter, r *http.Request) {
		items := make([]entity, maxViewRecords)
		for i := range items {
			items[i] = entity{ID: moreEntityID(i + 1), Name: "x", Quantity: 1}
		}
		_ = json.NewEncoder(w).Encode(entityPage{Items: items, Page: 1, PageSize: maxViewRecords, Total: maxViewRecords + 1})
	})
	defer srv.Close()
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	v, err := a.page(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{})
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Sections[0].Items) != maxViewRecords {
		t.Fatalf("items=%d, want %d", len(v.Sections[0].Items), maxViewRecords)
	}
	if v.Sections[0].More != nil {
		t.Fatal("More rendered at exactly the row cap while the server still claims more")
	}
	if v.Sections[0].Footer == "" {
		t.Fatal("truncation footer missing at exactly the row cap with server-more")
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
}
