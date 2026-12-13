// Package briefing gathers scheduled routine facts, writes the conversation feed, renders the
// delivery cards and handles the feed's deferred questions. It reaches the core through modapi.
package briefing

import (
	"context"
	_ "embed"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
)

//go:embed module.json
var manifest []byte

// Module is the briefing module.
type Module struct{}

// Info is the embedded manifest (module.json, checked against schema/module.schema.json).
func (Module) Info() modapi.Info {
	var info modapi.Info
	if err := json.Unmarshal(manifest, &info); err != nil {
		panic("briefing: module.json: " + err.Error()) // embedded and tested: never at run time
	}
	return info
}

type routineTasks interface {
	FeishuPushesOn(context.Context) bool
	TaskBriefDigest(context.Context, time.Time, *time.Location, bool) ([]modapi.BriefTask, []modapi.BriefTask)
	SetupFor(context.Context, time.Time, *time.Location, string, string) *modapi.BriefSetup
	SetupTold(*modapi.BriefSetup, time.Time)
}

type feedTodos interface {
	TodoTitle(string) (string, bool)
	StalePRFollowups(context.Context, time.Time, string) []modapi.BriefPRFollowup
	SupervisionBriefed(context.Context, []string, time.Time)
}

type runner struct {
	logf     func(format string, args ...any)
	source   factSource
	tasks    routineTasks
	todos    feedTodos
	schedule modapi.SchedulePort
	feed     modapi.FeedPort
	delivery modapi.DeliveryPort
	prompts  modapi.PromptPort
	book     book
}

var _ modapi.ScheduleFactsRunner = (*runner)(nil)
var _ modapi.ScheduleFactsPreflight = (*runner)(nil)

func newRunner(host modapi.Host) *runner {
	if host == nil {
		return &runner{logf: func(string, ...any) {}}
	}
	tasks, todos := host.Tasks(), host.Todos()
	return &runner{
		logf:     host.Logf,
		source:   hostFacts{tasks: tasks, todos: todos, inbox: host.Inbox(), later: host.Later(), dayRecap: host.DayRecap()},
		tasks:    tasks,
		todos:    todos,
		schedule: host.Schedule(),
		feed:     host.Feed(),
		delivery: host.Delivery(),
		prompts:  host.Prompts(),
	}
}

// Register adds the wait setting and the routine facts' wait rules and runtime runner.
func (Module) Register(h modapi.Host) error {
	if err := h.AddSetting(modapi.Setting{Key: SettingKey, Value: value, Check: check, Describe: describe(h.Prompts())}); err != nil {
		return err
	}
	return h.AddScheduleFacts(modapi.ScheduleFacts{
		Setting: SettingKey,
		Waits: func(stored json.RawMessage) modapi.WaitRules {
			return waitsOf(stored)
		},
		Runner: newRunner(h),
	})
}
