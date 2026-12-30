package book

import (
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/db"
)

func isAskTodo(id string) bool { return askround.IsAskTodo(id) }

// PromiseCovered reports whether an open task's inbox item or source message covers an owner promise.
func PromiseCovered(rows map[string]*Todo, requestID string, requestItems map[string]bool, message, itemID, chatID string) bool {
	for _, row := range rows {
		if row == nil || row.DoneAt != nil || row.Cancelled() {
			continue
		}
		if row.InboxItem == itemID || requestItems[row.InboxItem] {
			return true
		}
		if source := row.Source; source != nil && source.Channel == "feishu" &&
			source.ChatID == chatID &&
			(source.MessageID == message || requestID != "" && source.MessageID == requestID) {
			return true
		}
	}
	return false
}

// InboxBacklinks builds the inbox links whose inbox item is among ids.
func InboxBacklinks(rows map[string]*Todo, ids []string) []db.InboxTodoLink {
	values := slices.Collect(maps.Values(rows))
	return taskapp.BuildInboxBacklinks(ids, values, func(row *Todo) (string, string) {
		return row.ID, row.InboxItem
	})
}

// HandoffRefs returns open rows as handoff task references.
func HandoffRefs(rows map[string]*Todo) []taskapp.HandoffTaskRef {
	out := make([]taskapp.HandoffTaskRef, 0)
	for _, row := range rows {
		if row == nil || row.DoneAt != nil {
			continue
		}
		out = append(out, HandoffTaskRef(*row))
	}
	return out
}

// HandoffTaskRef projects one row into the handoff resolver.
func HandoffTaskRef(row Todo) taskapp.HandoffTaskRef {
	supervisor := ""
	if row.Supervision != nil {
		supervisor = row.Supervision.Supervisor
	}
	eligible := !row.Cancelled() && row.ItemType != db.ItemTypePersonal && !row.IsConcern() && !isAskTodo(row.ID)
	return taskapp.NewHandoffTaskRef(row.ID, row.Title, row.DoneAt == nil, eligible, row.Origin, supervisor)
}

// UnresolvedTaskIndex returns the unresolved-task predicate and backlink index.
func UnresolvedTaskIndex(rows map[string]*Todo, excludeTaskID string) (func(string) bool, map[string][]string) {
	values := slices.Collect(maps.Values(rows))
	return taskapp.IndexUnresolvedTasks(values, excludeTaskID, func(row *Todo) (string, string, bool) {
		return row.ID, row.InboxItem, row.ItemType != db.ItemTypePersonal && !row.IsConcern() &&
			!isAskTodo(row.ID) && row.DoneAt == nil && !row.Cancelled()
	})
}

// TerminalRows returns, by id, the closed rows an inbox item can hear about, each with its terminal event.
func TerminalRows(rows map[string]*Todo) (map[string]Todo, map[string]taskapp.TerminalEvent) {
	closed, events := map[string]Todo{}, map[string]taskapp.TerminalEvent{}
	for _, row := range rows {
		if row == nil {
			continue
		}
		if event := TerminalEvent(*row); event.Valid() {
			closed[row.ID], events[row.ID] = CopyTodo(row), event
		}
	}
	return closed, events
}

// TerminalEvent projects a row into the terminal inbox event.
func TerminalEvent(row Todo) taskapp.TerminalEvent {
	return taskapp.NewTodoTerminalEvent(row.ID, row.Title, row.InboxItem, row.DoneReason, row.CancelledReason,
		row.StartError, row.Cancelled(), row.DoneAt, row.CancelledAt, row.UpdatedAt).
		ForItemType(row.ItemType, row.DoneAt, row.Cancelled(), row.StartError, row.IsConcern(), isAskTodo(row.ID))
}

// FeedSessionTodos maps requested agent sessions to the todo ids linked to them.
func FeedSessionTodos(rows map[string]*Todo, want map[[2]string]bool) map[[2]string][]string {
	out := map[[2]string][]string{}
	for id, row := range rows {
		if row == nil {
			continue
		}
		for _, agent := range row.Agents {
			ref := [2]string{agent.MachineID, agent.SessionID}
			if want[ref] {
				out[ref] = append(out[ref], id)
			}
		}
	}
	return out
}

// Rerouted reports whether another open task from the same origin/title started after at.
func Rerouted(rows map[string]*Todo, current Todo, at time.Time) bool {
	title := strings.TrimSpace(current.Title)
	if title == "" || current.Origin == "" {
		return false
	}
	for _, row := range rows {
		if row != nil && row.ID != current.ID && row.Origin == current.Origin &&
			strings.TrimSpace(row.Title) == title && row.CreatedAt.After(at) {
			return true
		}
	}
	return false
}

// TodoTitles returns every row id and its trimmed title.
func TodoTitles(rows map[string]*Todo) map[string]string {
	return taskview.TitlesOf(rows, func(row *Todo) string { return row.Title })
}

// InboxLinkSourceState reports whether the in-memory book can answer backlinks.
func InboxLinkSourceState(rows map[string]*Todo, loaded, hasDB bool) bool {
	return len(rows) > 0 || !loaded && hasDB
}
