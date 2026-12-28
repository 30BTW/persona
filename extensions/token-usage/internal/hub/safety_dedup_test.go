package hub

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestUsageRejectsUnboundedSeriesBucketExpansion(t *testing.T) {
	// 40 points with step=86400s (1440 min each) = 57,600 buckets, exceeding the 32-day (46,080) cap.
	points := make([]Point, 40)
	for i := range points {
		points[i] = Point{T: 1700000000 + int64(i)*86400, In: 100}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"usage": Series{Step: 86400, Points: points},
		})
	}))
	defer srv.Close()

	_, err := New(srv.URL, "tok", nil).Usage(context.Background(), "m1", "7d", "alpha", "cli")
	if err == nil {
		t.Fatal("accepted series expanding to 57,600 minute buckets, want ErrKindBadAnswer")
	}
	var he *Error
	if !errors.As(err, &he) || he.Kind != ErrKindBadAnswer {
		t.Fatalf("error = %v, want *Error with ErrKindBadAnswer", err)
	}

	// Defense in depth: bucketsOf itself caps total expanded buckets at maxSeriesBuckets.
	for i := range points {
		points[i].Step = 86400
	}
	got := bucketsOf(Series{Step: 86400, Points: points}, "alpha", "cli", true)
	if len(got) > maxSeriesBuckets {
		t.Fatalf("bucketsOf produced %d buckets, exceeds cap %d", len(got), maxSeriesBuckets)
	}
}

func TestClientRejectsPathTraversalMachineIDs(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "should not be reached", http.StatusInternalServerError)
	}))
	defer srv.Close()

	c := New(srv.URL, "secret-token", nil)
	for _, badID := range []string{"", ".", "..", "../admin", "a/b", `a\b`, "m1\r\nX-Test: 1", "m1\x00"} {
		if _, _, err := c.Shares(context.Background(), badID, "24h"); err == nil {
			t.Errorf("Shares accepted bad machine ID %q", badID)
		}
		if _, err := c.Usage(context.Background(), badID, "24h", "alpha", "cli"); err == nil {
			t.Errorf("Usage accepted bad machine ID %q", badID)
		}
		if _, err := c.Pull(context.Background(), badID, "24h"); err == nil {
			t.Errorf("Pull accepted bad machine ID %q", badID)
		}
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("bad machine IDs still sent %d HTTP requests with bearer token", n)
	}
}

func TestPullDeduplicatesAliasLaunchersAndModels(t *testing.T) {
	var usageCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if !q.Has("model") && !q.Has("launcher") {
			write(w, map[string]any{"usage": map[string]any{
				"models":    []Share{{Name: "alpha", In: 100}, {Name: "alpha", In: 100}},
				"launchers": []Share{{Name: "", In: 100}, {Name: "-", In: 100}},
			}})
			return
		}
		usageCalls.Add(1)
		write(w, series(600, 60, 100, 0))
	}))
	defer srv.Close()

	got, err := New(srv.URL, "tok", nil).Pull(context.Background(), "m-a", "1h")
	if err != nil {
		t.Fatal(err)
	}
	if calls := usageCalls.Load(); calls != 1 {
		t.Fatalf("duplicate model/launcher aliases caused %d usage requests, want 1", calls)
	}
	var total int64
	for _, b := range got {
		total += b.Total()
	}
	if len(got) != 1 || total != 100 {
		t.Fatalf("got %d buckets totaling %d, want 1 bucket totaling 100", len(got), total)
	}
}

func TestBucketsOfConservationAndBoundProperties(t *testing.T) {
	const numSeeds = 16
	steps := []int{0, 60, 600, 3600}
	var hitSpread, hitGapSkip, hitZeroKeep, hitZeroDrop, hitCap int

	for seed := uint64(1); seed <= numSeeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*43+11))
		step := steps[rng.IntN(len(steps))]
		minutes := step / 60
		if minutes < 1 {
			minutes = 1
		}
		zeros := rng.IntN(2) == 1

		var points []Point
		var wantIn, wantCW, wantCR, wantOut int64
		var wantReq, wantCount int
		for i := 0; i < 12; i++ {
			p := Point{T: 1700000000 + int64(i)*int64(max(step, 60)), Step: step}
			switch i % 4 {
			case 0:
				p.Gap = true
				p.In = 999
				hitGapSkip++
			case 1:
				// Explicit zero point.
				if zeros {
					wantCount += minutes
					hitZeroKeep++
				} else {
					hitZeroDrop++
				}
			default:
				p.In = int64(1 + rng.IntN(5000))
				p.CW = int64(rng.IntN(2000))
				p.CR = int64(rng.IntN(3000))
				p.Out = int64(rng.IntN(1000))
				p.Req = 1 + rng.IntN(5)
				wantIn += p.In
				wantCW += p.CW
				wantCR += p.CR
				wantOut += p.Out
				wantReq += p.Req
				wantCount += minutes
			}
			points = append(points, p)
		}

		got := bucketsOf(Series{Step: step, Points: points}, "alpha", "cli", zeros)
		if len(got) != wantCount {
			t.Fatalf("seed=%d len=%d, want %d", seed, len(got), wantCount)
		}
		var gotIn, gotCW, gotCR, gotOut int64
		var gotReq int
		for _, b := range got {
			gotIn += b.Input
			gotCW += b.CacheWrite
			gotCR += b.CacheRead
			gotOut += b.Output
			gotReq += b.Requests
		}
		if gotIn != wantIn || gotCW != wantCW || gotCR != wantCR || gotOut != wantOut || gotReq != wantReq {
			t.Fatalf("seed=%d conservation failed: got=(%d,%d,%d,%d,%d) want=(%d,%d,%d,%d,%d)",
				seed, gotIn, gotCW, gotCR, gotOut, gotReq, wantIn, wantCW, wantCR, wantOut, wantReq)
		}
		if minutes > 1 && len(got) > 0 {
			hitSpread++
		}

		// Oversized expansion always obeys maxSeriesBuckets.
		hugePts := make([]Point, 35)
		for i := range hugePts {
			hugePts[i] = Point{T: 1700000000 + int64(i)*86400, Step: 86400, In: 1}
		}
		capped := bucketsOf(Series{Step: 86400, Points: hugePts}, "alpha", "cli", true)
		if len(capped) > maxSeriesBuckets {
			t.Fatalf("seed=%d capped len=%d > %d", seed, len(capped), maxSeriesBuckets)
		}
		if len(capped) == maxSeriesBuckets {
			hitCap++
		}
	}

	if hitSpread < numSeeds/4 || hitGapSkip < numSeeds || hitZeroKeep == 0 || hitZeroDrop == 0 || hitCap < numSeeds {
		t.Fatalf("insufficient hub property coverage: spread=%d gapSkip=%d zeroKeep=%d zeroDrop=%d cap=%d",
			hitSpread, hitGapSkip, hitZeroKeep, hitZeroDrop, hitCap)
	}
}
