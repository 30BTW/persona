package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestLifecycleStateMachineProperty exercises the generation-isolated app lifecycle
// state machine across deterministic seeded sequences of init, clear, invalid init,
// in-flight snapshots, out-of-order stale-generation completions, and health outcomes,
// asserting exact equivalence with a pure reference oracle and non-vacuous coverage.
func TestLifecycleStateMachineProperty(t *testing.T) {
	type inFlight struct {
		gen uint64
	}
	type oracle struct {
		gen        uint64
		configured bool
		hasOK      bool
		lastErr    error
		token      string
	}
	expectedState := func(o oracle) string {
		state := "ok"
		if !o.configured {
			state = "not_configured"
		}
		if o.lastErr != nil {
			switch {
			case errors.Is(o.lastErr, errToken):
				return "not_signed_in"
			case errors.Is(o.lastErr, errRateLimited):
				return "rate_limited"
			case state == "ok":
				return "error"
			}
		}
		return state
	}

	var (
		covInitValid           int
		covInitClear           int
		covInitInvalid         int
		covInitNoToken         int
		covStartFlight         int
		covCompleteOK          int
		covCompleteToken       int
		covCompleteRate        int
		covCompleteUnavail     int
		covCompleteEndpoint404 int
		covCompleteNonDoc404   int
		covCompleteDocErr      int
		covIgnoredCancel       int
		covIgnoredDocNotFound  int
		covIgnoredPageNotFound int
		covIgnoredInvalid      int
		covStaleDropped        int
	)

	const (
		numSeeds      = 16
		stepsPerSeed  = 80
		maxOpenFlight = 12
	)

	for seed := uint64(1); seed <= numSeeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*31+7))
		a := newApp()
		var o oracle
		var flights []inFlight

		checkInvariants := func(step int) {
			t.Helper()
			st := a.status()
			wantState := expectedState(o)
			if st["state"] != wantState {
				t.Fatalf("seed=%d step=%d: status state=%v, want %s (oracle=%+v status=%+v)", seed, step, st["state"], wantState, o, st)
			}
			_, hasSync := st["last_sync"]
			if hasSync != o.hasOK {
				t.Fatalf("seed=%d step=%d: last_sync present=%v, want %v", seed, step, hasSync, o.hasOK)
			}
			rawErr, hasErr := st["error"]
			if hasErr != (o.lastErr != nil) {
				t.Fatalf("seed=%d step=%d: error present=%v, want %v (status=%+v)", seed, step, hasErr, o.lastErr != nil, st)
			}
			if hasErr {
				errStr, _ := rawErr.(string)
				if o.token != "" && strings.Contains(errStr, o.token) {
					t.Fatalf("seed=%d step=%d: status error leaked token %q: %q", seed, step, o.token, errStr)
				}
				if strings.ContainsRune(errStr, '\u202e') {
					t.Fatalf("seed=%d step=%d: status error retained BiDi control: %q", seed, step, errStr)
				}
			}
			c, gen := a.snapshot()
			if gen != o.gen {
				t.Fatalf("seed=%d step=%d: generation=%d, want %d", seed, step, gen, o.gen)
			}
			if !o.configured && c.base != "" && c.token != "" {
				t.Fatalf("seed=%d step=%d: unconfigured oracle has live client base=%q token=%q", seed, step, c.base, c.token)
			}
		}

		for step := range stepsPerSeed {
			op := rng.IntN(10)
			switch op {
			case 0, 1: // Valid configured init (rotates URL and secret token)
				tok := fmt.Sprintf("secret-token-%d-%d", seed, step)
				urlStr := fmt.Sprintf("https://paperless-%d.example.com", rng.IntN(4)+1)
				if _, err := a.init(t.Context(), &ext.Init{
					InitializeParams: wire.InitializeParams{
						Config:  json.RawMessage(fmt.Sprintf(`{"instance_url":%q}`, urlStr)),
						Secrets: map[string]string{"api_token": tok},
					},
				}, nil); err != nil {
					t.Fatalf("seed=%d step=%d: valid init failed: %v", seed, step, err)
				}
				o.gen++
				o.configured = true
				o.hasOK = false
				o.lastErr = nil
				o.token = tok
				covInitValid++
			case 2: // Clear configuration completely
				if _, err := a.init(t.Context(), &ext.Init{
					InitializeParams: wire.InitializeParams{
						Config:  json.RawMessage(`{"instance_url":""}`),
						Secrets: map[string]string{},
					},
				}, nil); err != nil {
					t.Fatalf("seed=%d step=%d: clear init failed: %v", seed, step, err)
				}
				o.gen++
				o.configured = false
				o.hasOK = false
				o.lastErr = nil
				o.token = ""
				covInitClear++
			case 3: // URL configured without token
				if _, err := a.init(t.Context(), &ext.Init{
					InitializeParams: wire.InitializeParams{
						Config:  json.RawMessage(`{"instance_url":"https://paperless.example.com"}`),
						Secrets: map[string]string{},
					},
				}, nil); err != nil {
					t.Fatalf("seed=%d step=%d: url-only init failed: %v", seed, step, err)
				}
				o.gen++
				o.configured = false
				o.hasOK = false
				o.lastErr = nil
				o.token = ""
				covInitNoToken++
			case 4: // Invalid init (bad URL or bad token) must not mutate state or generation
				var initIn *ext.Init
				switch rng.IntN(3) {
				case 0:
					initIn = &ext.Init{InitializeParams: wire.InitializeParams{
						Config:  json.RawMessage(`{"instance_url":"https://:8000"}`),
						Secrets: map[string]string{"api_token": "valid-token-123"},
					}}
				case 1:
					initIn = &ext.Init{InitializeParams: wire.InitializeParams{
						Config:  json.RawMessage(`{"instance_url":"https://paperless.example.com"}`),
						Secrets: map[string]string{"api_token": "bad\r\ntoken"},
					}}
				default:
					initIn = nil
				}
				if _, err := a.init(t.Context(), initIn, nil); err == nil {
					t.Fatalf("seed=%d step=%d: invalid init unexpectedly succeeded", seed, step)
				}
				covInitInvalid++
			case 5, 6: // Snapshot an in-flight request
				if len(flights) < maxOpenFlight {
					_, gen := a.snapshot()
					flights = append(flights, inFlight{gen: gen})
					covStartFlight++
				}
			default: // Complete a random in-flight request (may be current or stale generation)
				if len(flights) == 0 {
					_, gen := a.snapshot()
					flights = append(flights, inFlight{gen: gen})
					covStartFlight++
				}
				idx := rng.IntN(len(flights))
				fl := flights[idx]
				flights[idx] = flights[len(flights)-1]
				flights = flights[:len(flights)-1]

				ctx := t.Context()
				var outcome error
				ignored := false
				isDocRead := false
				switch rng.IntN(11) {
				case 0:
					outcome = nil
				case 1:
					outcome = errToken
				case 2:
					outcome = errRateLimited
				case 3:
					tok := o.token
					if tok == "" {
						tok = "fallback-secret-token"
					}
					outcome = fmt.Errorf("%w: dial http://u:p@proxy:8080 %s\u202e", errUnavailable, tok)
				case 4:
					cctx, cancel := context.WithCancel(t.Context())
					cancel()
					ctx = cctx
					outcome = fmt.Errorf("%w: %w", errUnavailable, context.Canceled)
					ignored = true
					covIgnoredCancel++
				case 5:
					isDocRead = true
					outcome = errNotFound
					ignored = true
					covIgnoredDocNotFound++
				case 6:
					outcome = fmt.Errorf("%w: bad page", errInvalidInput)
					ignored = true
					covIgnoredInvalid++
				case 7:
					outcome = errEndpointNotFound
				case 8:
					outcome = errNotFound // non-document endpoint must NOT ignore errNotFound
				case 9:
					isDocRead = true
					outcome = errUnavailable
				case 10:
					outcome = errPageNotFound
					ignored = true
					covIgnoredPageNotFound++
				}
				if isDocRead {
					a.recordDocument(ctx, fl.gen, outcome)
				} else {
					a.record(ctx, fl.gen, outcome)
				}
				if !ignored {
					if fl.gen != o.gen {
						covStaleDropped++
					} else {
						switch {
						case outcome == nil:
							o.hasOK = true
							o.lastErr = nil
							covCompleteOK++
						case errors.Is(outcome, errToken):
							o.lastErr = outcome
							covCompleteToken++
						case errors.Is(outcome, errRateLimited):
							o.lastErr = outcome
							covCompleteRate++
						case errors.Is(outcome, errEndpointNotFound):
							o.lastErr = outcome
							covCompleteEndpoint404++
						case !isDocRead && errors.Is(outcome, errNotFound):
							o.lastErr = outcome
							covCompleteNonDoc404++
						case isDocRead:
							o.lastErr = outcome
							covCompleteDocErr++
						default:
							o.lastErr = outcome
							covCompleteUnavail++
						}
					}
				}
			}
			checkInvariants(step)
		}
	}

	// Anti-vacuity assertions: verify every protocol transition class actually exercised.
	for name, count := range map[string]int{
		"initValid":           covInitValid,
		"initClear":           covInitClear,
		"initInvalid":         covInitInvalid,
		"initNoToken":         covInitNoToken,
		"startFlight":         covStartFlight,
		"completeOK":          covCompleteOK,
		"completeToken":       covCompleteToken,
		"completeRate":        covCompleteRate,
		"completeUnavail":     covCompleteUnavail,
		"completeEndpoint404": covCompleteEndpoint404,
		"completeNonDoc404":   covCompleteNonDoc404,
		"completeDocErr":      covCompleteDocErr,
		"ignoredCancel":       covIgnoredCancel,
		"ignoredDocNotFound":  covIgnoredDocNotFound,
		"ignoredPageNotFound": covIgnoredPageNotFound,
		"ignoredInvalid":      covIgnoredInvalid,
		"staleDropped":        covStaleDropped,
	} {
		if count == 0 {
			t.Fatalf("anti-vacuity failure: transition %q never executed", name)
		}
	}
}

