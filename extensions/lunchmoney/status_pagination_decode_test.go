package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }

func TestStatusSequenceFenceBlocksStaleErrorAndStaleSuccess(t *testing.T) {
	t.Run("stale_error_does_not_clobber_newer_success", func(t *testing.T) {
		slowEntered := make(chan struct{})
		releaseSlow := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releaseSlow) }) }

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/v2/categories":
				close(slowEntered)
				<-releaseSlow
				w.WriteHeader(http.StatusServiceUnavailable)
			case "/v2/manual_accounts":
				_ = json.NewEncoder(w).Encode(map[string]any{"manual_accounts": []account{{ID: 1, Name: "Cash", Balance: "10.00", Currency: "usd"}}})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()
		defer release()

		a := &app{client: newClient(testToken)}
		a.client.http = srv.Client()
		a.client.http.Transport = rewriteHostTransport{base: http.DefaultTransport, host: srv.Listener.Addr().String()}

		slowDone := make(chan error, 1)
		go func() {
			_, err := a.callTool(t.Context(), "lunchmoney_categories", json.RawMessage(`{}`))
			slowDone <- err
		}()
		select {
		case <-slowEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("slow request did not start")
		}

		if _, err := a.callTool(t.Context(), "lunchmoney_accounts", json.RawMessage(`{"kind":"manual_accounts"}`)); err != nil {
			t.Fatalf("newer request failed: %v", err)
		}
		release()
		select {
		case err := <-slowDone:
			if err == nil {
				t.Fatal("expected slow 503 request to fail")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("slow request did not finish")
		}

		st := a.status()
		if st["state"] != "ok" || st["error"] != nil {
			t.Fatalf("stale 503 overwrote newer success: %+v", st)
		}
	})

	t.Run("stale_success_does_not_mask_newer_auth_error", func(t *testing.T) {
		slowEntered := make(chan struct{})
		releaseSlow := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releaseSlow) }) }

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/v2/categories":
				close(slowEntered)
				<-releaseSlow
				_ = json.NewEncoder(w).Encode(map[string]any{"categories": []category{{ID: 1, Name: "Books"}}})
			case "/v2/manual_accounts":
				w.WriteHeader(http.StatusUnauthorized)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()
		defer release()

		a := &app{client: newClient(testToken)}
		a.client.http = srv.Client()
		a.client.http.Transport = rewriteHostTransport{base: http.DefaultTransport, host: srv.Listener.Addr().String()}

		slowDone := make(chan error, 1)
		go func() {
			_, err := a.callTool(t.Context(), "lunchmoney_categories", json.RawMessage(`{}`))
			slowDone <- err
		}()
		select {
		case <-slowEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("slow request did not start")
		}

		if _, err := a.callTool(t.Context(), "lunchmoney_accounts", json.RawMessage(`{"kind":"manual_accounts"}`)); !errors.Is(err, errToken) {
			t.Fatalf("newer request err = %v, want errToken", err)
		}
		release()
		select {
		case err := <-slowDone:
			if err != nil {
				t.Fatalf("slow request unexpectedly failed: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("slow request did not finish")
		}

		st := a.status()
		if st["state"] != "not_signed_in" || st["error"] == nil {
			t.Fatalf("stale success masked newer 401 failure: %+v", st)
		}
	})
}

