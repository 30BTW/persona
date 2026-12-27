package project

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

const MaxWorkloadGoals = 8

var (
	ErrWorkload      = errors.New("Choose two to eight different open goals from one project space with effort recorded in hours.")
	ErrWorkloadLimit = errors.New("Choose goals with up to 300 open tasks and 3000 dependency links in total.")
)

type GoalWindow struct {
	Start       string `json:"first_work,omitempty"`
	Finish      string `json:"estimated_finish,omitempty"`
	Complete    bool   `json:"complete"`
	Late        bool   `json:"goal_late"`
	LateTasks   int    `json:"late_tasks"`
	Unscheduled int    `json:"unscheduled"`
}

type GoalForecast struct {
	GoalID      string       `json:"goal_id"`
	Title       string       `json:"title"`
	Phase       kernel.Phase `json:"phase"`
	Due         string       `json:"due,omitempty"`
	Active      int          `json:"active"`
	Done        int          `json:"done"`
	Dropped     int          `json:"dropped"`
	Minutes     int          `json:"known_work_minutes"`
	CrossLinks  int          `json:"cross_goal_prerequisites"`
	Primary     GoalWindow   `json:"primary"`
	Alternative *GoalWindow  `json:"alternative,omitempty"`
}

type WorkloadEstimate struct {
	DailyMinutes   int    `json:"daily_minutes"`
	Complete       bool   `json:"complete"`
	Unscheduled    int    `json:"unscheduled"`
	LateTasks      int    `json:"late_tasks"`
	LateGoals      int    `json:"late_goals"`
	Finish         string `json:"estimated_finish,omitempty"`
	FirstShortfall string `json:"first_shortfall,omitempty"`
}

type WorkTask struct {
	Task
	GoalID       string   `json:"goal_id"`
	Deadline     string   `json:"effective_deadline,omitempty"`
	Across       []string `json:"cross_goal_prerequisites,omitempty"`
	WaitingCount int      `json:"prerequisite_count"`
	CrossCount   int      `json:"cross_goal_count"`
	Clipped      bool     `json:"prerequisites_clipped,omitempty"`
}

type Workload struct {
	Revision     string            `json:"revision,omitempty"`
	Today        string            `json:"today"`
	Calendar     Options           `json:"calendar"`
	Active       int               `json:"active"`
	Ready        int               `json:"ready"`
	WorkMinutes  int               `json:"known_work_minutes"`
	CrossLinks   int               `json:"cross_goal_prerequisites"`
	CycleGroups  int               `json:"cycle_groups"`
	ChainMinutes int               `json:"longest_chain_minutes"`
	Summary      WorkloadEstimate  `json:"summary"`
	Alternative  *WorkloadEstimate `json:"alternative,omitempty"`
	Demand       DeadlineDemand    `json:"demand"`
	Goals        []GoalForecast    `json:"goals"`
	Tasks        []WorkTask        `json:"tasks,omitempty"`
	Days         []WorkDay         `json:"days,omitempty"`
	Deadlines    []DeadlineLoad    `json:"deadlines,omitempty"`
}

func selectGoals(b *kernel.Base, ids []string) (*kernel.Space, []GoalForecast, error) {
	if len(ids) < 2 || len(ids) > MaxWorkloadGoals {
		return nil, nil, ErrWorkload
	}
	ids = slices.Clone(ids)
	slices.Sort(ids)
	var space *kernel.Space
	var world *kernel.World
	var goals []GoalForecast
	for i, id := range ids {
		if id == "" || i > 0 && ids[i-1] == id {
			return nil, nil, ErrWorkload
		}
		sp, e, err := b.Find(id)
		if err != nil || e.Type != "goal" || space != nil && sp != space {
			return nil, nil, ErrWorkload
		}
		if space == nil {
			if !compatible(sp) {
				return nil, nil, ErrWorkload
			}
			space, world = sp, kernel.Open(sp)
		}
		phase := world.Phase(e)
		if phase != kernel.Todo && phase != kernel.Doing {
			return nil, nil, ErrWorkload
		}
		goals = append(goals, GoalForecast{GoalID: e.ID, Title: e.Title, Phase: phase, Due: value(e, "due")})
	}
	return space, goals, nil
}

// Build a single graph, so two selected goals can share a prerequisite
// without treating it as outside work or charging its effort twice.
func (r *Workload) collect(sp *kernel.Space) (map[string]*GoalForecast, []*node, []*node, error) {
	goals := map[string]*GoalForecast{}
	for i := range r.Goals {
		goals[r.Goals[i].GoalID] = &r.Goals[i]
	}
	world := kernel.Open(sp)
	owners := map[string]*GoalForecast{}
	indexed := map[string]*node{}
	var list []*node
	for _, e := range sp.Entities {
		if e.Type != "task" {
			continue
		}
		links, _ := e.Values["goal"].([]string)
		if len(links) == 0 {
			continue
		}
		// The template permits exactly one goal. Never silently drop a
		// selected link if a malformed record carries several.
		if len(links) != 1 {
			for _, id := range links {
				if goals[id] != nil {
					return nil, nil, nil, ErrWorkload
				}
			}
			continue
		}
		g := goals[links[0]]
		if g == nil {
			continue
		}
		phase := world.Phase(e)
		switch phase {
		case kernel.Done:
			g.Done++
			continue
		case kernel.Dropped:
			g.Dropped++
			continue
		}
		if len(list) >= MaxTasks {
			return nil, nil, nil, ErrWorkloadLimit
		}
		n := taskNode(e, phase)
		if earlier(g.Due, n.deadline) {
			n.deadline = g.Due
		}
		g.Active++
		g.Minutes += n.Minutes
		r.WorkMinutes += n.Minutes
		owners[e.ID] = g
		indexed[e.ID] = n
		list = append(list, n)
	}
	var summary Summary
	order, blocked, err := orderTasks(sp, world, list, indexed, &summary)
	if errors.Is(err, ErrLimit) {
		return nil, nil, nil, ErrWorkloadLimit
	}
	if err != nil {
		return nil, nil, nil, err
	}
	r.Active, r.Ready, r.CycleGroups, r.ChainMinutes = summary.Active, summary.Ready, summary.CycleGroups, summary.ChainMinutes
	return owners, order, blocked, nil
}

func PlanWorkload(b *kernel.Base, ids []string, now time.Time, options Options) (Workload, error) {
	sp, goals, err := selectGoals(b, ids)
	if err != nil {
		return Workload{}, err
	}
	opts, days, err := workdays(now, options)
	if err != nil {
		return Workload{}, err
	}
	r := Workload{Today: now.Format(time.DateOnly), Calendar: opts, Goals: goals}
	owners, order, blocked, err := r.collect(sp)
	if err != nil {
		return Workload{}, err
	}
	r.Summary = r.arrange(owners, order, blocked, days, opts.DailyMinutes, false)
	if opts.CompareMinutes > 0 {
		alternative := r.arrange(owners, order, blocked, days, opts.CompareMinutes, true)
		r.Alternative = &alternative
	}
	r.pressure(order, len(blocked), days)
	h := sha256.New()
	h.Write([]byte("project-workload-v1\n"))
	if err := json.NewEncoder(h).Encode(r); err != nil {
		return Workload{}, err
	}
	r.Revision = hex.EncodeToString(h.Sum(nil))
	return r, nil
}
