package inboxlink

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
)

// Match kinds the forward index assigns.
const (
	MatchPullRequest = "pull_request"
	MatchIssue       = "issue"
	MatchLink        = "link"
	MatchChat        = "chat"
	MatchJudge       = "judge"
)

// ForwardTask is the snapshot of an open to-do the forward index needs.
type ForwardTask struct {
	id          string
	prURL       string
	prs         []string
	inboxItem   string
	reviewLinks []string
	// waitRef/waitAt is the task's current explicit external wait, when it has one.
	waitRef string
	waitAt  time.Time
}

// NewForwardTask starts the snapshot of an open to-do the forward index needs.
func NewForwardTask(id string) ForwardTask { return ForwardTask{id: id} }

// WithDelivery sets the task's own pull-request URL and PR list.
func (t ForwardTask) WithDelivery(prURL string, prs []string) ForwardTask {
	t.prURL, t.prs = prURL, prs
	return t
}

// WithInboxItem names the inbox item the task was judged about.
func (t ForwardTask) WithInboxItem(id string) ForwardTask { t.inboxItem = id; return t }

// WithReviewLinks sets the non-PR links registered from the task's reviews.
func (t ForwardTask) WithReviewLinks(links []string) ForwardTask { t.reviewLinks = links; return t }

// WithWait sets the task's current explicit external wait.
func (t ForwardTask) WithWait(ref string, at time.Time) ForwardTask {
	t.waitRef, t.waitAt = ref, at
	return t
}

// ForwardMatch is the unique task an item should forward to.
type ForwardMatch struct {
	taskID       string
	canonicalURL string
	kind         string
	wait         bool
}

// TaskID is the matched open to-do.
func (m ForwardMatch) TaskID() string { return m.taskID }

// CanonicalURL is the event's canonical object URL.
func (m ForwardMatch) CanonicalURL() string { return m.canonicalURL }

// Kind is the match kind (pull_request, issue, link, chat or judge).
func (m ForwardMatch) Kind() string { return m.kind }

// Wait says the match is an explicit wait that is still current.
func (m ForwardMatch) Wait() bool { return m.wait }

// WithWait marks an explicit wait match as current after the caller checked its time.
func (m ForwardMatch) WithWait() ForwardMatch { m.wait = true; return m }

// ForwardIndex holds canonical PR and Issue URL bindings for open task to-dos.
type ForwardIndex struct {
	tasks          map[string]ForwardTask
	registered     map[string][]string
	waiting        map[string][]string
	chats          map[string]map[string]time.Time
	prByURL        map[string][]string
	issueByURL     map[string][]string
	prByRepoNum    map[string][]string
	issueByRepoNum map[string][]string
}

// NewForwardIndex builds an empty forward index.
func NewForwardIndex() *ForwardIndex {
	return &ForwardIndex{
		tasks:          map[string]ForwardTask{},
		registered:     map[string][]string{},
		waiting:        map[string][]string{},
		chats:          map[string]map[string]time.Time{},
		prByURL:        map[string][]string{},
		issueByURL:     map[string][]string{},
		prByRepoNum:    map[string][]string{},
		issueByRepoNum: map[string][]string{},
	}
}

// Add indexes open task t; excluded names the PRs it references or removed: they are the delivering task's.
func (x *ForwardIndex) Add(t ForwardTask, repos []repository.TaskRepository, excluded map[string]bool) {
	x.tasks[t.id] = t
	addLink := func(raw string) {
		if excluded[taskapp.NormalizePRURL(raw)] {
			return
		}
		x.addRegistered(raw, t.id)
		canonical, kind, ok := taskapp.NormalizeTaskLinkURL(raw)
		if !ok {
			return
		}
		repoNum := taskapp.GitHubCanonicalRepoNum(canonical)
		if kind == MatchPullRequest {
			if !slices.Contains(x.prByURL[canonical], t.id) {
				x.prByURL[canonical] = append(x.prByURL[canonical], t.id)
			}
			if repoNum != "" && !slices.Contains(x.prByRepoNum[repoNum], t.id) {
				x.prByRepoNum[repoNum] = append(x.prByRepoNum[repoNum], t.id)
			}
		} else if kind == MatchIssue {
			if !slices.Contains(x.issueByURL[canonical], t.id) {
				x.issueByURL[canonical] = append(x.issueByURL[canonical], t.id)
			}
			if repoNum != "" && !slices.Contains(x.issueByRepoNum[repoNum], t.id) {
				x.issueByRepoNum[repoNum] = append(x.issueByRepoNum[repoNum], t.id)
			}
		}
	}
	if t.prURL != "" {
		addLink(t.prURL)
	}
	for _, raw := range t.prs {
		addLink(raw)
	}
	for _, row := range repos {
		for _, link := range row.Links {
			addLink(link.CanonicalURL)
		}
	}
	for _, raw := range t.reviewLinks { // a review's link is what the supervisor looked at: a PR there is not one the task delivers
		if _, kind, _ := taskapp.NormalizeTaskLinkURL(raw); kind != MatchPullRequest {
			x.addRegistered(raw, t.id)
		}
	}
	if t.waitRef != "" && !taskapp.WaitExcluded(t.waitRef, excluded) {
		x.addWaiting(t.waitRef, t.id)
	}
}