func TestPaginatedFetchAllocatesFreshSeqPerPage(t *testing.T) {
	page1Done := make(chan struct{})
	allowPage2 := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(allowPage2) }) }

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v2/transactions":
			offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			if offset == 0 {
				_ = json.NewEncoder(w).Encode(transactionPage{
					Transactions: []transaction{{ID: 1, Payee: "A", Amount: "1.00", Currency: "usd", Date: "2026-11-10"}},
					HasMore:      true,
				})
				return
			}
			close(page1Done)
			<-allowPage2
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/v2/categories":
			_ = json.NewEncoder(w).Encode(map[string]any{"categories": []category{{ID: 1, Name: "Books"}}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	defer release()

	a := &app{client: newClient(testToken)}
	a.client.http = srv.Client()
	a.client.http.Transport = rewriteHostTransport{base: http.DefaultTransport, host: srv.Listener.Addr().String()}

	// First ensure page 1 completes, then pause before page 2 is sent by hooking via
	// a custom RoundTripper so the concurrent categories call is guaranteed to get a seq
	// strictly between page 1 and page 2.
	page1Returned := make(chan struct{})
	allowPage2Start := make(chan struct{})
	var releaseStartOnce sync.Once
	releaseStart := func() { releaseStartOnce.Do(func() { close(allowPage2Start) }) }
	defer releaseStart()

	baseRT := a.client.http.Transport
	a.client.http.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		resp, err := baseRT.RoundTrip(req)
		if err == nil && req.URL.Path == "/v2/transactions" && req.URL.Query().Get("offset") == "0" {
			close(page1Returned)
			<-allowPage2Start
		}
		return resp, err
	})

	pageDone := make(chan error, 1)
	go func() {
		_, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Offset: 50})
		pageDone <- err
	}()

	select {
	case <-page1Returned:
	case <-time.After(3 * time.Second):
		t.Fatal("page 1 did not return")
	}

	// Complete a concurrent healthy call AFTER page 1 started, BEFORE page 2 allocates its seq.
	if _, err := a.callTool(t.Context(), "lunchmoney_categories", json.RawMessage(`{}`)); err != nil {
		t.Fatalf("concurrent categories call failed: %v", err)
	}
	releaseStart()

	select {
	case <-page1Done:
	case <-time.After(3 * time.Second):
		t.Fatal("page 2 did not reach server")
	}
	release()

	select {
	case err := <-pageDone:
		if err == nil {
			t.Fatal("expected page 2 503 failure")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("paginated render did not finish")
	}

	st := a.status()
	if st["state"] != "error" || st["error"] == nil {
		t.Fatalf("later page 2 503 was discarded as stale: %+v", st)
	}
}

func TestLocalQueryValidationAndUnconfiguredDoNotPoisonStatus(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"categories": []category{{ID: 1, Name: "Books"}}})
	}))
	defer srv.Close()

	a := &app{client: newClient(testToken)}
	a.client.http = srv.Client()
	a.client.http.Transport = rewriteHostTransport{base: http.DefaultTransport, host: srv.Listener.Addr().String()}

	if _, err := a.callTool(t.Context(), "lunchmoney_categories", json.RawMessage(`{}`)); err != nil {
		t.Fatalf("initial healthy call failed: %v", err)
	}
	before := hits.Load()

	badCalls := []struct {
		tool string
		args string
	}{
		{"lunchmoney_transactions", `{"start_date":"2026-11-01"}`},
		{"lunchmoney_transactions", `{"start_date":"2026-11-11","end_date":"2026-11-01"}`},
		{"lunchmoney_transactions", `{"category_id":-1}`},
		{"lunchmoney_transactions", `{"offset":-1}`},
		{"lunchmoney_accounts", `{"kind":"bogus"}`},
	}
	for _, tc := range badCalls {
		if _, err := a.callTool(t.Context(), tc.tool, json.RawMessage(tc.args)); err == nil {
			t.Fatalf("%s(%s) unexpectedly succeeded", tc.tool, tc.args)
		}
		if st := a.status(); st["state"] != "ok" || st["error"] != nil {
			t.Fatalf("local validation error for %s(%s) poisoned status: %+v", tc.tool, tc.args, st)
		}
	}

	if _, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{StartDate: "2026-11-01"}); err == nil {
		t.Fatal("page with unpaired start_date unexpectedly succeeded")
	}
	if st := a.status(); st["state"] != "ok" || st["error"] != nil {
		t.Fatalf("UI local validation error poisoned status: %+v", st)
	}
	if hits.Load() != before {
		t.Fatalf("local validation errors issued %d upstream requests", hits.Load()-before)
	}

	unconfigured := newApp()
	if _, err := unconfigured.callTool(t.Context(), "lunchmoney_categories", json.RawMessage(`{}`)); err == nil {
		t.Fatal("unconfigured call unexpectedly succeeded")
	}
	if st := unconfigured.status(); st["state"] != "not_configured" || st["error"] != nil {
		t.Fatalf("unconfigured call polluted status error: %+v", st)
	}
}

