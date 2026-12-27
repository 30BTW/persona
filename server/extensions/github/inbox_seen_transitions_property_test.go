package github

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/extensions/github/internal/wire"
)

// detailOutcome classifies how one issue detail read answers.
type detailOutcome int

const (
	outcomePermanent404 detailOutcome = iota
	outcomePermanent403
	outcome401
	outcome407
	outcome408
	outcome429
	outcome500
	outcomeReadable
)

func (o detailOutcome) transient() bool {
	switch o {
	case outcome401, outcome407, outcome408, outcome429, outcome500:
		return true
	default:
		return false
	}
}

type propertyThread struct {
	id      int
	number  int
	outcome detailOutcome
	stamp   string
}

type transitionCoverage struct {
	permanent   int
	truncated   int
	transient   int
	proxyAuth   int
	stampBumped int
	seenSkipped int
	advanced    int
}

// TestPollerSeenStateTransitions is a bounded model-based property for the
// inbox detail scheduler. A shuffled, multi-round sequence of notifications is
// run through the real Poller; an independent oracle mirrors the seen-stamp,
// budget and retry rules, and the test compares the calls, persisted seen
// state and watermark each round. Coverage counters fail the test if any
// required transition is never exercised.
func TestPollerSeenStateTransitions(t *testing.T) {
	coverage := transitionCoverage{}

	rapid.Check(t, func(rt *rapid.T) {
		seed := uint64(rapid.Int64().Draw(rt, "seed"))
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))

		// One fixed thread per category guarantees every transition is reachable;
		// extra threads randomize the pool size and ordering.
		outcomes := []detailOutcome{
			outcomePermanent404, outcomePermanent403, outcome407, outcome500, outcomeReadable,
		}
		total := len(outcomes) + rng.IntN(7)
		threads := make([]*propertyThread, 0, total)
		base := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
		for i := 0; i < total; i++ {
			o := detailOutcome(rng.IntN(int(outcomeReadable) + 1))
			if i < len(outcomes) {
				o = outcomes[i]
			}
			stamp := base.Add(time.Duration(i) * time.Second).UTC().Format(time.RFC3339)
			threads = append(threads, &propertyThread{id: i + 1, number: 100 + i, outcome: o, stamp: stamp})
		}

		seen := map[int]string{} // thread id -> stamp the oracle expects persisted
		currentOrder := make([]*propertyThread, len(threads))
		copy(currentOrder, threads)
		marker := ""
		var issueCalls []int
		var bumped map[int]bool

		req := Request(func(_ context.Context, method, path string, _ http.Header, out any) (int, http.Header, error) {
			switch {
			case strings.HasPrefix(path, "/notifications?"):
				notifications := make([]wire.Notification, 0, len(currentOrder))
				for _, th := range currentOrder {
					var n wire.Notification
					n.ID = wire.NotificationID(fmt.Sprintf("n-%d", th.id))
					n.Reason = "mention"
					n.UpdatedAt, _ = time.Parse(time.RFC3339, th.stamp)
					n.Subject.Type = wire.SubjectIssue
					n.Subject.URL = fmt.Sprintf("https://api.github.com/repos/example-org/example-repo/issues/%d", th.number)
					n.Repository.FullName = "example-org/example-repo"
					notifications = append(notifications, n)
				}
				raw, _ := json.Marshal(notifications)
				if err := json.Unmarshal(raw, out); err != nil {
					return http.StatusInternalServerError, nil, err
				}
				return http.StatusOK, http.Header{"Last-Modified": {marker}}, nil
			case strings.Contains(path, "/comments"):
				_ = json.Unmarshal([]byte(`[]`), out)
				return http.StatusOK, http.Header{}, nil
			case strings.Contains(path, "/issues/"):
				rest := strings.TrimPrefix(path, "/repos/example-org/example-repo/issues/")
				rest = strings.SplitN(rest, "?", 2)[0]
				number := 0
				if _, err := fmt.Sscanf(rest, "%d", &number); err != nil {
					return http.StatusNotFound, http.Header{}, err
				}
				issueCalls = append(issueCalls, number)
				for _, th := range threads {
					if th.number != number {
						continue
					}
					switch th.outcome {
					case outcomePermanent404:
						return http.StatusNotFound, http.Header{}, fmt.Errorf("GitHub GET: 404 Not Found")
					case outcomePermanent403:
						return http.StatusForbidden, http.Header{}, fmt.Errorf("GitHub GET: 403 Forbidden")
					case outcome401:
						return http.StatusUnauthorized, http.Header{}, fmt.Errorf("GitHub GET: 401 Unauthorized")
					case outcome407:
						return http.StatusProxyAuthRequired, http.Header{}, fmt.Errorf("GitHub GET: 407 Proxy Authentication Required")
					case outcome408:
						return http.StatusRequestTimeout, http.Header{}, fmt.Errorf("GitHub GET: 408 Request Timeout")
					case outcome429:
						return http.StatusTooManyRequests, http.Header{}, fmt.Errorf("GitHub GET: 429 Too Many Requests")
					case outcome500:
						return http.StatusInternalServerError, http.Header{}, fmt.Errorf("GitHub GET: 500 Internal Server Error")
					case outcomeReadable:
						body := fmt.Sprintf(`{"number":%d,"title":"Issue","state":"open","body":"x","comments":0,"user":{"login":"alice"},"html_url":"https://github.com/example-org/example-repo/issues/%d","created_at":%q,"updated_at":%q}`,
							number, number, th.stamp, th.stamp)
						_ = json.Unmarshal([]byte(body), out)
						return http.StatusOK, http.Header{}, nil
					}
				}
				return http.StatusNotFound, http.Header{}, fmt.Errorf("unknown issue %d", number)
			default:
				return http.StatusNotFound, http.Header{}, fmt.Errorf("unexpected %s %s", method, path)
			}
		})

		var inbox Inbox
		hooks := InboxIO{
			Account:      func(context.Context) string { return "me" },
			RatesLow:     func() bool { return false },
			PauseLeft:    func() time.Duration { return 0 },
			MaxDetails:   DefaultMaxDetails,
			AvatarRef:    func(context.Context, string, string) string { return "" },
			PreviousLast: func(context.Context, string) string { return "" },
		}
		advanceClock := func(th *propertyThread) {
			t, _ := time.Parse(time.RFC3339, th.stamp)
			th.stamp = t.Add(time.Duration(1+rng.IntN(5)) * time.Second).UTC().Format(time.RFC3339)
		}

		rounds := 6 + rng.IntN(6)
		for round := 0; round < rounds; round++ {
			// Scaffold coverage: round 0 truncates with a tiny budget; round 1
			// re-reads every bumped stamp; round 2 keeps half known; the final
			// round recovers transients and advances the watermark. Middle rounds
			// are randomized.
			bumped = map[int]bool{}
			var budget int
			switch {
			case round == 0:
				budget = 1
			case round == 1:
				budget = 100
				for _, th := range threads {
					advanceClock(th)
					bumped[th.id] = true
				}
			case round == rounds-1:
				budget = 100
				for _, th := range threads {
					if th.outcome.transient() {
						th.outcome = outcomeReadable
					}
					advanceClock(th)
					bumped[th.id] = true
				}
			case round == 2:
				budget = 100
				for i, th := range threads {
					if i%2 == 0 {
						advanceClock(th)
						bumped[th.id] = true
					}
				}
			default:
				budget = []int{1, 2, 3, 50}[rng.IntN(4)]
				for _, th := range threads {
					if rng.IntN(2) == 0 {
						advanceClock(th)
						bumped[th.id] = true
					}
					if rng.IntN(8) == 0 {
						th.outcome = detailOutcome(rng.IntN(int(outcomeReadable) + 1))
						advanceClock(th)
						bumped[th.id] = true
					}
				}
			}
			hooks.MaxDetails = budget
			poller := inbox.Poller(req, Rules{}, hooks)

			order := append([]*propertyThread(nil), threads...)
			rng.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
			currentOrder = order
			marker = time.Date(2026, 12, 27, 9, round, 0, 0, time.UTC).Format(http.TimeFormat)
			issueCalls = nil

			_, _, pollErr := poller.Poll(context.Background())
			if pollErr != nil {
				rt.Fatalf("round %d poll: %v", round, pollErr)
			}

			// Independent oracle over the shuffled order.
			oracleSeen := map[int]string{}
			for id, stamp := range seen {
				oracleSeen[id] = stamp
			}
			remaining := budget
			expectedCalls := []int{}
			transientCalled := false
			truncated := false
			seenSkipped := false
			for _, th := range order {
				if seen[th.id] == th.stamp {
					seenSkipped = true
					continue
				}
				if remaining == 0 {
					truncated = true
					continue
				}
				remaining--
				expectedCalls = append(expectedCalls, th.number)
				switch th.outcome {
				case outcomePermanent404, outcomePermanent403, outcomeReadable:
					seen[th.id] = th.stamp
					oracleSeen[th.id] = th.stamp
					if th.outcome != outcomeReadable {
						coverage.permanent++
					}
				default:
					transientCalled = true
					if th.outcome == outcome407 {
						coverage.proxyAuth++
					}
					// Transient failures leave any prior stamp untouched.
				}
				if bumped[th.id] {
					coverage.stampBumped++
				}
			}
			if truncated {
				coverage.truncated++
			}
			if transientCalled {
				coverage.transient++
			}
			if seenSkipped {
				coverage.seenSkipped++
			}

			if strings.Join(intsToStrings(issueCalls), ",") != strings.Join(intsToStrings(expectedCalls), ",") {
				rt.Fatalf("round %d calls %v, want %v (budget %d)", round, issueCalls, expectedCalls, budget)
			}

			// Compare the persisted seen state with the oracle.
			inbox.mu.Lock()
			actual := map[int]string{}
			for id, stamp := range inbox.seen {
				if n, err := strconv.Atoi(strings.TrimPrefix(string(id), "n-")); err == nil {
					actual[n] = stamp
				}
			}
			inbox.mu.Unlock()
			if len(actual) != len(oracleSeen) {
				rt.Fatalf("round %d seen size %d, want %d", round, len(actual), len(oracleSeen))
			}
			for id, stamp := range oracleSeen {
				if actual[id] != stamp {
					rt.Fatalf("round %d seen[%d] = %q, want %q", round, id, actual[id], stamp)
				}
			}

			expectedAdvance := !(transientCalled || truncated)
			if expectedAdvance {
				if inbox.lastModified != marker {
					rt.Fatalf("round %d watermark = %q, want advance to %q", round, inbox.lastModified, marker)
				}
				coverage.advanced++
			} else if inbox.lastModified == marker {
				rt.Fatalf("round %d watermark advanced despite retry/truncation", round)
			}
		}
	})

	t.Logf("transition coverage: %+v", coverage)
	if coverage.permanent == 0 || coverage.truncated == 0 || coverage.transient == 0 ||
		coverage.proxyAuth == 0 || coverage.stampBumped == 0 || coverage.seenSkipped == 0 ||
		coverage.advanced == 0 {
		t.Fatalf("property did not cover every transition: %+v", coverage)
	}
}

func intsToStrings(in []int) []string {
	out := make([]string, len(in))
	for i, v := range in {
		out[i] = fmt.Sprint(v)
	}
	return out
}
