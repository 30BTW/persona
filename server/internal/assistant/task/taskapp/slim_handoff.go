package taskapp

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// A task can ask for a downloadable file in its text or criteria. Input attachments do not imply a file deliverable.
var workerFileDelivery = lazyre.New("(?im)" +
	`(?:^|[ \x60])file:[ \t]*(?:<|/|[a-z]:[\\/])|` +
	`\b(?:attach|deliver|export|provide|return|send)\b[^\n.!?]{0,64}\b(?:file|attachment|pdf|csv|xlsx|docx|zip|png|jpe?g|spreadsheet)s?\b|` +
	`(?:交付|导出|发送|提供|附上)[^\n。！？]{0,24}(?:文件|附件|表格|压缩包|pdf|csv|xlsx|docx|zip|png)|` + // i18n-ignore: Chinese words a task uses to ask for a file, matched in its own text
	`(?:ファイル|pdf|csv|xlsx|docx|zip|png)[^\n。！？]{0,24}(?:提出|納品|添付|出力|送付|エクスポート)`) // i18n-ignore: Japanese words a task uses to ask for a file, matched in its own text

var (
	workerSpawnMention    = lazyre.New(`(?i)\btask_spawn\b`)
	workerRepoToolMention = lazyre.New(`(?i)\btodo_repositor(?:ies|y_links)_(?:get|set|add)\b`)
)

// SlimWorkerTaskFiles returns the full or slim file-delivery instruction depending on whether the task text asks for a
// deliverable file.
func SlimWorkerTaskFiles(language string, texts, doneWhen []string) string {
	if anyMatches(workerFileDelivery, texts, doneWhen) {
		return prompts.RenderTaskFiles(language)
	}
	return prompts.RenderSlimTaskFiles(language)
}

// SlimAllowSpawnHint reports whether the slim task handoff should render the task_spawn delegation manual.
// Routine leaf workers (ordinary single-worker tasks, spawned children, role-pipeline stages, read-only or
// under-leader sessions, and tasks whose boundary denies task_spawn) omit it so Turn-1 prompts stay compact while
// task_spawn remains discoverable on demand when permitted. Coordinating tasks or assignments that explicitly ask to
// use task_spawn retain the paragraph.
func SlimAllowSpawnHint(readonly, underLeader, spawnedChild, rolePipeline bool, workMode assistantwire.WorkMode, deniedTools, texts, doneWhen []string) bool {
	if readonly || underLeader || spawnedChild || rolePipeline {
		return false
	}
	for _, name := range deniedTools {
		if strings.EqualFold(compat.MCPToolIdentity(strings.TrimSpace(name)), "task_spawn") {
			return false
		}
	}
	return workMode == assistantwire.WorkModeCoordinate || anyMatches(workerSpawnMention, texts, doneWhen)
}

// SlimHasRepoLinks reports whether the slim task handoff should render the 4-tool revision-checked repository
// association clause (todo_repositories_get / todo_repository_links_add). Tasks without bound repositories or prepared
// workspace repository links omit it unless the assignment explicitly mentions repository-link management tools;
// single-PR delivery already works through report_to_supervisor.delivery_pr.
func SlimHasRepoLinks(readonly bool, preparedRepoCount, boundRepoCount int, texts, doneWhen []string) bool {
	if readonly {
		return false
	}
	if preparedRepoCount > 0 || boundRepoCount > 0 {
		return true
	}
	return anyMatches(workerRepoToolMention, texts, doneWhen)
}

func anyMatches(re *lazyre.Regexp, groups ...[]string) bool {
	for _, group := range groups {
		for _, text := range group {
			if re.MatchString(text) {
				return true
			}
		}
	}
	return false
}

// BuildSlimTaskHandoff assembles prompts.SlimTaskHandoff with on-demand AllowSpawnHint and HasRepoLinks gates.
func BuildSlimTaskHandoff(entry prompts.TaskHandoff, workMode assistantwire.WorkMode, continues string, hasTodo, underLeader, investigation, planFirst, readonly, spawnedChild, rolePipeline bool, preparedRepos, boundRepos int, bc *proto.BoundaryConstraints, texts, doneWhen []string) prompts.SlimTaskHandoff {
	var denied []string
	if bc != nil {
		denied = bc.DeniedTools
	}
	return prompts.SlimTaskHandoff{
		TaskHandoff:    entry,
		HasTodo:        hasTodo,
		UnderLeader:    underLeader,
		Continues:      continues,
		Investigation:  investigation,
		PlanFirst:      planFirst,
		DeliveryPRHint: !readonly && prompts.DeliveryPRHintAllowed(string(workMode)),
		AllowSpawnHint: SlimAllowSpawnHint(readonly, underLeader, spawnedChild, rolePipeline, workMode, denied, texts, doneWhen),
		HasRepoLinks:   SlimHasRepoLinks(readonly, preparedRepos, boundRepos, texts, doneWhen),
	}
}
