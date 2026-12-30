package nodekit

import (
	"fmt"
	"os/exec"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// placesModel says where sessions run from what was listed, in the plainest way: processes are named by their place in a
// tree (parents), and nothing is kept but each process's last list.
type placesModel struct {
	parents [][]int // of each process, the nearest first
	ended   map[int]bool
	own     map[int]bool // the processes whose last list was of a runtime that runs a session at a time
	listed  map[int][]string
	at      map[string]modelPlace
	kept    map[string]modelPlace // the records, as the node keeps them
}

type modelPlace struct {
	process int
	said    bool // alone is as it was said of the process, which has not listed the session itself since
	alone   bool
	live    bool
	known   bool
}

type modelRow struct {
	session string
	live    bool
}

func (m *placesModel) list(p int, in modelPlace, own bool, rows []modelRow) {
	live, sessions := map[string]bool{}, []string(nil)
	for _, r := range rows {
		if !slices.Contains(sessions, r.session) {
			sessions = append(sessions, r.session)
		}
		live[r.session] = live[r.session] || r.live
	}
	m.listed[p], m.own[p] = sessions, own
	for id, at := range m.at {
		if at.process == p && !slices.Contains(sessions, id) {
			delete(m.at, id)
		}
	}
	for _, id := range sessions {
		was := m.at[id]
		was.known = was.known && !m.ended[was.process]
		switch {
		case was.known && was.process == p:
			was.live, was.said = live[id], false
		case was.known && slices.Contains(m.parents[p], was.process): // the session's own command started p
			was.live = was.live || live[id]
		case was.known && !live[id]: // p only knows of it
		case !was.known && in.known && !m.ended[in.process]:
			was = in
			was.live = live[id]
		default:
			was = modelPlace{process: p, live: live[id], known: true}
		}
		m.at[id] = was
	}
}

// where is the process session runs in, and whether it is alone there; known false: none.
func (m *placesModel) where(session string) modelPlace {
	at, kept := m.at[session], m.kept[session]
	if at.known && m.ended[at.process] {
		delete(m.at, session)
		at = modelPlace{}
	}
	_, heard := m.listed[kept.process]
	if kept.known && !m.ended[kept.process] && !heard && !(at.known && at.process == kept.process) &&
		(!at.live || slices.Contains(m.parents[at.process], kept.process)) {
		at = modelPlace{process: kept.process, said: true, alone: kept.alone, live: true, known: true}
		m.at[session] = at
	}
	if !at.live {
		return modelPlace{}
	}
	if !at.said {
		at.alone = m.own[at.process] && len(m.listed[at.process]) == 1
	}
	return at
}

// Whatever the runtimes list, in whatever order, also when their processes end, take each other's place or the node starts
// again: a session is where the plain model has it, and never in a process that has ended. It is alone there only where
// the process listed it alone, or was known to run a session at a time. Asking changes nothing.
func TestSessionProcessesFollowTheModel(t *testing.T) {
	const processes = 5
	sessions := []string{"visitor", "owner", "other"}
	run := make([]*exec.Cmd, processes) // one that ended is started again for the next check
	stop := func(i int) {
		if run[i] != nil {
			_ = run[i].Process.Kill()
			_ = run[i].Wait()
			run[i] = nil
		}
	}
	t.Cleanup(func() {
		for i := range run {
			stop(i)
		}
	})
	rapid.Check(t, func(t *rapid.T) {
		m := placesModel{parents: make([][]int, processes), ended: map[int]bool{}, own: map[int]bool{}, listed: map[int][]string{}, at: map[string]modelPlace{}, kept: map[string]modelPlace{}}
		pids, runtimes, ins := make([]int, processes), make([]RuntimeProcess, processes), make([]modelPlace, processes)
		for i := range processes {
			if run[i] == nil {
				run[i] = exec.Command("sleep", "600")
				if err := run[i].Start(); err != nil {
					t.Fatal(err)
				}
			}
			pids[i] = run[i].Process.Pid
			line := []int{pids[i]}
			if parent := rapid.IntRange(-1, i-1).Draw(t, fmt.Sprintf("parent of %d", i)); parent >= 0 {
				m.parents[i] = append([]int{parent}, m.parents[parent]...)
				for _, p := range m.parents[i] {
					line = append(line, pids[p])
				}
			}
			runtimes[i] = NewRuntimeProcess(line)
		}
		process, session := rapid.IntRange(0, processes-1), rapid.SampledFrom(sessions)
		var s SessionProcesses
		kept := map[string]string{}
		if p := rapid.IntRange(-1, processes-1).Draw(t, "kept in"); p >= 0 { // the node has just started, with a record
			alone := rapid.Bool().Draw(t, "kept alone")
			kept[sessions[0]], m.kept[sessions[0]] = visitorProcess(pids[p], alone), modelPlace{process: p, alone: alone, known: true}
		}
		note := func() { // as the store's visitor-process note does
			for _, id := range sessions {
				m.kept[id], kept[id] = m.where(id), s.Where(id, kept[id])
			}
		}
		check := func(t *rapid.T) {
			if !rapid.Bool().Draw(t, "asked") { // an answer is kept, so also go on without
				return
			}
			for _, id := range sessions {
				want := m.where(id)
				got := s.Where(id, kept[id])
				pid, alone := VisitorProcessRunning(got)
				if want.known != (pid > 0) || want.known && (pid != pids[want.process] || alone != want.alone) || !want.known && got != "" {
					t.Fatalf("%s runs in %q, want %+v of %v", id, got, want, pids)
				}
				if again := s.Where(id, kept[id]); again != got {
					t.Fatalf("%s runs in %q, asked again in %q", id, got, again)
				}
			}
		}
		t.Repeat(map[string]func(*rapid.T){
			"": check,
			"list": func(t *rapid.T) {
				p, own := process.Filter(func(p int) bool { return !m.ended[p] }).Draw(t, "process"), rapid.Bool().Draw(t, "own")
				rows := rapid.SliceOfN(rapid.Custom(func(t *rapid.T) modelRow {
					return modelRow{session.Draw(t, "session"), rapid.Bool().Draw(t, "live")}
				}), 0, 4).Draw(t, "rows")
				m.list(p, ins[p], own, rows)
				s.List(runtimes[p], own, func(add func([]proto.Session)) {
					for _, r := range rows { // each as if of a runtime of its own
						status := proto.StatusOffline
						if r.live {
							status = proto.StatusIdle
						}
						add([]proto.Session{{SessionID: r.session, Status: status}})
					}
				})
			},
			"take the place": func(t *rapid.T) {
				p, was := process.Draw(t, "process"), process.Draw(t, "was")
				if m.ended[p] || m.ended[was] || !slices.Contains(m.parents[p], was) {
					t.Skip("it is not started from there")
				}
				agent := rapid.SampledFrom([]string{"pi", "", "claude"}).Draw(t, "agent")
				runtimes[p] = runtimes[p].InPlaceOf(runtimes[was], agent, "pi")
				if in := ins[was]; in.known && !m.ended[in.process] {
					ins[p] = in
				} else {
					ins[p] = modelPlace{process: was, said: true, alone: agent != "claude", known: true}
				}
			},
			"end": func(t *rapid.T) {
				p := process.Draw(t, "process")
				if len(m.ended) == processes-1 {
					t.Skip("one goes on")
				}
				stop(p)
				m.ended[p] = true
			},
			"note": func(*rapid.T) { note() },
			"start again": func(*rapid.T) { // the node, with its records
				note()
				s, m.at, m.listed, m.own = SessionProcesses{}, map[string]modelPlace{}, map[int][]string{}, map[int]bool{}
			},
		})
	})
}
