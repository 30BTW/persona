package archive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/github/internal/ghwire"
)

// The knowledge base (docs/plans/plan-connectors.md "Knowledge base"): the PRs and issues the user is involved in
// (involves:@me — author, assignee, mentioned, commented, review requested), never whole repositories. One chat per
// PR / issue, kind pr or issue: its description, then comments, reviews and inline review comments in time order.

const (
	archiveFirstDays = 30
	archiveText      = 4000
	ArchiveForget    = 90 * 24 * time.Hour
	ArchiveListPages = 10
)

type ArchiveCursor = ghwire.ArchiveCursor
type ArchiveBatch = ghwire.ArchiveBatch

// Archive reads one account. Its caller commits the returned cursor only after
// ingesting all the batches. No progress is stored in the reader.
type Archive struct {
	request                  Request
	ratesLow, searchQuotaLow func() bool
	listPages                int
	forget                   time.Duration
}

func NewArchive(request Request, ratesLow, searchQuotaLow func() bool, pages int, forget time.Duration) *Archive {
	if pages <= 0 {
		pages = ArchiveListPages
	}
	return &Archive{request: request, ratesLow: ratesLow, searchQuotaLow: searchQuotaLow, listPages: pages, forget: forget}
}

// Changes returns unarchived messages oldest first. The caller discards any
// prefix on error and retries from the input cursor. A quota pause can return
// a successful page with a resumable checkpoint.
func (c *Archive) Changes(ctx context.Context, cursor string, limit int, me string) ([]ArchiveBatch, string, bool, error) {
	if c.ratesLow() || c.searchQuotaLow() {
		return nil, cursor, false, nil
	}
	var cur ArchiveCursor
	if cursor != "" {
		if err := json.Unmarshal([]byte(cursor), &cur); err != nil {
			return nil, cursor, false, fmt.Errorf("cursor: %v", err)
		}
	}
	if len(cur.Boundary) > ArchiveSearchWindow || len(cur.Overlap) > ArchiveSearchWindow {
		return nil, cursor, false, errors.New("GitHub archive cursor exceeds the search window")
	}
	if cur.Scan != nil && !validArchiveScan(cur.Scan, cur.Since) {
		return nil, cursor, false, errors.New("invalid GitHub archive scan checkpoint")
	}
	if cur.Threads == nil {
		cur.Threads = map[string]time.Time{}
	}
	bodies := restoreBodyMarks(cur)
	encode := func(c ArchiveCursor) string {
		pruneArchiveOverlap(&c, false)
		return bodies.encode(c)
	}
	if cur.Since.IsZero() {
		cur.Since = time.Now().UTC().AddDate(0, 0, -archiveFirstDays)
	}
	// Search timestamps have one-second precision, including an old cursor's initial time.
	cur.Since = cur.Since.UTC().Truncate(time.Second)
	limit = max(1, min(limit, 100))

	var batches []ArchiveBatch
	processed := 0
	// Threads known from before states were reported get theirs first, one read each (archive_state.go).
	archiveRecheckQueue(&cur)
	if len(cur.Recheck) > 0 {
		prior, n, limited, err := c.archiveRecheck(ctx, &cur, limit)
		batches = prior
		if err != nil {
			return batches, cursor, false, err
		}
		if len(cur.Recheck) > 0 { // the limit reached, or a rate limit: the next call goes on, or the next poll
			return batches, encode(cur), !limited && !c.ratesLow(), nil
		}
		processed = n // the reads count against this call's limit
	}
	// A partial thread must finish even if search reorders it out of the first page or its update time moves.
	var resumed string
	var resumedAt time.Time
	read := func(it Issue) (bool, error) {
		thread := archiveThread(it)
		after := cur.Threads[thread]
		partial := cur.Partial
		if partial == nil {
			partial = &ghwire.ArchivePartial{Repo: it.Repo(), Number: it.Number, At: it.UpdatedAt}
		}
		msgs, upTo, whole, err := c.threadMessages(ctx, it, after, me, partial)
		if err != nil {
			return false, err
		}
		processed++
		cur.Rechecked = true // a thread read from here on has its state sent: none to queue for a recheck
		if !upTo.IsZero() {
			cur.Threads[thread] = upTo
		}
		if !whole && after.IsZero() {
			bodies[thread] = descriptionMark(it)
		}
		// A merge, close or reopen adds no comment: the state goes with the chat, and a change adds its line
		// (archive_state.go). A thread read in part waits for its whole read.
		if whole {
			original := len(msgs)
			if line, ok := bodies.changed(it, me, after); ok {
				msgs = append(msgs, line)
			}
			// Advance the thread cursor to just before updated_at so recently updated old threads (whose
			// last comment predates ArchiveForget) stay retained without skipping same-second comments.
			if !it.UpdatedAt.IsZero() {
				if floor := it.UpdatedAt.UTC().Add(-time.Second); floor.After(cur.Threads[thread]) {
					cur.Threads[thread] = floor
				}
			}
			if line, ok := archiveStateLine(it, cur.States[thread]); ok {
				msgs = append(msgs, line)
			}
			if len(msgs) != original {
				sort.SliceStable(msgs, func(i, j int) bool { return msgs[i].At.Before(msgs[j].At) })
			}
			noteArchiveState(&cur, thread, it)
		}
		if len(msgs) > 0 {
			batches = append(batches, ArchiveBatch{Chat: archiveChat(it), Messages: msgs})
		}
		if !whole {
			if upTo.After(after) {
				partial.CommentPages, partial.InlinePages = 0, 0
				partial.CommentTail, partial.InlineTail = 0, 0
			}
			cur.Partial = partial
			return false, nil
		}
		cur.Partial = nil
		return true, nil
	}
	if cur.Partial != nil {
		partial := *cur.Partial
		partialAt := partial.At
		it, code, h, err := c.archivePartialIssue(ctx, partial)
		if err != nil {
			if !archiveGone(code, h, err) {
				return nil, cursor, false, err
			}
			cur.Partial = nil
			goneThread := ThreadID(partial.Repo, partial.Number)
			if partialAt.Equal(cur.Since) {
				if cur.Boundary == nil {
					cur.Boundary = map[string]bool{}
				}
				cur.Boundary[goneThread] = true
				if cur.Scan != nil && cur.Scan.Validated && archiveBoundaryDone(cur.Boundary, cur.Scan.Ready) {
					resetArchiveScan(cur.Scan)
				}
			}
			if !partialAt.Before(cur.Since.Add(-archiveSearchOverlap)) && !partialAt.After(cur.Since) {
				recordArchiveOverlap(&cur, goneThread, partialAt)
			}
		} else {
			whole, err := read(it)
			if err != nil {
				return batches, cursor, false, err
			}
			if !whole {
				return batches, encode(cur), true, nil
			}
			resumed, resumedAt = archiveThread(it), it.UpdatedAt
			if partialAt.Equal(cur.Since) {
				if cur.Boundary == nil {
					cur.Boundary = map[string]bool{}
				}
				cur.Boundary[resumed] = true
				if cur.Scan != nil && cur.Scan.Validated && archiveBoundaryDone(cur.Boundary, cur.Scan.Ready) {
					resetArchiveScan(cur.Scan) // verify the boundary again after completing the partial thread
				}
			}
			if !partialAt.Before(cur.Since.Add(-archiveSearchOverlap)) && !partialAt.After(cur.Since) {
				recordArchiveOverlap(&cur, resumed, partialAt)
			}
			if !resumedAt.Before(cur.Since.Add(-archiveSearchOverlap)) && !resumedAt.After(cur.Since) {
				recordArchiveOverlap(&cur, resumed, resumedAt)
			}
		}
	}

	var res archiveSearchResult
	var items []Issue
	var moreSearch bool
	var err error
	overlapFloor := cur.Since
	if cur.Rechecked || len(cur.Overlap) > 0 || len(cur.Boundary) > 0 || len(cur.Threads) > 0 {
		overlapFloor = cur.Since.Add(-archiveSearchOverlap)
	}
	if cur.Scan == nil {
		var searchPage int
		var exactBoundary bool
		items, moreSearch, searchPage, exactBoundary, err = c.archiveSearchWindow(ctx, &cur, overlapFloor)
		if errors.Is(err, errArchiveSearchPaused) {
			return batches, encode(cur), false, nil
		}
		if err != nil {
			return batches, cursor, false, err
		}
		if len(cur.Boundary) > 0 && moreSearch && len(items) > 0 && items[len(items)-1].UpdatedAt.Equal(cur.Since) && !hasUnseenBefore(&cur, items, cur.Since, overlapFloor) {
			cur.Scan = newArchiveBoundaryScan(cur.Since, 0)
		} else if searchPage == 1 && (!moreSearch || (exactBoundary && len(items) > 0 && items[len(items)-1].UpdatedAt.After(cur.Since))) {
			// This one page contains the whole current boundary, so departed IDs need no longer occupy the cursor.
			present := map[string]bool{}
			for _, it := range items {
				if it.UpdatedAt.Equal(cur.Since) {
					present[archiveThread(it)] = true
				}
			}
			for thread := range cur.Boundary {
				if !present[thread] {
					delete(cur.Boundary, thread)
				}
			}
		}
	}

	// Large ties keep a bounded scan checkpoint. Its page numbers find candidates only; two complete matching
	// identity sets, and a further verification after processing, are required before moving to a later second.
	for pages := 0; cur.Scan != nil && pages < 2*ArchiveSearchWindow/archiveSearchPageSize; pages++ {
		scan := cur.Scan
		justValidated := false
		if !scan.Validated {
			complete, scanErr := c.advanceArchiveBoundary(ctx, scan)
			if scanErr != nil {
				return batches, cursor, false, scanErr
			}
			if !complete {
				return batches, encode(cur), true, nil
			}
			justValidated = true
			for thread := range cur.Boundary {
				if !scan.Ready[thread] {
					delete(cur.Boundary, thread)
				}
			}
		}
		stamp := cur.Since.Format(time.RFC3339)
		if archiveBoundaryDone(cur.Boundary, scan.Ready) {
			if justValidated {
				return batches, encode(cur), true, nil
			}
			var changed, noRoom bool
			res, changed, noRoom, err = c.confirmArchiveBoundary(ctx, scan)
			if changed {
				resetArchiveScan(scan)
				return batches, encode(cur), true, nil
			}
			if err != nil {
				return batches, cursor, false, err
			}
			if noRoom {
				if scan.NoRoom >= 2 {
					return batches, cursor, false, errors.New("GitHub archive boundary needs enough search quota to verify every page and continue in one window; retry when more quota is available")
				}
				scan.NoRoom++
				scan.Epoch++
				return batches, encode(cur), false, nil
			}
			cur.Scan = nil
			items, moreSearch = res.Items, res.Total > len(res.Items)
			break
		}
		if processed >= limit {
			return batches, encode(cur), true, nil
		}
		page, scanErr := c.archiveSearch(ctx, stamp+".."+stamp, scan.ProcessPage)
		if errors.Is(scanErr, errArchiveSearchPaused) {
			return batches, encode(cur), true, nil
		}
		if scanErr != nil {
			return batches, cursor, false, scanErr
		}
		if !archiveBoundaryMatches(page, scan) {
			resetArchiveScan(scan)
			return batches, encode(cur), true, nil
		}
		for _, it := range page.Items {
			thread := archiveThread(it)
			if cur.Boundary[thread] {
				continue
			}
			if processed >= limit {
				return batches, encode(cur), true, nil
			}
			if c.ratesLow() {
				return batches, encode(cur), false, nil
			}
			whole, readErr := read(it)
			if readErr != nil {
				return batches, cursor, false, readErr
			}
			if !whole {
				return batches, encode(cur), true, nil
			}
			if cur.Boundary == nil {
				cur.Boundary = map[string]bool{}
			}
			cur.Boundary[thread] = true
			recordArchiveOverlap(&cur, thread, it.UpdatedAt)
		}
		if archiveBoundaryDone(cur.Boundary, scan.Ready) {
			resetArchiveScan(scan) // catch items inserted while the validated set was being processed
			return batches, encode(cur), true, nil
		}
		scan.ProcessPage++
		if scan.ProcessPage > max(1, (len(scan.Ready)+archiveSearchPageSize-1)/archiveSearchPageSize) {
			scan.ProcessPage = 1 // a reorder can move an unseen ID to a page already read
			scan.Epoch++
		}
	}
	if cur.Scan != nil {
		return batches, encode(cur), true, nil
	}

	more := moreSearch
	for _, it := range items {
		thread := archiveThread(it)
		if archiveItemSeen(&cur, thread, it.UpdatedAt, overlapFloor) {
			continue
		}
		alreadyRead := thread == resumed && it.UpdatedAt.Equal(resumedAt)
		if !alreadyRead && processed >= limit {
			more = true
			break
		}
		if !alreadyRead {
			if c.ratesLow() {
				return batches, encode(cur), false, nil
			}
			whole, err := read(it)
			if err != nil {
				return batches, cursor, false, err
			}
			if !whole {
				more = true
				break
			}
		}
		if it.UpdatedAt.After(cur.Since) {
			cur.Since = it.UpdatedAt
			cur.Boundary = nil
		}
		if it.UpdatedAt.Equal(cur.Since) {
			if cur.Boundary == nil {
				cur.Boundary = map[string]bool{}
			}
			cur.Boundary[thread] = true
		}
		recordArchiveOverlap(&cur, thread, it.UpdatedAt)
	}
	for t, at := range cur.Threads {
		if time.Since(at) > c.forget && (cur.Partial == nil || t != fmt.Sprintf("%s#%d", cur.Partial.Repo, cur.Partial.Number)) {
			delete(cur.Threads, t)
		}
	}
	for t := range cur.States {
		if _, ok := cur.Threads[t]; !ok {
			delete(cur.States, t)
		}
	}
	if !more {
		cur.Boundary = nil // a later poll must still revisit this second for new thread messages
		pruneArchiveOverlap(&cur, true)
	}
	cur.Rechecked = true // every thread from here on has its state sent when it is read
	return batches, encode(cur), more, nil
}

