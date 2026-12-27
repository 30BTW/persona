package dispatchmatch

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func ParentPreviewReceipt(result []assistantwire.ParentPreview) (string, error) {
	raw, err := json.Marshal(result)
	if err != nil {
		return "", err
	}
	header := "Parent preview only. No plan was saved or dispatched. For confirm_parent, verify the scope and choose explicitly: " +
		"continue the original delivery with continues and continues_why, set part_of for a separate delivery in the same matter, " +
		"or leave it unset for independent work. Use after only for a prerequisite. Call task_plan again without preview_parents to dispatch."
	if slices.ContainsFunc(result, func(row assistantwire.ParentPreview) bool { return len(row.RecentWorkers) > 0 }) {
		header += " Advisory recent_workers lists eligible still-idle sessions from recently accepted work in the same workspace: " +
			"to assign a separately accepted follow-up while keeping the prior accepted to-do closed, call agent_send " +
			"(or agent_send_advanced where agent_send omits task) with its machine, session_id, text and task (title, done_when, create_only: true, optional part_of); " +
			"eligibility and unassigned state are rechecked at send time. Keep independent reviews, parallel work and incompatible contexts fresh via task_plan."
	}
	return header + "\n" + string(raw), nil
}

// PlanParentRoot follows part_of pointers within a scoped book of to-do parents and returns the root ID,
// or "" if a hop leaves the book or cycles.
func PlanParentRoot(parents map[string]string, id string) string {
	cur := id
	for hops := 0; hops < len(parents); hops++ {
		parent, ok := parents[cur]
		if !ok {
			return ""
		}
		if parent == "" {
			return cur
		}
		cur = parent
	}
	return ""
}

func ParentSignals(source string, links []string, refs map[string]bool, similar, sameDir bool) []assistantwire.ParentEvidence {
	var evidence []assistantwire.ParentEvidence
	if source != "" {
		evidence = append(evidence, assistantwire.ParentEvidence{Kind: assistantwire.ParentEvidenceSourceTask, Detail: source})
	}
	for _, link := range links {
		if refs[link] {
			evidence = append(evidence, assistantwire.ParentEvidence{Kind: assistantwire.ParentEvidenceRepositoryLink, Detail: link})
			break
		}
	}
	if similar {
		detail := "Similar task title."
		if sameDir {
			detail = "Similar task title and shared working directory."
		}
		evidence = append(evidence, assistantwire.ParentEvidence{Kind: assistantwire.ParentEvidencePossibleDuplicate, Detail: detail})
	}
	return evidence
}

// ParentMatchSource describes one owned to-do candidate for MatchParentCandidates.
type ParentMatchSource struct {
	id, title, root, source string
	done                    bool
	links                   []string
}

// NewParentMatchSource constructs a ParentMatchSource.
func NewParentMatchSource(id, title, root, source string, done bool, links []string) ParentMatchSource {
	return ParentMatchSource{id: id, title: title, root: root, source: source, done: done, links: links}
}

// MatchParentCandidates evaluates parent signals for each task and collects IDs that require visibility checks.
func MatchParentCandidates(sources []ParentMatchSource, taskCount int, refs []map[string]bool,
	afterHas func(taskIndex int, root string) bool, similar func(taskIndex int, todoID string) (bool, bool),
	checkIDs map[string]bool) [][]assistantwire.ParentCandidate {
	candidates := make([][]assistantwire.ParentCandidate, taskCount)
	for _, src := range sources {
		if src.root == "" {
			continue
		}
		for i := range taskCount {
			if refs[i] == nil || afterHas(i, src.root) {
				continue
			}
			sim, sameDir := similar(i, src.id)
			evidence := ParentSignals(src.source, src.links, refs[i], !src.done && sim, sameDir)
			if len(evidence) == 0 {
				continue
			}
			candidates[i] = append(candidates[i], assistantwire.ParentCandidate{
				TodoID: wireids.TodoID(src.id), Title: src.title, SuggestedPartOf: wireids.TodoID(src.root), Evidence: evidence,
			})
			checkIDs[src.id], checkIDs[src.root] = true, true
		}
	}
	return candidates
}

// ParentPreviewHost supplies the scoped read callbacks needed to evaluate parent candidates and recent idle workers.
type ParentPreviewHost struct {
	wantParents  bool
	needLinks    bool
	currentID    string
	matchIDs     []string
	parents      map[string]string
	titleOf      func(id string) string
	doneOf       func(id string) bool
	linksOf      func(id string) []string
	sourceOf     func(id string) string
	afterHas     func(taskIndex int, root string) bool
	similar      func(taskIndex int, todoID string) (bool, bool)
	recentTodos  []RecentTodoRecord
	visible      func(ids []string) (map[string]bool, error)
	recentTasks  func() []RecentWorkerTask
	recentProbe  func() RecentWorkerProbe
	now          func() time.Time
	recentWindow time.Duration
}

