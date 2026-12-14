package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"slices"
	"time"

	gh "github.com/nwverse/persona/server/extensions/github"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// What of GitHub's notifications reaches the inbox, and how urgent it is (docs/assistant/inbox.md "Connector: GitHub"): the
// rules decide the tier, the model only what they cannot (a person's ordinary comment on my PR). CI failures are
// one item per repository and branch; branches pushed by automation are left out; the user picks which CI failures
// they want and mutes repositories (Options: Settings › Connectors › GitHub, or hub.json github.inbox).

func rulesFor(o InboxOptions) gh.Rules {
	return gh.NewRules(o.CI, o.MutedRepos, o.IgnoreBranches)
}

func (c *Connector) options() InboxOptions {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.opts
}

// Options are the inbox's choices as the app shows them (defaults filled in).
func (c *Connector) Options() json.RawMessage {
	o := c.options()
	rules := rulesFor(o)
	o.CI = rules.CI()
	o.IgnoreBranches = rules.BranchPatterns()
	if o.MutedRepos == nil {
		o.MutedRepos = []string{}
	}
	b, _ := json.Marshal(o)
	return b
}

// SetOptions takes the user's choices; the notifications are read again under them at the next poll, and the hub
// settles what they leave out (Settle).
func (c *Connector) SetOptions(raw json.RawMessage) error {
	_, publish, err := c.PrepareOptions(raw)
	if err != nil {
		return err
	}
	publish()
	return nil
}

// PrepareOptions validates a settings change and defers its Inbox effects
// until the manager commits the preferences.
func (c *Connector) PrepareOptions(raw json.RawMessage) (json.RawMessage, func(), error) {
	var o InboxOptions
	if err := json.Unmarshal(raw, &o); err != nil {
		return nil, nil, fmt.Errorf("options: %v", err)
	}
	if err := rulesFor(o).Validate(ValidRepo); err != nil {
		return nil, nil, err
	}
	return raw, func() { c.applyOptions(o) }, nil
}

func (c *Connector) applyOptions(o InboxOptions) {
	c.mu.Lock()
	c.opts = o
	c.mu.Unlock()
	st := &c.inbox
	st.mu.Lock()
	st.seen, st.fullAt = map[string]string{}, time.Time{}
	for thread, t := range st.things {
		if why := c.over(thread, o); why != "" && t.Done == "" {
			t.Done, t.Why = connectorwire.DoneRead, why
		}
	}
	st.mu.Unlock()
}

// ---- CI ----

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
	checked      time.Time // last follow-up check
}

var (
	ciRecheck   = 10 * time.Minute // how often an open CI item is checked for a later failure or success, a deleted branch, a closed PR
	ciChecks    = 10               // follow-up checks per poll
	repoMetaFor = 24 * time.Hour   // how long a repository's default branch is remembered
	// ciFoldAfter is how long a failed run waits before the follow-up adds it to the item: GitHub notifies the
	// account that started a run about 20 seconds after it ends, and that notification is the same failure.
	ciFoldAfter = 3 * time.Minute
)

type repoMeta struct {
	defaultBranch string
	at            time.Time
}

// defaultBranch is the repository's default branch (main, master…), remembered for a day.
func (c *Connector) defaultBranch(ctx context.Context, repo string) (string, error) {
	st := &c.inbox
	st.mu.Lock()
	m, ok := st.repos[repo]
	st.mu.Unlock()
	if ok && time.Since(m.at) < repoMetaFor {
		return m.defaultBranch, nil
	}
	var r struct {
		DefaultBranch string `json:"default_branch"`
	}
	_, epoch := st.bind(ctx)
	if _, err := c.Get(ctx, "/repos/"+repo, &r); err != nil {
		return "", err
	}
	if !st.enter(epoch) {
		return "", errAccountChanged
	}
	if st.repos == nil {
		st.repos = map[string]repoMeta{}
	}
	st.repos[repo] = repoMeta{defaultBranch: r.DefaultBranch, at: time.Now()}
	st.mu.Unlock()
	return r.DefaultBranch, nil
}

