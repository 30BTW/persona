package needsyoutest

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// PipelineStore is an in-memory role_pipeline store for the U8 test world: it persists pipeline documents so both
// the to-do list and the direction tree hydrate them through projectRolePipelines. The zero value is ready to use.
type PipelineStore struct {
	mu    sync.Mutex
	docs  map[string][]byte
	revs  map[string]int64
	times map[string]time.Time
}

// PutPipeline stores p for to-do id at at, replacing any earlier document.
func (s *PipelineStore) PutPipeline(id string, p *assistantwire.RolePipeline, at time.Time) {
	raw, err := json.Marshal(p)
	if err != nil {
		panic(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.docs == nil {
		s.docs, s.revs, s.times = map[string][]byte{}, map[string]int64{}, map[string]time.Time{}
	}
	s.docs[id] = raw
	s.revs[id]++
	s.times[id] = at
}

func (s *PipelineStore) TodoRolePipeline(_ context.Context, id string) (*db.TodoRolePipelineRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, ok := s.docs[id]
	if !ok {
		return nil, db.ErrTodoRolePipelineNotFound
	}
	return &db.TodoRolePipelineRow{TodoID: id, Pipeline: raw, Revision: s.revs[id], UpdatedAt: s.times[id]}, nil
}

func (s *PipelineStore) TodoRolePipelines(_ context.Context, ids []string) ([]*db.TodoRolePipelineRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*db.TodoRolePipelineRow, 0, len(ids))
	for _, id := range ids {
		if raw, ok := s.docs[id]; ok {
			out = append(out, &db.TodoRolePipelineRow{TodoID: id, Pipeline: raw, Revision: s.revs[id], UpdatedAt: s.times[id]})
		}
	}
	return out, nil
}

func (s *PipelineStore) PutTodoRolePipeline(_ context.Context, id string, pipeline json.RawMessage, expected int64, at time.Time) (*db.TodoRolePipelineRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.docs == nil {
		s.docs, s.revs, s.times = map[string][]byte{}, map[string]int64{}, map[string]time.Time{}
	}
	if s.revs[id] != expected {
		return nil, db.ErrTodoRolePipelineConflict
	}
	s.revs[id]++
	s.docs[id] = append([]byte(nil), pipeline...)
	s.times[id] = at
	return &db.TodoRolePipelineRow{TodoID: id, Pipeline: pipeline, Revision: s.revs[id], UpdatedAt: at}, nil
}

func (s *PipelineStore) DeleteTodoRolePipeline(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.docs, id)
	delete(s.revs, id)
	delete(s.times, id)
	return nil
}
