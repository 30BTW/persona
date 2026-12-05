package assistant

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/todocategory"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

const todoCategoryStoreWait = 350 * time.Millisecond

var (
	errTodoCategoriesUnavailable = errors.New("to-do categories are unavailable")
	errTodoCategoriesStale       = errors.New("categories changed while you were editing")
	errTodoCategoryUnknown       = errors.New("category no longer exists")
	errTodoCategoryRuleGone      = errors.New("the suggested rule no longer matches this to-do")
)

type todoCategoryStore interface {
	TodoCategoryAssignments(context.Context, []string) (map[string]assistantwire.TodoCategoryAssignment, error)
	SetTodoCategory(context.Context, string, assistantwire.TodoCategoryAssignment) (bool, error)
	StageTodoCategoryAI(context.Context, string, string) (bool, error)
	FinishTodoCategoryAI(context.Context, string, string, assistantwire.TodoCategoryID, int64) (bool, error)
}

var _ todoCategoryStore = (*db.DB)(nil)

// The deterministic rule engine moved to internal/assistant/todocategory (PR-D2 Orca B1 root-line ratchet).
// These aliases and thin wrappers keep the root category book, routes and existing tests on their old names.
type (
	todoCategorySettings     = todocategory.Settings
	todoCategorySignals      = todocategory.Signals
	compiledTodoCategoryRule = todocategory.CompiledRule
)

func compileTodoCategorySettings(in assistantwire.TodoCategorySettings) (todoCategorySettings, error) {
	return todocategory.Compile(in)
}

func newTodoCategorySignals(title, project, source string, repositories []string, fromInbox bool) todoCategorySignals {
	return todocategory.NewSignals(title, project, source, repositories, fromInbox)
}

// todoCategoryBook serializes foreground category writes separately from execution and supervision. Inference and
// durable AI result writes run outside mu.
// In-memory assignments are for storeless services only, as with the to-do ledger itself.
type todoCategoryBook struct {
	mu          sync.Mutex
	settings    atomic.Pointer[todoCategorySettings]
	assignments map[string]assistantwire.TodoCategoryAssignment
	pending     []todoCategoryJob
	running     *todoCategoryJob
	classify    func(context.Context, todoCategoryJob) assistantwire.TodoCategoryID // test override, installed before use
}

func (s *Service) todoCategorySettingsLocked(ctx context.Context) (*todoCategorySettings, error) {
	b := &s.categories
	if cfg := b.settings.Load(); cfg != nil {
		return cfg, nil
	}
	var raw assistantwire.TodoCategorySettings
	if st := s.store(); st != nil {
		if _, err := st.Setting(ctx, db.TodoCategorySettingsKey, &raw); err != nil {
			return nil, err
		}
	}
	cfg, err := compileTodoCategorySettings(raw)
	if err != nil {
		return nil, err
	}
	b.settings.Store(&cfg)
	return &cfg, nil
}

func (s *Service) readTodoCategorySettings(ctx context.Context) (assistantwire.TodoCategorySettings, error) {
	if cfg := s.categories.settings.Load(); cfg != nil {
		return cfg.Catalog(), nil
	}
	s.categories.mu.Lock()
	defer s.categories.mu.Unlock()
	cfg, err := s.todoCategorySettingsLocked(ctx)
	if err != nil {
		return assistantwire.TodoCategorySettings{}, err
	}
	return cfg.Catalog(), nil
}

