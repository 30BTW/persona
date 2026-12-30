package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/linkroles"
	"github.com/nwverse/persona/server/internal/assistant/reportline"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/reports"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larkhost"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// Task reports in Feishu (#2768, docs/extensions/bots.md "Task progress"): the user reads the bot's chat, not the app, so how the
// main conversation's tasks go — done, waiting for the user, cut off, did not start, closed by the judge — is told
// there by the bot itself (no lark-cli, nothing to approve per message). Changes within a minute are one card:
// what needs the user's decision on top (each with its own answerable card below it), then each task with its stage
// (plan → develop → review → merge → deploy → verified), a line of what happened and links to its page, its PR and its agent.
// That is the card with report_steps on; off (the default) only goal-level changes go out (#3218, below).
// The bot's reports switch turns it off (on by default). With only_conclusions on (#1226) the card carries only how tasks
// ended (closed, did not start): a finished turn, waiting and interrupted stay in the task list and the briefing, and a
// decision waiting still gets its own answerable card. A supervised task's review sends its conclusion card instead (conclusion.go).

// Goal-level reports (#3218): by default the card is not a log of the work. A finished turn, an interruption, a closing
// by the judge and the stage moving on are execution steps and are not pushed; what is pushed is a change of the task's
// goal: reached (the conclusion card, conclusion.go, or the "Please verify" card of deployed work), waiting on the owner
// (the decision's own answerable card) and stuck (it did not start, or its turns were cut off reports.StuckAfter times in a
// row). A stuck task's card says the goal, where it is now and one line of evidence with a link: no agent's words, no
// stage bar. The bot's report_steps switch brings back the card as it was.

// goalCardMaxItems bounds the stuck card; the rest are counted in a line pointing to the to-do list.
const goalCardMaxItems = 10

const (
	// Keep the existing card-budget names for the assistant's other card builders.
	reportCardMaxBytes    = botcard.MaxBytes
	reportCardMaxElements = botcard.MaxElements
	reportFallbackMax     = 1500 // runes of a card's rich-text fallback (PostMarkdown clips neither)
)

var (
	deployWords = lazyre.New(`(?i)\bdeployed\b|\bis live\b|\bwent live\b|已部署|已经部署|完成部署|部署好|部署了|部署完|部署到|部署上线|上线了|已上线|发布了|已发布|发版了`)
	verifyWords = lazyre.New(`(?i)\bverified\b|已验证|验证通过|实测通过|实测.{0,6}(通过|成功|收到)|截图.{0,4}(确认|为证)`)
	// A deploy or verify phrase does not count when, in its own clause, the few words right before it negate or defer
	// it ("not deployed to … yet", "don't deploy yet", "deploy after you confirm", not yet deployed, it will be deployed) or what follows asks or says
	// "yet" ("deployed?", deployed yet): a false "deployed" would ask the user to check something that is not there.
	notYetZh = lazyre.New(`没|未|不|别|无需|暂不|无法|待|等|还要|需要|准备`)
	notYetEn = lazyre.New(`(?i)\b(not|never|nothing|before|will|once|awaiting|pending)\b|n't\b|\byet to\b|\bto be\b`)
	askAfter = lazyre.New(`(?i)^\s*(吗|么|没有?|与否|\?|？|yet\b)`)
)

// clauseMarks end a clause: a negation before one of them is about something else.
const clauseMarks = "，。；：,.;:!?！？\n"

// said: re matches text somewhere it is told as done, not negated, deferred or asked.
func said(re *lazyre.Regexp, text string) bool {
	for _, m := range re.FindAllStringIndex(text, -1) {
		if askAfter.MatchString(text[m[1]:]) || negatedBefore(text[:m[0]]) {
			continue
		}
		return true
	}
	return false
}

// negatedBefore: the end of pre, within its last clause, negates or defers what comes next (8 characters for
// Chinese, 3 words for English).
func negatedBefore(pre string) bool {
	if i := strings.LastIndexAny(pre, clauseMarks); i >= 0 {
		_, w := utf8.DecodeRuneInString(pre[i:])
		pre = pre[i+w:]
	}
	tail := pre
	for i, n := len(pre), 0; i > 0; n++ {
		if n == 8 {
			tail = pre[i:]
			break
		}
		_, w := utf8.DecodeLastRuneInString(pre[:i])
		i -= w
	}
	words := strings.Fields(pre)
	if len(words) > 3 {
		words = words[len(words)-3:]
	}
	return notYetZh.MatchString(tail) || notYetEn.MatchString(strings.Join(words, " "))
}

// stageOf reads a reply on its own. A structured closeout may name a PR, and unbound legacy tasks can use a single
// unambiguous PR from prose.
func stageOf(text string) (stage, pr string) {
	if closeout.DeliveryBlock(text) != "" {
		pr = prLink.FindString(closeoutPRRef(text))
		return stageFromReply(text, pr != ""), pr
	}
	pr, seen, _ := linkroles.LegacyReportPR(text)
	return stageFromReply(text, seen), pr
}

func stageFromReply(text string, sawPR bool) string {
	stage := "develop"
	if sawPR {
		stage = "review"
		if said(mergedWords, text) {
			stage = "merge"
		}
	}
	if said(deployWords, text) {
		stage = "deploy"
	}
	if stage == "deploy" && said(verifyWords, text) {
		stage = "verify" // checked on what was deployed
	}

	return stage
}

