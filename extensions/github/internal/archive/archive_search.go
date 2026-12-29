package archive

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/github/internal/ghwire"
)

const (
	archiveSearchPageSize = 100
	ArchiveSearchWindow   = 1000 // GitHub search exposes no results beyond this window.
	// archiveSearchOverlap is how far back before cur.Since normal search queries
	// look so items with slightly out-of-order updated_at timestamps near page or
	// checkpoint boundaries are still discovered without being skipped.
	archiveSearchOverlap = 60 * time.Second
)

var errArchiveSearchPaused = errors.New("GitHub archive search paused for quota")

type archiveSearchResult struct {
	Total      int     `json:"total_count"`
	Incomplete bool    `json:"incomplete_results"`
	Items      []Issue `json:"items"`
	Remaining  int     `json:"-"`
	RateLimit  int     `json:"-"`
	QuotaKnown bool    `json:"-"`
}

func archiveThread(it Issue) string { return ThreadID(it.Repo(), it.Number) }

func (c *Archive) archiveSearch(ctx context.Context, updated string, page int) (archiveSearchResult, error) {
	var res archiveSearchResult
	if c.ratesLow() || c.searchQuotaLow() {
		return res, errArchiveSearchPaused
	}
	q := url.Values{"q": {"involves:@me updated:" + updated}, "sort": {"updated"}, "order": {"asc"},
		"per_page": {fmt.Sprint(archiveSearchPageSize)}, "page": {fmt.Sprint(page)}}
	headers, err := c.request.get(ctx, "/search/issues?"+q.Encode(), &res)
	if err != nil {
		return res, err
	}
	remaining, remainingErr := strconv.Atoi(headers.Get("X-RateLimit-Remaining"))
	limit, limitErr := strconv.Atoi(headers.Get("X-RateLimit-Limit"))
	if headers.Get("X-RateLimit-Resource") == "search" && remainingErr == nil && limitErr == nil && limit > 0 {
		res.Remaining, res.RateLimit, res.QuotaKnown = remaining, limit, true
	}
	if res.Incomplete || res.Total < 0 || len(res.Items) != min(archiveSearchPageSize, max(0, res.Total-(page-1)*archiveSearchPageSize)) {
		return res, errors.New("GitHub archive search returned incomplete results; retry")
	}
	seen := make(map[string]bool, len(res.Items))
	for _, it := range res.Items {
		thread := archiveThread(it)
		if it.Number <= 0 || it.UpdatedAt.IsZero() || !validArchiveRepo(it.Repo()) || seen[thread] {
			return res, errors.New("GitHub archive search returned inconsistent results; retry")
		}
		seen[thread] = true
	}
	sortArchiveSearchItems(res.Items)
	return res, nil
}

// sortArchiveSearchItems orders a validated search page deterministically by
// UpdatedAt ascending, breaking ties by repository name and issue number.
// GitHub's search index can return slightly non-monotonic updated_at values
// within a page; sorting in place lets archive sync make steady progress
// instead of rejecting the page in a retry loop.
func sortArchiveSearchItems(items []Issue) {
	slices.SortStableFunc(items, func(a, b Issue) int {
		if c := a.UpdatedAt.Compare(b.UpdatedAt); c != 0 {
			return c
		}
		if c := strings.Compare(a.Repo(), b.Repo()); c != 0 {
			return c
		}
		return cmp.Compare(a.Number, b.Number)
	})
}

// archiveItemSeen reports whether thread at updatedAt was already archived
// within the current cursor/overlap window and should be skipped.
func archiveItemSeen(cur *ArchiveCursor, thread string, at, overlapFloor time.Time) bool {
	if at.Before(overlapFloor) {
		return true
	}
	if at.Equal(cur.Since) && cur.Boundary[thread] {
		return true
	}
	if !at.After(cur.Since) {
		if seenAt, ok := cur.Overlap[thread]; ok && !at.After(seenAt) {
			return true
		}
	}
	return false
}

func hasUnseenBefore(cur *ArchiveCursor, items []Issue, cutoff, overlapFloor time.Time) bool {
	for _, it := range items {
		if !it.UpdatedAt.Before(cutoff) {
			break
		}
		if !archiveItemSeen(cur, archiveThread(it), it.UpdatedAt, overlapFloor) {
			return true
		}
	}
	return false
}

func recordArchiveOverlap(cur *ArchiveCursor, thread string, at time.Time) {
	at = at.UTC()
	if cur.Overlap == nil {
		cur.Overlap = map[string]time.Time{}
	}
	if prev, ok := cur.Overlap[thread]; !ok || at.After(prev) {
		cur.Overlap[thread] = at
	}
}