func (s *Service) saveTodoCategorySettingsLocked(ctx context.Context, next assistantwire.TodoCategorySettings) (assistantwire.TodoCategorySettings, error) {
	current, err := s.todoCategorySettingsLocked(ctx)
	if err != nil {
		return assistantwire.TodoCategorySettings{}, errTodoCategoriesUnavailable
	}
	if next.Revision != current.Catalog().Revision {
		return assistantwire.TodoCategorySettings{}, errTodoCategoriesStale
	}
	next.Categories = slices.Clone(next.Categories)
	for i := range next.Categories {
		category := &next.Categories[i]
		if category.ID == "" {
			category.ID = assistantwire.TodoCategoryID("cat_" + randomHex(8))
		} else if _, ok := current.Category(category.ID); !ok {
			return assistantwire.TodoCategorySettings{}, errTodoCategoryUnknown
		}
	}
	next.Revision++
	cfg, err := compileTodoCategorySettings(next)
	if err != nil {
		return assistantwire.TodoCategorySettings{}, err
	}
	if st := s.store(); st != nil {
		if err := st.PutSetting(ctx, db.TodoCategorySettingsKey, cfg.Catalog()); err != nil {
			return assistantwire.TodoCategorySettings{}, errTodoCategoriesUnavailable
		}
	}
	s.categories.settings.Store(&cfg)
	s.categories.pending = nil // old revisions no longer describe this catalog
	s.todoCategoriesChanged()
	return cfg.Catalog(), nil
}

func (s *Service) todoCategoryRowsLocked(ctx context.Context, ids []string) (map[string]assistantwire.TodoCategoryAssignment, error) {
	if st, ok := s.store().(todoCategoryStore); ok {
		return st.TodoCategoryAssignments(ctx, ids)
	}
	out := make(map[string]assistantwire.TodoCategoryAssignment)
	for _, id := range ids {
		if a, ok := s.categories.assignments[id]; ok {
			out[id] = a
		}
	}
	return out, nil
}

func (s *Service) setTodoCategoryLocked(ctx context.Context, id string, a assistantwire.TodoCategoryAssignment) error {
	var changed bool
	if st, ok := s.store().(todoCategoryStore); ok {
		updated, err := st.SetTodoCategory(ctx, id, a)
		if err != nil {
			return err
		}
		changed = updated
	} else {
		b := &s.categories
		old := b.assignments[id]
		if old == a || old.CategorySource == assistantwire.TodoCategoryManual && a.CategorySource != assistantwire.TodoCategoryManual {
			return nil
		}
		if a.CategorySource == "" {
			delete(b.assignments, id)
		} else {
			if b.assignments == nil {
				b.assignments = make(map[string]assistantwire.TodoCategoryAssignment)
			}
			b.assignments[id] = a
		}
		changed = true
	}
	if changed {
		s.todoCategoriesChanged()
	}
	return nil
}

// Read assignments in one query for the requested list window. Category storage cannot take the base to-do API down.
func (s *Service) todoCategoryProjection(ctx context.Context, ids []string) (map[string]assistantwire.TodoCategoryAssignment, bool) {
	if len(ids) == 0 {
		return nil, true
	}
	ctx, cancel := context.WithTimeout(ctx, todoCategoryStoreWait)
	defer cancel()
	s.categories.mu.Lock()
	defer s.categories.mu.Unlock()
	cfg, err := s.todoCategorySettingsLocked(ctx)
	if err != nil || cfg.Catalog().Revision == 0 {
		return nil, err == nil
	}
	rows, err := s.todoCategoryRowsLocked(ctx, ids)
	if err != nil {
		s.logf("todo categories: cannot read assignments: %v", err)
		return nil, false
	}
	for id, a := range rows {
		if _, ok := cfg.Category(a.CategoryID); ok {
			continue
		}
		if a.CategorySource == assistantwire.TodoCategoryManual {
			// Removing the category preserves the user's lock, even without a displayed assignment.
			a.CategoryID = ""
			rows[id] = a
		} else {
			delete(rows, id)
		}
	}
	return rows, true
}

func (s *Service) decorateTodoCategories(ctx context.Context, rows []listedTodo) bool {
	if cfg := s.categories.settings.Load(); cfg != nil && cfg.Catalog().Revision == 0 {
		return true
	}
	ids := make([]string, len(rows))
	for i := range rows {
		ids[i] = rows[i].ID
	}
	assignments, ok := s.todoCategoryProjection(ctx, ids)
	for i := range rows {
		rows[i].TodoCategoryAssignment = assignments[rows[i].ID]
	}
	return ok
}

func (s *Service) decorateTodoCategory(ctx context.Context, todo *Todo) {
	assignments, _ := s.todoCategoryProjection(ctx, []string{todo.ID})
	todo.TodoCategoryAssignment = assignments[todo.ID]
}

