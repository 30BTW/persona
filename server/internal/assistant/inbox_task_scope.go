package assistant

import (
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/prompts"
)

const judgeEvidenceMin = 4

func taskOfRepo(t Todo, repo string) bool {
	paths := make([]string, 0, len(t.Agents)+len(t.Spaces))
	for _, a := range t.Agents {
		if a.DismissedAt == nil {
			paths = append(paths, a.Cwd)
		}
	}
	for _, sp := range t.Spaces {
		paths = append(paths, sp.Space)
	}
	return taskapp.TaskMatchesRepo(taskText(t), paths, repo)
}

func (s *Service) scopeInboxTasks(repo string, keys []string, tasks []prompts.InboxTask) []prompts.InboxTask {
	return taskapp.ScopeInboxTasks(repo, keys, tasks, func(id string) (bool, string, bool) {
		t, ok := s.todoNow(id)
		return ok && repo != "" && taskOfRepo(t, repo), t.Title + "\n" + t.Notes, ok
	})
}