func (s *Service) replyRepositoryBindings(ctx context.Context, id string) ([]repository.TaskRepository, bool) {
	st, ok := s.store().(todoRepositoryStore)
	if !ok {
		return nil, true
	}
	set, err := st.TodoRepositories(ctx, id)
	if err != nil {
		s.logf("task %s: repository bindings could not be read: %v", id, err)
		return nil, false
	}
	return set.Repositories, true
}

// advanceTaskReply handles progress and final answers identically, including the running-hub deploy check.
// Without a recorded turn, ownership must come from the independent checkout read.
func (s *Service) advanceTaskReply(ctx context.Context, t Todo, machine, session, text string) bool {
	return s.advanceTaskReplyAt(ctx, t, machine, session, text, time.Time{})
}

func (s *Service) advanceTaskReplyAt(ctx context.Context, t Todo, machine, session, text string, at time.Time) bool {
	if cur, ok := s.todoNow(t.ID); ok {
		t.PRURL, t.PRs = cur.PRURL, cur.PRs
		t.Phase, t.WaitState = cur.Phase, cur.WaitState
	}
	brief, _ := s.tbriefs.CommittedOfTodo(s, t.ID)
	structured := t.HasStructuredDelivery(brief)
	urls := taskRepositoryReportLinks(text)
	references := linkroles.ReferenceReportLinks(text, urls)
	block := closeout.DeliveryBlock(text)
	var rows []repository.TaskRepository
	bindingsRead := true
	if block == "" && !structured && t.PRURL == "" && len(t.PRs) == 0 && (len(urls) != 0 || strings.Contains(text, "#")) {
		rows, bindingsRead = s.replyRepositoryBindings(ctx, t.ID)
	}
	var pr string
	var deliveries []string
	var sawPR, legacy bool
	switch {
	case block != "":
		pr = prLink.FindString(closeoutPRRef(text))
		if pr == "" {
			pr = s.prFromNumber(ctx, t, machine, session, text)
		}
		_, artifacts, _ := closeout.Parse(block)
		for _, a := range artifacts {
			if u := strings.TrimSpace(a.Ref); a.Kind == "pr" && u != "" && prLink.FindString(u) == u {
				deliveries = append(deliveries, u)
			}
		}
		if pr != "" && !slices.Contains(deliveries, pr) {
			deliveries = append(deliveries, pr)
		}
		sawPR = pr != ""
	case !structured && bindingsRead && t.PRURL == "" && len(t.PRs) == 0:
		var reference bool
		pr, sawPR, reference = linkroles.LegacyReportPR(text)
		if !sawPR {
			pr = s.prFromNumber(ctx, t, machine, session, text)
			sawPR = pr != ""
		}
		if pr != "" && (reference || linkroles.ReportBindingsBlockAcceptedLegacy(rows, pr)) {
			pr = ""
		}
		if pr != "" {
			legacy = true
			deliveries = []string{pr}
		} else if !sawPR && !linkroles.ReportBindingsBlockLegacy(rows, "") {
			legacy = true
		}
	}
	var ownedCandidates []string
	// Structured tasks still verify link ownership. Only the stage inferred from prose is legacy.
	for _, raw := range urls {
		if !references[raw] && !slices.Contains(ownedCandidates, raw) {
			ownedCandidates = append(ownedCandidates, raw)
		}
	}
	for _, raw := range deliveries {
		if (structured || !references[raw]) && !slices.Contains(ownedCandidates, raw) {
			ownedCandidates = append(ownedCandidates, raw)
		}
	}
	var stage string
	if !structured {
		stage = stageFromReply(text, sawPR)
	} else if block == "" {
		pr = t.PRURL // a verified link can join the task without replacing its chosen primary PR
	}
	var accepted []acceptedReportLink
	if len(ownedCandidates) != 0 {
		var err error
		accepted, err = s.importOwnedTaskRepositoryLinks(ctx, t, machine, session, ownedCandidates, "", text, at,
			func(ctx context.Context, accepted []acceptedReportLink) {
				link := taskReplyAcceptedPR(pr, accepted)
				if link.canonical == "" || len(s.taskRepositoryReportTurn(ctx, t, machine, session, text, at)) == 0 {
					return
				}
				current, active := s.todos.activeTodo([2]string{machine, session})
				if !active || current.ID != t.ID ||
					!todobook.TaskRepositoryAgentLinkedAt(current, machine, session).Equal(todobook.TaskRepositoryAgentLinkedAt(t, machine, session)) ||
					current.PRURL != t.PRURL && !sameReplyPR(current.PRURL, link.canonical) {
					return
				}
				if s.applyTaskReplyStage(ctx, current, machine, session, text, stage, link, len(accepted) > 0, legacy) {
					s.tasks.judging.Go(ctx, t.ID, func(ctx context.Context) { s.askAcceptance(ctx, current, machine, session, text) })
				}
			})
		if err != nil {
			s.logf("task %s: owned repository links not saved: %v", t.ID, err)
		}
	}
	link := taskReplyAcceptedPR(pr, accepted)
	return s.applyTaskReplyStage(ctx, t, machine, session, text, stage, link, len(accepted) > 0, legacy && link.canonical != "")
}

