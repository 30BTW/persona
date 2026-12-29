package briefing

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func newPrepareRecorder() *httptest.ResponseRecorder {
	return httptest.NewRecorder()
}

func prepareRequest(body string) *http.Request {
	return httptest.NewRequest(http.MethodPost, "/prepare", strings.NewReader(body))
}

const concurrentWaitTimeout = 30 * time.Second

func waitForGroup(t *testing.T, wg *sync.WaitGroup, label string) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(concurrentWaitTimeout):
		t.Fatalf("timed out waiting for %s", label)
	}
}

func TestPrepareHTTPResponseContractAndRedaction(t *testing.T) {
	prog := Program()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	disabled := at.Add(-2 * time.Hour)
	facts := snapshot{At: at, Waiting: 35, Failed: 2, Accept: 31, Truncated: true, DisabledAt: &disabled}
	raw, err := json.Marshal(facts)
	if err != nil {
		t.Fatal(err)
	}

	rec := newPrepareRecorder()
	req := prepareRequest(string(raw))
	req.Header.Set("Content-Type", "text/plain") // the hub does not require a JSON content type
	prog.HTTP.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	body := rec.Body.Bytes()
	if len(body) == 0 || body[len(body)-1] != '\n' {
		t.Fatalf("response must end with a newline: %q", body)
	}
	if bytes.Count(body, []byte{'\n'}) != 1 {
		t.Fatalf("response must be a single JSON line: %q", body)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(bytes.TrimSpace(body), &fields); err != nil {
		t.Fatalf("response is not JSON: %v (%q)", err, body)
	}
	wantKeys := []string{"AcceptRows", "Checkpoint", "FallbackOnly", "Quiet", "Summary", "WaitingRows"}
	gotKeys := make([]string, 0, len(fields))
	for key := range fields {
		gotKeys = append(gotKeys, key)
	}
	slices.Sort(gotKeys)
	if !slices.Equal(gotKeys, wantKeys) {
		t.Fatalf("response keys = %v, want %v", gotKeys, wantKeys)
	}
	var got plan
	if err := json.Unmarshal(bytes.TrimSpace(body), &got); err != nil {
		t.Fatal(err)
	}
	if want := prepare(facts); !reflect.DeepEqual(got, want) {
		t.Fatalf("HTTP plan %+v != direct plan %+v", got, want)
	}

	// Query strings do not change routing, and trailing whitespace stays accepted.
	withQuery := httptest.NewRequest(http.MethodPost, "/prepare?source=hub", strings.NewReader(string(raw)+" \n\t"))
	queryRec := newPrepareRecorder()
	prog.HTTP.ServeHTTP(queryRec, withQuery)
	if queryRec.Code != http.StatusOK {
		t.Fatalf("query request status = %d", queryRec.Code)
	}

	// Rejected bodies never echo request content or host paths back to the caller.
	const sentinel = "secret-token-/private/var/persona/data"
	rejected := []struct {
		name string
		body string
	}{
		{"unknown_field", `{"At":"2026-12-01T00:00:00Z","Title":"` + sentinel + `"}`},
		{"bad_time", `{"At":"` + sentinel + `"}`},
		{"negative", `{"At":"2026-12-01T00:00:00Z","Waiting":-1,"Note":"` + sentinel + `"}`},
		{"duplicate", `{"At":"2026-12-01T00:00:00Z","Waiting":1,"Waiting":2}`},
		{"malformed", `{"At":"` + sentinel},
		{"oversized", `{"At":"2026-12-01T00:00:00Z"}` + strings.Repeat(" ", maxPrepareBodyBytes) + sentinel},
		{"bom", string([]byte{0xEF, 0xBB, 0xBF}) + `{"At":"2026-12-01T00:00:00Z"}`},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			rec := newPrepareRecorder()
			prog.HTTP.ServeHTTP(rec, prepareRequest(tc.body))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", rec.Code)
			}
			if rec.Body.Len() != 0 {
				t.Fatalf("error response echoed body: %q", rec.Body.String())
			}
			for key, values := range rec.Header() {
				for _, value := range values {
					if strings.Contains(value, sentinel) || strings.Contains(value, "/private/") {
						t.Fatalf("error response leaked header %s=%q", key, value)
					}
				}
			}
		})
	}

	// Method and path guards keep non-POST and unknown routes out with empty bodies.
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		rec := newPrepareRecorder()
		prog.HTTP.ServeHTTP(rec, httptest.NewRequest(method, "/prepare", strings.NewReader(string(raw))))
		if rec.Code != http.StatusMethodNotAllowed || strings.Contains(rec.Body.String(), "Waiting") || strings.Contains(rec.Body.String(), sentinel) {
			t.Fatalf("%s /prepare status=%d body=%q", method, rec.Code, rec.Body.String())
		}
	}
	for _, path := range []string{"/", "/other", "/prepare/", "/prepare/extra"} {
		rec := newPrepareRecorder()
		prog.HTTP.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(raw))))
		if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "Waiting") || strings.Contains(rec.Body.String(), sentinel) {
			t.Fatalf("POST %s status=%d body=%q", path, rec.Code, rec.Body.String())
		}
	}

	// Exact body-size boundary: 4096 bytes accepted, 4097 rejected.
	valid := `{"At":"2026-12-01T00:00:00Z"}`
	exact := valid + strings.Repeat(" ", maxPrepareBodyBytes-len(valid))
	exactRec := newPrepareRecorder()
	prog.HTTP.ServeHTTP(exactRec, prepareRequest(exact))
	if exactRec.Code != http.StatusOK {
		t.Fatalf("4096-byte body status = %d", exactRec.Code)
	}
	overRec := newPrepareRecorder()
	prog.HTTP.ServeHTTP(overRec, prepareRequest(exact+" "))
	if overRec.Code != http.StatusBadRequest || overRec.Body.Len() != 0 {
		t.Fatalf("4097-byte body status=%d body=%q", overRec.Code, overRec.Body.String())
	}
}