// pruneArchiveOverlap trims entries older than the search overlap window (and,
// when a poll finishes with no more results, entries at cur.Since itself so a
// later poll still revisits cur.Since for same-second messages). It also caps
// the map to ArchiveSearchWindow newest entries so the cursor stays bounded.
func pruneArchiveOverlap(cur *ArchiveCursor, clearAtSince bool) {
	if len(cur.Overlap) == 0 {
		return
	}
	floor := cur.Since.Add(-archiveSearchOverlap)
	for thread, at := range cur.Overlap {
		if at.Before(floor) || (clearAtSince && !at.Before(cur.Since)) {
			delete(cur.Overlap, thread)
		}
	}
	if len(cur.Overlap) > ArchiveSearchWindow {
		type entry struct {
			thread string
			at     time.Time
		}
		entries := make([]entry, 0, len(cur.Overlap))
		for thread, at := range cur.Overlap {
			entries = append(entries, entry{thread: thread, at: at})
		}
		slices.SortFunc(entries, func(a, b entry) int {
			if c := a.at.Compare(b.at); c != 0 {
				return c
			}
			return strings.Compare(a.thread, b.thread)
		})
		for _, e := range entries[:len(entries)-ArchiveSearchWindow] {
			delete(cur.Overlap, e.thread)
		}
	}
	if len(cur.Overlap) == 0 {
		cur.Overlap = nil
	}
}

// archiveSearchWindow queries GitHub search starting from overlapFloor (up to
// archiveSearchOverlap before cur.Since) so out-of-order threads near page
// boundaries are not missed. If an overlap page contains only already-seen
// threads while more results exist, it advances pages within the search window
// and falls back to >=cur.Since when the overlap window itself is saturated.
func (c *Archive) archiveSearchWindow(ctx context.Context, cur *ArchiveCursor, overlapFloor time.Time) (items []Issue, moreSearch bool, searchPage int, exactBoundary bool, err error) {
	if !overlapFloor.Before(cur.Since) {
		res, searchErr := c.archiveSearch(ctx, ">="+cur.Since.Format(time.RFC3339), 1)
		if searchErr != nil {
			return nil, false, 1, true, searchErr
		}
		return res.Items, res.Total > len(res.Items), 1, true, nil
	}

	stamp := ">=" + overlapFloor.Format(time.RFC3339)
	maxPages := min(ArchiveSearchWindow/archiveSearchPageSize, len(cur.Overlap)/archiveSearchPageSize+2)
	for page := 1; page <= maxPages; page++ {
		res, searchErr := c.archiveSearch(ctx, stamp, page)
		if searchErr != nil {
			return nil, false, page, false, searchErr
		}
		pageMore := res.Total > page*archiveSearchPageSize
		hasUnseen := false
		for _, it := range res.Items {
			if !archiveItemSeen(cur, archiveThread(it), it.UpdatedAt, overlapFloor) {
				hasUnseen = true
				break
			}
		}
		if hasUnseen || !pageMore {
			return res.Items, pageMore, page, false, nil
		}
		// If every item on page 1 is already at cur.Since (a large same-second tie),
		// hand off directly so Changes can start ArchiveBoundaryScan without extra pages.
		if page == 1 && len(cur.Boundary) > 0 && len(res.Items) > 0 &&
			res.Items[0].UpdatedAt.Equal(cur.Since) && res.Items[len(res.Items)-1].UpdatedAt.Equal(cur.Since) {
			return res.Items, pageMore, 1, true, nil
		}
	}

	res, searchErr := c.archiveSearch(ctx, ">="+cur.Since.Format(time.RFC3339), 1)
	if searchErr != nil {
		return nil, false, 1, true, searchErr
	}
	return res.Items, res.Total > len(res.Items), 1, true, nil
}

func validArchiveRepo(repo string) bool {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" || len(owner) > 100 || len(name) > 100 ||
		owner == "." || owner == ".." || name == "." || name == ".." {
		return false
	}
	return validRepoSegment(owner) && validRepoSegment(name)
}

func validRepoSegment(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == '-') {
			return false
		}
	}
	return true
}

func (c *Archive) archivePartialIssue(ctx context.Context, partial ghwire.ArchivePartial) (Issue, int, http.Header, error) {
	var it Issue
	if !validArchiveRepo(partial.Repo) || partial.Number <= 0 {
		return it, 0, nil, errors.New("invalid partial GitHub archive thread in cursor")
	}
	owner, repo, _ := strings.Cut(partial.Repo, "/")
	path := fmt.Sprintf("/repos/%s/%s/issues/%d", url.PathEscape(owner), url.PathEscape(repo), partial.Number)
	code, h, err := c.request(ctx, http.MethodGet, path, nil, &it)
	if err != nil {
		return it, code, h, err
	}
	if it.Number != partial.Number || !strings.EqualFold(it.Repo(), partial.Repo) || it.UpdatedAt.IsZero() {
		return it, code, h, errArchiveMoved
	}
	return it, code, h, nil
}

func newArchiveBoundaryScan(at time.Time, epoch uint64) *ghwire.ArchiveBoundaryScan {
	return &ghwire.ArchiveBoundaryScan{At: at, Page: 1, Total: -1, Epoch: epoch}
}

func resetArchiveScan(s *ghwire.ArchiveBoundaryScan) {
	*s = *newArchiveBoundaryScan(s.At, s.Epoch+1)
}