// Apply the stored spelling, including when the provider supplied it after the report was read.
func taskReplyAcceptedPR(pr string, accepted []acceptedReportLink) acceptedReportLink {
	if pr == "" && len(accepted) == 1 {
		return accepted[0] // a provider-specific URL can be absent from stageOf's syntax
	}
	for _, link := range accepted {
		if sameReplyPR(link.raw, pr) || sameReplyPR(link.canonical, pr) {
			return link
		}
	}
	return acceptedReportLink{}
}

func (s *Service) applyTaskReplyStage(ctx context.Context, t Todo, machine, session, text, stage string, link acceptedReportLink,
	hasOwnedPR, legacy bool) bool {
	pr := link.canonical
	if stage == "" || t.HasTaskRuntime() {
		if pr != "" && stage == "" {
			s.writeTaskStage(ctx, t.ID, "", pr, "", false, "", false, false)
		}
		return false // a legacy reply overtaken by a structured report has no stage evidence
	}
	if pr == "" && !hasOwnedPR && (stage == "review" || stage == "merge") {
		stage = "develop"
	}
	if taskapp.ChangeSeen(text) {
		s.restage(ctx, t.ID, stages.ChangeShown())
	}
	if replyNamesOtherPR(text, cmp.Or(pr, t.PRURL), link.raw) {
		if pr != "" || hasOwnedPR {
			if !s.writeTaskStage(ctx, t.ID, "review", pr, "", false, "", legacy, true) {
				return false
			}
			if pr != "" {
				s.learnRepoRoot(ctx, machine, session, pr)
			}
		}
		return false // the reported merge or deploy is not attributable to this task
	}
	if pr != "" && stage == "develop" {
		stage = "review" // as stageOf has it for a linked PR (#7921)
		if said(mergedWords, text) {
			stage = "merge"
		}
	}
	if taskview.StageIndex(stage) < taskview.StageIndex("merge") && pr == "" && t.PRURL != "" && said(mergedWords, text) {
		stage = "merge" // later replies need not repeat the link already kept on the task
	}
	if pr == "" && (stage == "develop" || t.PRURL == "" && taskview.StageIndex(stage) >= taskview.StageIndex("deploy")) {
		return false // a delivery claim needs a bound PR for the deployment check
	}
	stage, deployed := s.gateDeployStage(ctx, t, stage, pr, machine, session, text)
	if !deployed {
		if cur, ok := s.todoNow(t.ID); ok {
			t = cur
		}
		if t.Delivery != nil {
			if st := stages.DeliveryStage(t.Delivery.State); st != "" {
				stage = st
			} else if t.Delivery.State == stages.DeliveryNone {
				stage = "develop"
			}
		}
	}
	if !s.writeTaskStage(ctx, t.ID, stage, pr, "", false, "", legacy, true) {
		return false
	}
	if pr != "" {
		s.learnRepoRoot(ctx, machine, session, pr)
	}
	return deployed
}

// stages is how far the tasks' work went (task/stages), made on first use so a Service a test builds as a literal has it.
func (s *Service) stages() *stages.Book {
	if l := s.tasks.stageBook.Load(); l != nil {
		return l
	}
	s.tasks.stageBook.CompareAndSwap(nil, stages.New(taskHost{s}))
	return s.tasks.stageBook.Load()
}

// reports is the task changes waiting for the bot's next card (task/reports), made on first use too.
func (s *Service) reports() *reports.Queue {
	if q := s.tasks.reportQueue.Load(); q != nil {
		return q
	}
	s.tasks.reportQueue.CompareAndSwap(nil, reports.NewQueue(taskHost{s}, s.tasks.timings.ReportDelay, s.tasks.timings.ReportRetry))
	return s.tasks.reportQueue.Load()
}

// taskHost is what the task stages and reports ask of the Service.
type taskHost struct{ s *Service }

func (h taskHost) StageStore() stages.Store {
	if st := h.s.store(); st != nil {
		return st
	}
	return nil
}
func (h taskHost) Logf(format string, args ...any) { h.s.logf(format, args...) }
func (h taskHost) Write(ctx context.Context, write func(context.Context) error) error {
	return h.s.tasks.judging.Write(ctx, write)
}
func (h taskHost) ReportsStopped() bool { return h.s.tasks.judging.Stopped() }

// stageMirrorsLink matches an unbound link to the current or an earlier stage PR. Rows saved before provenance was
// recorded use the same stage comparison (#17796).
func stageMirrorsLink(pr string, earlier []string, link repository.TaskLink) bool {
	if link.Provenance == repository.LinkProvenanceExplicit {
		return false
	}
	key := taskapp.NormalizePRURL(link.CanonicalURL)
	same := func(p string) bool { return taskapp.NormalizePRURL(p) == key }
	return key != "" && (same(pr) || slices.ContainsFunc(earlier, same))
}

// forgetTaskPR removes a non-delivery record (stages.Book.ForgetPR).
func (s *Service) forgetTaskPR(ctx context.Context, id, pr, replacement string) error {
	return s.stages().ForgetPR(ctx, id, pr, replacement,
		func(st stages.TodoStage) error { return s.forgetReportedPRLinks(ctx, id, st) },
		func(st stages.TodoStage) { s.showChangedPRs(ctx, id, st) })
}