func TestPrepareConcurrentValidAndInvalidRequests(t *testing.T) {
	prog := Program()
	const workers = 16
	const iterations = 40
	zones := []*time.Location{
		time.UTC,
		time.FixedZone("UTC+8", 8*3600),
		time.FixedZone("UTC-5", -5*3600),
		time.FixedZone("UTC+5:30", 5*3600+1800),
	}
	var wg sync.WaitGroup
	var validCount, invalidCount int
	var mu sync.Mutex
	for worker := range workers {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			rng := rand.New(rand.NewPCG(uint64(worker+1), 0xB21EF1A6))
			localValid, localInvalid := 0, 0
			for iter := range iterations {
				at := time.Date(2026, time.Month(1+rng.IntN(12)), 1+rng.IntN(28), rng.IntN(24), rng.IntN(60), rng.IntN(60), rng.IntN(1e9), zones[rng.IntN(len(zones))])
				facts := snapshot{At: at}
				if rng.IntN(2) == 0 {
					disabled := at.Add(-time.Duration(rng.IntN(30)-6) * time.Hour)
					facts.DisabledAt = &disabled
				}
				facts.Report = rng.IntN(5) == 0
				facts.Truncated = rng.IntN(5) == 0
				facts.WaitingUnknown = rng.IntN(5) == 0
				facts.Incomplete = rng.IntN(5) == 0
				facts.Waiting = rng.IntN(70)
				facts.Accept = rng.IntN(70)
				facts.Failed = rng.IntN(5)
				facts.Done = rng.IntN(5)
				facts.Later = rng.IntN(5)
				facts.Topics = rng.IntN(5)
				facts.Progress = rng.IntN(3)
				facts.Decisions = rng.IntN(3)
				facts.Followups = rng.IntN(3)
				facts.Changes = rng.IntN(3)
				facts.Captures = rng.IntN(3)
				facts.Suggestions = rng.IntN(3)
				facts.Contributions = rng.IntN(3)
				facts.Day = rng.IntN(4) == 0
				facts.Activity = rng.IntN(4) == 0
				facts.Confirmations = rng.IntN(4) == 0
				facts.LeaderUpdate = rng.IntN(4) == 0
				facts.DirectionUpdate = rng.IntN(4) == 0
				facts.UndatedDisable = rng.IntN(4) == 0
				raw, err := json.Marshal(facts)
				if err != nil {
					t.Errorf("worker %d iter %d marshal: %v", worker, iter, err)
					return
				}
				rec := newPrepareRecorder()
				prog.HTTP.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/prepare", bytes.NewReader(raw)))
				if rec.Code != http.StatusOK {
					t.Errorf("worker %d iter %d valid status=%d", worker, iter, rec.Code)
					return
				}
				var got plan
				if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
					t.Errorf("worker %d iter %d decode: %v", worker, iter, err)
					return
				}
				decoded, err := decodeSnapshot(bytes.NewReader(raw))
				if err != nil {
					t.Errorf("worker %d iter %d decodeSnapshot: %v", worker, iter, err)
					return
				}
				if want := prepare(decoded); !reflect.DeepEqual(got, want) {
					t.Errorf("worker %d iter %d plan=%+v want=%+v", worker, iter, got, want)
					return
				}
				localValid++

				invalidBodies := []string{
					`{"At":"2026-12-01T00:00:00Z","Waiting":-1}`,
					`{"At":"2026-12-01T00:00:00Z","Unknown":1}`,
					`{"At":"2026-12-01T00:00:00Z","Report":null}`,
					`{"At":"2026-12-01T00:00:00Z","Waiting":1,"Waiting":2}`,
					`{"At":"2026-12-01T00:00:00Z","Waiting":1.5}`,
					`{"At":"2026-12-01T00:00:00Z","waiting":1}`,
					`{"At":`,
				}
				bad := invalidBodies[(worker+iter)%len(invalidBodies)]
				badRec := newPrepareRecorder()
				prog.HTTP.ServeHTTP(badRec, prepareRequest(bad))
				if badRec.Code != http.StatusBadRequest || badRec.Body.Len() != 0 {
					t.Errorf("worker %d iter %d invalid status=%d body=%q", worker, iter, badRec.Code, badRec.Body.String())
					return
				}
				localInvalid++
			}
			mu.Lock()
			validCount += localValid
			invalidCount += localInvalid
			mu.Unlock()
		}(worker)
	}

	// Concurrent Program() construction and manifest clone mutation must not share bytes.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range iterations {
			p := Program()
			if p.ID != "briefing" || p.Version == "" || len(p.Manifest) == 0 {
				t.Errorf("concurrent Program identity = (%q, %q, %d)", p.ID, p.Version, len(p.Manifest))
				return
			}
			p.Manifest[0] = 'X'
		}
	}()
	waitForGroup(t, &wg, "concurrent prepare workers")
	if validCount != workers*iterations || invalidCount != workers*iterations {
		t.Fatalf("observed valid=%d invalid=%d, want %d each", validCount, invalidCount, workers*iterations)
	}
}