func (s *Service) forgetLocalTodoCategory(id string) {
	if _, durable := s.store().(todoCategoryStore); !durable {
		s.categories.mu.Lock()
		delete(s.categories.assignments, id)
		s.categories.mu.Unlock()
	}
}

func (s *Service) todoCategorySignals(ctx context.Context, t Todo) (todoCategorySignals, error) {
	source := "manual"
	fromInbox := false
	var repositories []string
	if t.Source != nil || t.Origin != "" {
		source = "chat"
	}
	if t.InboxItem != "" {
		source, fromInbox = "inbox", true
		item, ok := s.workbenchItem(t.InboxItem)
		if !ok {
			var err error
			item, ok, err = s.storedInboxItem(ctx, t.InboxItem)
			if err != nil {
				return newTodoCategorySignals(t.Title, t.Project, source, repositories, fromInbox), err
			}
		}
		if ok && item.Source == "github" {
			source = "github"
			if inboxItemNumber(&item) != 0 {
				repo, _, _ := strings.Cut(item.Connector.Thread, "#")
				identity, err := repository.ParseReference("https://github.com/" + strings.TrimSpace(repo))
				if err == nil {
					repositories = append(repositories, identity.CanonicalURL)
				}
			}
		}
	}
	if store, ok := s.store().(todoRepositoryStore); ok {
		set, err := store.TodoRepositories(ctx, t.ID)
		if err != nil {
			return newTodoCategorySignals(t.Title, t.Project, source, repositories, fromInbox), err
		}
		for _, repo := range set.Repositories {
			if url := repo.SourceSnapshot.Identity.CanonicalURL; url != "" {
				repositories = append(repositories, url)
			}
		}
	}
	slices.Sort(repositories)
	repositories = slices.Compact(repositories)
	return newTodoCategorySignals(t.Title, t.Project, source, repositories, fromInbox), nil
}

// categoryAfterTodoWrite runs the cheap tier after a committed change and outside the to-do writer. Classification is
// an independent, best-effort write. Neither storage failure nor an unavailable model changes the underlying task.
func (s *Service) categoryAfterTodoWrite(ctx context.Context, id string) {
	if cfg := s.categories.settings.Load(); cfg != nil && (!cfg.Catalog().Enabled || len(cfg.Catalog().Categories) == 0) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, todoCategoryStoreWait)
	defer cancel()
	b := &s.categories
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := s.classifyTodoByRuleLocked(ctx, id); err != nil && !errors.Is(err, db.ErrTodoNotFound) {
		s.logf("todo categories: rule classification: %v", err)
	}
}

func (s *Service) classifyTodoByRuleLocked(ctx context.Context, id string) error {
	cfg, err := s.todoCategorySettingsLocked(ctx)
	if err != nil || !cfg.Catalog().Enabled || len(cfg.Catalog().Categories) == 0 {
		return err
	}
	todo, ok := s.todoNow(id)
	if !ok || todo.isConcern() {
		return nil
	}
	rows, err := s.todoCategoryRowsLocked(ctx, []string{id})
	assignment := rows[id]
	if err != nil || assignment.CategorySource == assistantwire.TodoCategoryManual {
		return err
	}
	if category, ok := cfg.Category(assignment.CategoryID); ok && category.Paused {
		return nil
	}
	signals, err := s.todoCategorySignals(ctx, todo)
	if err != nil {
		return err
	}
	if category := cfg.RuleMatch(signals); category != "" {
		return s.setTodoCategoryLocked(ctx, id, assistantwire.TodoCategoryAssignment{
			CategoryID: category, CategorySource: assistantwire.TodoCategoryByRule,
		})
	}
	replacedAssignment := assignment.CategorySource != ""
	if replacedAssignment {
		if err := s.setTodoCategoryLocked(ctx, id, assistantwire.TodoCategoryAssignment{}); err != nil {
			return err
		}
	}
	if cfg.Catalog().UseAI {
		return s.queueTodoCategoryLocked(ctx, id, cfg, signals, replacedAssignment)
	}
	return nil
}
