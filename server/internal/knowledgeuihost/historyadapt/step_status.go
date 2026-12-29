package historyadapt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/localpath"
)

// Edit only the source's stop and pause fields in the status file used
// by the existing resume tool. Preserve the other sources and counters.
func sourceStatus(data string) (map[string]map[string]json.RawMessage, error) {
	all := map[string]map[string]json.RawMessage{}
	b, err := os.ReadFile(filepath.Join(data, "history", "status.json"))
	if errors.Is(err, os.ErrNotExist) {
		return all, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &all); err != nil {
		return nil, err
	}
	return all, nil
}

func (s *boundSource) loadPause(data string) error {
	all, err := sourceStatus(data)
	if err != nil {
		return err
	}
	fields := all[s.config.Name]
	switch string(fields["state"]) {
	case `"stopped"`:
		s.view.State = history.HistoryPaused
	case `"paused"`:
		if until := fields["until"]; len(until) > 0 {
			if err := json.Unmarshal(until, &s.until); err != nil {
				return err
			}
			s.view.State = history.HistoryPaused
		}
	}
	return nil
}

func (s *boundSource) paused(now time.Time) bool {
	if s.view.State != history.HistoryPaused {
		return false
	}
	if s.until.IsZero() || now.Before(s.until) {
		return true
	}
	s.view.State = ""
	return false
}

func (s *boundSource) sourceCommit(revision uint64) assistantwire.KBHistoryCommit {
	return assistantwire.KBHistoryCommit{Read: history.KBHistoryRead{Source: s.config.Name}, Revision: revision, Owner: s.owner, Media: s.media, Fence: s.fence}
}

func (r *stepRound) pauseSource(ctx context.Context, s *boundSource, c *boundChat, v stepPage, wake, now time.Time) error {
	if v.Stop && !wake.IsZero() {
		return errStep
	}
	if err := r.current(ctx, s); err != nil {
		return err
	}
	code := v.Reason
	if v.Stop {
		code = "source_stop"
	}
	if code == "" {
		code = "pace"
	}
	page := s.sourceCommit(r.revision)
	page.SaveSource = func() error {
		all, err := sourceStatus(r.assets.DataDir())
		if err != nil {
			return err
		}
		fields := all[s.config.Name]
		if fields == nil {
			fields = map[string]json.RawMessage{}
			all[s.config.Name] = fields
		}
		if c != nil {
			prev, _, err := r.assets.HistoryState(c.id)
			if err != nil || !reflect.DeepEqual(prev, c.previous) {
				return history.ErrHistoryNotApproved
			}
		}
		if wake.IsZero() {
			fields["state"] = json.RawMessage(`"stopped"`)
			delete(fields, "until")
			fields["last_stop"], err = json.Marshal(map[string]any{"at": now.UTC(), "code": code})
		} else {
			fields["state"] = json.RawMessage(`"paused"`)
			fields["until"], err = json.Marshal(wake.UTC())
		}
		if err != nil {
			return err
		}
		b, err := json.Marshal(all)
		if err != nil {
			return err
		}
		if err := localpath.WriteAtomic(filepath.Join(r.assets.DataDir(), "history", "status.json"), bytes.NewReader(b)); err != nil {
			return err
		}
		if c == nil {
			return nil
		}
		st := c.checkpoint().Next
		st.State, st.LastError, st.UpdatedAt = history.HistoryPaused, code, now.UTC()
		return r.assets.PutHistoryState(c.id, st)
	}
	if err := r.assets.CommitPage(ctx, page); err != nil {
		return err
	}
	s.view.State, s.until = history.HistoryPaused, wake
	r.pending = nil
	if c != nil {
		return r.load(c, c.view.Before)
	}
	return nil
}

// Resume may already have released a deferred chat at the approval
// timestamp. Mark that chat and any errors left for explicit requeue.
// The next result clears only its own marker by checkpoint comparison.
func (r *stepRound) requeue(ctx context.Context, s *boundSource) error {
	page := s.sourceCommit(r.revision)
	page.SaveSource = func() error {
		for _, c := range s.chats {
			if slices.Contains(s.view.Settings.DeferChats, c.view.Ref) {
				continue
			}
			st := c.previous
			released := st.State == history.HistoryRunning && st.UpdatedAt.Equal(s.view.ApprovedAt) && st.Deferred > 0
			if !released && !c.view.Requeue && st.State != history.HistoryDeferred && st.State != history.HistoryError {
				continue
			}
			old, _, err := r.assets.HistoryState(c.id)
			if err != nil || !reflect.DeepEqual(old, st) {
				return history.ErrHistoryNotApproved
			}
			if st.DeferredReason == "visibility_excluded" {
				st.Cursor, st.Positions, st.Filter = "", nil, &history.AnchorFilterState{}
			}
			clearStepRetry(&st)
			st.State, st.DeferredReason, st.DeferredFill = history.HistoryRunning, "requeued", ""
			st.UpdatedAt = s.view.ApprovedAt
			if err := r.assets.PutHistoryState(c.id, st); err != nil {
				return err
			}
		}
		return nil
	}
	return r.assets.CommitPage(ctx, page)
}
