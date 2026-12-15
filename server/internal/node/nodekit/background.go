package nodekit

import (
	"slices"

	"github.com/nwverse/persona/server/internal/proto"
)

// AttachBackgroundMetadata joins locally verified log paths and daemon flags by ID.
// The companion owns the inventory after a rewind. Keep its rows and leave its cached slices untouched.
func AttachBackgroundMetadata(s *proto.Session, running, ended []proto.BackgroundTask) {
	type metadata struct {
		log    string
		daemon bool
	}
	local := make(map[proto.BackgroundTaskID]metadata)
	for _, tasks := range [][]proto.BackgroundTask{running, ended} {
		for _, task := range tasks {
			if task.OutputFile != "" || task.Daemon {
				local[task.ID] = metadata{task.OutputFile, task.Daemon}
			}
		}
	}
	if len(local) == 0 {
		return
	}
	attach := func(tasks []proto.BackgroundTask) []proto.BackgroundTask {
		tasks = slices.Clone(tasks)
		for i := range tasks {
			info := local[tasks[i].ID]
			tasks[i].OutputFile = info.log
			tasks[i].Daemon = tasks[i].Daemon || info.daemon
		}
		return tasks
	}
	s.Background = attach(s.Background)
	s.SetBackgroundEnded(attach(s.BackgroundEnded()))
}
