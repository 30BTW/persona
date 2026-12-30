package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/node/subagentlife"
	"github.com/nwverse/persona/server/internal/proto"
)

// TaskSyncTimeout bounds one Codex background-terminal list read.
const TaskSyncTimeout = 5 * time.Second

// ClaudeTasksSnapshotWait bounds the wait for the task list that follows a
// repeated initialize's success.
const ClaudeTasksSnapshotWait = 2 * time.Second

// MergeLiveBackgroundTasks adds running tasks reported by the live assistant
// process to the session row when not already listed from the transcript.
func MergeLiveBackgroundTasks(s *proto.Session, live []proto.BackgroundTask) {
	subagentlife.MergeLive(s, live, subagentlife.BlockingDescRunes)
}
