package selfcheck

import (
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/repositorywire"
)

// Match visible ASCII URL characters only (excluding delimiters), so CJK prose
// and fullwidth punctuation immediately after a URL terminate the match cleanly.
var httpURLPattern = lazyre.New(`(?i)https?://[A-Za-z0-9\-._~:/?#@!$&*+,;=%]+`)

// TodoSample carries the pre-extracted read-only efficiency signals of one todo.
// All fields stay unexported to respect application record boundaries.
type TodoSample struct {
	completedAt    time.Time
	excludedProbe  bool
	hasPR          bool
	urls           []string
	texts          []string
	hasReview      bool
	reviewAt       time.Time
	reviewProbe    bool
	reviewState    assistantwire.AutoReviewRunState
	reviewOutcome  assistantwire.AutoReviewOutcome
	reviewBlocking int
}

// NewTodoSample starts building an efficiency sample for one todo.
func NewTodoSample(excludedProbe bool) TodoSample {
	return TodoSample{excludedProbe: excludedProbe}
}

// WithCompleted attaches a todo's completion timestamp (zero means not completed or excluded such as cancelled/start-error).
func (s TodoSample) WithCompleted(doneAt time.Time) TodoSample {
	s.completedAt = doneAt
	return s
}

// WithKnownPR marks the todo as already having a verified PR/MR delivery link (e.g. from stored repository links).
func (s TodoSample) WithKnownPR(hasPR bool) TodoSample {
	s.hasPR = s.hasPR || hasPR
	return s
}

// WithURLs attaches direct URL fields (such as PRURL, PRs, PRStatus.URL, and deliverable artifact URLs).
func (s TodoSample) WithURLs(urls ...string) TodoSample {
	s.urls = append(s.urls, urls...)
	return s
}

// WithTexts attaches prose/result/notes fields scanned conservatively for valid PR/MR URLs.
func (s TodoSample) WithTexts(texts ...string) TodoSample {
	s.texts = append(s.texts, texts...)
	return s
}

// WithAutoReview attaches the todo's latest independent auto-review run signals.
// at should be EndedAt when present, falling back to StartedAt.
func (s TodoSample) WithAutoReview(
	at time.Time,
	probeDir bool,
	state assistantwire.AutoReviewRunState,
	outcome assistantwire.AutoReviewOutcome,
	blocking int,
) TodoSample {
	s.hasReview = true
	s.reviewAt = at
	s.reviewProbe = probeDir
	s.reviewState = state
	s.reviewOutcome = outcome
	s.reviewBlocking = blocking
	return s
}

// ComputeEfficiency aggregates 24h and 7d completed todos, PR/MR deliverables, terminal auto-review
// outcomes, and tokens per completed todo over the half-open windows [win24hStart, until) and [win7dStart, until).
func ComputeEfficiency(
	samples []TodoSample,
	win7dStart, win24hStart, until time.Time,
	totalTokens7d int64,
	usageUnknown bool,
) *assistantwire.SelfCheckEfficiency {
	eff := &assistantwire.SelfCheckEfficiency{}
	for _, s := range samples {
		if !s.excludedProbe && inHalfOpen(s.completedAt, win7dStart, until) {
			eff.TodosCompleted7d++
			in24h := !s.completedAt.Before(win24hStart)
			if in24h {
				eff.TodosCompleted24h++
			}
			if s.hasPR || hasAnyPRDeliverable(s.urls, s.texts) {
				eff.PRDeliverables7d++
				if in24h {
					eff.PRDeliverables24h++
				}
			}
		}
		if !s.hasReview || s.excludedProbe || s.reviewProbe || !inHalfOpen(s.reviewAt, win7dStart, until) {
			continue
		}
		switch s.reviewState {
		case assistantwire.AutoReviewRunStateRunning,
			assistantwire.AutoReviewRunStateSkipped,
			assistantwire.AutoReviewRunStateCancelled:
		case assistantwire.AutoReviewRunStateBlocking:
			eff.AutoReviewBlocking7d++
		case assistantwire.AutoReviewRunStateClean:
			if s.reviewBlocking > 0 {
				eff.AutoReviewBlocking7d++
			} else {
				eff.AutoReviewClean7d++
			}
		case assistantwire.AutoReviewRunStateFailed:
			eff.AutoReviewFailed7d++
		default:
			switch s.reviewOutcome {
			case assistantwire.AutoReviewOutcomeBlocking, assistantwire.AutoReviewOutcomeReworkCapReached:
				eff.AutoReviewBlocking7d++
			case assistantwire.AutoReviewOutcomeClean:
				eff.AutoReviewClean7d++
			case assistantwire.AutoReviewOutcomeFailed,
				assistantwire.AutoReviewOutcomeTimedOut,
				assistantwire.AutoReviewOutcomeBudgetExceeded,
				assistantwire.AutoReviewOutcomePermissionBlocked,
				assistantwire.AutoReviewOutcomeUnavailable:
				eff.AutoReviewFailed7d++
			}
		}
	}
	eff.AutoReviewCleanRate7d = FiniteRatio(int64(eff.AutoReviewClean7d), int64(eff.AutoReviewClean7d+eff.AutoReviewBlocking7d))
	if !usageUnknown && eff.TodosCompleted7d > 0 && totalTokens7d > 0 {
		eff.TokensPerCompletedTodo7d = totalTokens7d / int64(eff.TodosCompleted7d)
	}
	return eff
}

// HasEfficiencySignal reports whether eff carries unknown state or any non-zero output/review activity.
func HasEfficiencySignal(eff *assistantwire.SelfCheckEfficiency) bool {
	if eff == nil {
		return false
	}
	return eff.Unknown || HasEfficiencyDisplay(eff)
}