// showChangedPRs shows task id's stage after its PRs changed, and has its deployment looked up again.
func (s *Service) showChangedPRs(ctx context.Context, id string, st stages.TodoStage) {
	s.publishRuntimeStage(id, st)
	s.deploy.mu.Lock()
	delete(s.deploy.seen, id)
	s.deploy.mu.Unlock()
	s.todosChanged(ctx)
}

// forgetReportedPRLinks removes reported PRs and retains other links. A saved delivery binding can appear while
// acceptance checks the forge, so recheck the links and require the revision read here when saving.
func (s *Service) forgetReportedPRLinks(ctx context.Context, id string, stage stages.TodoStage) error {
	st, ok := s.store().(todoRepositoryStore)
	if !ok {
		return nil
	}
	set, err := st.TodoRepositories(ctx, id)
	if err != nil {
		return fmt.Errorf("task %s: read repository links to remove a non-PR: %w", id, err)
	}
	for _, row := range set.Repositories {
		if slices.ContainsFunc(row.Links, func(link repository.TaskLink) bool {
			role, _ := repository.NormalizeLinkRole(link.Role)
			return link.Kind == "pull_request" && role == repository.LinkRoleDelivery &&
				!stageMirrorsLink(stage.PR, stage.PRs, link)
		}) {
			return fmt.Errorf("task %s: its delivery links changed during verification; retry the review", id)
		}
	}
	for _, row := range set.Repositories {
		kept := make([]repository.LinkInput, 0, len(row.Links))
		changed := false
		for _, link := range row.Links {
			if role, _ := repository.NormalizeLinkRole(link.Role); link.Kind == "pull_request" && role == repository.LinkRoleDelivery {
				changed = true
				continue
			}
			in := repository.LinkInput{URL: link.CanonicalURL, Title: link.Title, Role: link.Role}
			if repository.IsCustomProvider(row.SourceSnapshot.Identity.Provider) {
				in.Resolved = &repository.ResolvedLink{Source: row.SourceSnapshot, Link: link}
			}
			kept = append(kept, in)
		}
		if !changed {
			continue
		}
		revision := set.Revision
		if _, err := st.SetTodoRepositoryLinks(ctx, id, row.RepoID, repository.LinksInput{ExpectedRevision: &revision, Links: kept}); err != nil {
			return fmt.Errorf("task %s: remove non-PR repository links: %w", id, err)
		}
		set.Revision++
	}
	return nil
}

// taskReport notes a change of task t for the next card. ix: what it asks (needs).
func (s *Service) taskReport(t Todo, state, machine string, session [2]string, text string, ix *proto.Interaction) {
	if t.Origin == "" || s.isLeaderRef(t.Origin) { // a task leader's worker is no task of the owner's chat (task_leader.go)
		return
	}
	s.reports().Add(reports.New(t.ID, state, text, ix).By(machine, session))
}

// setTaskStage moves task id to stage (never back) with its PR, kept in the store and on the todo.
func (s *Service) setTaskStage(ctx context.Context, id, stage, pr string) {
	s.setTaskStageKind(ctx, id, stage, pr, "", false)
}

func (s *Service) setTaskStageKind(ctx context.Context, id, stage, pr, kind string, verified bool) {
	s.setTaskStageOn(ctx, id, stage, pr, kind, verified, "")
}

// setTaskStageOn is setTaskStageKind, and when onPR is set it does nothing unless, under the stage lock, the open to-do
// and its stage still name that PR: an observation of a PR that was replaced meanwhile moves no stage (#7614 review).
func (s *Service) setTaskStageOn(ctx context.Context, id, stage, pr, kind string, verified bool, onPR string) {
	s.writeTaskStage(ctx, id, stage, pr, kind, verified, onPR, false, false)
}

// writeTaskStage checks the prior PR under the same lock that publishes stage updates. A legacy fallback may fill an
// empty PR slot only while there is no target or candidate binding, including when another reply overtook it.
func (s *Service) writeTaskStage(ctx context.Context, id, stage, pr, kind string, verified bool, onPR string, legacy, prose bool) bool {
	if !verified && stage == "verify" {
		if t, ok := s.todoNow(id); ok && t.Supervision != nil {
			v := t.Supervision
			if v.StateOf(t) == todobook.ReviewRework || v.StateOf(t) == todobook.ReviewNeedsUser || todobook.UserCheckAsked(t) {
				stage = "deploy" // a keyword cannot pass a check the review left outstanding
			}
		}
	}
	step := stages.NewStep(stage, pr, kind).Verified(verified).OnPR(onPR)
	if prose {
		step = step.FromReply(legacy)
	}
	if pr != "" {
		if in, err := s.runtimeInputs(ctx, id); err == nil {
			step = step.WithRuntime(in)
		}
	}
	return s.stages().Advance(ctx, id, step, func() bool {
		if onPR != "" || legacy {
			// The to-do's PR changes only with its stage, which waits for this.
			if t, ok := s.todoNow(id); !ok || t.DoneAt != nil || t.PRURL != onPR {
				return false
			}
		}
		if legacy {
			rows, ok := s.replyRepositoryBindings(ctx, id)
			return ok && !linkroles.ReportBindingsBlockAcceptedLegacy(rows, pr)
		}
		return true
	}, func(st stages.TodoStage) {
		s.todos.setStage(id, st)
		s.syncTaskRuntimeWork(ctx, id, st)
		s.todosChanged(ctx)
	})
}