func encode(cur ArchiveCursor) string {
	b, _ := json.Marshal(cur)
	return string(b)
}

// threadMessages are a thread's messages after after in time order (all of them, the description first, when it is
// zero) and upTo, the thread's next cursor. When a list goes on past ArchiveListPages pages, whole is false and the
// messages from the last one read on are left to the next call, since the rest of that second may be on the next
// page; should that leave nothing, the messages up to that second are taken, and a list without since (reviews) gets
// no further.
func (c *Archive) threadMessages(ctx context.Context, it Issue, after time.Time, me string, partial *ghwire.ArchivePartial) (out []ghwire.ArchiveMessage, upTo time.Time, whole bool, err error) {
	repo, n := it.Repo(), it.Number
	add := func(id string, u User, app *ghwire.GitHubApp, at time.Time, text string) {
		text = strings.TrimSpace(text)
		if !at.After(after) || text == "" {
			return
		}
		out = append(out, archiveTextLine(id, u, app, at, text, me))
	}
	comment := func(id string, u User, app *ghwire.GitHubApp, created, updated time.Time, text string) {
		if updated.After(created) {
			add(revisionID(id, updated), u, app, updated, "[edit:"+id+"] "+text)
			return
		}
		add(id, u, app, created, text)
	}
	var cut time.Time // the earliest end of a list read in part, among those past after
	end := func(last time.Time) {
		if last.After(after) && (cut.IsZero() || last.Before(cut)) {
			cut = last
		}
	}
	add("body", it.User, it.PerformedViaGitHubApp, it.CreatedAt, description(it))

	since := ""
	if !after.IsZero() {
		since = "&since=" + url.QueryEscape(after.UTC().Format(time.RFC3339))
	}
	cs, more, err := archivePages[Remark](c, ctx, fmt.Sprintf("/repos/%s/issues/%d/comments?per_page=100%s", repo, n, since), &partial.CommentPages, partial.CommentTail)
	if err != nil {
		return nil, after, false, err
	}
	for _, cm := range cs {
		comment(fmt.Sprint("c", cm.ID), cm.User, cm.PerformedViaGitHubApp, cm.CreatedAt, cm.UpdatedAt, cm.Body)
	}
	if more && len(cs) > 0 {
		if !cs[len(cs)-1].CreatedAt.After(after) {
			partial.CommentPages += c.listPages
			partial.CommentTail = cs[len(cs)-1].ID
			return editWindow(out, partial), after, false, nil
		}
		end(cs[len(cs)-1].CreatedAt)
	}
	if it.PullRequest != nil {
		rs, more, err := archivePages[Remark](c, ctx, fmt.Sprintf("/repos/%s/pulls/%d/reviews?per_page=100", repo, n), nil, 0)
		if err != nil {
			return nil, after, false, err
		}
		for _, r := range rs {
			verb := reviewVerb(r.State)
			if verb == "" || r.State == "COMMENTED" && strings.TrimSpace(r.Body) == "" {
				continue
			}
			text := "（review）" + verb
			if b := strings.TrimSpace(r.Body); b != "" {
				text += "：" + b
			}
			add(fmt.Sprint("r", r.ID), r.User, r.PerformedViaGitHubApp, r.SubmittedAt, text)
		}
		if more && len(rs) > 0 {
			end(rs[len(rs)-1].SubmittedAt)
		}
		type inline struct {
			ID                    int64             `json:"id"`
			User                  User              `json:"user"`
			PerformedViaGitHubApp *ghwire.GitHubApp `json:"performed_via_github_app,omitempty"`
			Body                  string            `json:"body"`
			Path                  string            `json:"path"`
			Line                  *int              `json:"line"`
			CreatedAt             time.Time         `json:"created_at"`
			UpdatedAt             time.Time         `json:"updated_at"`
		}
		ics, more, err := archivePages[inline](c, ctx, fmt.Sprintf("/repos/%s/pulls/%d/comments?per_page=100%s", repo, n, since), &partial.InlinePages, partial.InlineTail)
		if err != nil {
			return nil, after, false, err
		}
		start := len(out)
		for _, ic := range ics {
			where := ic.Path
			if ic.Line != nil {
				where += fmt.Sprintf(":%d", *ic.Line)
			}
			comment(fmt.Sprint("i", ic.ID), ic.User, ic.PerformedViaGitHubApp, ic.CreatedAt, ic.UpdatedAt, "（"+where+"）"+ic.Body)
		}
		if more && len(ics) > 0 {
			if !ics[len(ics)-1].CreatedAt.After(after) {
				partial.InlinePages += c.listPages
				partial.InlineTail = ics[len(ics)-1].ID
				return editWindow(out[start:], partial), after, false, nil
			}
			end(ics[len(ics)-1].CreatedAt)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	upTo = after
	if !cut.IsZero() {
		keep := sort.Search(len(out), func(i int) bool { return !out[i].At.Before(cut) })
		if keep == 0 {
			keep, upTo = sort.Search(len(out), func(i int) bool { return out[i].At.After(cut) }), cut
		}
		out = out[:keep]
	}
	if len(out) > 0 && out[len(out)-1].At.After(upTo) {
		upTo = out[len(out)-1].At
	}
	if cut.IsZero() && partial.EditedThrough.After(upTo) {
		upTo = partial.EditedThrough
	}
	return out, upTo, cut.IsZero(), nil
}

// archivePages reads a list (path asks per_page=100) up to ArchiveListPages pages; more says it goes on past them.
func archivePages[T any](c *Archive, ctx context.Context, path string, checkpoint *int, tail int64) (all []T, more bool, err error) {
	skipped := 0
	if checkpoint != nil && *checkpoint > 0 {
		// A deletion on an earlier page shifts the first unread comment back.
		// Confirm the previous page still ends at the same ID. On drift or
		// a legacy checkpoint, replay from the original time filter; the KB
		// already has receipts for edits that were successfully ingested.
		var previous []struct {
			ID int64 `json:"id"`
		}
		if tail != 0 {
			if _, err := c.request.get(ctx, fmt.Sprintf("%s&page=%d", path, *checkpoint), &previous); err != nil {
				return nil, false, err
			}
		}
		if len(previous) == 100 && previous[99].ID == tail {
			skipped = *checkpoint
		} else {
			*checkpoint = 0
		}
	}
	for i := 1; i <= c.listPages; i++ {
		page := skipped + i
		if page <= 0 || checkpoint != nil && *checkpoint < 0 {
			return nil, false, errors.New("invalid GitHub archive page in cursor")
		}
		var batch []T
		if _, err := c.request.get(ctx, fmt.Sprintf("%s&page=%d", path, page), &batch); err != nil {
			return nil, false, err
		}
		all = append(all, batch...)
		if len(batch) < 100 {
			return all, false, nil
		}
	}
	return all, true, nil
}
