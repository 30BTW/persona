package agentdelivery

import (
	"html"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

var (
	ciPRURLRe        = lazyre.New(`https://github\.com/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/pull/([1-9][0-9]*)\b`)
	ciPRNumberRe     = lazyre.New(`(?i)\b(?:pr|pull request)\s*#?([1-9][0-9]*)\b`)
	ciBareNumberRe   = lazyre.New(`(?:^|[^A-Za-z0-9_/#])#([1-9][0-9]*)\b`)
	ciArtifactNumRe  = lazyre.New(`^#?[1-9][0-9]*$`)
	ciArtifactRepoRe = lazyre.New(`^([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)#([1-9][0-9]*)$`)
	ciWaitSignal     = lazyre.New(`(?i)\b(ci|checks?|pipelines?|workflows?)\b|持续集成|检查|チェック|ワークフロー|パイプライン`)                                                                                  // i18n-ignore: match model output
	ciExplicitSignal = lazyre.New(`(?i)\b(ci|pipelines?|workflows?)\b|持续集成|ワークフロー|パイプライン`)                                                                                                  // i18n-ignore: match model output
	ciExternalSignal = lazyre.New(`(?i)\bexternal\b|外部`)                                                                                                                                    // i18n-ignore: match model output
	ciPRWaitSignal   = lazyre.New(`(?i)\b(pr|pull request)\b|拉取请求|合并请求|プルリクエスト`)                                                                                                            // i18n-ignore: match model output
	ciBuildSignal    = lazyre.New(`(?i)\b(builds?|tests?)\b|构建|测试|ビルド|テスト`)                                                                                                                 // i18n-ignore: match model output
	ciOtherWait      = lazyre.New(`(?i)\b(review|reviews|approval|deployment|deploy|feedback|manual|customer|client|user)\b|审核|审查|评审|部署|上线|反馈|手动|手工|客户|用户|レビュー|承認|デプロイ|フィードバック|手動|顧客|ユーザー`) // i18n-ignore: match model output
)

func validCIRepo(repo string) bool {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return false
	}
	if owner == "." || owner == ".." || name == "." || name == ".." {
		return false
	}
	return owner[0] != '-' && name[0] != '-'
}

// CIWaitIntent is shared by triage and watch registration so unrelated waits
// never require a second transcript read.
func CIWaitIntent(w *proto.WorkState) bool {
	if w == nil {
		return false
	}
	wait := w.Wait + " " + w.Line
	if ciOtherWait.MatchString(wait) || ciExternalSignal.MatchString(wait) && !ciExplicitSignal.MatchString(wait) {
		return false
	}
	return ciWaitSignal.MatchString(wait) || ciPRWaitSignal.MatchString(wait) && ciBuildSignal.MatchString(wait)
}

// StartCIWatch records only an unambiguous PR. A number without a repository
// can be checked only against the session directory's current branch.
func StartCIWatch(c proto.Session, e *db.SessionWork, now time.Time, ask, reply string) {
	if e == nil {
		return
	}
	w := &e.Work
	if e.WakeAt == nil || w.On != proto.WaitExternal || !w.ResetsAt.IsZero() {
		return
	}
	if !CIWaitIntent(w) {
		return
	}
	texts := []string{w.Wait, w.Line, c.LastText, ask, reply}
	for _, a := range w.Artifacts {
		if a.Kind == proto.WorkArtifactPR || a.Kind == proto.WorkArtifactURL {
			ref := strings.TrimSpace(a.Ref)
			if a.Kind == proto.WorkArtifactPR && ciArtifactNumRe.MatchString(ref) {
				ref = "PR #" + strings.TrimPrefix(ref, "#")
			} else if match := ciArtifactRepoRe.FindStringSubmatch(ref); a.Kind == proto.WorkArtifactPR && len(match) == 3 {
				if !validCIRepo(match[1]) {
					return
				}
				ref = "https://github.com/" + match[1] + "/pull/" + match[2]
			}
			texts = append(texts, ref)
		}
	}
	var repo string
	var number int
	for _, text := range texts {
		for _, match := range ciPRURLRe.FindAllStringSubmatch(text, -1) {
			n, err := strconv.Atoi(match[2])
			if err != nil || n <= 0 || !validCIRepo(match[1]) || number != 0 && number != n || repo != "" && !strings.EqualFold(repo, match[1]) {
				return
			}
			repo, number = match[1], n
		}
		for _, pattern := range []*lazyre.Regexp{ciPRNumberRe, ciBareNumberRe} {
			for _, match := range pattern.FindAllStringSubmatch(text, -1) {
				n, err := strconv.Atoi(match[1])
				if err != nil || n <= 0 || number != 0 && number != n {
					return
				}
				number = n
			}
		}
	}
	if number == 0 || repo == "" && c.Cwd == "" {
		return
	}
	KeepCIWatch(e, now, repo, number)
}