// NewParentPreviewHost constructs a ParentPreviewHost.
func NewParentPreviewHost(
	wantParents, needLinks bool, currentID string, matchIDs []string, parents map[string]string,
	titleOf func(string) string, doneOf func(string) bool, linksOf func(string) []string, sourceOf func(string) string,
	afterHas func(int, string) bool, similar func(int, string) (bool, bool),
	recentTodos []RecentTodoRecord, visible func([]string) (map[string]bool, error),
	recentTasks func() []RecentWorkerTask, recentProbe func() RecentWorkerProbe,
	now func() time.Time, recentWindow time.Duration,
) ParentPreviewHost {
	return ParentPreviewHost{
		wantParents: wantParents, needLinks: needLinks, currentID: currentID, matchIDs: matchIDs, parents: parents,
		titleOf: titleOf, doneOf: doneOf, linksOf: linksOf, sourceOf: sourceOf, afterHas: afterHas, similar: similar,
		recentTodos: recentTodos, visible: visible, recentTasks: recentTasks, recentProbe: recentProbe,
		now: now, recentWindow: recentWindow,
	}
}

// PreviewPlanParents builds the initial ParentPreview slice, collects repository references for tasks without an
// explicit parent, calls run when any task qualifies for parent or recent-worker preview, and formats the receipt.
func PreviewPlanParents(count int, taskInfo func(i int) (reuseTodo, continues, partOf string),
	refsOf func(i int) (map[string]bool, error),
	run func(refs []map[string]bool, needsLinks bool, result []assistantwire.ParentPreview) error) (string, error) {
	result, refs := make([]assistantwire.ParentPreview, count), make([]map[string]bool, count)
	var needsPreview, needsLinks bool
	for i := range count {
		reuseTodo, continues, partOf := taskInfo(i)
		result[i].TaskNumber, result[i].PartOf = i+1, wireids.TodoID(strings.TrimSpace(partOf))
		if reuseTodo != "" || strings.TrimSpace(continues) != "" {
			continue
		}
		needsPreview = true
		if result[i].PartOf != "" {
			continue
		}
		links, err := refsOf(i)
		if err != nil {
			return "", fmt.Errorf("task %d: %w", i+1, err)
		}
		refs[i], needsLinks = links, needsLinks || len(links) > 0
	}
	if needsPreview {
		if err := run(refs, needsLinks, result); err != nil {
			return "", fmt.Errorf("verify parent candidate visibility: %w; nothing was dispatched", err)
		}
	}
	return ParentPreviewReceipt(result)
}