// myOpenPR is my open PR from branch in repo, 0 when there is none.
func (c *Connector) myOpenPR(ctx context.Context, repo, branch, me string) (int, error) {
	var prs []struct {
		Number int  `json:"number"`
		User   user `json:"user"`
	}
	if _, err := c.Get(ctx, gh.OpenPullsPath(repo, branch), &prs); err != nil {
		return 0, err
	}
	for _, p := range prs {
		if gh.SameAccount(p.User.Login, me) {
			return p.Number, nil
		}
	}
	return 0, nil
}

// describeCI makes a failed CI run into its branch's item and follow-up metadata. A nil meta means the branch
// is excluded by the inbox options.
func (c *Connector) describeCI(ctx context.Context, n notification, run gh.CIRun, me string, o gh.Rules) (connectorwire.InboxThing, *ciMeta, error) {
	repo, branch := n.Repository.FullName, run.Branch()
	t := connectorwire.InboxThing{Kind: "ci_failed", Label: "CI 失败", Sender: "GitHub Actions", Preview: n.Subject.Title, At: n.UpdatedAt,
		Title: ciItemTitle(repo, branch), URL: gh.ActionsURL(n.Repository.HTMLURL, branch),
		Avatar: c.ownerAvatar(ctx, n)}
	def, err := c.defaultBranch(ctx, repo)
	if err != nil {
		return t, nil, err
	}
	pr := 0
	switch {
	case branch == def:
		t.Tier, t.Why = connectorwire.TierAction, "规则：默认分支的 CI 失败"
	case o.CI() == gh.CIDefaultBranch:
		return t, nil, nil
	case o.CI() == gh.CIAll:
		t.Tier, t.Why = connectorwire.TierAction, "规则：CI 失败（设置为全部提醒）"
	default: // mine
		if pr, err = c.myOpenPR(ctx, repo, branch, me); err != nil {
			return t, nil, err
		}
		if pr > 0 {
			t.Tier, t.Why = connectorwire.TierAction, "规则：你开着的 PR 的 CI 失败"
		} else {
			t.Tier, t.Why = connectorwire.TierFYI, "规则：功能分支的 CI 失败"
		}
	}
	t.Context = ciContext(repo, branch, pr, n.Subject.Title)
	if pr > 0 {
		t.Tags = append(t.Tags, connectorwire.Tag{Key: connectorwire.TagExternalObject,
			Value: fmt.Sprintf("%s/pull/%d", n.Repository.HTMLURL, pr)})
	}
	return t, &ciMeta{repo: repo, branch: branch, pr: pr, checked: time.Now()}, nil
}

