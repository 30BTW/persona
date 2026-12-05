package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// reportDeploymentFailure admits the fingerprint and wake in the existing durable relay in
// one write. A script may name a task, never an arbitrary recipient or another machine.
func (s *Service) reportDeploymentFailure(ctx context.Context, machine string, f assistantwire.DeploymentFailure, now time.Time) (string, error) {
	if f.TodoID == "" {
		return "unowned", nil
	}
	if f.Batch == "" || f.Stage == "" || f.Log == "" || f.Fingerprint == "" || f.Summary == "" ||
		len(f.Batch) > 200 || len(f.Stage) > 200 || len(f.Log) > 2000 || len(f.Fingerprint) > 256 || len(f.Summary) > 4000 || len(f.PRs) > 50 {
		return "", errors.New("invalid deployment failure report")
	}
	for _, pr := range f.PRs {
		if len(pr) > 500 {
			return "", errors.New("deployment PR reference is too long")
		}
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return "", err
	}
	task, ok := s.todoNow(string(f.TodoID))
	if !ok || task.DoneAt != nil || task.CancelledAt != nil {
		return "unowned", nil
	}
	bound := slices.ContainsFunc(task.Agents, func(a TodoAgent) bool {
		return a.MachineID == machine && a.SessionID != "" && a.ReleasedAt == nil && a.DismissedAt == nil && a.StartError == ""
	})
	if !bound {
		return "unowned", nil
	}
	cfg := s.settings(ctx)
	to := s.effectiveSupervisor(ctx, cfg, task)
	if to == "" {
		return "unowned", nil
	}
	identity, _ := json.Marshal([]string{machine, task.ID, f.Fingerprint})
	sum := sha256.Sum256(identity)
	key := hex.EncodeToString(sum[:])
	text := prompts.RenderDeploymentFailure(prompts.DeploymentFailure{
		Language: answerLanguage(string(s.botLang(ctx))), TodoID: task.ID, Batch: f.Batch, Stage: f.Stage,
		Log: f.Log, PRs: f.PRs, Summary: f.Summary,
	})
	msg := relayMsg{From: task.ID, FromTitle: task.Title, Tool: "deployment_failure", Text: text, At: now,
		OnceID: "deployment-" + key}
	b := &s.relays
	b.mu.Lock()
	if !s.relayLocked(ctx) {
		b.mu.Unlock()
		return "", errors.New("the relay queue cannot be read")
	}
	if at, seen := b.st.DeploymentFailures[key]; seen && now.Sub(at) < 24*time.Hour {
		b.mu.Unlock()
		return "duplicate", nil
	}
	previousSeen, previousQueue := b.st.DeploymentFailures, b.st.Queue
	b.st.DeploymentFailures = maps.Clone(previousSeen)
	if b.st.DeploymentFailures == nil {
		b.st.DeploymentFailures = map[string]time.Time{}
	}
	for id, at := range b.st.DeploymentFailures {
		if now.Sub(at) >= 24*time.Hour {
			delete(b.st.DeploymentFailures, id)
		}
	}
	b.st.DeploymentFailures[key] = now
	// A new occurrence after the cooldown must have a new node delivery identity.
	msg.OnceID += "-" + now.Format("20060102T150405.000000000")
	msg.QueuedAt, msg.Depth = now, len(previousQueue[to])+1
	b.st.Queue = maps.Clone(previousQueue)
	b.st.Queue[to] = append(slices.Clone(previousQueue[to]), msg)
	if err := s.saveRelayLocked(); err != nil {
		b.st.DeploymentFailures, b.st.Queue = previousSeen, previousQueue
		b.mu.Unlock()
		return "", err
	}
	b.mu.Unlock()
	s.publish(ctx)
	s.drainIfIdle(ctx, s.directionMachine(ctx, cfg, to), to)
	return "queued", nil
}
