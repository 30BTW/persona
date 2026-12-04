package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Personal Agents (the club connector's club_agent_start / club_agent_send) as to-do external runs.
//
// A run handed to a personal Agent is followed on a Persona to-do as its external run (source "club_agent", run_id the
// session_key), so the to-do shows it as working and its supervisor is woken when the Agent replies (the run is done:
// review it) or stops on a confirmation (waiting). The connector's tools keep their arguments: Persona adds two optional
// ones (todo_id, todo_title) to the assistant's copy of the schema and takes them off before the connector sees the
// call. The connector does not push session state, so clubAgentRunLoop reads each followed session's latest turn.

const (
	clubAgentStartTool = "club_agent_start"
	clubAgentSendTool  = "club_agent_send"
	clubAgentReadTool  = "club_agent_read"
	clubAgentRunSource = "club_agent"
	// clubAgentNoTodo as todo_id: do not follow this run on any to-do.
	clubAgentNoTodo = "none"
)

// clubAgentPollEvery is how often followed personal Agent sessions are read; tests shorten it.
var clubAgentPollEvery = 30 * time.Second

// clubAgentObservation is one session's state as last read, for the two reads a reply inferred from the turn needs.
type clubAgentObservation struct {
	status assistantwire.TodoExternalRunStatus
	reply  string
}

// clubAgentRuns is the poller's memory: when each followed session's current stretch started and what was last seen.
type clubAgentRuns struct {
	mu      sync.Mutex
	started map[string]time.Time
	seen    map[string]clubAgentObservation
}

func (r *clubAgentRuns) init() {
	if r.started == nil {
		r.started, r.seen = map[string]time.Time{}, map[string]clubAgentObservation{}
	}
}

func isClubAgentWrite(name string) bool {
	return name == clubAgentStartTool || name == clubAgentSendTool
}

// clubAgentBinding is the optional to-do arguments of one club_agent_start / club_agent_send call.
type clubAgentBinding struct {
	todoID, todoTitle string
}

// takeClubAgentBinding takes todo_id and todo_title off a club write's arguments. Arguments that do not hold them, that
// are no object, or that repeat a field (which the gate refuses as they are) are passed on byte for byte.
func takeClubAgentBinding(name string, args json.RawMessage) (clubAgentBinding, json.RawMessage) {
	if !isClubAgentWrite(name) || len(args) == 0 || connector.HasRepeatedField(args) {
		return clubAgentBinding{}, args
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(args, &fields) != nil || fields == nil {
		return clubAgentBinding{}, args
	}
	rawID, hasID := fields["todo_id"]
	rawTitle, hasTitle := fields["todo_title"]
	if !hasID && !hasTitle {
		return clubAgentBinding{}, args
	}
	var b clubAgentBinding
	_ = json.Unmarshal(rawID, &b.todoID)
	_ = json.Unmarshal(rawTitle, &b.todoTitle)
	b.todoID, b.todoTitle = strings.TrimSpace(b.todoID), strings.TrimSpace(b.todoTitle)
	delete(fields, "todo_id")
	delete(fields, "todo_title")
	out, err := json.Marshal(fields)
	if err != nil {
		return clubAgentBinding{}, args
	}
	return b, out
}

// withClubAgentTodoArgs adds the optional to-do arguments to the club write tools in an assistant's tool list.
func withClubAgentTodoArgs(tools []proto.Tool) []proto.Tool {
	var extra map[string]json.RawMessage
	for i, t := range tools {
		if !isClubAgentWrite(t.Name) {
			continue
		}
		var schema map[string]json.RawMessage
		if json.Unmarshal(t.InputSchema, &schema) != nil || schema == nil {
			continue
		}
		var props map[string]json.RawMessage
		if raw := schema["properties"]; len(raw) > 0 && json.Unmarshal(raw, &props) != nil {
			continue
		}
		if props == nil {
			props = map[string]json.RawMessage{}
		}
		if extra == nil {
			if json.Unmarshal([]byte(prompts.RenderClubAgentTodoProperties()), &extra) != nil {
				return tools
			}
		}
		changed := false
		for k, v := range extra {
			if _, ok := props[k]; !ok {
				props[k], changed = v, true
			}
		}
		if !changed {
			continue
		}
		rawProps, err := json.Marshal(props)
		if err != nil {
			continue
		}
		schema["properties"] = rawProps
		out, err := json.Marshal(schema)
		if err != nil {
			continue
		}
		tools[i].InputSchema = out
	}
	return tools
}

// clubAgentStartedKey is the session_key a club_agent_start result names (the connector answers with a line and the
// new session as JSON).
func clubAgentStartedKey(res proto.ToolResult) string {
	for _, c := range res.Content {
		text := c.Text
		for i := strings.IndexByte(text, '{'); i >= 0; {
			var v struct {
				SessionKey string `json:"session_key"`
			}
			if json.NewDecoder(strings.NewReader(text[i:])).Decode(&v) == nil && strings.TrimSpace(v.SessionKey) != "" {
				return strings.TrimSpace(v.SessionKey)
			}
			next := strings.IndexByte(text[i+1:], '{')
			if next < 0 {
				break
			}
			i += next + 1
		}
	}
	return ""
}

// clubAgentRunOf is the open to-do that follows personal Agent session key.
func (s *Service) clubAgentRunOf(key string) (Todo, bool) {
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	for _, t := range s.todos.todos {
		if t.DoneAt == nil && t.ExternalRun != nil && t.ExternalRun.Source == clubAgentRunSource && string(t.ExternalRun.RunID) == key {
			return copyTodoLocked(t), true
		}
	}
	return Todo{}, false
}

// clubAgentTracked follows a club write that went through on a to-do and returns res with a line saying which. The tool's
// own result is never turned into a failure: a run Persona cannot follow is only logged.
func (s *Service) clubAgentTracked(ctx context.Context, session, name string, args json.RawMessage, b clubAgentBinding, res proto.ToolResult) proto.ToolResult {
	if res.IsError || b.todoID == clubAgentNoTodo || !s.externalRunSupervisionEnabled(ctx) {
		return res
	}
	var a struct {
		SessionKey string `json:"session_key"`
		Title      string `json:"title"`
		Text       string `json:"text"`
	}
	_ = json.Unmarshal(args, &a)
	key := strings.TrimSpace(a.SessionKey)
	if name == clubAgentStartTool {
		key = clubAgentStartedKey(res)
	}
	if key == "" {
		return res
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		s.logf("club agent %s: to-dos: %v", key, err)
		return res
	}
	var todo Todo
	created := false
	switch linked, ok := s.clubAgentRunOf(key); {
	case b.todoID != "":
		t, ok := s.todoNow(b.todoID)
		if !ok || t.DoneAt != nil {
			s.logf("club agent %s: no open to-do %s to follow it on", key, b.todoID)
			return res
		}
		todo = t
	case ok:
		todo = linked
	case name == clubAgentStartTool || b.todoTitle != "":
		title := firstNonEmpty(b.todoTitle, strings.TrimSpace(a.Title), firstLine(a.Text))
		if title == "" {
			return res
		}
		t, err := s.createTodo(ctx, clipRunesTo(title, 120), "", session, "")
		if err != nil {
			s.logf("club agent %s: open a to-do: %v", key, err)
			return res
		}
		todo, created = t, true
	default:
		return res // a send to a session no to-do follows, with no to-do asked for
	}
	s.ensureSupervisor(ctx, todo.ID)
	if err := s.startClubAgentRun(ctx, todo.ID, key); err != nil {
		s.logf("club agent %s: follow on to-do %s: %v", key, todo.ID, err)
		return res
	}
	res.Content = append(append([]proto.Content(nil), res.Content...), proto.Content{Type: "text",
		Text: prompts.RenderClubAgentTracked(prompts.ClubAgentTracked{TodoID: todo.ID, Title: todo.Title, Created: created})})
	return res
}

// startClubAgentRun marks session key running on to-do id: a new stretch of the run. A finished stretch of the same
// session, or another personal Agent session that finished, is unlinked first (a terminal run never moves back); a
// different external run that is still active is left alone.
func (s *Service) startClubAgentRun(ctx context.Context, id, key string) error {
	t, ok := s.todoNow(id)
	if !ok {
		return errors.New("the to-do is gone")
	}
	if cur := t.ExternalRun; cur != nil {
		same := cur.Source == clubAgentRunSource && string(cur.RunID) == key
		switch {
		case same && cur.Status == assistantwire.TodoExternalRunStatusRunning:
			s.noteClubAgentStretch(key, time.Now().UTC())
			return nil
		case externalRunTerminal(cur) && (same || cur.Source == clubAgentRunSource):
			if _, _, err := s.clearTodoExternalRun(ctx, id); err != nil {
				return err
			}
		case !same:
			return errTodoExternalRunLinked
		}
	}
	now := s.nextClubAgentRunAt(id)
	_, _, err := s.putTodoExternalRun(ctx, id, assistantwire.TodoExternalRun{
		Source: clubAgentRunSource, RunID: assistantwire.TodoExternalRunID(key),
		Status: assistantwire.TodoExternalRunStatusRunning, UpdatedAt: now,
	}, externalRunUpsert)
	if err == nil {
		s.noteClubAgentStretch(key, now)
	}
	return err
}

// nextClubAgentRunAt is now, at the store's precision and strictly after the to-do's run's last update.
func (s *Service) nextClubAgentRunAt(id string) time.Time {
	now := time.Now().UTC().Truncate(time.Microsecond)
	if t, ok := s.todoNow(id); ok && t.ExternalRun != nil && !now.After(t.ExternalRun.UpdatedAt) {
		now = t.ExternalRun.UpdatedAt.UTC().Truncate(time.Microsecond).Add(time.Microsecond)
	}
	return now
}

func (s *Service) noteClubAgentStretch(key string, at time.Time) {
	r := &s.clubAgents
	r.mu.Lock()
	defer r.mu.Unlock()
	r.init()
	r.started[key] = at
	delete(r.seen, key)
}

// clubAgentRunLoop reads the followed personal Agent sessions until ctx ends.
func (s *Service) clubAgentRunLoop(ctx context.Context) {
	t := time.NewTicker(clubAgentPollEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.pollClubAgentRuns(ctx)
		}
	}
}

// pollClubAgentRuns reads each followed session whose run is running or waiting and moves the run on.
func (s *Service) pollClubAgentRuns(ctx context.Context) {
	if s.ext == nil || !s.externalRunSupervisionEnabled(ctx) {
		return
	}
	type followed struct {
		id  string
		run assistantwire.TodoExternalRun
	}
	var runs []followed
	s.todos.mu.RLock()
	for id, t := range s.todos.todos {
		if t.DoneAt == nil && t.ExternalRun != nil && t.ExternalRun.Source == clubAgentRunSource && externalRunActive(t.ExternalRun) {
			runs = append(runs, followed{id, *t.ExternalRun})
		}
	}
	s.todos.mu.RUnlock()
	for _, f := range runs {
		if ctx.Err() != nil {
			return
		}
		s.pollClubAgentRun(ctx, f.id, f.run)
	}
}

func (s *Service) pollClubAgentRun(ctx context.Context, id string, run assistantwire.TodoExternalRun) {
	key := string(run.RunID)
	args, _ := json.Marshal(map[string]any{"session_key": key, "turns": 1})
	readCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	res, ok := s.ext.CallTool(readCtx, "", "", clubAgentReadTool, args, true)
	cancel()
	if !ok || res.IsError {
		return
	}
	r := &s.clubAgents
	r.mu.Lock()
	r.init()
	since, known := r.started[key]
	if !known {
		since = run.UpdatedAt // a manager that restarted: the stretch began no later than the run's last update
	}
	r.mu.Unlock()
	obs, explicit, ok := clubAgentObserve(res, since)
	if !ok {
		return
	}
	r.mu.Lock()
	last, seen := r.seen[key]
	r.seen[key] = obs
	r.mu.Unlock()
	if obs.status == run.Status {
		return
	}
	// A reply read off the turn may still be streaming: it counts once two reads in a row show the same text.
	if !explicit && obs.status == assistantwire.TodoExternalRunStatusDone && (!seen || last != obs) {
		return
	}
	next := assistantwire.TodoExternalRun{
		Source: clubAgentRunSource, RunID: run.RunID, Status: obs.status, UpdatedAt: s.nextClubAgentRunAt(id),
		Summary: clipRunesTo(oneLine(obs.reply), 300),
	}
	if _, _, err := s.putTodoExternalRun(ctx, id, next, externalRunUpdate); err != nil {
		s.logf("club agent %s: %s on to-do %s: %v", key, obs.status, id, err)
		return
	}
	if externalRunTerminal(&next) {
		r.mu.Lock()
		delete(r.started, key)
		delete(r.seen, key)
		r.mu.Unlock()
	}
}

// clubAgentObserve reads a club_agent_read result: the session's state when the connector says it (explicit), else
// what its latest turn shows (a reply after since is done; the owner's message, or none newer, is still running). A
// failed send is failed. false: nothing could be read.
func clubAgentObserve(res proto.ToolResult, since time.Time) (clubAgentObservation, bool, bool) {
	var text strings.Builder
	for _, c := range res.Content {
		text.WriteString(c.Text)
	}
	raw := text.String()
	i := strings.IndexByte(raw, '{')
	if i < 0 {
		return clubAgentObservation{}, false, false
	}
	var v struct {
		State    string `json:"state"`
		Messages []struct {
			Role   string `json:"role"`
			At     string `json:"at"`
			Text   string `json:"text"`
			Status string `json:"local_status"`
		} `json:"messages"`
	}
	if json.NewDecoder(bytes.NewReader([]byte(raw[i:]))).Decode(&v) != nil {
		return clubAgentObservation{}, false, false
	}
	var reply string
	if n := len(v.Messages); n > 0 && !strings.EqualFold(v.Messages[n-1].Role, "user") {
		reply = v.Messages[n-1].Text
	}
	switch strings.ToLower(strings.TrimSpace(v.State)) {
	case "running", "working", "busy":
		return clubAgentObservation{status: assistantwire.TodoExternalRunStatusRunning}, true, true
	case "waiting", "needs_confirmation", "awaiting_confirmation":
		return clubAgentObservation{status: assistantwire.TodoExternalRunStatusWaiting, reply: reply}, true, true
	case "idle", "done", "finished":
		return clubAgentObservation{status: assistantwire.TodoExternalRunStatusDone, reply: reply}, true, true
	case "failed", "error":
		return clubAgentObservation{status: assistantwire.TodoExternalRunStatusFailed, reply: reply}, true, true
	}
	n := len(v.Messages)
	if n == 0 {
		return clubAgentObservation{status: assistantwire.TodoExternalRunStatusRunning}, false, true
	}
	m := v.Messages[n-1]
	if strings.EqualFold(m.Role, "user") {
		if strings.EqualFold(m.Status, "failed") {
			return clubAgentObservation{status: assistantwire.TodoExternalRunStatusFailed}, false, true
		}
		return clubAgentObservation{status: assistantwire.TodoExternalRunStatusRunning}, false, true
	}
	if strings.TrimSpace(m.Text) == "" {
		return clubAgentObservation{status: assistantwire.TodoExternalRunStatusRunning}, false, true
	}
	// The reply must be newer than the stretch: an earlier answer read before the new message shows is not it. The
	// connector gives seconds, so the stretch's second counts.
	if at, err := time.Parse(time.RFC3339Nano, m.At); err == nil && at.Before(since.Truncate(time.Second)) {
		return clubAgentObservation{status: assistantwire.TodoExternalRunStatusRunning}, false, true
	}
	return clubAgentObservation{status: assistantwire.TodoExternalRunStatusDone, reply: m.Text}, false, true
}