func TestAPIErrorHygieneControlCharTokenNullJSONAndClipText(t *testing.T) {
	t.Run("transport_error_does_not_leak_raw_details", func(t *testing.T) {
		a := &app{client: newClient(testToken)}
		a.client.http.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("proxyconnect tcp 10.9.8.7:8080: secret-proxy-token-xyz")
		})
		_, err := a.callTool(t.Context(), "lunchmoney_categories", json.RawMessage(`{}`))
		if !errors.Is(err, errUnavailable) {
			t.Fatalf("err = %v, want errUnavailable", err)
		}
		if strings.Contains(err.Error(), "secret-proxy-token-xyz") || strings.Contains(err.Error(), "10.9.8.7") {
			t.Fatalf("transport error leaked raw details: %v", err)
		}
		if errText, _ := a.status()["error"].(string); strings.Contains(errText, "secret-proxy-token-xyz") || strings.Contains(errText, "10.9.8.7") {
			t.Fatalf("status error leaked raw details: %q", errText)
		}
	})

	t.Run("control_char_token_rejected_before_network", func(t *testing.T) {
		var dialed atomic.Int32
		a := &app{client: newClient("bad-token\r\nX-Injected: 1")}
		a.client.http.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
			dialed.Add(1)
			return nil, errors.New("should not dial")
		})
		_, err := a.callTool(t.Context(), "lunchmoney_categories", json.RawMessage(`{}`))
		if !errors.Is(err, errToken) {
			t.Fatalf("err = %v, want errToken", err)
		}
		if dialed.Load() != 0 {
			t.Fatalf("control-char token dialed network %d times", dialed.Load())
		}
		if st := a.status(); st["state"] != "not_signed_in" {
			t.Fatalf("state = %v, want not_signed_in", st)
		}
	})

	t.Run("http_200_null_json_rejected", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("  null  "))
		}))
		defer srv.Close()

		a := &app{client: newClient(testToken)}
		a.client.http = srv.Client()
		a.client.http.Transport = rewriteHostTransport{base: http.DefaultTransport, host: srv.Listener.Addr().String()}

		if _, err := a.callTool(t.Context(), "lunchmoney_categories", json.RawMessage(`{}`)); err == nil {
			t.Fatal("HTTP 200 JSON null was accepted as valid response")
		}
	})

	t.Run("clipText_non_positive_limit", func(t *testing.T) {
		if got := clipText("hello", 0); got != "" {
			t.Fatalf("clipText(hello, 0) = %q, want empty", got)
		}
		if got := clipText("hello", -3); got != "" {
			t.Fatalf("clipText(hello, -3) = %q, want empty", got)
		}
		if got := clipText("hello", 1); got != "…" {
			t.Fatalf("clipText(hello, 1) = %q, want ellipsis", got)
		}
	})
}

func TestToolDecodePerToolSchemaAndTrailingTokens(t *testing.T) {
	f := newFakeLunchMoney(t)
	a := f.app()

	rejected := []struct {
		tool string
		args string
	}{
		{"lunchmoney_categories", `{"kind":"manual_accounts"}`},
		{"lunchmoney_categories", `{"offset":50}`},
		{"lunchmoney_accounts", `{"start_date":"2026-11-01","end_date":"2026-11-10"}`},
		{"lunchmoney_accounts", `{"category_id":83}`},
		{"lunchmoney_transactions", `{"kind":"plaid_accounts"}`},
		{"lunchmoney_categories", `{}}`},
		{"lunchmoney_categories", `{]`},
		{"lunchmoney_categories", `{}{}`},
		{"lunchmoney_categories", `{} 123`},
		{"lunchmoney_categories", `[]`},
		{"lunchmoney_categories", `"hello"`},
		{"lunchmoney_categories", `123`},
	}
	for _, tc := range rejected {
		if _, err := a.callTool(t.Context(), tc.tool, json.RawMessage(tc.args)); err == nil {
			t.Errorf("%s(%s) unexpectedly accepted", tc.tool, tc.args)
		}
	}

	for _, emptyArgs := range []string{"", "   ", "null", "  null  ", " {} "} {
		if _, err := a.callTool(t.Context(), "lunchmoney_categories", json.RawMessage(emptyArgs)); err != nil {
			t.Errorf("lunchmoney_categories(%q) unexpectedly failed: %v", emptyArgs, err)
		}
	}

	text, err := a.callTool(t.Context(), "lunchmoney_transactions", json.RawMessage(`{"offset":100000000}`))
	if err != nil {
		t.Fatalf("max offset transactions failed: %v", err)
	}
	if strings.Contains(text, "Next offset:") {
		t.Fatalf("emitted out-of-range Next offset past maxToolOffset:\n%s", text)
	}
}