// taskStage is how far task id's work went, nothing while the stages cannot be read.
func (s *Service) taskStage(ctx context.Context, id string) stages.TodoStage {
	st, _ := s.stages().Of(ctx, id)
	return st
}

var errTaskModeUnread = errors.New("could not verify the task mode; retry the report or review")

// readonlyStage reads one persisted dispatch flag. A failed load must not
// silently turn a read-only report into an ordinary one.
func (s *Service) readonlyStage(ctx context.Context, id string) (bool, error) {
	st, err := s.readonlyReportStage(ctx, id)
	return st.Readonly, err
}

func (s *Service) readonlyReportStage(ctx context.Context, id string) (stages.TodoStage, error) {
	st, read := s.stages().Of(ctx, id)
	if !read {
		return st, errTaskModeUnread
	}
	return st, nil
}

// SendReports sends the changes noted since the last card: one card, the decisions first. Nothing goes out while the
// bot is off, unpaired or its reports switch is off (the changes are dropped: a later card says how things are then).
// A status that cannot be read or a transport failure is no drop: what it returns goes back to the queue and is retried.
func (h taskHost) SendReports(items []reports.Report) (left []reports.Report, tried bool) {
	s := h.s
	ctx, cancel := s.tasks.judging.Detach(context.Background(), 60*time.Second) // 60s report-card budget; also ends on stop
	defer cancel()
	if ctx.Err() != nil {
		s.logf("bots: report: stopped before send (%d dropped)", len(items))
		return nil, false
	}
	st, err := s.chat().Status(ctx)
	f := st.Features
	s.larkModule().WorkbenchOn(f, err == nil && st.Ready)
	if err != nil || s.writerLease.Held().Err() != nil { // an unread bot is not one that is off: defer without burning retry budget
		if s.tasks.judging.Stopped() {
			s.logf("bots: report: stopped before send (%d dropped)", len(items))
		}
		return items, false
	}
	if !st.Ready || !f.Reports {
		return nil, false
	}
	var keep, asks []reports.Report // asks: decisions whose own card goes out without a line in the report (only_conclusions)
	quiet := s.quietModeOn(ctx)
	for _, it := range items {
		t, ok := s.todoNow(it.Todo())
		if !ok {
			continue // deleted meanwhile
		}
		if it.Is(reports.Needs) && !s.taskWaits(ctx, t) {
			continue // answered meanwhile
		}
		if it.Is(reports.Needs) && it.Ask() != nil && s.botCardOut(it.Ask().ID) {
			continue // its question card is in the chat already (cards / all_cards): that says it waits
		}
		if t.Quiet && f.Sync && !it.Is(reports.Closed) {
			continue // told in the main conversation, whose turns the chat mirrors (sync); closing is not told there
		}
		// Low-distraction mode (push_quiet.go), only_conclusions, and ask-only retries skip the report card; a decision
		// still gets its own answerable card.
		if it.OnlyAsks() || quiet || f.OnlyConclusions && !it.Ends() {
			if it.Is(reports.Needs) && it.Ask() != nil {
				asks = append(asks, it)
			}
			continue
		}
		if !f.ReportSteps {
			if it.Is(reports.Needs) && it.Ask() != nil {
				asks = append(asks, it) // the decision is the push: its own answerable card
			}
			if !it.Stuck() {
				continue // an execution step: a turn ended, was cut off once, or the judge closed it (#3218)
			}
		}
		keep = append(keep, it)
	}
	reports.Sort(keep)
	reports.Sort(asks)
	if len(keep) == 0 {
		return s.postReportAsks(asks), false
	}
	var cards []*botcard.Card
	var fallbacks []string
	if f.ReportSteps {
		cards, fallbacks = s.reportCards(ctx, keep)
	} else {
		c, fb := s.goalCard(ctx, keep)
		cards, fallbacks = []*botcard.Card{c}, []string{fb}
	}
	// A notifications companion takes the report (feishu_companions.go); the decisions' own cards, which answer for
	// the owner, still go to the chat below.
	if s.divertNotices(ctx, assistantwire.NoticeReport(), cards, fallbacks) {
		return s.postReportAsks(append(asks, keep...)), false
	}
	// Every card must land: a failure after some went out requeues the whole batch (reposts early ones, retry-capped).
	for i, c := range cards {
		if _, err := s.chat().Post(ctx, larkhost.Target{}, "", c, fallbacks[i], ""); err != nil {
			if !s.tasks.judging.StoppedErr(err) {
				if !errors.Is(err, db.ErrWriterLeaseLost) {
					s.logf("bots: report: %v", err)
				}
				return append(keep, asks...), !errors.Is(err, roundbind.ErrSendNotStarted)
			}
			s.logf("bots: report: stopped during send (%d dropped)", len(keep)+len(asks))
			return nil, false
		}
	}
	return s.postReportAsks(append(asks, keep...)), false
}

