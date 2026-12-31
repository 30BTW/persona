package github

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/extensions/github/internal/wire"
)

// ciItemTitle names the repository as well as the branch: the items of several repositories' main differ.
func ciItemTitle(repo, branch string) string {
	return path.Base(repo) + " · " + branch + " 的 CI 失败"
}

// ciContext is a CI item's context, with its newest failure.
func ciContext(repo, branch string, pr int, failure string) string {
	where := branch + " 分支"
	if pr > 0 {
		where += fmt.Sprintf("（PR #%d）", pr)
	}
	return fmt.Sprintf("仓库 %s 的 CI（GitHub Actions）在 %s 上失败了：%s", repo, where, failure)
}

// ciMeta is what the follow-up check of a CI item needs.
type ciMeta struct {
	repo, branch string
	pr           int       // my open PR of the branch, 0 when none
	billingOwner string    // non-empty when folded into ci-billing:<owner>
	checked      time.Time // last follow-up check
}

type ciInspection struct {
	billing      bool
	billingOwner string
	billingMsg   string
	scheduled    bool
}

func isFailedConclusion(conclusion string) bool {
	return conclusion == "failure" || conclusion == "timed_out" || conclusion == "startup_failure"
}

func (c *Poller) inspectBillingSuite(ctx context.Context, repo string, suiteID int64) (bool, string) {
	if suiteID <= 0 || c.io.RatesLow() {
		return false, ""
	}
	var res struct {
		Runs []wire.CheckRun `json:"check_runs"`
	}
	if _, err := c.request.get(ctx, CheckSuiteRunsPath(repo, suiteID), &res); err != nil {
		return false, ""
	}
	failedCount, billingMsg := 0, ""
	for _, cr := range res.Runs {
		if cr.Status != "completed" || !cr.Failed() {
			continue
		}
		failedCount++
		if IsBillingFailureMessage(cr.Output.Title) || IsBillingFailureMessage(cr.Output.Summary) {
			if billingMsg == "" {
				billingMsg = firstNonEmptyStr(cr.Output.Summary, cr.Output.Title)
			}
			continue
		}
		if cr.Output.AnnotationsCount <= 0 || failedCount > 5 {
			return false, ""
		}
		var annotations []wire.CheckRunAnnotation
		if _, err := c.request.get(ctx, CheckRunAnnotationsPath(repo, cr.ID), &annotations); err != nil {
			return false, ""
		}
		matched := ""
		for _, a := range annotations {
			if IsBillingFailureMessage(a.Message) {
				matched = a.Message
				break
			}
		}
		if matched == "" {
			return false, ""
		}
		if billingMsg == "" {
			billingMsg = matched
		}
	}
	return failedCount > 0 && billingMsg != "", billingMsg
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// inspectRuns examines workflow runs for a branch to classify account-level billing
// blocks and schedule-only default-branch failures without holding inbox locks.
func (c *Poller) inspectRuns(ctx context.Context, repo string, runs []WorkflowRun, workflow string) ciInspection {
	if len(runs) == 0 {
		return ciInspection{}
	}
	settled := map[string]bool{}
	var matching []WorkflowRun
	allSchedule := true
	for _, r := range runs {
		if settled[r.Name] || r.Status != "completed" {
			continue
		}
		switch {
		case r.Conclusion == "success":
			settled[r.Name] = true
		case isFailedConclusion(r.Conclusion):
			settled[r.Name] = true
			if r.Event != "schedule" {
				allSchedule = false
			}
			if workflow == "" || strings.EqualFold(r.Name, workflow) {
				matching = append(matching, r)
			}
		}
	}
	if len(matching) == 0 {
		return ciInspection{}
	}
	owner, _, _ := strings.Cut(repo, "/")
	out := ciInspection{scheduled: allSchedule}
	for _, r := range matching {
		if r.CheckSuiteID <= 0 {
			return out
		}
		ok, msg := c.inspectBillingSuite(ctx, repo, r.CheckSuiteID)
		if !ok {
			return out
		}
		if out.billingMsg == "" {
			out.billingMsg = msg
		}
	}
	if owner != "" && out.billingMsg != "" {
		out.billing = true
		out.billingOwner = strings.ToLower(owner)
	}
	return out
}

func (c *Poller) inspectLatestFailedRun(ctx context.Context, repo, branch, workflow string) ciInspection {
	var runs struct {
		Runs []WorkflowRun `json:"workflow_runs"`
	}
	if _, err := c.request.get(ctx, RunsPath(repo, branch), &runs); err != nil {
		return ciInspection{}
	}
	return c.inspectRuns(ctx, repo, runs.Runs, workflow)
}

const (
	DefaultCIRecheck = 10 * time.Minute // how often an open CI item is checked for a later failure or success, a deleted branch, a closed PR
	ciChecks         = 10               // follow-up checks per poll
	repoMetaFor      = 24 * time.Hour   // how long a repository's default branch is remembered
	// ciFoldAfter is how long a failed run waits before the follow-up adds it to the item: GitHub notifies the
	// account that started a run about 20 seconds after it ends, and that notification is the same failure.
	ciFoldAfter = 3 * time.Minute
)

type repoMeta struct {
	defaultBranch string
	at            time.Time
}

// defaultBranch is the repository's default branch (main, master…), remembered for a day.
func (c *Poller) defaultBranch(ctx context.Context, repo string) (string, error) {
	st := c.inbox
	st.mu.Lock()
	m, ok := st.repos[repo]
	st.mu.Unlock()
	if ok && time.Since(m.at) < repoMetaFor {
		return m.defaultBranch, nil
	}
	var r struct {
		DefaultBranch string `json:"default_branch"`
	}
	_, epoch := st.Bind(ctx)
	if _, err := c.request.get(ctx, "/repos/"+repo, &r); err != nil {
		return "", err
	}
	if !st.enter(epoch) {
		return "", ErrAccountChanged
	}
	if st.repos == nil {
		st.repos = map[string]repoMeta{}
	}
	st.repos[repo] = repoMeta{defaultBranch: r.DefaultBranch, at: time.Now()}
	st.mu.Unlock()
	return r.DefaultBranch, nil
}

// myOpenPR is my open PR from branch in repo, 0 when there is none.
func (c *Poller) myOpenPR(ctx context.Context, repo, branch, me string) (int, error) {
	var prs []struct {
		Number int  `json:"number"`
		User   User `json:"user"`
	}
	if _, err := c.request.get(ctx, OpenPullsPath(repo, branch), &prs); err != nil {
		return 0, err
	}
	for _, p := range prs {
		if SameAccount(p.User.Login, me) {
			return p.Number, nil
		}
	}
	return 0, nil
}

// describeCI makes a failed CI run into its branch's item and follow-up metadata. A nil meta means the branch
// is excluded by the inbox options.
func (c *Poller) describeCI(ctx context.Context, n Notification, run CIRun, me string) (wire.InboxThing, *ciMeta, error) {
	repo, branch := n.Repository.FullName, run.Branch()
	info := c.inspectLatestFailedRun(ctx, repo, branch, run.workflow)
	if info.billing {
		if c.rules.CI() == CIOff {
			return wire.InboxThing{}, nil, nil
		}
		t := wire.InboxThing{
			Kind:    wire.InboxCIFailed,
			Label:   "Actions 受限",
			Sender:  "GitHub Actions",
			Preview: info.billingMsg,
			At:      n.UpdatedAt,
			Title:   info.billingOwner + " · GitHub Actions 账单/额度受限",
			URL:     "https://github.com/settings/billing",
			Tier:    "action",
			Why:     "规则：GitHub Actions 账单或消费额度受限（非代码 CI 失败）",
			Context: fmt.Sprintf("GitHub 账户 %s 的 Actions 账单或消费额度受限（例如 %s/%s 的 %s 未能启动）：%s", info.billingOwner, repo, branch, run.workflow, info.billingMsg),
			Avatar:  c.ownerAvatar(ctx, n),
		}
		return t, &ciMeta{repo: repo, branch: branch, billingOwner: info.billingOwner, checked: time.Now()}, nil
	}
	t := wire.InboxThing{Kind: wire.InboxCIFailed, Label: "CI 失败", Sender: "GitHub Actions", Preview: n.Subject.Title, At: n.UpdatedAt,
		Title: ciItemTitle(repo, branch), URL: ActionsURL(n.Repository.HTMLURL, branch),
		Avatar: c.ownerAvatar(ctx, n)}
	def, err := c.defaultBranch(ctx, repo)
	if err != nil {
		return t, nil, err
	}
	pr := 0
	switch {
	case branch == def && info.scheduled:
		t.Tier, t.Why = "fyi", "规则：定时工作流 CI 失败"
	case branch == def:
		t.Tier, t.Why = "action", "规则：默认分支的 CI 失败"
	case c.rules.CI() == CIDefaultBranch:
		return t, nil, nil
	case c.rules.CI() == CIAll:
		t.Tier, t.Why = "action", "规则：CI 失败（设置为全部提醒）"
	default: // mine
		if pr, err = c.myOpenPR(ctx, repo, branch, me); err != nil {
			return t, nil, err
		}
		if pr > 0 {
			t.Tier, t.Why = "action", "规则：你开着的 PR 的 CI 失败"
		} else {
			t.Tier, t.Why = "fyi", "规则：功能分支的 CI 失败"
		}
	}
	t.Context = ciContext(repo, branch, pr, n.Subject.Title)
	if pr > 0 {
		t.Tags = append(t.Tags, wire.Tag{Key: "external_object",
			Value: fmt.Sprintf("%s/pull/%d", n.Repository.HTMLURL, pr)})
	}
	return t, &ciMeta{repo: repo, branch: branch, pr: pr, checked: time.Now()}, nil
}

// FollowUpCI checks open CI items (at most ciChecks, each every ciRecheck). The branch green again (no workflow's
// newest run failed), the branch deleted, the PR merged or closed ends the item; a newer failed run joins it, since
// GitHub notifies only the account that started a run.
func (c *Poller) FollowUpCI(ctx context.Context) bool {
	st := c.inbox
	ctx, epoch := st.Bind(ctx)
	if !st.enter(epoch) {
		return false
	}
	var due []string
	for thread, m := range st.ci {
		if t := st.things[thread]; t != nil && t.Done == "" && time.Since(m.checked) >= c.io.CIRecheck {
			due = append(due, thread)
		}
	}
	st.mu.Unlock()
	slices.Sort(due)
	moved := false
	for i, thread := range due {
		if i >= ciChecks || c.io.RatesLow() {
			break
		}
		if !st.enter(epoch) {
			return moved
		}
		meta := st.ci[thread]
		thing := st.things[thread]
		if meta == nil || thing == nil || thing.Done != "" {
			st.mu.Unlock()
			continue
		}
		m := *meta
		meta.checked = time.Now()
		st.mu.Unlock()
		check, err := c.ciCheck(ctx, m, time.Now())
		if err != nil {
			continue
		}
		if !st.enter(epoch) {
			return moved
		}
		if t := st.things[thread]; t != nil && t.Done == "" {
			switch {
			case check.over != "":
				t.Done, t.Why, moved = "read", check.over, true
				if m.billingOwner != "" {
					delete(st.billingAt, m.billingOwner)
					prefix := "ci:" + m.billingOwner + "/"
					for th := range st.billingThreads {
						if strings.HasPrefix(strings.ToLower(th), prefix) {
							delete(st.billingThreads, th)
						}
					}
				}
			case check.failed.at.After(t.At):
				// News the user has not seen, even if they read the item's notification: GitHub sent none of this run.
				t.At, t.Last, t.Read = check.failed.at, MarkLast(check.failed.at.UTC().Format(time.RFC3339), epoch), false
				t.Preview = check.failed.workflow + " workflow run failed for " + m.branch + " branch" // as GitHub titles its notification
				t.Context = ciContext(m.repo, m.branch, m.pr, t.Preview)
				moved = true
			}
		}
		st.mu.Unlock()
	}
	return moved
}

// ciState is what a follow-up check found: why the item is over ("" while it is not), else the branch's newest
// failed run settled long enough to add (zero when none).
type ciState struct {
	over   string
	failed struct {
		workflow string
		at       time.Time
	}
}

// ciCheck reads where a CI item's branch stands now (now: the check's time).
func (c *Poller) ciCheck(ctx context.Context, m ciMeta, now time.Time) (ciState, error) {
	var s ciState
	if m.pr > 0 {
		var pr struct {
			State  string `json:"state"`
			Merged bool   `json:"merged"`
		}
		if _, err := c.request.get(ctx, fmt.Sprintf("/repos/%s/pulls/%d", m.repo, m.pr), &pr); err != nil {
			return s, err
		}
		if pr.Merged {
			s.over = "GitHub：PR 已合并"
			return s, nil
		}
		if pr.State == "closed" {
			s.over = "GitHub：PR 已关闭"
			return s, nil
		}
	}
	var runs struct {
		Runs []WorkflowRun `json:"workflow_runs"`
	}
	if _, err := c.request.get(ctx, RunsPath(m.repo, m.branch), &runs); err != nil {
		return s, err
	}
	var green bool
	s.failed.workflow, s.failed.at, green = LatestFailure(runs.Runs, now, ciFoldAfter)
	if m.billingOwner != "" {
		if green {
			s.over = "GitHub：Actions 已恢复运行"
			return s, nil
		}
		if len(runs.Runs) > 0 && !c.inspectRuns(ctx, m.repo, runs.Runs, "").billing {
			s.over = "GitHub：Actions 已恢复运行"
		}
		return s, nil
	}
	if green {
		s.over = "GitHub：后来成功了"
		return s, nil
	}
	if len(runs.Runs) > 0 && c.inspectRuns(ctx, m.repo, runs.Runs, "").billing {
		s.over = "GitHub：已合并至账户 Actions 账单受限提醒"
		return s, nil
	}
	code, _, err := c.request(ctx, http.MethodGet, "/repos/"+m.repo+"/branches/"+url.PathEscape(m.branch), nil, nil)
	if code == http.StatusNotFound {
		s.over = "GitHub：分支已删除"
		return s, nil
	}
	if err != nil {
		return s, err
	}
	return s, nil
}