func TestPageMoreBoundsAndModeGuards(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v2/transactions":
			offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			txs := make([]transaction, 5)
			for i := range txs {
				txs[i] = transaction{ID: int64(offset + i + 1), Payee: fmt.Sprintf("P%d", offset+i+1), Amount: "1.00", Currency: "usd", Date: "2026-11-10"}
			}
			_ = json.NewEncoder(w).Encode(transactionPage{Transactions: txs, HasMore: true})
		case "/v2/categories":
			_ = json.NewEncoder(w).Encode(map[string]any{"categories": []category{{ID: 1, Name: "Books"}}})
		case "/v2/manual_accounts":
			_ = json.NewEncoder(w).Encode(map[string]any{"manual_accounts": []account{{ID: 1, Name: "Cash", Balance: "10.00", Currency: "usd"}}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	a := &app{client: newClient(testToken)}
	a.client.http = srv.Client()
	a.client.http.Transport = rewriteHostTransport{base: http.DefaultTransport, host: srv.Listener.Addr().String()}

	// At st.Offset == maxViewOffset with < maxViewRecords transactions and has_more=true,
	// page must NOT offer a Load more button for offset=550 (which action("more") rejects).
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Offset: maxViewOffset})
	if err != nil {
		t.Fatalf("page at maxViewOffset: %v", err)
	}
	if v.Sections[1].More != nil {
		t.Fatalf("offered broken More button beyond maxViewOffset: %+v", v.Sections[1].More)
	}

	// Filter action from categories/accounts mode must transition back to transactions view.
	for _, from := range []pageState{
		{Mode: "categories"},
		{Mode: "accounts", Kind: "manual_accounts"},
	} {
		res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6, Action: "filter", State: ext.EncodeState(from),
			Values: map[string]string{"start_date": "2026-11-01", "end_date": "2026-11-10", "category_id": ""},
		}})
		if err != nil || res.View == nil {
			t.Fatalf("filter from %+v failed: %v", from, err)
		}
		if res.View.Title != locales["en"].finance {
			t.Fatalf("filter from %+v rendered %q instead of transactions view", from, res.View.Title)
		}
		if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6, Action: "more", State: ext.EncodeState(from),
			Values: map[string]string{"offset": "50"},
		}}); err == nil {
			t.Fatalf("more action from %+v unexpectedly succeeded", from)
		}
	}
}

func TestTextsForLocaleVariants(t *testing.T) {
	cases := []struct {
		locale string
		want   *texts
	}{
		{"zh-Hans", locales["zh-Hans"]},
		{"zh-CN", locales["zh-Hans"]},
		{"zh_CN", locales["zh-Hans"]},
		{"zh", locales["zh-Hans"]},
		{"zh-Hans-CN", locales["zh-Hans"]},
		{"zh-hans", locales["zh-Hans"]},
		{"ZH-HANS", locales["zh-Hans"]},
		{"ja", locales["ja"]},
		{"ja-JP", locales["ja"]},
		{"ja_JP", locales["ja"]},
		{"JA", locales["ja"]},
		{"en", locales["en"]},
		{"en-US", locales["en"]},
		{"fr-FR", locales["en"]},
		{"", locales["en"]},
	}
	for _, tc := range cases {
		if got := textsFor(tc.locale); got != tc.want {
			t.Errorf("textsFor(%q) = %q, want %q", tc.locale, got.finance, tc.want.finance)
		}
	}
}