// postReportAsks: a decision to make gets its own card with the choices, answerable there, unless one is already in the chat.
// Each card gets its own 30s stop-only context (fenced inside appCall) so a slow report card or earlier timeout never
// drops later decisions; only unattempted or refused-before-send decisions are returned, and stops log any drops.
func (s *Service) postReportAsks(items []reports.Report) (left []reports.Report) {
	for i, it := range items {
		if !it.Is(reports.Needs) || it.Ask() == nil || s.botCardOut(it.Ask().ID) {
			continue
		}
		actx, cancel := s.tasks.judging.Detach(context.Background(), 30*time.Second)
		stopped, deferNow := actx.Err() != nil, s.writerLease.Held().Err() != nil
		if !stopped && !deferNow {
			err := s.larkModule().AskPost(actx, *it.Ask())
			deferNow = errors.Is(err, roundbind.ErrSendNotStarted)
			stopped = deferNow && s.tasks.judging.StoppedErr(err)
		}
		cancel()
		if stopped || deferNow {
			for _, r := range items[i:] {
				if r.Is(reports.Needs) && r.Ask() != nil && !s.botCardOut(r.Ask().ID) {
					left = append(left, r.AskAgain())
				}
			}
			if stopped {
				s.logf("bots: report: stopped before decision card (%d dropped)", len(left))
				return nil
			}
			return left
		}
	}
	return nil
}

// goalCard is the goal-level card for stuck tasks: for each, the goal, where it is now and one line of evidence with its
// link (#3218). items are sorted; past goalCardMaxItems a line counts the rest.
func (s *Service) goalCard(ctx context.Context, items []reports.Report) (*botcard.Card, string) {
	l, web := s.botLang(ctx), s.webBase(ctx)
	names := s.feishuDirections(ctx)
	var titles, lines []string
	for _, it := range items[:min(len(items), goalCardMaxItems)] {
		t, _ := s.todoNow(it.Todo())
		direction := s.feishuDirection(ctx, t, names)
		titles = append(titles, direction+clip(oneLine(t.Title), 40))
		if len(items) == 1 {
			direction = "" // the header already identifies this row
		}
		lines = append(lines, goalLines(l, web, t, it, direction))
	}
	status := i18n.T(l, "assistant-reports.goal_stuck_title", i18n.Args{"n": len(items)})
	title := reportTitle(l, titles, status)
	c := botcard.NewCard(title, botcard.Red, title).Tag(i18n.T(l, "assistant-reports.tag_stuck"), botcard.Red)
	for i, line := range lines {
		if i > 0 {
			c.HR()
		}
		c.Markdown(line)
	}
	if len(items) > len(lines) {
		c.HR()
		c.Markdown(i18n.T(l, "assistant-reports.goal_more", i18n.Args{"n": len(items) - len(lines)}))
	}
	return c, i18n.T(l, "assistant-reports.goal_summary", i18n.Args{"title": status,
		"tasks": clip(strings.Join(titles, i18n.T(l, "assistant-tasks.list_sep")), reportFallbackMax)})
}

// goalLines are a stuck task's three lines: its goal, where it is now, and the evidence — the error in a line and a link
// (the agent's conversation, else the task's page).
func goalLines(l i18n.Lang, web string, t Todo, it reports.Report, direction string) string {
	now := i18n.T(l, "assistant-reports.goal_now_failed")
	if it.Is(reports.Interrupted) {
		now = i18n.T(l, "assistant-reports.goal_now_cut", i18n.Args{"n": it.Cuts()})
	}
	link := todoLink(web, t.ID)
	if it.Session()[1] != "" && web != "" {
		link = sessionLink(web, it.Session()[0], it.Session()[1], false)
	}
	evidence := botcard.EscapeMarkdown(clip(oneLine(it.Text()), 80))
	if link != "" {
		a := "[" + i18n.T(l, "assistant-reports.goal_open") + "](" + link + ")"
		evidence = strings.TrimSpace(evidence + " " + a)
	}
	if evidence == "" {
		evidence = i18n.T(l, "assistant-reports.goal_no_evidence")
	}
	return i18n.T(l, "assistant-reports.goal_lines", i18n.Args{"goal": botcard.EscapeMarkdown(direction + clip(oneLine(t.Title), 80)),
		"now": now, "evidence": evidence})
}

// botCardOut: the bot has posted (or is posting) a card for interaction id.
func (s *Service) botCardOut(id string) bool {
	ok := false
	s.larkModule().Book(context.Background(), func(b assistantwire.ChatBook) { _, ok = b.Card(id) })
	return ok
}

type reportEntry struct {
	title   string
	md      string
	buttons []botcard.Button
	bytes   int // marshaled JSON length of its Markdown block plus button row
}

