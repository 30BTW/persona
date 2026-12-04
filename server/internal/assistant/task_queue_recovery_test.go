//go:build !assistant_shard || assistant_task

package assistant

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

func TestAdmissionQueueRecoveryFlexibleReroutesOnRetry(t *testing.T) {
	s, f, d := supervisedQueueHub(t)
	stopSupervisionTimers(s)
	swapSampleOS(d, "darwin", 16*gib, 13*gib, 58*gib/10, 6*gib)
	healthyIdle(d) // Healthy, but outside the task's allowed computers.
	f.mu.Lock()
	f.devices = append(f.devices, Device{ID: "spare", Name: "Spare", Home: "/home/spare", Online: true, Reachable: true})
	f.sessions["spare"] = nil
	f.mu.Unlock()
	d.add("spare", "Spare")
	d.machines["spare"] = admissionMachine(8)

	task := admissionPlanTask("busy", machineFlexible)
	task.PlacementConstraints = &assistantwire.PlacementConstraints{CandidateMachines: []string{"busy", "spare"}}
	plan, initial := startAdmissionRecoveryTask(t, s, *task)
	if initial.Queue == nil || initial.Queue.Key != "assistant-tasks.admission_swap_memory" || initial.Machine != "busy" {
		t.Fatalf("expected original machine's swap refusal to queue, got machine=%q queue=%+v", initial.Machine, initial.Queue)
	}
	if starts := taskStartMachines(f); len(starts) != 0 {
		t.Fatalf("the ineligible computer received a start: %v", starts)
	}

	d.samples["spare"] = admissionSample(0.5, 16*gib, 6*gib, 2)
	recovered := retryAdmissionRecoveryTask(t, s, plan)
	if recovered.Queue != nil || recovered.Error != "" || recovered.Machine != "spare" || recovered.Cwd != "/home/spare/code/app" {
		t.Fatalf("expected compatible computer and its mapped directory, got machine=%q cwd=%q queue=%+v error=%q",
			recovered.Machine, recovered.Cwd, recovered.Queue, recovered.Error)
	}
	if starts := taskStartMachines(f); !slices.Equal(starts, []string{"spare"}) {
		t.Fatalf("start machines = %v, want one start on spare", starts)
	}
	if todo := todoNow(s, recovered.TodoID); len(todo.Agents) != 1 || todo.Agents[0].MachineID != "spare" || todo.StartError != "" {
		t.Fatalf("expected one linked Agent on spare, got agents=%+v error=%q", todo.Agents, todo.StartError)
	}
	s.sendDigest(t.Context())
	if notices := f.notices(); len(notices) != 0 {
		t.Fatalf("automatic recovery sent a supervision notice: %q", notices)
	}
}