func TestStatusSequenceFenceProperty(t *testing.T) {
	type pendingReq struct {
		client *client
		gen    int
		seq    uint64
	}
	type model struct {
		gen          int
		configured   bool
		nextSeq      uint64
		lastRecorded uint64
		hasOK        bool
		lastErr      error
	}

	outcomes := []error{
		nil,
		errToken,
		errRateLimited,
		errUnavailable,
		context.Canceled,
		errNotConfigured,
		localQueryError{"invalid query"},
	}

	isIgnored := func(err error) bool {
		var lq localQueryError
		return errors.Is(err, context.Canceled) || errors.Is(err, errNotConfigured) || errors.As(err, &lq)
	}

	checkStatus := func(rt *rapid.T, a *app, m model) {
		st := a.status()
		wantState := "ok"
		if !m.configured {
			wantState = "not_configured"
		}
		if m.lastErr != nil {
			switch {
			case errors.Is(m.lastErr, errToken):
				wantState = "not_signed_in"
			case errors.Is(m.lastErr, errRateLimited):
				wantState = "rate_limited"
			case wantState == "ok":
				wantState = "error"
			}
		}
		if st["state"] != wantState {
			rt.Fatalf("state = %v, want %q (model=%+v status=%+v)", st["state"], wantState, m, st)
		}
		if m.lastErr == nil {
			if st["error"] != nil {
				rt.Fatalf("unexpected error = %v (model=%+v)", st["error"], m)
			}
		} else {
			wantErr := clipText(m.lastErr.Error(), 200)
			if st["error"] != wantErr {
				rt.Fatalf("error = %v, want %q (model=%+v)", st["error"], wantErr, m)
			}
		}
		_, gotSync := st["last_sync"]
		if gotSync != m.hasOK {
			rt.Fatalf("has last_sync = %v, want %v (model=%+v)", gotSync, m.hasOK, m)
		}
	}

	rapid.Check(t, func(rt *rapid.T) {
		a := newApp()
		m := model{}
		var inflight []pendingReq
		var completed []pendingReq
		knownClients := []*client{a.currentClient()}

		checkStatus(rt, a, m)

		steps := rapid.IntRange(10, 60).Draw(rt, "steps")
		for step := range steps {
			op := rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("op_%d", step))
			switch op {
			case 0: // beginRequest (single tool/page request)
				cl, seq := a.beginRequest()
				m.nextSeq++
				if seq != m.nextSeq {
					rt.Fatalf("beginRequest seq = %d, want %d", seq, m.nextSeq)
				}
				inflight = append(inflight, pendingReq{client: cl, gen: m.gen, seq: seq})

			case 1: // nextSeq on active or stale client (per-page paginated request)
				idx := rapid.IntRange(0, len(knownClients)-1).Draw(rt, fmt.Sprintf("client_%d", step))
				cl := knownClients[idx]
				seq, ok := a.nextSeq(cl)
				isActive := cl == a.currentClient()
				if ok != isActive {
					rt.Fatalf("nextSeq active=%v returned ok=%v", isActive, ok)
				}
				if ok {
					m.nextSeq++
					if seq != m.nextSeq {
						rt.Fatalf("nextSeq seq = %d, want %d", seq, m.nextSeq)
					}
					inflight = append(inflight, pendingReq{client: cl, gen: m.gen, seq: seq})
				} else {
					if seq != 0 {
						rt.Fatalf("stale nextSeq returned non-zero seq %d", seq)
					}
					// Stale per-page request calling record(cl, 0, err) must be a no-op.
					errIdx := rapid.IntRange(0, len(outcomes)-1).Draw(rt, fmt.Sprintf("stale_err_%d", step))
					a.record(cl, seq, outcomes[errIdx])
				}

			case 2: // Complete a pending request in arbitrary order
				if len(inflight) == 0 {
					continue
				}
				idx := rapid.IntRange(0, len(inflight)-1).Draw(rt, fmt.Sprintf("pick_%d", step))
				req := inflight[idx]
				inflight = append(inflight[:idx], inflight[idx+1:]...)
				errIdx := rapid.IntRange(0, len(outcomes)-1).Draw(rt, fmt.Sprintf("err_%d", step))
				outcome := outcomes[errIdx]

				a.record(req.client, req.seq, outcome)
				completed = append(completed, req)

				if req.gen == m.gen && req.seq > 0 && !isIgnored(outcome) && req.seq > m.lastRecorded {
					m.lastRecorded = req.seq
					if outcome == nil {
						m.hasOK = true
						m.lastErr = nil
					} else {
						m.lastErr = outcome
					}
				}

			case 3: // Duplicate/replayed record call on an already-completed request (must be no-op)
				if len(completed) == 0 {
					continue
				}
				idx := rapid.IntRange(0, len(completed)-1).Draw(rt, fmt.Sprintf("dup_%d", step))
				req := completed[idx]
				errIdx := rapid.IntRange(0, len(outcomes)-1).Draw(rt, fmt.Sprintf("dup_err_%d", step))
				outcome := outcomes[errIdx]

				a.record(req.client, req.seq, outcome)
				if req.gen == m.gen && req.seq > 0 && !isIgnored(outcome) && req.seq > m.lastRecorded {
					m.lastRecorded = req.seq
					if outcome == nil {
						m.hasOK = true
						m.lastErr = nil
					} else {
						m.lastErr = outcome
					}
				}

			case 4: // Client rotation or credential removal via init
				hasToken := rapid.Bool().Draw(rt, fmt.Sprintf("token_%d", step))
				tok := ""
				if hasToken {
					tok = fmt.Sprintf("synthetic-token-gen-%d", m.gen+1)
				}
				if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
					Secrets: map[string]string{"api_token": tok},
				}}, nil); err != nil {
					rt.Fatalf("init failed: %v", err)
				}
				m = model{
					gen:        m.gen + 1,
					configured: hasToken,
				}
				knownClients = append(knownClients, a.currentClient())
			}

			checkStatus(rt, a, m)
		}
	})
}