// RunParentPreview runs parent-candidate matching, fail-closed visibility filtering, and recent-worker discovery.
func RunParentPreview(taskCount int, refs []map[string]bool, host ParentPreviewHost, result []assistantwire.ParentPreview) error {
	checkIDs := map[string]bool{}
	var sources []ParentMatchSource
	if host.wantParents {
		for _, id := range host.matchIDs {
			var links []string
			if host.needLinks {
				links = host.linksOf(id)
				slices.Sort(links)
			}
			sources = append(sources, NewParentMatchSource(id, host.titleOf(id), PlanParentRoot(host.parents, id), host.sourceOf(id), host.doneOf(id), links))
		}
	}
	candidates := MatchParentCandidates(sources, taskCount, refs, host.afterHas, host.similar, checkIDs)
	for _, rec := range host.recentTodos {
		checkIDs[string(rec.id)] = true
	}
	if len(checkIDs) == 0 {
		return nil
	}
	ids := make([]string, 0, len(checkIDs))
	for id := range checkIDs {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	visible, err := host.visible(ids)
	if err != nil {
		return err
	}
	for i, matches := range candidates {
		result[i].ParentCandidates = SelectParents(matches, func(id wireids.TodoID) bool { return visible[string(id)] })
		result[i].ConfirmParent = len(result[i].ParentCandidates) > 0
	}
	if len(host.recentTodos) == 0 {
		return nil
	}
	shownRecent := make([]RecentTodoRecord, 0, len(host.recentTodos))
	for _, rec := range host.recentTodos {
		if visible[string(rec.id)] {
			shownRecent = append(shownRecent, rec)
		}
	}
	if len(shownRecent) == 0 {
		return nil
	}
	PopulateRecentWorkers(host.now(), host.recentWindow, shownRecent, host.recentTasks(), host.recentProbe(), result)
	return nil
}

// LinkedRepoTodo holds one open to-do and its saved repository links for MatchRepositoryDuplicates.
type LinkedRepoTodo struct {
	id, title string
	refs      []string
}

// NewLinkedRepoTodo constructs a LinkedRepoTodo.
func NewLinkedRepoTodo(id, title string, refs []string) LinkedRepoTodo {
	return LinkedRepoTodo{id: id, title: title, refs: refs}
}

// MatchRepositoryDuplicates returns conflict descriptions, first conflict index (-1 if none), and extra conflict IDs.
func MatchRepositoryDuplicates(linked []LinkedRepoTodo, taskRefs, distinct map[string]bool) (conflicts []string, firstIdx int, extraIDs []wireids.TodoID) {
	firstIdx = -1
	for idx, row := range linked {
		var shared []string
		for _, ref := range row.refs {
			if taskRefs[ref] {
				shared = append(shared, ref)
			}
		}
		if len(shared) == 0 {
			continue
		}
		if distinct[row.id] {
			delete(distinct, row.id)
			continue
		}
		if firstIdx < 0 {
			firstIdx = idx
		} else {
			extraIDs = append(extraIDs, wireids.TodoID(row.id))
		}
		conflicts = append(conflicts, fmt.Sprintf("to-do %s (%q): %s", row.id, row.title, strings.Join(shared, ", ")))
	}
	return conflicts, firstIdx, extraIDs
}

// FormatRepositoryDuplicateWarning formats the model-led advisory warning for repository link overlap.
func FormatRepositoryDuplicateWarning(taskNumber int, title string, conflicts []string) string {
	label := fmt.Sprintf("task %d (%s)", taskNumber, title)
	if strings.TrimSpace(title) == "" {
		label = fmt.Sprintf("task %d", taskNumber)
	}
	return fmt.Sprintf("Advisory: %s references repository links already bound to open %s.", label, strings.Join(conflicts, "; "))
}

// FormatRepositoryDuplicateRefusal formats the blocking error for repository link overlap.
func FormatRepositoryDuplicateRefusal(taskNumber int, title string, conflicts []string) error {
	return fmt.Errorf("task %d (%s): repository references already belong to open %s. For the same work, send to its Agent with agent_send if available, or use continues "+
		"with continues_why, or todo_id, naming that to-do; do not create another one. For different work, give "+
		"distinct_from: [{\"todo_id\":\"<existing to-do>\",\"reason\":\"<why this is separate work>\"}] for every "+
		"conflicting to-do; the reasons are kept in the new task's brief. Nothing was dispatched",
		taskNumber, title, strings.Join(conflicts, "; "))
}

// NormalizeDistinctReasons trims and validates distinct_from entries for one task.
func NormalizeDistinctReasons(taskNumber int, count int, get func(int) (string, string), set func(int, string, string)) (map[string]bool, error) {
	distinct := make(map[string]bool, count)
	for j := range count {
		id, reason := get(j)
		id, reason = strings.TrimSpace(id), strings.TrimSpace(reason)
		set(j, id, reason)
		if id == "" || reason == "" || distinct[id] {
			return nil, fmt.Errorf("task %d: distinct_from for todo_id %q needs a unique todo_id and a nonempty reason", taskNumber, id)
		}
		distinct[id] = true
	}
	return distinct, nil
}

// SelectParents filters and caps parent candidates to four distinct visible matter roots.
func SelectParents(matches []assistantwire.ParentCandidate, visible func(wireids.TodoID) bool) []assistantwire.ParentCandidate {
	priority := map[assistantwire.ParentEvidenceKind]int{
		assistantwire.ParentEvidenceSourceTask:        0,
		assistantwire.ParentEvidenceRepositoryLink:    1,
		assistantwire.ParentEvidencePossibleDuplicate: 2,
	}
	slices.SortStableFunc(matches, func(a, b assistantwire.ParentCandidate) int {
		return priority[a.Evidence[0].Kind] - priority[b.Evidence[0].Kind]
	})
	var selected []assistantwire.ParentCandidate
	roots := map[wireids.TodoID]bool{}
	for _, match := range matches {
		root := match.SuggestedPartOf
		if !visible(match.TodoID) || !visible(root) || roots[root] {
			continue
		}
		selected = append(selected, match)
		roots[root] = true
		if len(selected) == 4 {
			break
		}
	}
	return selected
}