// HasEfficiencyDisplay reports whether eff has known, non-zero efficiency activity worth rendering in rep.Lines.
func HasEfficiencyDisplay(eff *assistantwire.SelfCheckEfficiency) bool {
	if eff == nil || eff.Unknown {
		return false
	}
	return eff.TodosCompleted24h > 0 ||
		eff.TodosCompleted7d > 0 ||
		eff.PRDeliverables24h > 0 ||
		eff.PRDeliverables7d > 0 ||
		eff.AutoReviewClean7d > 0 ||
		eff.AutoReviewBlocking7d > 0 ||
		eff.AutoReviewFailed7d > 0
}

func inHalfOpen(at, start, end time.Time) bool {
	return !at.IsZero() && !at.Before(start) && at.Before(end)
}

func hasAnyPRDeliverable(urls, texts []string) bool {
	for _, raw := range urls {
		if IsValidPRURL(raw) {
			return true
		}
	}
	for _, text := range texts {
		if ContainsPRURL(text) {
			return true
		}
	}
	return false
}

// ContainsPRURL reports whether text contains at least one valid pull-request or merge-request URL.
func ContainsPRURL(text string) bool {
	if text == "" {
		return false
	}
	for _, match := range httpURLPattern.FindAllString(text, -1) {
		if IsValidPRURL(match) {
			return true
		}
	}
	return false
}

// IsValidPRURL validates whether raw is a conservative HTTP(S) pull-request or merge-request URL
// (e.g. GitHub /pull/<n>, GitLab /-/merge_requests/<n> or /merge_requests/<n>, or /pulls/<n>).
func IsValidPRURL(raw string) bool {
	clean := trimURLPunctuation(raw)
	if clean == "" {
		return false
	}
	u, err := url.Parse(clean)
	if err != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || strings.TrimSpace(u.Hostname()) == "" {
		return false
	}
	u.RawQuery, u.ForceQuery = "", false
	u.Fragment, u.RawFragment = "", ""
	u.Path = strings.TrimRight(u.Path, "/")
	if u.RawPath != "" {
		u.RawPath = strings.TrimRight(u.RawPath, "/")
	}
	if _, link, err := repositorywire.ParseTaskLink(u.String()); err == nil && link.Kind == "pull_request" {
		return true
	}
	parts := nonEmptyPathSegments(u.Path)
	for i := len(parts) - 1; i >= 3; i-- {
		if !isPositiveIntSegment(parts[i]) {
			continue
		}
		if !isAllowedPRTail(parts[i+1:]) {
			continue
		}
		seg := strings.ToLower(parts[i-1])
		switch seg {
		case "pull", "pulls", "pull-requests":
			// Require at least <owner>/<repo>/pull/<n>.
			if i >= 3 && parts[i-2] != "-" {
				return true
			}
		case "merge_requests":
			// Support both <group>/<project>/-/merge_requests/<n> and <group>/<project>/merge_requests/<n>.
			if parts[i-2] == "-" {
				if i >= 4 {
					return true
				}
			} else if i >= 3 {
				return true
			}
		}
	}
	return false
}

func trimURLPunctuation(raw string) string {
	return strings.TrimRightFunc(strings.TrimSpace(raw), func(r rune) bool {
		switch r {
		case '.', ',', ';', ':', '!', '?', ')', ']', '}', '>', '\'', '"', '`',
			'\u3002', '\uff0c', '\u3001', '\uff1b', '\uff1a', '\uff01', '\uff1f',
			'\uff09', '\u3011', '\u300b', '\u300d', '\u300f':
			return true
		default:
			return false
		}
	})
}

func nonEmptyPathSegments(p string) []string {
	raw := strings.Split(p, "/")
	out := make([]string, 0, len(raw))
	for _, seg := range raw {
		if seg != "" {
			out = append(out, seg)
		}
	}
	return out
}

func isPositiveIntSegment(seg string) bool {
	if seg == "" || seg[0] < '1' || seg[0] > '9' {
		return false
	}
	n, err := strconv.ParseUint(seg, 10, 64)
	return err == nil && n > 0
}

func isAllowedPRTail(tail []string) bool {
	switch len(tail) {
	case 0:
		return true
	case 1:
		return isKnownPRSubpath(tail[0])
	case 2:
		switch strings.ToLower(tail[0]) {
		case "commits":
			return isHexSHA(tail[1])
		case "checks":
			return isPositiveIntSegment(tail[1])
		default:
			return false
		}
	default:
		return false
	}
}

func isHexSHA(seg string) bool {
	if len(seg) < 7 || len(seg) > 64 {
		return false
	}
	for i := range len(seg) {
		c := seg[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func isKnownPRSubpath(seg string) bool {
	switch strings.ToLower(seg) {
	case "diffs", "diff", "commits", "pipelines", "checks", "changes", "files", "overview", "activity", "notes":
		return true
	default:
		return false
	}
}

// FormatCompactTokens formats a positive token count concisely (e.g. 950, 12.5K, 1.2M, 3.4B).
func FormatCompactTokens(n int64) string {
	if n < 0 {
		n = 0
	}
	formatScaled := func(v float64, unit string) string {
		s := strings.TrimSuffix(strconv.FormatFloat(v, 'f', 1, 64), ".0")
		return s + unit
	}
	switch {
	case n >= 1_000_000_000:
		return formatScaled(float64(n)/1_000_000_000, "B")
	case n >= 1_000_000:
		return formatScaled(float64(n)/1_000_000, "M")
	case n >= 1_000:
		return formatScaled(float64(n)/1_000, "K")
	default:
		return strconv.FormatInt(n, 10)
	}
}