func (s *Service) reportCards(ctx context.Context, items []reports.Report) ([]*botcard.Card, []string) {
	l, web, kept := s.botLang(ctx), s.webBase(ctx), s.stages().All(ctx)
	names := s.feishuDirections(ctx)
	es, needs := make([]reportEntry, len(items)), 0
	for i, it := range items {
		if it.Is(reports.Needs) {
			needs++
		}
		t, _ := s.todoNow(it.Todo())
		direction := s.feishuDirection(ctx, t, names)
		title := direction + clip(oneLine(t.Title), 40)
		if len(items) == 1 {
			direction = ""
		}
		md, buttons := s.reportItemView(l, web, kept[t.ID], t, it, direction)
		es[i] = reportEntry{title: title, md: md, buttons: buttons}
		es[i].bytes = feishuElBytes(func(c *botcard.Card) {
			c.Markdown(md)
			if len(buttons) > 0 {
				c.Buttons(buttons...)
			}
		})
	}
	head1, headN := reportCardHeads(l, needs, len(items))
	hr := feishuElBytes(func(c *botcard.Card) { c.HR() })
	segs := reportCardSegments(es, head1, headN, hr)
	cards, fallbacks := make([]*botcard.Card, 0, len(segs)), make([]string, 0, len(segs))
	offset := 0
	for k, seg := range segs {
		c, fb := reportCardOne(l, seg, k, len(segs), offset, needs, len(items))
		cards, fallbacks, offset = append(cards, c), append(fallbacks, fb), offset+len(seg)
	}
	return cards, fallbacks
}

func feishuElBytes(add func(*botcard.Card)) int {
	return botcard.ElementBytes(add)
}

// Several tasks may share a report. Name the tasks on this card in delivery
// order, within a bounded header; the complete entries follow in the body.
const reportTitleRunes = 140

func reportTitle(l i18n.Lang, titles []string, status string) string {
	if len(titles) == 0 {
		return status
	}
	return clip(strings.Join(titles, i18n.T(l, "assistant-tasks.list_sep")), reportTitleRunes) + " · " + status
}

// reportCardHeads measures the first card (longest title, both section labels charged) and the plain later cards.
func reportCardHeads(l i18n.Lang, needs, total int) (head1, headN int) {
	part := i18n.T(l, "assistant-reports.part", i18n.Args{"k": total, "n": total})
	first := i18n.T(l, "assistant-reports.title", i18n.Args{"n": total}) + part
	if needs > 0 {
		first = i18n.T(l, "assistant-reports.title_needs", i18n.Args{"n": needs}) + part
	}
	c1 := reportCardStart(l, first, botcard.Orange)
	c1.Markdown("**" + i18n.T(l, "assistant-reports.decide") + "**")
	c1.Markdown("**" + i18n.T(l, "assistant-reports.progress") + "**")
	plain := i18n.T(l, "assistant-reports.title", i18n.Args{"n": total}) + part
	cN := reportCardStart(l, plain, botcard.Blue)                      // suffix measured with the longest part too
	cN.Markdown("**" + i18n.T(l, "assistant-reports.progress") + "**") // a progress label may land past card 1
	// Each escaped rune in the new header and its 60-rune chat preview costs
	// at most six JSON bytes (e.g. a control character).
	const titleBudget = (reportTitleRunes + 3 + 60) * 6
	return len(c1.JSON()) + titleBudget, len(cN.JSON()) + titleBudget
}

// reportCardSegments keeps the report entry API on botcard's generic packer.
func reportCardSegments(es []reportEntry, head1, headN, hr int) [][]reportEntry {
	return botcard.Segments(es, head1, headN, hr, func(e reportEntry) (bytes, elements int) {
		elements = 1
		if len(e.buttons) > 0 {
			elements++ // its button row
		}
		return e.bytes, elements
	})
}

// reportCardOne builds one segment; k is its 0-based index of n, off its first item's global position.
func reportCardOne(l i18n.Lang, seg []reportEntry, k, n, off, needs, total int) (*botcard.Card, string) {
	title, template := i18n.T(l, "assistant-reports.title", i18n.Args{"n": total}), botcard.Blue
	if needs > 0 && k == 0 { // only the first card carries the decisions
		title, template = i18n.T(l, "assistant-reports.title_needs", i18n.Args{"n": needs}), botcard.Orange
	}
	if n > 1 {
		title += i18n.T(l, "assistant-reports.part", i18n.Args{"k": k + 1, "n": n})
	}
	titles := make([]string, len(seg))
	for i, e := range seg {
		titles[i] = e.title
	}
	header := reportTitle(l, titles, title)
	c := reportCardStart(l, header, template)
	for i, e := range seg {
		if i > 0 {
			c.HR()
		}
		if g := off + i; g == 0 && needs > 0 {
			c.Markdown("**" + i18n.T(l, "assistant-reports.decide") + "**")
		} else if g == needs && needs > 0 {
			c.Markdown("**" + i18n.T(l, "assistant-reports.progress") + "**")
		}
		c.Markdown(e.md)
		if len(e.buttons) > 0 {
			c.Buttons(e.buttons...)
		}
	}
	return c, title + "：" + clip(strings.Join(titles, i18n.T(l, "assistant-tasks.list_sep")), reportFallbackMax)
}

// reportCardStart is a report card's header: its title, its colour (orange while it carries decisions) and its kind.
func reportCardStart(l i18n.Lang, title, template string) *botcard.Card {
	return botcard.NewCard(title, template, title).Tag(i18n.T(l, "assistant-reports.tag_report"), botcard.Neutral)
}

