package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const propertySeeds = 12

// TestRefreshSingleFlightProperty drives concurrent token refreshes across
// seeded waves. Exactly one HTTP refresh must happen per expired wave even
// though many callers race for the same mutex, and every caller receives the
// same new token. The counters are an anti-vacuity gate.
func TestRefreshSingleFlightProperty(t *testing.T) {
	var totalWaves int
	maxConcurrency := 0
	for seed := 0; seed < propertySeeds; seed++ {
		dir := t.TempDir()
		store := &tokenStore{path: filepath.Join(dir, "t.json")}
		c := newWebClient(store)
		rng := rand.New(rand.NewSource(int64(seed*7919 + 101)))
		waves := 1 + rng.Intn(4)
		goroutines := 2 + (seed % 14)
		if goroutines > maxConcurrency {
			maxConcurrency = goroutines
		}
		for w := 0; w < waves; w++ {
			expired := &webTokenRecord{
				AccessToken: "old-at", RefreshToken: "old-rt",
				ExpireAt: time.Now().Add(-time.Hour),
			}
			if err := store.saveWeb(expired); err != nil {
				t.Fatal(err)
			}
			var hits atomic.Int32
			entered := make(chan struct{}, 1)
			release := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/token/refresh" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				hits.Add(1)
				select {
				case entered <- struct{}{}:
				default:
				}
				<-release
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"access_token":"at-new","refresh_token":"rt-new","expires_in":3600}`))
			}))
			c.refreshURL = srv.URL + "/token/refresh"

			var wg sync.WaitGroup
			var mu sync.Mutex
			tokens := make([]string, 0, goroutines)
			errs := make([]error, 0)
			for i := 0; i < goroutines; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					rec, err := c.token(context.Background())
					mu.Lock()
					defer mu.Unlock()
					if err != nil {
						errs = append(errs, err)
						return
					}
					tokens = append(tokens, rec.AccessToken)
				}()
			}
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatalf("seed %d wave %d: refresh leader never entered", seed, w)
			}
			close(release)
			wg.Wait()
			srv.Close()

			mu.Lock()
			gotTokens := append([]string(nil), tokens...)
			gotErrs := append([]error(nil), errs...)
			mu.Unlock()
			if len(gotErrs) != 0 {
				t.Fatalf("seed %d wave %d: refresh errors: %v", seed, w, gotErrs)
			}
			if len(gotTokens) != goroutines {
				t.Fatalf("seed %d wave %d: tokens=%d want %d", seed, w, len(gotTokens), goroutines)
			}
			for _, tok := range gotTokens {
				if tok != "at-new" {
					t.Fatalf("seed %d wave %d: caller got %q", seed, w, tok)
				}
			}
			if got := hits.Load(); got != 1 {
				t.Fatalf("seed %d wave %d: refresh HTTP calls=%d want exactly 1", seed, w, got)
			}
			totalWaves++
		}
	}
	if totalWaves < propertySeeds {
		t.Fatalf("anti-vacuity: only %d waves", totalWaves)
	}
	if maxConcurrency < 8 {
		t.Fatalf("anti-vacuity: max concurrency %d never high", maxConcurrency)
	}
}

// TestOfficialSessionStateMachineProperty drives the QR session through
// scanned/new/confirmed/expired/canceled/transient-error paths across seeds.
// Terminal states are stable and a confirmed token is persisted.
func TestOfficialSessionStateMachineProperty(t *testing.T) {
	seen := map[string]int{}
	note := func(name string) { seen[name]++ }

	for seed := 0; seed < propertySeeds; seed++ {
		rng := rand.New(rand.NewSource(int64(seed*104729 + 7)))
		dir := t.TempDir()
		var epoch atomic.Uint64
		epoch.Store(1)
		tokenPath := filepath.Join(dir, "official-token.json")
		newSession := func() (*officialLoginSession, *fakeOfficialClient) {
			f := &fakeOfficialClient{}
			s := &officialLoginSession{
				client:    f,
				dataDir:   dir,
				now:       time.Now,
				epoch:     &epoch,
				gen:       1,
				status:    loginIdle,
				tokenPath: tokenPath,
			}
			return s, f
		}

		// Scan then cancel.
		s, f := newSession()
		f.status = "NEW"
		if _, err := s.start(context.Background()); err != nil {
			t.Fatal(err)
		}
		noise := 1 + rng.Intn(4)
		for i := 0; i < noise; i++ {
			f.status = []string{"NEW", "SCANED"}[rng.Intn(2)]
			if _, err := s.poll(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		f.status = "SCANED"
		out, _ := s.poll(context.Background())
		if out["status"] != loginScanned {
			t.Fatalf("seed %d scanned status=%v", seed, out["status"])
		}
		note("scanned")
		f.status = "CANCELED"
		out, _ = s.poll(context.Background())
		if out["status"] != loginCanceled {
			t.Fatalf("seed %d canceled status=%v", seed, out["status"])
		}
		calls := f.calls.Load()
		_, _ = s.poll(context.Background())
		if f.calls.Load() != calls {
			t.Fatalf("seed %d terminal canceled state kept querying", seed)
		}
		note("canceled")

		// Expire after random waiting.
		s2, f2 := newSession()
		f2.status = "NEW"
		_, _ = s2.start(context.Background())
		for i := 0; i < rng.Intn(4); i++ {
			f2.status = "NEW"
			_, _ = s2.poll(context.Background())
		}
		f2.status = "EXPIRED"
		out, _ = s2.poll(context.Background())
		if out["status"] != loginExpired {
			t.Fatalf("seed %d expired status=%v", seed, out["status"])
		}
		note("expired")

		// Transient query error keeps the session waiting, then confirms.
		s3, f3 := newSession()
		f3.status = "NEW"
		_, _ = s3.start(context.Background())
		f3.err = errors.New("temporary network failure")
		out, _ = s3.poll(context.Background())
		if out["status"] != loginWaiting {
			t.Fatalf("seed %d transient error changed status to %v", seed, out["status"])
		}
		note("transient_error")
		f3.err = nil
		f3.status = "CONFIRMED"
		f3.tok = &officialToken{AccessToken: "at-seed", RefreshToken: "rt-seed"}
		out, _ = s3.poll(context.Background())
		if out["status"] != loginSuccess {
			t.Fatalf("seed %d success status=%v", seed, out["status"])
		}
		rec, err := (&tokenStore{path: tokenPath}).loadWeb()
		if err != nil || rec.AccessToken != "at-seed" {
			t.Fatalf("seed %d token not persisted: %+v err=%v", seed, rec, err)
		}
		note("confirmed")
	}

	for _, name := range []string{"scanned", "canceled", "expired", "transient_error", "confirmed"} {
		if seen[name] == 0 {
			t.Fatalf("anti-vacuity: session branch %q never exercised", name)
		}
	}
}

// TestUploadChunkingProperty verifies the streaming uploader sends every byte
// exactly once in bounded parts across seeded file sizes, including empty and
// boundary sizes around the (test-shrunk) part size.
func TestUploadChunkingProperty(t *testing.T) {
	oldPartSize := nativePartSize
	nativePartSize = 64
	t.Cleanup(func() { nativePartSize = oldPartSize })

	sizes := []int{0, 1, 63, 64, 65, 127, 128, 129, 200}
	sawZero, sawMulti := false, false
	for seed := 0; seed < propertySeeds; seed++ {
		size := sizes[(seed*3+seed%2)%len(sizes)]
		if size == 0 {
			sawZero = true
		}
		if size > int(nativePartSize) {
			sawMulti = true
		}
		rng := rand.New(rand.NewSource(int64(seed*131 + 3)))
		data := make([]byte, size)
		_, _ = rng.Read(data)

		dir := t.TempDir()
		local := filepath.Join(dir, "f.bin")
		if err := os.WriteFile(local, data, 0o600); err != nil {
			t.Fatal(err)
		}
		store := &tokenStore{path: filepath.Join(dir, "t.json")}
		if err := store.saveWeb(&webTokenRecord{
			AccessToken: "at", DefaultDrive: "d", ExpireAt: time.Now().Add(time.Hour),
		}); err != nil {
			t.Fatal(err)
		}

		var mu sync.Mutex
		parts := map[int][]byte{}
		var partCount int
		mux := http.NewServeMux()
		mux.HandleFunc("/v2/file/create_with_proof", func(w http.ResponseWriter, r *http.Request) {
			var req createProofReq
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			partCount = len(req.PartInfoList)
			mu.Unlock()
			infos := make([]uploadPartInfo, 0, partCount)
			for _, p := range req.PartInfoList {
				infos = append(infos, uploadPartInfo{
					PartNumber: p.PartNumber,
					UploadURL:  fmt.Sprintf("http://%s/put/%d", r.Host, p.PartNumber),
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"file_id": "f1", "upload_id": "u1", "part_info_list": infos,
			})
		})
		mux.HandleFunc("/put/", func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			var n int
			_, _ = fmt.Sscanf(r.URL.Path, "/put/%d", &n)
			mu.Lock()
			parts[n] = body
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		})
		mux.HandleFunc("/v2/file/complete", func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"file_id": "f1"})
		})
		srv := httptest.NewServer(mux)
		defer srv.Close()

		c := newWebClient(store)
		c.apiBase = srv.URL
		c.userBase = srv.URL
		c.refreshURL = srv.URL + "/token/refresh"
		res, err := c.uploadFile(context.Background(), "d", "parent", local, "f.bin")
		if err != nil {
			t.Fatalf("seed %d size %d upload: %v", seed, size, err)
		}
		if res.Size != int64(size) {
			t.Fatalf("seed %d size %d result size=%d", seed, size, res.Size)
		}

		mu.Lock()
		defer mu.Unlock()
		expectedParts := partCount
		if size == 0 {
			// Empty files upload no bytes and are completed directly.
			expectedParts = 0
		}
		if len(parts) != expectedParts {
			t.Fatalf("seed %d size %d: uploaded parts=%d want %d", seed, size, len(parts), expectedParts)
		}
		var assembled bytes.Buffer
		for n := 1; n <= expectedParts; n++ {
			body, ok := parts[n]
			if !ok {
				t.Fatalf("seed %d size %d: missing part %d", seed, size, n)
			}
			if int64(len(body)) > nativePartSize {
				t.Fatalf("seed %d part %d exceeded bounded size", seed, n)
			}
			assembled.Write(body)
		}
		if !bytes.Equal(assembled.Bytes(), data) {
			t.Fatalf("seed %d size %d: reassembled bytes mismatch", seed, size)
		}
	}
	if !sawZero {
		t.Fatal("anti-vacuity: empty file size never exercised")
	}
	if !sawMulti {
		t.Fatal("anti-vacuity: multi-part file never exercised")
	}
}
