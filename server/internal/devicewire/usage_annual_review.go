package devicewire

import "github.com/nwverse/persona/server/internal/wireids"

// Annual review (Year in Review): GET /api/v1/usage/annual-review[?year=YYYY] and
// PUT /api/v1/usage/annual-review/seen. The manager aggregates the user's token usage over a calendar year in the
// user's configured time zone and tracks a monotonic cross-device seen_year in manager settings so each client shows
// the annual review automatically at most once per year during the Dec 20 – Jan 10 window.

const (
	UsageAnnualReviewRoute     = "GET /api/v1/usage/annual-review"
	UsageAnnualReviewSeenRoute = "PUT /api/v1/usage/annual-review/seen"
)

func init() {
	UsageRoutes = append(UsageRoutes, UsageAnnualReviewRoute, UsageAnnualReviewSeenRoute)
}

// UsageRouteRequiresDeviceWrite reports whether a pattern in UsageRoutes requires one of the user's own signed-in
// devices (userDeviceWrite) instead of the hub's master token, a pairing code, or a read-only/answer-only device.
func UsageRouteRequiresDeviceWrite(pattern string) bool {
	return pattern == UsageDetailsRoute || pattern == UsageRefreshRoute || pattern == UsageAnnualReviewSeenRoute
}

// AnnualReviewTokens are the token totals of one annual review bucket (a day, month, agent, machine, model or
// project), with total_tokens precomputed as input + output + cache_read + cache_write so clients never re-derive it.
type AnnualReviewTokens struct {
	TotalTokens int64 `json:"total_tokens"`
	Input       int64 `json:"input"`
	Output      int64 `json:"output"`
	CacheRead   int64 `json:"cache_read"`
	CacheWrite  int64 `json:"cache_write"`
}

// AnnualReviewPeakDay is the single highest-token calendar day in the reviewed year.
type AnnualReviewPeakDay struct {
	Date string `json:"date"` // 2006-01-02 in the user's time zone
	AnnualReviewTokens
}

// AnnualReviewMonth is one calendar month (1–12) of the reviewed year.
type AnnualReviewMonth struct {
	Month int `json:"month"` // 1–12
	AnnualReviewTokens
}

// AnnualReviewAgent is one agent / harness's share of the reviewed year, largest first.
type AnnualReviewAgent struct {
	Agent string `json:"agent"`
	AnnualReviewTokens
}

// AnnualReviewMachine is one machine's share of the reviewed year, largest first.
type AnnualReviewMachine struct {
	ID   wireids.MachineID `json:"id"`
	Name string            `json:"name"`
	AnnualReviewTokens
}

// AnnualReviewModel is one model's share of the reviewed year, largest first (capped to Top 8).
type AnnualReviewModel struct {
	Model string `json:"model"`
	AnnualReviewTokens
}

// AnnualReviewProject is one project's share of the reviewed year, largest first (capped to Top 8).
type AnnualReviewProject struct {
	Key  string           `json:"key"`
	Kind UsageProjectKind `json:"kind"`
	Name string           `json:"name"`
	AnnualReviewTokens
}

// AnnualReview is GET /api/v1/usage/annual-review's response body.
type AnnualReview struct {
	Year              int                   `json:"year"`
	Zone              string                `json:"zone"`
	Stored            bool                  `json:"stored"`
	InWindow          bool                  `json:"in_window"`
	WindowYear        int                   `json:"window_year"`
	WindowStart       string                `json:"window_start"`
	WindowEnd         string                `json:"window_end"`
	Seen              bool                  `json:"seen"`
	SeenYear          int                   `json:"seen_year"`
	ShouldAutoShow    bool                  `json:"should_auto_show"`
	Total             UsageTokens           `json:"total"`
	TotalTokens       int64                 `json:"total_tokens"`
	ActiveDays        int                   `json:"active_days"`
	LongestStreakDays int                   `json:"longest_streak_days"`
	PeakDay           *AnnualReviewPeakDay  `json:"peak_day,omitempty"`
	Months            []AnnualReviewMonth   `json:"months"`
	Agents            []AnnualReviewAgent   `json:"agents"`
	Machines          []AnnualReviewMachine `json:"machines"`
	Models            []AnnualReviewModel   `json:"models"`
	Projects          []AnnualReviewProject `json:"projects"`
}

// AnnualReviewSeenRequest is PUT /api/v1/usage/annual-review/seen's request body.
type AnnualReviewSeenRequest struct {
	Year int `json:"year"`
}

// AnnualReviewSeenReply is PUT /api/v1/usage/annual-review/seen's response body.
type AnnualReviewSeenReply struct {
	SeenYear int `json:"seen_year"`
}