// KeepCIWatch stores a durable PR CI watch and sets the next poll time on e.
func KeepCIWatch(e *db.SessionWork, now time.Time, repo string, number int) {
	if e == nil || e.WakeAt == nil {
		return
	}
	w := &e.Work
	fallback := e.WakeAt.UTC().Round(0)
	w.CI = &proto.WorkCI{Repo: repo, Number: number, FallbackAt: fallback}
	at := now.Add(time.Minute).UTC().Round(0)
	if at.After(fallback) {
		at = fallback
	}
	e.WakeAt, w.WakeAt = &at, at
}

// CICheckNames formats untrusted external check names safely for a wake message.
func CICheckNames(names []string) string {
	out := make([]string, 0, min(len(names), 5))
	for _, name := range names {
		if len(out) == 5 {
			break
		}
		out = append(out, strconv.Quote(html.EscapeString(textfmt.Clip(textfmt.OneLine(name), 40))))
	}
	if len(names) > len(out) {
		out = append(out, "…")
	}
	return strings.Join(out, ", ")
}

// SameCIWatch verifies both the turn and the specific scheduled watch.
func SameCIWatch(a, b db.SessionWork) bool {
	if !a.TurnAt.Equal(b.TurnAt) || a.WakeAt == nil || b.WakeAt == nil || !a.WakeAt.Equal(*b.WakeAt) ||
		a.Work.CI == nil || b.Work.CI == nil {
		return false
	}
	ca, cb := a.Work.CI, b.Work.CI
	return ca.Repo == cb.Repo && ca.Number == cb.Number && ca.FallbackAt.Equal(cb.FallbackAt) &&
		ca.Polls == cb.Polls && ca.SourceErrors == cb.SourceErrors &&
		ca.Observed == cb.Observed && ca.ObservedAt.Equal(cb.ObservedAt) &&
		ca.TodoProof == cb.TodoProof && ca.Message == cb.Message
}

// StartRuntimeCIWatch attaches a PR CI watch when the task waits externally on
// an exact tracked PR whose fresh status is open with pending checks.
func StartRuntimeCIWatch(phase assistantwire.TaskPhase, w *assistantwire.TaskWaitState, prURL string,
	samePR func(a, b string) bool, pending bool, e *db.SessionWork, now, fallback time.Time) bool {
	if e == nil || samePR == nil || phase != assistantwire.TaskPhaseWaiting || w == nil || w.WaitingOn != assistantwire.WaitExternal {
		return false
	}
	ref, checksTab := taskapp.RuntimeWaitPR(w.Target.Ref)
	if !checksTab && w.Target.Kind != assistantwire.WaitTargetPR {
		return false
	}
	if !pending || !samePR(prURL, ref) {
		return false
	}
	match := ciPRURLRe.FindStringSubmatch(prURL)
	if len(match) != 3 || match[0] != prURL || !validCIRepo(match[1]) {
		return false
	}
	if number, err := strconv.Atoi(match[2]); err == nil && number > 0 {
		fb := fallback.UTC()
		e.WakeAt = &fb
		KeepCIWatch(e, now, match[1], number)
		return true
	}
	return false
}
