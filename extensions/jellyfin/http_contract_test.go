package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

type trackingBody struct{ closed atomic.Bool }

func (b *trackingBody) Read([]byte) (int, error) { return 0, io.EOF }
func (b *trackingBody) Close() error             { b.closed.Store(true); return nil }

type fakeDoer func(*http.Request) (*http.Response, error)

func (f fakeDoer) Do(r *http.Request) (*http.Response, error) { return f(r) }

func TestDoClosesBodyWhenTransportReturnsResponseAndError(t *testing.T) {
	body := &trackingBody{}
	c := &client{
		base:  "http://127.0.0.1:1",
		token: testToken,
		http:  &http.Client{},
		doer: fakeDoer(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       body,
				Request:    req,
			}, errors.New("transport failure with response")
		}),
	}
	var out user
	if err := c.do(context.Background(), http.MethodGet, "/Users/Me", nil, &out); err == nil {
		t.Fatal("expected transport error")
	}
	if !body.closed.Load() {
		t.Fatal("response body leaked when Do returned a response with an error")
	}
}

func TestReadResponsesFailClosed(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{"null", http.StatusOK, `null`},
		{"empty", http.StatusOK, ``},
		{"whitespace", http.StatusOK, `   `},
		{"no content", http.StatusNoContent, ``},
		{"created null", http.StatusCreated, `null`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			c := newClient(srv.URL, testToken)
			_, err := c.items(context.Background(), userID, "resume", "", 0)
			if err == nil {
				t.Fatalf("read accepted %d %q", tc.status, tc.body)
			}
		})
	}
}

func TestWriteResponsesAllowEmptyBodies(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusNoContent, http.StatusCreated} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
		}))
		c := newClient(srv.URL, testToken)
		if err := c.favorite(context.Background(), userID, itemID, true); err != nil {
			t.Fatalf("write status %d rejected: %v", status, err)
		}
		srv.Close()
	}
}

func TestCanceledContextKeepsChain(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()
	c := newClient(srv.URL, testToken)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := c.currentUser(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled request err=%v, want context.Canceled", err)
	}

	// Cancel while the body is streaming: ReadAll must preserve the chain.
	entered := make(chan struct{})
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		close(entered)
		<-r.Context().Done()
	}))
	defer srv2.Close()
	c2 := newClient(srv2.URL, testToken)
	ctx2, cancel2 := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() { _, e := c2.currentUser(ctx2); errCh <- e }()
	<-entered
	cancel2()
	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("streaming read err=%v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("request did not return after cancel")
	}
}

func TestReadObjectShapeRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]int{1, 2, 3})
	}))
	defer srv.Close()
	c := newClient(srv.URL, testToken)
	if _, err := c.items(context.Background(), userID, "resume", "", 0); err == nil {
		t.Fatal("JSON array accepted as item page")
	}
}