// TestPaginationAndViewBoundsProperty runs a bounded seeded property test across
// randomized adversarial Paperless responses (duplicates, invalid/BiDi-only titles,
// highlights, sparse pages, negative counts, and detail notes) verifying that every
// rendered View satisfies wire.CheckView, bounded request counts, filtered-page
// continuation, and BiDi stripping.
func TestPaginationAndViewBoundsProperty(t *testing.T) {
	var (
		covEmptyStop             int
		covCapPages              int
		covCapRecords            int
		covDupSkipped            int
		covBadTitleDrop          int
		covBiDiSanitized         int
		covFilteredPageContinued int
		covFilteredPageCapped    int
		covDetailChecked         int
	)

	const numSeeds = 22
	for seed := uint64(1); seed <= numSeeds; seed++ {
		rng := rand.New(rand.NewPCG(seed*17+3, seed*53+11))

		totalPages := rng.IntN(30) + 1
		switch seed {
		case 1:
			totalPages = 5
		case 2:
			totalPages = 25
		case 3:
			totalPages = 6
		case 4:
			totalPages = 3
		case 5:
			totalPages = 25
		}
		pages := make([][]document, totalPages)
		for p := range totalPages {
			if seed == 4 {
				// Page 1: valid doc #1; Page 2: duplicate #1 + BiDi-only title; Page 3: valid doc #2.
				switch p {
				case 0:
					pages[p] = []document{{ID: 1, Title: "First valid", Created: "2026-11-01", PageCount: 1}}
				case 1:
					pages[p] = []document{
						{ID: 1, Title: "First valid", Created: "2026-11-01", PageCount: 1},
						{ID: 99, Title: "\u202e\x00", Created: "2026-11-01", PageCount: 1},
					}
					covDupSkipped++
					covBadTitleDrop++
				case 2:
					pages[p] = []document{{ID: 2, Title: "Second valid", Created: "2026-11-02", PageCount: 1}}
				}
				continue
			}
			if seed == 5 {
				// Every page contains only BiDi-only titles; must still cap cleanly at maxCollectPages.
				pages[p] = []document{{ID: int64(p + 1), Title: "\u202e\x00", Created: "2026-11-01", PageCount: 1}}
				covBadTitleDrop++
				continue
			}
			n := rng.IntN(18)
			if seed == 1 {
				n = 0 // guarantee empty-page stop coverage
			} else if seed == 2 {
				n = 1 // guarantee maxCollectPages coverage
			} else if seed == 3 {
				n = 30 // guarantee maxViewRecords coverage
			}
			batch := make([]document, 0, n)
			for j := range n {
				id := int64(p*30 + j + 1)
				if seed > 5 && j > 0 && rng.IntN(5) == 0 {
					id = int64(p*30 + 1) // duplicate ID
					covDupSkipped++
				}
				title := fmt.Sprintf("Doc %d-%d", p+1, j+1)
				if seed > 5 {
					switch rng.IntN(6) {
					case 0:
						title = "\u202e\x00\x07"
						covBadTitleDrop++
					case 1:
						title = "Receipt\u202e\nInjected"
						covBiDiSanitized++
					}
				}
				d := document{
					ID:               id,
					Title:            title,
					Content:          strings.Repeat("OCR line \u202e\n", rng.IntN(25)+1),
					Created:          "2026-11-01\x1b",
					OriginalFileName: "file_\u202efdp.exe",
					PageCount:        rng.IntN(5) - 1,
				}
				if rng.IntN(2) == 0 {
					d.SearchHit.Highlights = `hit <span class="m">text</span> &#x202e;<script>x</script>`
				}
				batch = append(batch, d)
			}
			pages[p] = batch
		}

		// Compute exact expected renderable IDs under the pagination specification.
		wantIDs := make([]int64, 0)
		wantSeen := map[int64]bool{}
		for p := 0; p < len(pages) && p < maxCollectPages && len(wantIDs) < maxViewRecords; p++ {
			if len(pages[p]) == 0 {
				break
			}
			for _, item := range pages[p] {
				if item.ID <= 0 || sanitizeSingleLine(item.Title) == "" || wantSeen[item.ID] {
					continue
				}
				wantSeen[item.ID] = true
				wantIDs = append(wantIDs, item.ID)
			}
		}
		if len(wantIDs) > maxViewRecords {
			wantIDs = wantIDs[:maxViewRecords]
		}

		requests := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/documents/":
				requests++
				pNum, _ := strconv.Atoi(r.URL.Query().Get("page"))
				if pNum < 1 || pNum > len(pages) {
					_ = json.NewEncoder(w).Encode(page[document]{Count: 0, Results: nil})
					return
				}
				var next *string
				if pNum < len(pages) {
					u := fmt.Sprintf("https://paperless.example.com/api/documents/?page=%d", pNum+1)
					next = &u
				}
				_ = json.NewEncoder(w).Encode(page[document]{Count: rng.IntN(500) - 5, Next: next, Results: pages[pNum-1]})
			case "/api/documents/1/":
				nNotes := rng.IntN(100)
				notes := make([]note, nNotes)
				for i := range notes {
					notes[i] = note{ID: int64(i + 1), Note: fmt.Sprintf("Note %d\u202e", i+1)}
					notes[i].User.Username = "u\u202e"
				}
				_ = json.NewEncoder(w).Encode(document{
					ID:               1,
					Title:            "Detail\u202e\nTitle",
					Content:          strings.Repeat("line\n", rng.IntN(250)+1),
					Created:          "2026-11-01",
					OriginalFileName: "scan_\u202efdp.exe",
					PageCount:        rng.IntN(10) - 2,
					Notes:            notes,
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))

		a := &app{client: newClient(srv.URL, testToken)}
		req := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
		targetPage := len(pages) + 5
		v, err := a.page(t.Context(), req, pageState{Page: targetPage})
		if err != nil {
			srv.Close()
			t.Fatalf("seed=%d list page error: %v", seed, err)
		}
		if err := wire.CheckView(v); err != nil {
			srv.Close()
			t.Fatalf("seed=%d list CheckView failed: %v", seed, err)
		}
		if requests > maxCollectPages {
			srv.Close()
			t.Fatalf("seed=%d exceeded maxCollectPages: got %d > %d", seed, requests, maxCollectPages)
		}
		gotKeys := rowKeys(v.Sections[0])
		rows := len(gotKeys)
		if rows > maxViewRecords {
			srv.Close()
			t.Fatalf("seed=%d rows=%d > maxViewRecords=%d", seed, rows, maxViewRecords)
		}
		if rows != len(wantIDs) {
			srv.Close()
			t.Fatalf("seed=%d rows=%d, want %d (keys=%v wantIDs=%v)", seed, rows, len(wantIDs), gotKeys, wantIDs)
		}
		for i, id := range wantIDs {
			if wantKey := fmt.Sprintf("document-%d", id); gotKeys[i] != wantKey {
				srv.Close()
				t.Fatalf("seed=%d row[%d]=%q, want %q", seed, i, gotKeys[i], wantKey)
			}
		}
		if seed == 4 && rows == 2 && requests == 3 {
			covFilteredPageContinued++
		}
		if seed == 5 && rows == 0 && requests == maxCollectPages && v.Sections[0].More == nil {
			covFilteredPageCapped++
		}
		if rows == 0 && requests == 1 {
			covEmptyStop++
		}
		if requests == maxCollectPages {
			covCapPages++
			if v.Sections[0].More != nil {
				srv.Close()
				t.Fatalf("seed=%d capped at maxCollectPages but still offered More", seed)
			}
		}
		if rows == maxViewRecords {
			covCapRecords++
			if v.Sections[0].More != nil {
				srv.Close()
				t.Fatalf("seed=%d capped at maxViewRecords but still offered More", seed)
			}
		}
		rawList, _ := json.Marshal(v)
		for _, r := range string(rawList) {
			if isBiDiControl(r) {
				srv.Close()
				t.Fatalf("seed=%d list view leaked BiDi rune U+%04X", seed, r)
			}
		}

		dv, err := a.page(t.Context(), req, pageState{Mode: "detail", DocumentID: 1})
		srv.Close()
		if err != nil || wire.CheckView(dv) != nil {
			t.Fatalf("seed=%d detail view failed: err=%v check=%v", seed, err, wire.CheckView(dv))
		}
		rawDetail, _ := json.Marshal(dv)
		for _, r := range string(rawDetail) {
			if isBiDiControl(r) {
				t.Fatalf("seed=%d detail view leaked BiDi rune U+%04X", seed, r)
			}
		}
		covDetailChecked++
	}

	for name, count := range map[string]int{
		"emptyStop":             covEmptyStop,
		"capPages":              covCapPages,
		"capRecords":            covCapRecords,
		"dupSkipped":            covDupSkipped,
		"badTitleDrop":          covBadTitleDrop,
		"bidiSanitized":         covBiDiSanitized,
		"filteredPageContinued": covFilteredPageContinued,
		"filteredPageCapped":    covFilteredPageCapped,
		"detailChecked":         covDetailChecked,
	} {
		if count == 0 {
			t.Fatalf("anti-vacuity failure: view/pagination case %q never executed", name)
		}
	}
}
