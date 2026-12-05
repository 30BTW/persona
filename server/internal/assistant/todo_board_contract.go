package assistant

import (
	"cmp"
	"context"
	"net/url"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/todo/mergetrain"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (s *Service) todoBoardOf(ctx context.Context, rows []listedTodo, p todoProjection, directions map[string]string, options todoBoardOptions) *assistantwire.TodoBoardProjection {
	board := projectTodoBoard(rows, directions, options)
	board.ProjectGroups = boardProjectGroups(rows, p.repos, s.todoProjectTitles(ctx, p.facts))
	board.PendingDecisions = s.pendingBoardDecisions(ctx, rows)
	return board
}

func todoPrimaryWait(wait *assistantwire.TodoWait, blocker assistantwire.TodoBlockerID, repos []repository.TaskRepository) *assistantwire.TodoPrimaryWait {
	if wait == nil {
		return nil
	}
	w := &assistantwire.TodoPrimaryWait{TodoWait: *wait, TargetKind: assistantwire.TodoWaitTargetKindExternalTarget}
	if blocker != "" {
		w.BlockerID, w.TargetKind = blocker, assistantwire.TodoWaitTargetKindBlocker
	}
	if w.HandoffTodoID != "" {
		w.TodoID, w.TargetKind = w.HandoffTodoID, assistantwire.TodoWaitTargetKindTodo
		return w
	}
	if repo, number, _, ok := mergetrain.ParsePRURL(w.URL); ok {
		w.TargetKind, w.RepoKey, w.PrNumber = assistantwire.TodoWaitTargetKindPullRequest, repo, number
		w.RepoID = assistantwire.TodoRepositoryID(repo)
		for _, binding := range repos {
			if u, err := url.Parse(binding.SourceSnapshot.Identity.CanonicalURL); err == nil &&
				strings.EqualFold(strings.TrimRight(u.Host+u.Path, "/"), repo) {
				w.RepoID = assistantwire.TodoRepositoryID(binding.RepoID)
				break
			}
		}
	}
	return w
}

// Each to-do belongs to one group: its explicit project, its bound repository set, or its direction's remaining
// work. The repository set keeps all bindings even when several repositories share a name.
func boardProjectGroups(list []listedTodo, repos map[string][]repository.TaskRepository, titles map[string]string) []assistantwire.TodoBoardProjectGroup {
	groups := make(map[string]*assistantwire.TodoBoardProjectGroup)
	for _, row := range list {
		direction := row.EffectiveDirectionID
		key := "direction:" + url.QueryEscape(direction)
		group := assistantwire.TodoBoardProjectGroup{DirectionID: wireids.ConversationID(direction), Project: row.Project}
		if row.Project != "" {
			key += "/project:" + url.QueryEscape(row.Project)
			group.Label = cmp.Or(titles[row.Project], row.Project)
		} else if bindings := repos[row.ID]; len(bindings) > 0 {
			repositories := make([]assistantwire.TodoBoardRepository, 0, len(bindings))
			for _, b := range bindings {
				repositories = append(repositories, assistantwire.TodoBoardRepository{RepoID: assistantwire.TodoRepositoryID(b.RepoID), Label: taskapp.WorkspaceRepositoryLabel(b)})
			}
			slices.SortFunc(repositories, func(a, b assistantwire.TodoBoardRepository) int { return cmp.Compare(a.RepoID, b.RepoID) })
			group.Repositories = repositories
			key += "/repositories"
			for _, repo := range repositories {
				key += "/" + url.QueryEscape(string(repo.RepoID))
			}
		} else {
			group.Label = row.EffectiveDirectionName
		}
		current := groups[key]
		if current == nil {
			group.Key = key
			current = &group
			groups[key] = current
		}
		current.TodoIds = append(current.TodoIds, wireids.TodoID(row.ID))
		current.Counts.Total++
		section, _ := classifyBoardSection(row)
		if isBoardOpenSection(section) {
			current.Counts.Open++
		}
		if section == boardSectionNeedsYou && !row.Quiet {
			current.Counts.NeedsYou++
		}
	}
	out := make([]assistantwire.TodoBoardProjectGroup, 0, len(groups))
	for _, g := range groups {
		out = append(out, *g)
	}
	slices.SortFunc(out, func(a, b assistantwire.TodoBoardProjectGroup) int { return cmp.Compare(a.Key, b.Key) })
	return out
}

func (s *Service) pendingBoardDecisions(ctx context.Context, rows []listedTodo) []assistantwire.TodoPendingDecision {
	out := make([]assistantwire.TodoPendingDecision, 0)
	for i := range rows {
		row := &rows[i]
		if row.DecisionReview != nil && row.DecisionReview.DismissalID != "" || !batchDecisionCandidate(row.Todo, row.Ask) {
			continue
		}
		round, err := s.askRound(ctx, row.ID, row.Ask.AskedAt.Format(timeKeyLayout))
		if err != nil {
			rejectTodoListCache(ctx)
		}
		if err != nil || round == nil {
			continue
		}
		out = append(out, assistantwire.TodoPendingDecision{
			TodoID: wireids.TodoID(row.ID), AskID: assistantwire.TodoAskID(projection.DecisionAskID(round.AskedAt)),
			AskedAt: round.AskedAt, Ask: row.Ask.TodoDecisionAsk,
		})
	}
	slices.SortFunc(out, func(a, b assistantwire.TodoPendingDecision) int {
		return cmp.Or(a.AskedAt.Compare(b.AskedAt), cmp.Compare(a.TodoID, b.TodoID))
	})
	return out
}

func decisionAskTerminal(ref SessionRef) *assistantwire.TodoDecisionTerminal {
	return &assistantwire.TodoDecisionTerminal{
		MachineID: wireids.MachineID(ref.MachineID), SessionID: wireids.SessionID(ref.SessionID),
	}
}

func decisionAskSuggestion(s proto.RuleSuggestion) *assistantwire.TodoDecisionRuleSuggestion {
	return &assistantwire.TodoDecisionRuleSuggestion{
		ID: assistantwire.TodoDecisionRuleSuggestionID(s.ID), Kind: assistantwire.TodoDecisionSuggestionKind(s.Kind), Text: s.Text,
		Creates: s.Creates, Setting: s.Setting, Count: s.Count,
		Scope: assistantwire.TodoDecisionRuleScope{
			MachineID: wireids.MachineID(s.Scope.MachineID), Machine: s.Scope.Machine, Directory: s.Scope.Directory,
			Action: s.Scope.Action, Conditions: s.Scope.Conditions, Quote: s.Scope.Quote,
		},
	}
}
