package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
)

const (
	todoCategoryQueueLimit = 64
	todoCategoryTimeout    = 20 * time.Second
)

type todoCategoryJob struct {
	id      string
	attempt string
	cfg     *todoCategorySettings
	signals todoCategorySignals
}

// Queue at most one pending input per to-do, with a single worker per manager. Bursts beyond the queue's capacity
// leave items uncategorized until their next meaningful edit. Automatic matching never waits for a model.
func (s *Service) queueTodoCategoryLocked(ctx context.Context, id string, cfg *todoCategorySettings, signals todoCategorySignals, replacedAssignment bool) error {
	if !cfg.Catalog().UseAI || !cfg.Catalog().Enabled {
		return nil
	}
	active := false
	for _, category := range cfg.Catalog().Categories {
		if !category.Paused {
			active = true
			break
		}
	}
	if !active {
		return nil
	}
	b := &s.categories
	index := slices.IndexFunc(b.pending, func(pending todoCategoryJob) bool { return pending.id == id })
	if index < 0 && !replacedAssignment && b.running != nil && b.running.id == id && b.running.cfg == cfg && b.running.signals.Equal(signals) {
		return nil
	}
	if index < 0 && len(b.pending) >= todoCategoryQueueLimit {
		return nil
	}
	job := todoCategoryJob{id: id, cfg: cfg, signals: signals}
	if st, ok := s.store().(todoCategoryStore); ok {
		job.attempt = randomHex(8)
		staged, err := st.StageTodoCategoryAI(ctx, id, job.attempt)
		if err != nil || !staged {
			return err
		}
	}
	switch {
	case index >= 0:
		b.pending[index] = job
	case b.running == nil:
		b.running = &job
		go s.runTodoCategoryQueue(s.runCtx(), job)
	default:
		b.pending = append(b.pending, job)
	}
	return nil
}

func (s *Service) runTodoCategoryQueue(ctx context.Context, job todoCategoryJob) {
	b := &s.categories
	for {
		s.runTodoCategoryJob(ctx, job)
		b.mu.Lock()
		if len(b.pending) == 0 || ctx.Err() != nil {
			b.pending = nil
			b.running = nil
			b.mu.Unlock()
			return
		}
		next := b.pending[0]
		b.pending[0] = todoCategoryJob{}
		b.pending = b.pending[1:]
		b.running = &next
		job = next
		b.mu.Unlock()
	}
}

func (s *Service) runTodoCategoryJob(ctx context.Context, job todoCategoryJob) {
	ctx, cancel := context.WithTimeout(db.Background(ctx), todoCategoryTimeout)
	defer cancel()
	b := &s.categories
	st, _ := s.store().(todoCategoryStore)
	if !s.todoCategoryJobCurrent(ctx, job, st) {
		return
	}
	classify := b.classify
	if classify == nil {
		classify = s.askTodoCategoryModel
	}
	id := classify(ctx, job)
	category, ok := job.cfg.Category(id)
	if !ok || category.Paused || ctx.Err() != nil {
		return
	}
	if st != nil {
		if !s.todoCategoryJobCurrent(ctx, job, st) {
			return
		}
		ctx, cancel := context.WithTimeout(ctx, todoCategoryStoreWait)
		defer cancel()
		changed, err := st.FinishTodoCategoryAI(ctx, job.id, job.attempt, id, job.cfg.Catalog().Revision)
		if err != nil {
			s.logf("todo categories: cannot save classification: %v", err)
		} else if changed {
			s.todoCategoriesChanged()
		}
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.todoCategoryJobMatches(ctx, job, s.todoCategoryRowsLocked) {
		return
	}
	if err := s.setTodoCategoryLocked(ctx, job.id, assistantwire.TodoCategoryAssignment{
		CategoryID: id, CategorySource: assistantwire.TodoCategoryByAI,
	}); err != nil {
		s.logf("todo categories: cannot save classification: %v", err)
	}
}

func (s *Service) todoCategoryJobCurrent(ctx context.Context, job todoCategoryJob, st todoCategoryStore) bool {
	if st != nil {
		return s.todoCategoryJobMatches(ctx, job, st.TodoCategoryAssignments)
	}
	s.categories.mu.Lock()
	defer s.categories.mu.Unlock()
	return s.todoCategoryJobMatches(ctx, job, s.todoCategoryRowsLocked)
}

func (s *Service) todoCategoryJobMatches(ctx context.Context, job todoCategoryJob,
	read func(context.Context, []string) (map[string]assistantwire.TodoCategoryAssignment, error),
) bool {
	if ctx.Err() != nil || s.categories.settings.Load() != job.cfg {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, todoCategoryStoreWait)
	defer cancel()
	todo, ok := s.todoNow(job.id)
	if !ok {
		return false
	}
	rows, err := read(ctx, []string{job.id})
	if err != nil || rows[job.id].CategorySource != "" {
		return false
	}
	signals, err := s.todoCategorySignals(ctx, todo)
	return err == nil && job.signals.Equal(signals)
}

func (s *Service) askTodoCategoryModel(ctx context.Context, job todoCategoryJob) assistantwire.TodoCategoryID {
	type modelCategory struct {
		ID   assistantwire.TodoCategoryID `json:"id"`
		Name string                       `json:"name"`
		Hint string                       `json:"hint,omitempty"`
	}
	// The opt-in classifier gets the title and user-supplied category hints. Notes, links, and source contents
	// are unnecessary, and it receives no tools or ability to change a to-do.
	input := struct {
		Title      string          `json:"title"`
		Categories []modelCategory `json:"categories"`
	}{Title: clipRunesTo(job.signals.Title(), 240)}
	for _, category := range job.cfg.Catalog().Categories {
		if !category.Paused {
			input.Categories = append(input.Categories, modelCategory{ID: category.ID, Name: category.Name, Hint: category.Hint})
		}
	}
	raw, _ := json.Marshal(input)
	var answer struct {
		CategoryID assistantwire.TodoCategoryID `json:"category_id"`
	}
	req := ai.Request{System: prompts.RenderTodoCategory(), Messages: []ai.Message{{Role: ai.RoleUser, Content: string(raw)}},
		MaxTokens: 80, DisableThinking: true, BoundOutput: true}
	err := s.models().PurposeModel(purposeTriage).JSONRequest(ctx, req, &answer)
	if modelUnconfigured(err) {
		answer.CategoryID = ""
		err = s.models().PurposeModel("kb").JSONRequest(ctx, req, &answer)
	}
	if err != nil {
		return ""
	}
	return answer.CategoryID
}