func validArchiveScan(s *ghwire.ArchiveBoundaryScan, at time.Time) bool {
	return s.At.Equal(at) && s.Generation >= 0 && s.Generation <= 1 && s.Page >= 1 &&
		s.Page <= ArchiveSearchWindow/archiveSearchPageSize && s.Total >= -1 && s.Total <= ArchiveSearchWindow &&
		len(s.First) <= ArchiveSearchWindow && len(s.Current) <= ArchiveSearchWindow && len(s.Ready) <= ArchiveSearchWindow && s.NoRoom >= 0 && s.NoRoom <= 2 &&
		(!s.Validated || s.ProcessPage >= 1 && s.ProcessPage <= ArchiveSearchWindow/archiveSearchPageSize)
}

func archiveBoundaryDone(boundary, ready map[string]bool) bool {
	for thread := range ready {
		if !boundary[thread] {
			return false
		}
	}
	return true
}

func archiveBoundaryMatches(res archiveSearchResult, scan *ghwire.ArchiveBoundaryScan) bool {
	if res.Total != len(scan.Ready) {
		return false
	}
	for _, it := range res.Items {
		if !it.UpdatedAt.Equal(scan.At) || !scan.Ready[archiveThread(it)] {
			return false
		}
	}
	return true
}

// confirmArchiveBoundary verifies every identity again immediately before the exclusive search. Its transient
// verification is deliberately discarded on quota pauses: neither a page-one probe nor an old full scan is authority
// after a later search window begins. If repeated windows cannot fit the final scan and search, report the limitation.
func (c *Archive) confirmArchiveBoundary(ctx context.Context, scan *ghwire.ArchiveBoundaryScan) (res archiveSearchResult, changed, noRoom bool, err error) {
	stamp := scan.At.UTC().Format(time.RFC3339)
	pageCount := max(1, (len(scan.Ready)+archiveSearchPageSize-1)/archiveSearchPageSize)
	seen := make(map[string]bool, len(scan.Ready))
	for page := 1; page <= pageCount; page++ {
		part, searchErr := c.archiveSearch(ctx, stamp+".."+stamp, page)
		if errors.Is(searchErr, errArchiveSearchPaused) {
			return res, false, true, nil
		}
		if searchErr != nil {
			return res, false, false, searchErr
		}
		if part.Total > ArchiveSearchWindow {
			return res, false, false, fmt.Errorf("GitHub archive search has %d threads in one second, exceeding the %d-result window; retry when the boundary is smaller", part.Total, ArchiveSearchWindow)
		}
		if !archiveBoundaryMatches(part, scan) {
			return res, true, false, nil
		}
		for _, it := range part.Items {
			thread := archiveThread(it)
			if seen[thread] {
				return res, true, false, nil
			}
			seen[thread] = true
		}
		// Leave enough quota for the remaining pages and the exclusive search, respecting the same low-quota threshold.
		if part.QuotaKnown && part.Remaining < (part.RateLimit+9)/10+pageCount-page {
			return res, false, true, nil
		}
	}
	if len(seen) != len(scan.Ready) {
		return res, true, false, nil
	}
	res, err = c.archiveSearch(ctx, ">"+stamp, 1)
	if errors.Is(err, errArchiveSearchPaused) {
		return archiveSearchResult{}, false, true, nil
	}
	return res, false, false, err
}

// advanceArchiveBoundary checkpoints each page. An inconsistent generation is discarded before retrying; no page
// number by itself is evidence that its earlier results were processed. Search quotas can pause either generation.
func (c *Archive) advanceArchiveBoundary(ctx context.Context, s *ghwire.ArchiveBoundaryScan) (bool, error) {
	stamp := s.At.UTC().Format(time.RFC3339)
	for pages := 0; pages < 2*ArchiveSearchWindow/archiveSearchPageSize; pages++ {
		res, err := c.archiveSearch(ctx, stamp+".."+stamp, s.Page)
		if errors.Is(err, errArchiveSearchPaused) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if res.Total > ArchiveSearchWindow {
			return false, fmt.Errorf("GitHub archive search has %d threads in one second, exceeding the %d-result window; retry when the boundary is smaller", res.Total, ArchiveSearchWindow)
		}
		if s.Total < 0 {
			s.Total = res.Total
		} else if s.Total != res.Total {
			resetArchiveScan(s)
			return false, nil
		}
		if s.Current == nil {
			s.Current = map[string]bool{}
		}
		for _, it := range res.Items {
			thread := archiveThread(it)
			if !it.UpdatedAt.Equal(s.At) || s.Current[thread] {
				resetArchiveScan(s)
				return false, nil
			}
			s.Current[thread] = true
		}
		if len(s.Current) < s.Total {
			s.Page++
			continue
		}
		if len(s.Current) != s.Total {
			resetArchiveScan(s)
			return false, nil
		}
		if s.Generation == 0 {
			s.First, s.Current = s.Current, nil
			s.Generation, s.Page, s.Total = 1, 1, -1
			continue
		}
		if len(s.First) != len(s.Current) {
			resetArchiveScan(s)
			return false, nil
		}
		for thread := range s.First {
			if !s.Current[thread] {
				resetArchiveScan(s)
				return false, nil
			}
		}
		s.Ready, s.First, s.Current = s.Current, nil, nil
		s.Validated, s.ProcessPage = true, 1
		return true, nil
	}
	return false, nil
}
