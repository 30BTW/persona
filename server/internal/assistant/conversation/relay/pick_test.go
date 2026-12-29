package relay

import (
	"fmt"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestPick(t *testing.T) {
	const maxWait = 5 * time.Minute
	fresh, old, older := start.Add(-time.Minute), start.Add(-maxWait), start.Add(-time.Hour)
	for name, tc := range map[string]struct {
		queue []Candidate
		at    int
		wait  time.Duration
	}{
		"nothing":                          {nil, -1, 0},
		"in order":                         {[]Candidate{{since: fresh}, {since: fresh}}, 0, 0},
		"the owner's word":                 {[]Candidate{{rank: 0, waits: true}, {rank: 6, owner: true}}, 1, 0},
		"somebody waits for it":            {[]Candidate{{rank: 6, since: older}, {rank: 1, waits: true, since: fresh}}, 1, 0},
		"the oldest that waited too long":  {[]Candidate{{rank: 2, urgent: true, since: fresh}, {rank: 6, since: old}, {rank: 6, since: older}}, 2, 0},
		"urgent":                           {[]Candidate{{rank: 1, since: fresh}, {rank: 4, urgent: true, since: fresh}}, 1, 0},
		"rank":                             {[]Candidate{{rank: 6, since: fresh}, {rank: 4, since: fresh}}, 1, 0},
		"held":                             {[]Candidate{{hold: time.Minute}, {hold: time.Second}, {hold: time.Hour}}, -1, time.Second},
		"failed last, another goes first":  {[]Candidate{{passed: true, rank: 0, waits: true, since: fresh}, {rank: 6, since: fresh}}, 1, 0},
		"failed last, nothing else":        {[]Candidate{{hold: time.Minute}, {passed: true}, {passed: true}}, 1, 0},
		"failed last, but waited too long": {[]Candidate{{passed: true, since: old}, {since: fresh}}, 0, 0},
	} {
		if at, wait := Pick(tc.queue, start, maxWait); at != tc.at || wait != tc.wait {
			t.Errorf("%s: %d after %v, want %d after %v", name, at, wait, tc.at, tc.wait)
		}
	}
}

func TestRapidPick(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	const maxWait = 5 * time.Minute

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 12).Draw(rt, "n")
		items := make([]Candidate, n)
		for i := range n {
			var hold time.Duration
			if rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("held_%d", i)) == 0 {
				hold = time.Duration(rapid.IntRange(1, 300).Draw(rt, fmt.Sprintf("holdSec_%d", i))) * time.Second
			}
			stuck := rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("stuck_%d", i)) == 0
			owner := rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("owner_%d", i)) == 0
			rank := rapid.IntRange(0, 6).Draw(rt, fmt.Sprintf("rank_%d", i))
			waits, urgent := rank <= 1, rank == 2 || rank == 3
			var queuedSince time.Time
			switch rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("ageMode_%d", i)) {
			case 1:
				queuedSince = now.Add(-time.Duration(rapid.IntRange(1, 240).Draw(rt, fmt.Sprintf("freshAge_%d", i))) * time.Second)
			case 2:
				queuedSince = now.Add(-maxWait - time.Duration(rapid.IntRange(0, 600).Draw(rt, fmt.Sprintf("oldAge_%d", i)))*time.Second)
			case 3:
				queuedSince = now
			}
			items[i] = Candidate{hold: hold, passed: stuck, owner: owner, waits: waits, urgent: urgent, rank: rank, since: queuedSince}
		}

		idx, wait := Pick(items, now, maxWait)

		isUnagedStuck := func(m Candidate) bool {
			return m.passed && (m.since.IsZero() || now.Sub(m.since) < maxWait)
		}
		var minHold time.Duration
		hasHealthy := false
		firstUnagedStuck := -1
		hasHealthyOwner := false
		hasHealthyFirst := false
		hasHealthyWaits := false

		for j, m := range items {
			if m.hold > 0 {
				if minHold == 0 || m.hold < minHold {
					minHold = m.hold
				}
				continue
			}
			if isUnagedStuck(m) {
				if firstUnagedStuck < 0 {
					firstUnagedStuck = j
				}
				continue
			}
			hasHealthy = true
			if m.owner {
				hasHealthyOwner = true
			}
			if m.rank == 0 {
				hasHealthyFirst = true
			}
			if m.waits {
				hasHealthyWaits = true
			}
		}

		if !hasHealthy && firstUnagedStuck < 0 {
			if idx != -1 || wait != minHold {
				rt.Fatalf("all held/empty: got (%d, %v), want (-1, %v)", idx, wait, minHold)
			}
			return
		}

		if idx < 0 || idx >= len(items) || wait != 0 {
			rt.Fatalf("eligible item existed: got (%d, %v)", idx, wait)
		}
		chosen := items[idx]
		if chosen.hold > 0 {
			rt.Fatalf("picked held item %d with hold %v", idx, chosen.hold)
		}
		if hasHealthy {
			if isUnagedStuck(chosen) {
				rt.Fatalf("picked unaged stuck item %d while healthy candidate existed", idx)
			}
			if hasHealthyOwner && !chosen.owner {
				rt.Fatalf("picked non-owner item %d while eligible owner candidate existed", idx)
			}
			if !hasHealthyOwner && hasHealthyFirst && chosen.rank != 0 {
				rt.Fatalf("picked rank %d while one of rank 0 existed", chosen.rank)
			}
			if !hasHealthyOwner && hasHealthyWaits && !chosen.waits {
				rt.Fatalf("picked rank %d while one somebody waits for existed", chosen.rank)
			}
		} else if idx != firstUnagedStuck {
			rt.Fatalf("all-stuck fallback picked %d, want first unaged stuck %d", idx, firstUnagedStuck)
		}
	})
}