func TestAdmissionQueueRecoveryPinnedSignalsOnce(t *testing.T) {
	memoryPressure := func(d *resourceDevs) {
		busyHealthy(d)
		d.samples["busy"].MemUsed = 15 * gib
	}
	swapPressure := func(d *resourceDevs) {
		swapSampleOS(d, "darwin", 16*gib, 13*gib, 58*gib/10, 6*gib)
	}
	for _, tc := range []struct {
		name, key, policy string
		pressure          func(*resourceDevs)
		workspace         *TaskWorkspace
	}{
		{name: "fixed memory", key: "assistant-tasks.admission_memory", policy: machineFixed, pressure: memoryPressure},
		{name: "fixed macOS swap", key: "assistant-tasks.admission_swap_memory", policy: machineFixed, pressure: swapPressure},
		{name: "pinned checkout", key: "assistant-tasks.admission_memory", policy: machineFlexible, pressure: memoryPressure,
			workspace: &TaskWorkspace{Mode: workspaceExisting, Existing: "/home/me/code/app"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, d := supervisedQueueHub(t)
			stopSupervisionTimers(s)
			healthyIdle(d)
			tc.pressure(d)
			task := admissionPlanTask("busy", tc.policy)
			task.Workspace = tc.workspace
			plan, first := startAdmissionRecoveryTask(t, s, *task)
			if first.Queue == nil || first.Queue.Key != tc.key || first.Queue.Attempt != 1 {
				t.Fatalf("expected first resource refusal, got %+v", first.Queue)
			}
			s.sendDigest(t.Context())
			if notices := f.notices(); len(notices) != 0 {
				t.Fatalf("first refusal sent a supervision notice: %q", notices)
			}

			second := retryAdmissionRecoveryTask(t, s, plan)
			if second.Queue == nil || second.Queue.Key != tc.key || second.Queue.Attempt != 2 || second.Machine != "busy" {
				t.Fatalf("expected repeated refusal on the pinned machine, got machine=%q queue=%+v", second.Machine, second.Queue)
			}
			s.sendDigest(t.Context())
			notices := f.notices()
			recommendation := strings.TrimSpace(admissionText(s, "admission_recommend", i18n.Args{"machine": "Idle"}))
			if len(notices) != 1 || !strings.Contains(notices[0], "signal="+sigAdmissionWait) ||
				!strings.Contains(notices[0], second.Queue.Reason) || !strings.Contains(notices[0], recommendation) {
				t.Fatalf("expected one admission notice with refusal and recommendation %q, got %q", second.Queue.Reason, notices)
			}

			third := retryAdmissionRecoveryTask(t, s, plan)
			if third.Queue == nil || third.Queue.Attempt != 3 || !third.Queue.QueuedAt.Equal(first.Queue.QueuedAt) || third.Machine != "busy" {
				t.Fatalf("expected the same queue to retry after the notice, got machine=%q queue=%+v", third.Machine, third.Queue)
			}
			s.sendDigest(t.Context())
			if notices := f.notices(); len(notices) != 1 {
				t.Fatalf("third refusal sent another notice: %q", notices)
			}
			if starts := taskStartMachines(f); len(starts) != 0 {
				t.Fatalf("a pinned task started on another computer: %v", starts)
			}
			if todo := todoNow(s, third.TodoID); todo.DoneAt != nil || todo.StartError != "" || third.Error != "" {
				t.Fatalf("queued task became a failure: done=%v start error=%q plan error=%q", todo.DoneAt, todo.StartError, third.Error)
			}
		})
	}
}

func TestAdmissionQueueRecoveryTransientRefusalStaysQuiet(t *testing.T) {
	s, f, d := supervisedQueueHub(t)
	stopSupervisionTimers(s)
	busyOverloaded(d)
	healthyIdle(d)
	plan, todo := queuedStart(t, s, "busy")
	if q := plan.Tasks[0].Queue; q == nil || q.Key != "assistant-tasks.admission_load" || q.Attempt != 1 {
		t.Fatalf("expected first load refusal, got %+v", q)
	}
	s.sendDigest(t.Context())

	busyHealthy(d)
	if recovered := retryAdmissionRecoveryTask(t, s, plan.ID); recovered.Queue != nil || recovered.Error != "" {
		t.Fatalf("a transient wait did not clear on admission: queue=%+v error=%q", recovered.Queue, recovered.Error)
	}
	if starts := taskStartMachines(f); !slices.Equal(starts, []string{"busy"}) {
		t.Fatalf("start machines = %v, want one start on busy", starts)
	}
	s.sendDigest(t.Context())
	if notices := f.notices(); len(notices) != 0 {
		t.Fatalf("transient refusal sent a supervision notice: %q", notices)
	}
	if current := todoNow(s, todo.ID); current.DoneAt != nil || current.StartError != "" || len(current.Agents) != 1 {
		t.Fatalf("expected one linked Agent on the recovered computer, got done=%v error=%q agents=%+v",
			current.DoneAt, current.StartError, current.Agents)
	}
}

