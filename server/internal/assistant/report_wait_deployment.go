package assistant

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/parkwatch"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// reportedDeploymentHead stays in the root because park_closeout also expands artifact refs with it.
var reportedDeploymentHead = lazyre.New(`(?i)(?:PR\s*(?:head|头)|commit|提交|head)\s*[:=：]?\s*([0-9a-f]{8,40})\b`) // i18n-ignore: literal Agent closeout labels.

// Expand a short head only against fresh task-bound Persona PR facts, never a global Git lookup or a batch name.
func reportedTaskDeploymentWait(t Todo, text string, now time.Time) *parkDeployment {
	if d := todobook.ReportedDeploymentWait(text); d != nil {
		return d
	}
	lower := strings.ToLower(text)
	if !parkwatch.WaitIntent(text) || !containsAny(lower, []string{"local_hub", "local deployment", "local hub", "deployment batch", "deploy batch", "部署批次", "本机部署"}) || // i18n-ignore: literal Agent deployment-scope inputs.
		todobook.CloseoutOwnPRWork.MatchString(text) || containsAny(lower, []string{"remote", "staging", "非本机", "远端", "user approval", "owner approval", "owner decision", "user decision", "用户批准", "用户决定", "用户拍板", "等我", "待我", "由我", "我来", "not contain", "不包含"}) { // i18n-ignore: literal Agent scope/authority inputs.
		return nil
	}
	head, ok := parkwatch.ShortDeploymentHead(text)
	if !ok || !parkwatch.OnlyPersonaRepository(text) {
		return nil
	}
	var commit string
	for _, url := range todobook.PolledPRs(t) {
		if !strings.HasPrefix(url, "https://github.com/nwverse/persona/pull/") {
			continue
		}
		fact := todobook.PrFacts(t, url)
		if fact == nil || fact.CheckedAt.After(now) || now.Sub(fact.CheckedAt) > triagePRStatusFreshFor ||
			len(fact.HeadOID) != 40 || !parkwatch.IsFullSHA(fact.HeadOID) || !strings.HasPrefix(strings.ToLower(fact.HeadOID), strings.ToLower(head)) {
			continue
		}
		if commit != "" && !strings.EqualFold(commit, fact.HeadOID) {
			return nil
		}
		commit = strings.ToLower(fact.HeadOID)
	}
	if commit == "" {
		return nil
	}
	for _, full := range parkwatch.DeploymentCommits(text) {
		if !strings.EqualFold(full, commit) {
			return nil // A different full commit makes the declaration ambiguous.
		}
	}
	// Recheck the complete declaration with the resolved SHA before clipping its prose.
	return todobook.ReportedDeploymentWait(text + " [local_hub nwverse/persona contains commit " + commit + "]")
}