// reportStateColors are the colours of an item's state tag: waiting for the owner orange, failed or cut off red, a
// turn finished blue (the task goes on), done green.
var reportStateColors = map[string]string{reports.Needs: botcard.Orange, reports.Failed: botcard.Red,
	reports.Interrupted: botcard.Red, reports.Done: botcard.Blue, reports.Closed: botcard.Green}

// reportItemView renders one item's Markdown body and its link buttons (task page, PR, agent chat).
func (s *Service) reportItemView(l i18n.Lang, web string, kept stages.TodoStage, t Todo, it reports.Report, direction string) (string, []botcard.Button) {
	var md strings.Builder
	color := reportStateColors[it.State()]
	if color == "" {
		color = botcard.Neutral
	}
	md.WriteString(botcard.InlineTag(i18n.T(l, "assistant-reports.state_"+it.State()), color) + " **" + botcard.EscapeMarkdown(direction+clip(oneLine(t.Title), 40)) + "**")
	if it.Machine() != "" {
		md.WriteString(" · " + botcard.EscapeMarkdown(it.Machine()))
	}
	if t.StageKind != "general" {
		t.Stage, t.Delivery = cmp.Or(t.Stage, kept.Stage), currentDelivery(t)
		t.Stage = t.DisplayStage(t.Delivery)
		md.WriteString("\n" + taskview.StageBar(l, t.Stage, todobook.StageDone(t)))
	}
	if text := strings.TrimSpace(it.Text()); text != "" {
		// Charts become numbers first, as the bot's answers and the briefing card do: clipMarkdown drops a persona-card
		// block it cannot draw down to its title, so a chart in the answer would reach the owner without its numbers.
		md.WriteString("\n" + botcard.CardMarkdown(clipMarkdown(botcard.PersonaCards(text), 300)))
	}
	if it.Is(reports.Needs) {
		md.WriteString("\n" + i18n.T(l, "assistant-reports.answer_below"))
	}
	var bs []botcard.Button
	if link := todoLink(web, t.ID); link != "" {
		bs = append(bs, botcard.PageBtn(i18n.T(l, "assistant-reports.open_task"), link))
	}
	if pr := kept.PR; pr != "" {
		bs = append(bs, botcard.LinkBtn(i18n.T(l, "assistant-reports.open_pr"), pr))
	}
	if it.Session()[1] != "" && web != "" {
		bs = append(bs, botcard.PageBtn(i18n.T(l, "assistant-reports.open_agent"), sessionLink(web, it.Session()[0], it.Session()[1], false)))
	}
	return md.String(), bs
}

// taskAsks notes a card of a task's agent (not a quiet one: InteractionRaised notes those) for the next report.
func (s *Service) taskAsks(ix proto.Interaction) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	t, ok := s.taskOf(ctx, ix.MachineID, ix.SessionID)
	if !ok || t.Quiet {
		return
	}
	name := ix.MachineID
	if m, ok := s.device(ctx, ix.MachineID); ok {
		name = m.Name
	}
	s.taskReport(t, reports.Needs, name, [2]string{ix.MachineID, ix.SessionID}, noticeAsk(ix), &ix)
}

// taskClosedReport: the judge closed task t (reason: why). Its done report still waiting becomes this one, keeping
// what the agent said; else the reason is the line.
func (s *Service) taskClosedReport(t Todo, reason string) {
	if s.reports().Close(t.ID) {
		return
	}
	s.taskReport(t, reports.Closed, "", [2]string{}, reason, nil)
}

// A supervised task's report gets a one-sentence line in the user's language for the Progress row (#3181,
// internal/assistant/reportline): written after the report is kept, off the agent's tool call, at most one per task
// per window and none when the owner turned report lines off. A newer report wins: a line is written only while the
// progress is still the report it paraphrases. With no model, an error or an empty answer there is no line and the
// apps show the report's text.

// goReportLine asks for the line of task t's report of kind, said at at (paced by reportline.Lines, each paraphrase in
// the background, counted in supervise.lines). The tool call waits for the setting's read alone, given up after
// reportline.SettingTimeout. text is the report as kept for the supervisor (at most 2000 characters), not the
// progress's one clipped line.
func (s *Service) goReportLine(t Todo, at time.Time, kind, text string) {
	rctx, cancel := s.tasks.judging.Ctx(context.Background())
	defer cancel()
	if rctx.Err() != nil {
		return
	}
	s.supervise.reportLines.Report(rctx, s.store(), t.ID, func() {
		ctx, leave, ok := s.tasks.judging.TrackTimeout(context.Background(), "", reportline.Timeout)
		if !ok {
			return
		}
		s.supervise.lines.Go(func() {
			defer leave()
			if line := roundbind.WithSend(ctx, func(mctx context.Context) string {
				return reportline.Paraphrase(mctx, s.models().PurposeModel(reportline.Purpose), s.hello(ctx).Locale, t.Title, kind, text, s.logf)
			}); line != "" {
				s.setProgressLine(ctx, t.ID, at, line)
			}
		})
	})
}

// setProgressLine writes line as task id's progress line while the progress is still the report said at at; a newer
// report (or none) drops it.
func (s *Service) setProgressLine(ctx context.Context, id string, at time.Time, line string) {
	if s.todos.setProgressLine(id, at, line) {
		s.todosChanged(ctx)
	}
}