func (x *ForwardIndex) addRegistered(raw, id string) {
	if key := taskapp.ForwardLink(raw); key != "" && !slices.Contains(x.registered[key], id) {
		x.registered[key] = append(x.registered[key], id)
	}
}

func (x *ForwardIndex) addWaiting(raw, id string) {
	if key := taskapp.ForwardLink(raw); key != "" && !slices.Contains(x.waiting[key], id) {
		x.waiting[key] = append(x.waiting[key], id)
	}
}

// AddChatWriter records that a task spoke in a Lark chat after at; later writes keep the newest time.
func (x *ForwardIndex) AddChatWriter(feed, id string, at time.Time) {
	if x.chats[feed] == nil {
		x.chats[feed] = map[string]time.Time{}
	}
	if at.After(x.chats[feed][id]) {
		x.chats[feed][id] = at
	}
}

func (x *ForwardIndex) matchChat(it Subject) (ForwardMatch, bool) {
	connector, thread := it.Group()
	if connector != record.MigratedConnectorID {
		return ForwardMatch{}, false
	}
	feed, _ := outboundvoice.LarkChatFeed(thread)
	var m ForwardMatch
	for id, written := range x.chats[feed] {
		if !it.At().After(written) {
			continue
		}
		if m.taskID != "" {
			return ForwardMatch{}, true // more than one task spoke here
		}
		m = ForwardMatch{taskID: id, kind: MatchChat}
	}
	return m, m.taskID != ""
}

func (x *ForwardIndex) matchJudge(it Subject) (ForwardMatch, bool) {
	// A judgement that is not confirmed names no task here, and forwardInboxToTodos asks the task's links once more.
	if id := it.Judged(); id != "" {
		prs, _ := it.PRs() // an item about PRs goes only to a task delivering one or made from it, whatever was judged
		if t, ok := x.tasks[id]; ok && (t.inboxItem == it.ID() || len(prs) == 0 ||
			slices.ContainsFunc(prs, func(pr string) bool { return slices.Contains(x.prByURL[pr], t.id) })) {
			return ForwardMatch{taskID: id, kind: MatchJudge}, true
		}
	}
	return ForwardMatch{}, false
}

// MatchWait considers only explicitly registered waits, including current notification text; never a conflict notice.
func (x *ForwardIndex) MatchWait(it Subject) (ForwardMatch, bool, bool) {
	if it.Kind() == "review_conflict" {
		return ForwardMatch{}, false, false
	} else if prs, _ := it.PRs(); len(prs) > 0 {
		return x.matchCandidates(prs, x.waiting, MatchLink) // an item about PRs is theirs alone, as in Match
	}
	links := it.SourceLinks()
	// A platform notification may carry the exact awaited object link only in its text. Use those links solely
	// for explicit waits, never as a general inferred task assignment or as proof that the event succeeded.
	waitLinks := slices.Clone(links)
	for _, text := range it.NewestTexts() {
		for _, raw := range taskapp.TaskURLsInText(text) {
			if key := taskapp.ForwardLink(raw); key != "" && !slices.Contains(waitLinks, key) {
				waitLinks = append(waitLinks, key)
			}
		}
	}
	return x.matchCandidates(waitLinks, x.waiting, MatchLink)
}

// MatchForward limits a muted item to its exact current wait.
func (x *ForwardIndex) MatchForward(it Subject, waitSince func(string) time.Time) (ForwardMatch, bool) {
	if it.Open() {
		return x.Match(it, waitSince)
	}
	m, ok, ambiguous := x.MatchWait(it)
	if !ok || ambiguous || it.At().IsZero() || it.At().Before(waitSince(m.TaskID())) {
		return ForwardMatch{}, false
	}
	return m.WithWait(), true
}

