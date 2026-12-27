// Package project plans the open tasks of selected Spaces goals. Scheduling is
// an estimate for a single person. Reading a plan never reserves time.
package project

import (
	"cmp"
	"errors"
	"math"
	"slices"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

const (
	MaxTasks   = 300
	MaxEdges   = 3000
	MaxMinutes = 720
	MaxDaysOff = 60
	Horizon    = 366
)

var (
	ErrGoal     = errors.New("Choose an open goal from a project space with task effort recorded in hours.")
	ErrCalendar = errors.New("Check the start date, available minutes, workdays and dates off for this plan.")
	ErrLimit    = errors.New("Choose a smaller goal with up to 300 tasks and 3000 dependency links.")
)

type Options struct {
	Start          string   `json:"start,omitempty"`
	DailyMinutes   int      `json:"daily_minutes,omitempty"`
	CompareMinutes int      `json:"compare_minutes,omitempty"`
	Weekdays       []int    `json:"weekdays,omitempty"`
	DaysOff        []string `json:"days_off,omitempty"`
}

type Task struct {
	Phase      kernel.Phase `json:"phase"`
	CanFill    bool         `json:"can_fill_due"`
	Issue      string       `json:"issue,omitempty"`
	Cycle      string       `json:"cycle_group,omitempty"`
	External   int          `json:"outside_prerequisites,omitempty"`
	Canceled   int          `json:"canceled_prerequisites,omitempty"`
	ID         string       `json:"id"`
	Title      string       `json:"title"`
	Due        string       `json:"due,omitempty"`
	Minutes    int          `json:"minutes,omitempty"`
	WaitingFor []string     `json:"waiting_for,omitempty"`
	Ready      bool         `json:"ready"`
	OnChain    bool         `json:"on_longest_chain"`
	Start      string       `json:"start,omitempty"`
	Finish     string       `json:"finish,omitempty"`
	Late       bool         `json:"late"`
}

type Summary struct {
	Proposed     int    `json:"proposed_dates"`
	Unscheduled  int    `json:"unscheduled"`
	CycleGroups  int    `json:"cycle_groups"`
	CycleTasks   int    `json:"cycle_tasks"`
	Active       int    `json:"active"`
	Done         int    `json:"done"`
	Dropped      int    `json:"dropped"`
	Ready        int    `json:"ready"`
	DailyMinutes int    `json:"daily_minutes"`
	WorkMinutes  int    `json:"known_work_minutes"`
	ChainMinutes int    `json:"longest_chain_minutes,omitempty"`
	LateTasks    int    `json:"late_tasks"`
	Complete     bool   `json:"complete"`
	Finish       string `json:"estimated_finish,omitempty"`
	Late         bool   `json:"goal_late"`
}

type Day struct {
	Date string  `json:"date"`
	Used int     `json:"minutes_used"`
	Work []Block `json:"work"`
}

type Block struct {
	TaskID  string `json:"task_id"`
	Minutes int    `json:"minutes"`
}

type Schedule struct {
	Revision    string       `json:"revision,omitempty"`
	Today       string       `json:"today"`
	GoalPhase   kernel.Phase `json:"goal_phase"`
	GoalID      string       `json:"goal_id"`
	Goal        string       `json:"goal"`
	Due         string       `json:"goal_due,omitempty"`
	Calendar    Options      `json:"calendar"`
	Summary     Summary      `json:"summary"`
	Alternative *Summary     `json:"alternative,omitempty"`
	Tasks       []Task       `json:"tasks"`
	Days        []Day        `json:"days"`
}

type node struct {
	Task
	needs, followers []*node
	remaining        int
	criticalNext     *node
	path             int
	deadline         string
}

func value(e *kernel.Entity, key string) string {
	v, _ := e.Values[key].(string)
	return v
}

func hours(v any) int {
	n, ok := v.(float64)
	if !ok || n <= 0 || n > 10000 || math.Abs(n*60-math.Round(n*60)) > 1e-7 {
		return 0
	}
	return int(math.Round(n * 60))
}

func Plan(b *kernel.Base, goalID string, now time.Time, options Options) (Schedule, error) {
	sp, goal, err := b.Find(goalID)
	if err != nil || goal.Type != "goal" || !compatible(sp) {
		return Schedule{}, ErrGoal
	}
	world := kernel.Open(sp)
	if phase := world.Phase(goal); phase != kernel.Todo && phase != kernel.Doing {
		return Schedule{}, ErrGoal
	}
	opts, days, err := workdays(now, options)
	if err != nil {
		return Schedule{}, err
	}
	result := Schedule{Today: now.Format(time.DateOnly), GoalPhase: world.Phase(goal), GoalID: goalID, Goal: goal.Title, Due: value(goal, "due"), Calendar: opts, Days: []Day{}, Tasks: []Task{}}
	var list []*node
	indexed := map[string]*node{}
	for _, e := range sp.Entities {
		links, _ := e.Values["goal"].([]string)
		if e.Type != "task" || !slices.Contains(links, goalID) {
			continue
		}
		switch world.Phase(e) {
		case kernel.Done:
			result.Summary.Done++
			continue
		case kernel.Dropped:
			result.Summary.Dropped++
			continue
		}
		if len(list) >= MaxTasks {
			return Schedule{}, ErrLimit
		}
		n := taskNode(e, world.Phase(e))
		list = append(list, n)
		indexed[e.ID] = n
		result.Summary.WorkMinutes += n.Minutes
	}
	order, blocked, err := orderTasks(sp, world, list, indexed, &result.Summary)
	if err != nil {
		return Schedule{}, err
	}
	if opts.CompareMinutes > 0 {
		alt := result
		alt.arrange(order, blocked, days, opts.CompareMinutes)
		result.Alternative = &alt.Summary
	}
	result.arrange(order, blocked, days, opts.DailyMinutes)
	result.Revision, err = revision(result)
	if err != nil {
		return Schedule{}, err
	}
	return result, nil
}

func taskNode(e *kernel.Entity, phase kernel.Phase) *node {
	n := &node{Task: Task{Phase: phase, ID: e.ID, Title: e.Title, Due: value(e, "due"), Minutes: hours(e.Values["effort"])}}
	n.deadline = n.Due
	return n
}

// The single-goal and shared forecasts resolve the same graph rules.
// A caller may supply an earlier goal deadline before sequencing.
func orderTasks(sp *kernel.Space, world *kernel.World, list []*node, indexed map[string]*node, summary *Summary) ([]*node, []*node, error) {
	slices.SortFunc(list, func(a, b *node) int { return cmp.Compare(a.ID, b.ID) })
	summary.Active = len(list)
	if err := connect(sp, world, indexed); err != nil {
		return nil, nil, err
	}
	valid, blocked := available(list, summary)
	order := sequence(valid)
	if len(order) != len(valid) {
		return nil, nil, ErrGoal
	}
	if len(order) > 0 {
		start := order[0]
		for _, n := range order {
			if n.path > start.path {
				start = n
			}
		}
		summary.ChainMinutes = start.path
		for n := start; n != nil; n = n.criticalNext {
			n.OnChain = true
		}
	}
	return order, blocked, nil
}

func earlier(a, b string) bool { return a != "" && (b == "" || a < b) }

func sequence(list []*node) []*node {
	var ready, ordered []*node
	for _, n := range list {
		if n.remaining == 0 {
			ready = append(ready, n)
		}
	}
	for len(ready) > 0 {
		n := ready[0]
		ready = ready[1:]
		ordered = append(ordered, n)
		for _, child := range n.followers {
			child.remaining--
			if child.remaining == 0 {
				ready = append(ready, child)
			}
		}
	}
	for i := len(ordered) - 1; i >= 0; i-- {
		n := ordered[i]
		n.path = n.Minutes
		for _, child := range n.followers {
			if earlier(child.deadline, n.deadline) {
				n.deadline = child.deadline
			}
			if n.Minutes+child.path > n.path {
				n.path = n.Minutes + child.path
				n.criticalNext = child
			}
		}
	}
	// A fresh frontier keeps all predecessors ahead of their dependents.
	// An earlier downstream deadline can promote an otherwise undated task.
	for _, n := range ordered {
		n.remaining = len(n.needs)
		if n.remaining == 0 {
			ready = append(ready, n)
		}
	}
	ordered = ordered[:0]
	for len(ready) > 0 {
		slices.SortFunc(ready, func(a, b *node) int {
			if earlier(a.deadline, b.deadline) {
				return -1
			}
			if earlier(b.deadline, a.deadline) {
				return 1
			}
			return cmp.Or(cmp.Compare(b.path, a.path), cmp.Compare(a.ID, b.ID))
		})
		n := ready[0]
		ready = ready[1:]
		ordered = append(ordered, n)
		for _, child := range n.followers {
			child.remaining--
			if child.remaining == 0 {
				ready = append(ready, child)
			}
		}
	}
	return ordered
}