// followUpCI checks open CI items (at most ciChecks, each every ciRecheck). The branch green again (no workflow's
// newest run failed), the branch deleted, the PR merged or closed ends the item; a newer failed run joins it, since
// GitHub notifies only the account that started a run.
func (c *Connector) followUpCI(ctx context.Context) bool {
	st := &c.inbox
	ctx, epoch := st.bind(ctx)
	if !st.enter(epoch) {
		return false
	}
	var due []string
	for thread, m := range st.ci {
		if t := st.things[thread]; t != nil && t.Done == "" && time.Since(m.checked) >= ciRecheck {
			due = append(due, thread)
		}
	}
	st.mu.Unlock()
	slices.Sort(due)
	moved := false
	for i, thread := range due {
		if i >= ciChecks || c.ratesLow() {
			break
		}
		if !st.enter(epoch) {
			return moved
		}
		m := *st.ci[thread]
		st.ci[thread].checked = time.Now()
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
				t.Done, t.Why, moved = connectorwire.DoneRead, check.over, true
			case check.failed.at.After(t.At):
				// News the user has not seen, even if they read the item's notification: GitHub sent none of this run.
				t.At, t.Last, t.Read = check.failed.at, gh.MarkLast(check.failed.at.UTC().Format(time.RFC3339), epoch), false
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
func (c *Connector) ciCheck(ctx context.Context, m ciMeta, now time.Time) (ciState, error) {
	var s ciState
	if m.pr > 0 {
		var pr struct {
			State  string `json:"state"`
			Merged bool   `json:"merged"`
		}
		if _, err := c.Get(ctx, fmt.Sprintf("/repos/%s/pulls/%d", m.repo, m.pr), &pr); err != nil {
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
		Runs []gh.WorkflowRun `json:"workflow_runs"`
	}
	if _, err := c.Get(ctx, gh.RunsPath(m.repo, m.branch), &runs); err != nil {
		return s, err
	}
	var green bool
	s.failed.workflow, s.failed.at, green = gh.LatestFailure(runs.Runs, now, ciFoldAfter)
	if green {
		s.over = "GitHub：后来成功了"
		return s, nil
	}
	code, _, err := c.request(ctx, http.MethodGet, "/repos/"+m.repo+"/branches/"+url.PathEscape(m.branch), nil, nil, nil)
	if code == http.StatusNotFound {
		s.over = "GitHub：分支已删除"
		return s, nil
	}
	if err != nil {
		return s, err
	}
	return s, nil
}

// ---- settling what the hub still has open ----

// over maps the matching rule to the existing Inbox explanation.
func (c *Connector) over(thread string, o InboxOptions) string {
	switch rulesFor(o).Exclusion(thread) {
	case gh.LegacyNotification:
		return "GitHub 降噪：CI 失败改为按分支合并成一条"
	case gh.IgnoredBranch:
		return "GitHub：自动分支的 CI 不提醒"
	case gh.DisabledCI:
		return "GitHub：CI 失败已设为不提醒"
	case gh.MutedRepo:
		return "GitHub：仓库已静音"
	}
	return ""
}

// Settle closes the hub's open GitHub items the current rules leave out: CI items made one per notification
// (before CI failures were merged per branch), muted repositories, branches and CI the user does not want.
//
// After a change of account it also closes the items of the account before (#7832): once the account in use has
// tried to read its inbox, and until the hub has asked once, every open item the connector holds no thing of. The hub's items come only from the things it was handed, and
// it asks in the same round it takes them, so an item of the account in use has its thing here when the hub first
// asks, and whatever has none was read as the account before: answered through Persona, older than things are
// kept, or from before a restart. A thread both accounts have is held, so its item stays: the hub gives it the
// new account's thing as a new move (gh.MarkLast).
//
// That it is done is saved before the hub is told (keepSettled), and it is done once. So whatever goes wrong
// around it (the save fails, the manager stops, the answer is lost) leaves items of the account before open,
// which cannot be answered, and never closes one of the account in use.
func (c *Connector) Settle(ctx context.Context, threads []string) map[string]string {
	c.restore(ctx) // what a restart left unsettled
	o := c.options()
	out := map[string]string{}
	st := &c.inbox
	st.mu.Lock()
	epoch, closing := st.epoch, st.unsettled && st.polled && len(threads) > 0
	st.mu.Unlock()
	if closing {
		closing = c.keepSettled(ctx, epoch)
	}
	st.mu.Lock()
	closing = closing && st.unsettled && st.epoch == epoch
	for _, t := range threads {
		if why := c.over(t, o); why != "" {
			out[t] = why
		} else if closing && st.things[t] == nil {
			out[t] = i18n.T(i18n.From(ctx), "hub-connectors.github_account_before")
		}
	}
	if closing {
		st.unsettled = false
	}
	st.mu.Unlock()
	if closing {
		c.keepAccount(ctx) // a save that ran in between wrote it as unsettled again: what holds now
	}
	return out
}