// Match prefers registered task links, the PRs the item is about among them, then explicit waits, before inferred forge
// hints: a task delivering a PR owns the item before one waiting on it, and an item about PRs (Subject.prs; a PR's own
// thread by that PR and number alone) matches by them alone. Ambiguous matches select no task, nor does a merge conflict
// notice without a registered (delivery) link. waitSince gives each task's explicit wait time, when MatchWait matched.
func (x *ForwardIndex) Match(it Subject, waitSince func(id string) time.Time) (ForwardMatch, bool) {
	prs, own := it.PRs()
	links := append(it.SourceLinks(), prs...)
	if own {
		links = prs
	}
	if m, found, ambiguous := x.matchCandidates(links, x.registered, MatchLink); found {
		return m, true
	} else if ambiguous || it.Kind() == "review_conflict" {
		return ForwardMatch{}, false
	}
	if m, found, ambiguous := x.MatchWait(it); found {
		if waitSince != nil {
			if since := waitSince(m.taskID); !it.At().IsZero() && !it.At().Before(since) {
				m.wait = true
				return m, true
			}
		}
		return ForwardMatch{}, false
	} else if ambiguous || !it.Eligible() {
		return ForwardMatch{}, false
	}
	if m, decided := x.matchChat(it); decided {
		return m, m.taskID != ""
	}
	var issues, fallbackRepoNums []string
	if len(prs) == 0 { // an item about PRs matches by them alone: never by an issue or number its text names
		prs, issues, fallbackRepoNums = it.TaskURLs(false)
	}
	if len(prs) == 0 && len(issues) == 0 && len(fallbackRepoNums) == 0 {
		return x.matchJudge(it)
	}

	// 1. Exact canonical PR URL match (highest precedence).
	if m, matched, ambiguous := x.matchCandidates(prs, x.prByURL, MatchPullRequest); matched {
		return m, true
	} else if ambiguous {
		return ForwardMatch{}, false
	}

	// 2. Exact canonical Issue URL match.
	if m, matched, ambiguous := x.matchCandidates(issues, x.issueByURL, MatchIssue); matched {
		return m, true
	} else if ambiguous {
		return ForwardMatch{}, false
	}

	// 3. Fallback for GitHub shared numbering (e.g. notification URL uses /issues/N for PR #N, or thread owner/repo#N).
	// Still prefer PR bindings over Issue bindings, while preserving the event's exact canonical URL and kind when known.
	candidates := make([]repoNumCandidate, 0, len(prs)+len(issues)+len(fallbackRepoNums))
	seen := map[string]bool{}
	addCandidate := func(c repoNumCandidate) {
		if c.repoNum != "" && !seen[c.repoNum] {
			seen[c.repoNum] = true
			candidates = append(candidates, c)
		}
	}
	for _, u := range prs {
		addCandidate(repoNumCandidate{repoNum: taskapp.GitHubCanonicalRepoNum(u), canonicalURL: u, kind: MatchPullRequest})
	}
	for _, u := range issues {
		addCandidate(repoNumCandidate{repoNum: taskapp.GitHubCanonicalRepoNum(u), canonicalURL: u, kind: MatchIssue})
	}
	for _, rn := range fallbackRepoNums {
		addCandidate(repoNumCandidate{repoNum: rn})
	}

	if m, matched, ambiguous := x.matchRepoNumCandidates(candidates, x.prByRepoNum, MatchPullRequest); matched {
		return m, true
	} else if ambiguous {
		return ForwardMatch{}, false
	}
	if m, matched, _ := x.matchRepoNumCandidates(candidates, x.issueByRepoNum, MatchIssue); matched {
		return m, true
	}
	return x.matchJudge(it)
}

// repoNumCandidate is one repository-number reference the item names, with the event's own canonical URL and kind.
type repoNumCandidate struct {
	repoNum      string
	canonicalURL string
	kind         string
}

func (x *ForwardIndex) matchCandidates(urls []string, table map[string][]string, kind string) (ForwardMatch, bool, bool) {
	found := map[string]string{} // task id -> first matched canonical URL
	for _, u := range urls {
		for _, id := range table[u] {
			if _, exists := found[id]; !exists {
				found[id] = u
			}
		}
	}
	if len(found) == 0 {
		return ForwardMatch{}, false, false
	}
	if len(found) > 1 {
		return ForwardMatch{}, false, true
	}
	for id, u := range found {
		if kind == MatchLink {
			if _, linkKind, ok := taskapp.NormalizeTaskLinkURL(u); ok {
				kind = linkKind
			}
		}
		return ForwardMatch{taskID: id, canonicalURL: u, kind: kind}, true, false
	}
	return ForwardMatch{}, false, false
}

func (x *ForwardIndex) matchRepoNumCandidates(candidates []repoNumCandidate, table map[string][]string, fallbackKind string) (ForwardMatch, bool, bool) {
	found := map[string]ForwardMatch{} // task id -> first matched candidate
	seg := "issues"
	if fallbackKind == MatchPullRequest {
		seg = "pull"
	}
	for _, c := range candidates {
		canonical, kind := c.canonicalURL, c.kind
		if canonical == "" {
			repo, num, ok := strings.Cut(c.repoNum, "#")
			if !ok || repo == "" {
				continue
			}
			n, err := strconv.ParseUint(num, 10, 64)
			if err != nil || n == 0 {
				continue
			}
			canonical = fmt.Sprintf("https://github.com/%s/%s/%d", repo, seg, n)
			kind = fallbackKind
		}
		for _, id := range table[c.repoNum] {
			if _, exists := found[id]; !exists {
				found[id] = ForwardMatch{taskID: id, canonicalURL: canonical, kind: kind}
			}
		}
	}
	if len(found) == 0 {
		return ForwardMatch{}, false, false
	}
	if len(found) > 1 {
		return ForwardMatch{}, false, true
	}
	for _, m := range found {
		return m, true, false
	}
	return ForwardMatch{}, false, false
}
