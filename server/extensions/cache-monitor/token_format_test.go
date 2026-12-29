package cachemonitor

import (
	"encoding/json"
	"math"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

// TestTokenCountCanonicalCases pins the shared token-count contract
// (spec/fixtures/token-count) without reading files outside the extension.
func TestTokenCountCanonicalCases(t *testing.T) {
	cases := []struct {
		n    int64
		want string
	}{
		{0, "0"},
		{7, "7"},
		{950, "950"},
		{999, "999"},
		{1000, "1K"},
		{1250, "1.25K"},
		{1999, "2K"},
		{12340, "12.3K"},
		{31000, "31K"},
		{950000, "950K"},
		{999499, "999K"},
		{999500, "1M"},
		{1000000, "1M"},
		{1290000, "1.29M"},
		{2960000, "2.96M"},
		{91700000, "91.7M"},
		{178000000, "178M"},
		{999999999, "1B"},
		{3210000000, "3.21B"},
		{3214567890, "3.21B"},
		{28400000000, "28.4B"},
		{176000000000, "176B"},
		{999500000000, "1T"},
		{1250000000000, "1.25T"},
		{1500000000000000, "1500T"},
		{-1250, "-1.25K"},
	}
	for _, tc := range cases {
		if got := tokenCount(tc.n); got != tc.want {
			t.Errorf("tokenCount(%d) = %q, want %q", tc.n, got, tc.want)
		}
	}
}

func TestTokenCountExtremes(t *testing.T) {
	cases := []struct {
		n    int64
		want string
	}{
		{math.MinInt64, "-9223372T"},
		{math.MinInt64 + 1, "-9223372T"},
		{math.MaxInt64 - 1, "9223372T"},
		{math.MaxInt64, "9223372T"},
		{-999, "-999"},
		{-1000, "-1K"},
		{-999499, "-999K"},
		{-999500, "-1M"},
	}
	for _, tc := range cases {
		got := tokenCount(tc.n)
		if got != tc.want {
			t.Errorf("tokenCount(%d) = %q, want %q", tc.n, got, tc.want)
		}
		checkTokenText(t, tc.n, got)
	}
}

func referenceTokenCount(n int64) string {
	if n < 0 {
		return "-" + referencePositive(uint64(-(n+1))+1)
	}
	return referencePositive(uint64(n))
}

func referencePositive(n uint64) string {
	switch {
	case n < 1_000:
		return strconv.FormatUint(n, 10)
	case n < 999_500:
		return referenceDigits(n, 1_000) + "K"
	case n < 999_500_000:
		return referenceDigits(n, 1_000_000) + "M"
	case n < 999_500_000_000:
		return referenceDigits(n, 1_000_000_000) + "B"
	default:
		return referenceDigits(n, 1_000_000_000_000) + "T"
	}
}

func referenceDigits(n, unit uint64) string {
	x := float64(n) / float64(unit)
	pow := 100.0
	switch {
	case x >= 100:
		pow = 1
	case x >= 10:
		pow = 10
	}
	return strconv.FormatFloat(math.Round(x*pow)/pow, 'f', -1, 64)
}

func checkTokenText(t *testing.T, n int64, got string) {
	t.Helper()
	if got == "" || len(got) > 40 || !utf8.ValidString(got) {
		t.Fatalf("tokenCount(%d) = %q is empty, overlong or invalid UTF-8", n, got)
	}
	lower := strings.ToLower(got)
	if strings.Contains(lower, "nan") || strings.Contains(lower, "inf") || strings.ContainsAny(got, "+eE") {
		t.Fatalf("tokenCount(%d) = %q has a non-decimal form", n, got)
	}
	body := got
	if strings.HasPrefix(body, "-") {
		body = body[1:]
	}
	if body == "" {
		t.Fatalf("tokenCount(%d) = %q has no digits", n, got)
	}
	suffix := byte(0)
	switch body[len(body)-1] {
	case 'K', 'M', 'B', 'T':
		suffix = body[len(body)-1]
		body = body[:len(body)-1]
	}
	if body == "" || strings.HasPrefix(body, ".") || strings.HasSuffix(body, ".") {
		t.Fatalf("tokenCount(%d) = %q has a malformed number", n, got)
	}
	for i := 0; i < len(body); i++ {
		c := body[i]
		if (c < '0' || c > '9') && c != '.' {
			t.Fatalf("tokenCount(%d) = %q has unexpected byte %q", n, got, c)
		}
	}
	if suffix == 0 {
		if strings.Contains(body, ".") {
			t.Fatalf("tokenCount(%d) = %q has a decimal without a unit", n, got)
		}
		if got != strconv.FormatInt(n, 10) {
			t.Fatalf("tokenCount(%d) = %q, want plain decimal", n, got)
		}
		return
	}
	if strings.Contains(body, ".") && (strings.HasSuffix(body, "0") || strings.HasSuffix(body, ".")) {
		t.Fatalf("tokenCount(%d) = %q keeps a trailing zero", n, got)
	}
	x, err := strconv.ParseFloat(body, 64)
	if err != nil || math.IsNaN(x) || math.IsInf(x, 0) || x < 1 {
		t.Fatalf("tokenCount(%d) = %q has an invalid mantissa %q (%v)", n, got, body, err)
	}
	if suffix != 'T' && x >= 1000 {
		t.Fatalf("tokenCount(%d) = %q did not move up a unit", n, got)
	}
	if raw, err := json.Marshal(got); err != nil || !utf8.Valid(raw) {
		t.Fatalf("tokenCount(%d) = %q is not JSON safe: %v", n, got, err)
	}
}

// TestTokenCountSeededProperty compares tokenCount against an independent
// implementation across 16 deterministic seeds and checks format invariants.
func TestTokenCountSeededProperty(t *testing.T) {
	const seeds = 16
	const trialsPerSeed = 120
	units := [...]int64{1_000, 1_000_000, 1_000_000_000, 1_000_000_000_000}
	boundaries := []int64{
		0, 1, 999, 1000, 999_499, 999_500, 999_501,
		999_499_999, 999_500_000, 999_500_001,
		999_499_999_999, 999_500_000_000, 999_500_000_001,
		math.MaxInt64, math.MinInt64, math.MinInt64 + 1,
	}
	var plain, negative, zero int
	var byUnit [4]int
	var boundaryHits int
	for seed := 1; seed <= seeds; seed++ {
		rng := rand.New(rand.NewPCG(uint64(seed)*0x9e3779b97f4a7c15, uint64(seed)^0x517cc1b727220a95))
		for trial := 0; trial < trialsPerSeed; trial++ {
			var n int64
			switch rng.IntN(9) {
			case 0:
				n = rng.Int64N(1000)
			case 1:
				n = 1000 + rng.Int64N(2001) - 1000
			case 2:
				n = 1000 + rng.Int64N(999_499_000_000_000)
			case 3:
				unit := units[rng.IntN(len(units))]
				n = unit*999 + rng.Int64N(2001) - 1000
				if n < 0 || n > math.MaxInt64 {
					n = unit
				}
			case 4:
				unit := units[rng.IntN(len(units))]
				n = unit * int64(1+rng.IntN(999))
				if n < 0 || n > math.MaxInt64 {
					n = math.MaxInt64 - rng.Int64N(1000)
				}
			case 5:
				n = math.MaxInt64 - rng.Int64N(5000)
			case 6:
				n = math.MinInt64 + rng.Int64N(5000)
			case 7:
				n = -rng.Int64N(math.MaxInt64 / 2)
			default:
				n = int64(rng.Uint64())
			}
			if trial%15 == 0 {
				n = boundaries[(seed+trial/15)%len(boundaries)]
				boundaryHits++
			}
			got := tokenCount(n)
			want := referenceTokenCount(n)
			if got != want {
				t.Fatalf("seed %d trial %d: tokenCount(%d) = %q, reference %q", seed, trial, n, got, want)
			}
			checkTokenText(t, n, got)
			switch {
			case n == 0:
				zero++
			case n < 0:
				negative++
			}
			switch got[len(got)-1] {
			case 'K':
				byUnit[0]++
			case 'M':
				byUnit[1]++
			case 'B':
				byUnit[2]++
			case 'T':
				byUnit[3]++
			default:
				plain++
			}
		}
	}
	if plain == 0 || negative == 0 || zero == 0 || boundaryHits == 0 {
		t.Fatalf("vacuous token property: plain=%d negative=%d zero=%d boundaries=%d", plain, negative, zero, boundaryHits)
	}
	for i, count := range byUnit {
		if count == 0 {
			t.Fatalf("vacuous token property: unit %d never observed", i)
		}
	}
}

func TestTokenCountConcurrent(t *testing.T) {
	values := []int64{
		math.MinInt64, math.MinInt64 + 1, -999_500, -1000, -1, 0, 1, 999,
		1000, 999_499, 999_500, 999_999, 1_000_000, 999_500_000,
		999_500_000_000, math.MaxInt64 - 1, math.MaxInt64,
	}
	want := make(map[int64]string, len(values))
	for _, n := range values {
		want[n] = referenceTokenCount(n)
		if got := tokenCount(n); got != want[n] {
			t.Fatalf("tokenCount(%d) = %q, want %q", n, got, want[n])
		}
	}
	const workers = 8
	const iterations = 120
	var wg sync.WaitGroup
	errCh := make(chan string, workers)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				n := values[(id+i)%len(values)]
				if got := tokenCount(n); got != want[n] {
					errCh <- "tokenCount mismatch under concurrency"
					return
				}
			}
		}(w)
	}
	waitForWorkers(t, &wg)
	close(errCh)
	for msg := range errCh {
		t.Fatal(msg)
	}
}