func TestAdmissionQueueRecoveryDropsNoticeAfterAdmission(t *testing.T) {
	s, f, d := supervisedQueueHub(t)
	stopSupervisionTimers(s)
	busyOverloaded(d)
	healthyIdle(d)
	plan, todo := queuedStart(t, s, "busy")
	second := retryAdmissionRecoveryTask(t, s, plan.ID)
	if second.Queue == nil || second.Queue.Attempt != 2 {
		t.Fatalf("expected second resource refusal, got %+v", second.Queue)
	}
	s.supervise.mu.Lock()
	pending := s.supervise.pending[todo.ID+"|"+sigAdmissionWait]
	s.supervise.mu.Unlock()
	if pending.Key == "" {
		t.Fatal("sustained refusal did not queue the supervision signal")
	}
	busyHealthy(d)
	if recovered := retryAdmissionRecoveryTask(t, s, plan.ID); recovered.Queue != nil || recovered.Error != "" {
		t.Fatalf("expected the task to start on its pinned computer, got queue=%+v error=%q", recovered.Queue, recovered.Error)
	}
	s.sendDigest(t.Context())
	if notices := f.notices(); len(notices) != 0 {
		t.Fatalf("the obsolete notice reached the supervisor: %q", notices)
	}
}

func TestAdmissionQueueRecoveryDeduplicatesAfterRestart(t *testing.T) {
	s, _ := newQuietServiceOn(t, &memStore{})
	stopSupervisionTimers(s)
	ctx, now := t.Context(), time.Now()
	g := superviseSignal{Todo: "todo_example", Kind: sigAdmissionWait, Key: "plan_example@first-wait", At: now}
	entry := prompts.SuperviseEntry{ID: g.Todo, Kind: g.Kind, Detail: "Memory is low."}
	s.signal(g)
	if entries, _, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{g}, now); err != nil || len(entries) != 1 {
		t.Fatalf("initial reservation returned %d entries, %v", len(entries), err)
	}
	s.supervise.dedupMu.Lock()
	s.ackLeaderSourceDedup(ctx, []superviseSignal{g})
	s.supervise.dedupMu.Unlock()
	s.ackSupervisePending([]superviseSignal{g})

	simulateSupervisionRestart(t, s)
	g.Detail, entry.Detail = "Swap is full.", "Swap is full."
	s.signal(g) // The next refusal can re-register the same episode with different measurements.
	if entries, _, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{g}, now.Add(time.Minute)); err != nil || len(entries) != 0 {
		t.Fatalf("the acknowledged episode repeated after restart: %d entries, %v", len(entries), err)
	}
}

func startAdmissionRecoveryTask(t *testing.T, s *Service, task PlanTask) (string, PlanTask) {
	t.Helper()
	ctx := t.Context()
	now := time.Now().UTC()
	plan := &TaskPlan{ID: "plan_admission_recovery", Conversation: "conv1", State: planStarted, CreatedAt: now, UpdatedAt: now}
	todo, err := s.createTodo(ctx, task.Title, task.Prompt, plan.Conversation, plan.ID)
	if err != nil {
		t.Fatal(err)
	}
	s.superviseTodo(ctx, todo.ID, plan.Conversation, nil, 0)
	task.TodoID = todo.ID
	plan.Tasks = []PlanTask{task}
	if err := s.savePlan(ctx, plan); err != nil {
		t.Fatal(err)
	}
	s.startPlanTask(plan.ID, plan.Conversation, 0, task, false)
	return plan.ID, loadAdmissionRecoveryTask(t, s, plan.ID)
}

func retryAdmissionRecoveryTask(t *testing.T, s *Service, plan string) PlanTask {
	t.Helper()
	ctx := t.Context()
	if err := s.patchPlanTask(ctx, plan, 0, func(task *PlanTask) {
		task.Queue.NextAt = time.Now().Add(-time.Second)
	}); err != nil {
		t.Fatal(err)
	}
	s.sweepAdmissionQueue(ctx)
	waitFor(t, "the admission retry to settle", func() bool { return s.taskStarting.Load() == 0 })
	return loadAdmissionRecoveryTask(t, s, plan)
}

func loadAdmissionRecoveryTask(t *testing.T, s *Service, plan string) PlanTask {
	t.Helper()
	loaded, err := s.loadPlan(t.Context(), plan)
	if err != nil {
		t.Fatal(err)
	}
	return loaded.Tasks[0]
}