func TestProgramConcurrentManifestAndLocaleReads(t *testing.T) {
	original := bytes.Clone(Manifest)
	var wg sync.WaitGroup
	for worker := range 12 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for iter := range 30 {
				prog := Program()
				if prog.ID != about.ID || prog.Version != about.Version {
					t.Errorf("worker %d iter %d identity = (%q, %q)", worker, iter, prog.ID, prog.Version)
					return
				}
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(prog.Manifest, &fields); err != nil {
					t.Errorf("worker %d iter %d manifest: %v", worker, iter, err)
					return
				}
				if string(fields["id"]) != `"briefing"` {
					t.Errorf("worker %d iter %d manifest id = %s", worker, iter, fields["id"])
					return
				}
				prog.Manifest[0] = 'X'
				for _, lang := range []string{"en", "zh-Hans", "ja"} {
					if len(Locales[lang]) == 0 {
						t.Errorf("worker %d iter %d missing locale %s", worker, iter, lang)
						return
					}
				}
				rec := newPrepareRecorder()
				prog.HTTP.ServeHTTP(rec, prepareRequest(fmt.Sprintf(`{"At":"2026-12-01T00:00:00Z","Waiting":%d}`, iter)))
				if rec.Code != http.StatusOK {
					t.Errorf("worker %d iter %d status=%d", worker, iter, rec.Code)
					return
				}
				_, _ = io.Copy(io.Discard, rec.Body)
			}
		}(worker)
	}
	waitForGroup(t, &wg, "concurrent manifest and locale readers")
	if !bytes.Equal(Manifest, original) {
		t.Fatal("concurrent callers mutated the package manifest")
	}
}
