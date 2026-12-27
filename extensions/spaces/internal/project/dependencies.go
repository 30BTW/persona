package project

import (
	"cmp"
	"slices"
	"strings"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

func compatible(sp *kernel.Space) bool {
	var task, goal *kernel.Type
	for _, t := range sp.Types {
		switch t.Key {
		case "task":
			task = t
		case "goal":
			goal = t
		}
	}
	if task == nil || goal == nil || len(task.Flow) == 0 || len(goal.Flow) == 0 {
		return false
	}
	goalDue, _ := sp.Field(goal, "due")
	taskDue, _ := sp.Field(task, "due")
	hours, _ := sp.Field(task, "effort")
	link, _ := sp.Field(task, "goal")
	needs, _ := sp.Field(task, "blocked_by")
	switch strings.ToLower(hours.Unit) {
	case "h", "hr", "hrs", "hour", "hours", "小时", "時間":
	default:
		return false
	}
	return goalDue.Kind == kernel.KindDate && taskDue.Kind == kernel.KindDate && hours.Kind == kernel.KindNumber &&
		link.Kind == kernel.KindRelation && !link.Many && link.Target == "goal" &&
		needs.Kind == kernel.KindRelation && needs.Many && needs.Target == "task"
}

func connect(sp *kernel.Space, world *kernel.World, indexed map[string]*node) error {
	phases := map[string]kernel.Phase{}
	for _, e := range sp.Entities {
		if e.Type == "task" {
			phases[e.ID] = world.Phase(e)
		}
	}
	edges := 0
	for _, e := range sp.Entities {
		n := indexed[e.ID]
		if n == nil {
			continue
		}
		if _, ok := e.Values["effort"]; !ok {
			n.Issue = "missing_effort"
		} else if n.Minutes <= 0 {
			n.Issue = "invalid_effort"
		}
		needs, _ := e.Values["blocked_by"].([]string)
		edges += len(needs)
		if edges > MaxEdges {
			return ErrLimit
		}
		for _, id := range needs {
			switch phases[id] {
			case kernel.Done:
				continue
			case kernel.Dropped:
				n.Canceled++
				continue
			}
			dep := indexed[id]
			if dep == nil {
				n.External++
				continue
			}
			n.needs = append(n.needs, dep)
			dep.followers = append(dep.followers, n)
			n.WaitingFor = append(n.WaitingFor, id)
		}
		if n.Canceled > 0 {
			n.Issue = "canceled_dependency"
		} else if n.External > 0 {
			n.Issue = "external_dependency"
		}
		slices.Sort(n.WaitingFor)
	}
	return nil
}

// Kosaraju's two passes isolate actual cycle members. A task that only
// depends on a cycle can be held back without telling the owner to remove
// a valid dependency from it. Traversal depth is bounded by MaxTasks.
func cycles(list []*node, summary *Summary) {
	seen := map[*node]bool{}
	var postorder []*node
	var visit func(*node)
	visit = func(n *node) {
		if seen[n] {
			return
		}
		seen[n] = true
		for _, next := range n.followers {
			visit(next)
		}
		postorder = append(postorder, n)
	}
	for _, n := range list {
		visit(n)
	}
	clear(seen)
	var group []*node
	visit = func(n *node) {
		if seen[n] {
			return
		}
		seen[n] = true
		group = append(group, n)
		for _, next := range n.needs {
			visit(next)
		}
	}
	for i := len(postorder) - 1; i >= 0; i-- {
		root := postorder[i]
		if seen[root] {
			continue
		}
		group = group[:0]
		visit(root)
		if len(group) == 1 && !slices.Contains(root.needs, root) {
			continue
		}
		label := slices.MinFunc(group, func(a, b *node) int { return cmp.Compare(a.ID, b.ID) }).ID
		summary.CycleGroups++
		summary.CycleTasks += len(group)
		for _, n := range group {
			n.Cycle = label
			n.Issue = "dependency_cycle"
		}
	}
}

// Propagate uncertainty before sorting. Otherwise a missing estimate can
// look like a zero-minute prerequisite and make a dependent start early.
func available(list []*node, summary *Summary) (valid, blocked []*node) {
	cycles(list, summary)
	var queue []*node
	for _, n := range list {
		if n.Issue != "" {
			queue = append(queue, n)
		}
	}
	for i := 0; i < len(queue); i++ {
		for _, child := range queue[i].followers {
			if child.Issue == "" {
				child.Issue = "blocked_by_unplanned"
				queue = append(queue, child)
			}
		}
	}
	for _, n := range list {
		if n.Issue != "" {
			blocked = append(blocked, n)
			continue
		}
		n.remaining = len(n.needs)
		n.Ready = n.remaining == 0
		if n.Ready {
			summary.Ready++
		}
		n.followers = slices.DeleteFunc(n.followers, func(child *node) bool { return child.Issue != "" })
		slices.SortFunc(n.followers, func(a, b *node) int { return cmp.Compare(a.ID, b.ID) })
		valid = append(valid, n)
	}
	return valid, blocked
}
