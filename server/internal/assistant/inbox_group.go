package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Inbox events (#1680, docs/assistant/inbox.md "Event grouping"). A connector that declares group hands a conversation's new messages
// over as a batch (InboxThing.Group) instead of an item. The hub asks the model which events — inbox items of that
// conversation — the messages belong to: it reads the events (the events tool, its own) and the conversation (the
// connector's tools, group.tool through the hub), at most groupCalls calls, and answers with a title, a summary and a tier for every
// event it touches. The connector writes each event (group.append: one event a call, its meta in and out; the hub never
// reads meta) and the hub stores what comes back with the model's words, triaged_by "model". When the model can't (not
// set up, held, failing, too slow, or an answer that does not hold up) the connector groups the batch by structure
// itself (group.fallback). Newly opened events get its title and rule tier. Appends preserve the event's wording
// and use the tier rules of source.Grouping.Put.

const (
	groupCalls       = 4 // call allowances per batch (tools and a possible correction)
	groupConcurrency = 4 // batches related at once (the others wait for the next round)
	groupAttempts    = 3 // tries of one event's append
)

// Bounds, variables for tests.
var (
	groupTimeout     = 2 * time.Minute  // the model's part of one batch, its tool calls included
	groupStepTimeout = 45 * time.Second // one model call
	groupCallTimeout = 30 * time.Second // one call to the connector (a tool, the fallback, an append)
	groupRetryWait   = time.Second      // before an append is tried again (doubling)
)

type InboxGroup = assistantwire.InboxGroup

// inboxGrouping is the batches being related: one conversation at a time (two batches of one conversation would
// write the same event's meta over each other), a batch handed again meanwhile is left alone.
type inboxGrouping struct {
	mu      sync.Mutex
	running map[string]string // connector id + thread → the batch being related
	why     map[string]string // connector id → why its last batch went by rules ("" by the model): logged on change
	wg      sync.WaitGroup
}

var undeclaredGroups sync.Map

// relateBatches starts relating c's batches (things with Group) in the background and returns its other things.
// Batches past groupConcurrency, and those of a conversation being related, wait for the next round: the connector
// hands them again until each of their messages is in an event.
func (s *Service) relateBatches(ctx context.Context, c assistantwire.InboxSource, things []connector.InboxThing) []connector.InboxThing {
	rest, batches := inboxreconcile.PartitionGroupBatches(things)
	if len(batches) == 0 {
		return rest
	}
	if !c.Group {
		if _, logged := undeclaredGroups.LoadOrStore(c.ID, true); !logged {
			s.logf("inbox: %s: hands batches to relate but does not declare group: they are dropped", c.ID)
		}
		return rest
	}
	ctx = context.WithoutCancel(ctx) // the round (a pull to refresh) does not wait for them
	gr := &s.inbox.grouping
	for _, t := range batches {
		if t.Thread == "" || t.Group.Batch == "" || len(t.Group.New) == 0 {
			continue
		}
		key := c.ID + "\x00" + t.Thread
		gr.mu.Lock()
		if gr.running == nil {
			gr.running = map[string]string{}
		}
		if _, busy := gr.running[key]; busy || len(gr.running) >= groupConcurrency {
			gr.mu.Unlock()
			continue
		}
		gr.running[key] = t.Group.Batch
		gr.wg.Add(1)
		gr.mu.Unlock()
		go func() {
			defer func() {
				gr.mu.Lock()
				delete(gr.running, key)
				gr.mu.Unlock()
				gr.wg.Done()
			}()
			s.relateBatch(ctx, c, t)
		}()
	}
	return rest
}

// groupEvent is an event as the events tool lists it, and as the model's answer may name it.
type groupEvent struct {
	ID      string          `json:"id"`
	Title   string          `json:"title"`
	Summary string          `json:"summary,omitempty"`
	Tier    string          `json:"tier,omitempty"`
	Version string          `json:"version"`
	Done    bool            `json:"done"`
	Meta    json.RawMessage `json:"meta"`
}

// relateBatch relates one batch: by the model, else by the connector's fallback; then has each event written.
func (s *Service) relateBatch(ctx context.Context, c assistantwire.InboxSource, t connector.InboxThing) {
	fullCfg, allowed := s.inboxVisibilityBatchAllowed(ctx, c.ID, t)
	if !allowed {
		s.noteGroupWhy(c.ID, "chat visibility or its configuration withheld this batch before any model or connector read")
		return
	}
	events := s.groupEvents(c.ID, t.Thread, "", fullCfg.Visibility)
	plan, why := (*source.GroupPlan)(nil), "grouping by the model is switched off in Settings › Models"
	scoped, off := s.externalGroupingConfigured(ctx, c, t), s.models().PurposeDisabled(ctx, assistantwire.PurposeInboxTriageGroup)
	if scoped {
		why = "scoped external routing uses structural grouping"
	} else if !off {
		plan, why = s.askGroup(ctx, c, t, events)
	}
	if plan == nil {
		var err error
		plan, err = s.fallbackGroup(ctx, c, t, events)
		if (scoped || off) && errors.Is(err, errNoFallback) { // no model to wait for: the batch is one event
			plan = source.RulePlan(nil, source.Plan("", t.Group.New...).Worded(t.Title, "", ""))
			err = nil
		}
		if err != nil {
			if errors.Is(err, errNoFallback) { // the batch waits for the model, as an inbox item without a fallback does
				s.noteGroupWhy(c.ID, why+"; no fallback: waiting for the model")
				return
			}
			s.logf("inbox: %s: batch %s: not related (%s), and its fallback failed: %v", c.ID, t.Group.Batch, why, err)
			return
		}
	}
	s.noteGroupWhy(c.ID, why)
	s.inbox.pace.Related(c.ID, t.Thread, t.Last, !s.writeGroup(ctx, c, t, plan) && why == "") // the model read t once its events are written
}

// errNoFallback: the connector has no group.fallback (it answered an unknown method).
var errNoFallback = errors.New("no group.fallback")

// unsupported says whether a connector answered that it has no such method.
func unsupported(err error) bool { return callerror.Unsupported(err) }

// noteGroupWhy logs when a connector's batches start going by rules (or why changes), and when the model is back.
func (s *Service) noteGroupWhy(id, why string) {
	gr := &s.inbox.grouping
	gr.mu.Lock()
	if gr.why == nil {
		gr.why = map[string]string{}
	}
	prev, seen := gr.why[id]
	gr.why[id] = why
	gr.mu.Unlock()
	switch {
	case why != "" && why != prev:
		s.logf("inbox: %s: relating by the connector's rules: %s", id, why)
	case why == "" && seen && prev != "":
		s.logf("inbox: %s: relating by the model again", id)
	}
}

// groupEvents are the conversation's events as the model and the connector are given them.
func (s *Service) groupEvents(connectorID, thread, query string, visibility *assistantwire.InboxVisibilityConfig) []groupEvent {
	items := s.inbox.sources.GroupEvents(connectorID, thread, query, visibility)
	out := make([]groupEvent, 0, len(items))
	for i := range items {
		it := &items[i]
		out = append(out, groupEvent{ID: it.ID, Title: it.Title, Summary: it.Summary, Tier: it.Tier, Version: record.VersionOf(it), Done: it.DoneAt != nil, Meta: it.Meta})
	}
	return out
}

type groupAssign struct {
	Message string `json:"message"`
	Event   string `json:"event"`
}
type groupEventDesc struct {
	Event        string `json:"event"`
	Title        string `json:"title"`
	Summary      string `json:"summary"`
	Tier         string `json:"tier"`
	ResponseTier string `json:"response_tier"`
	Reason       string `json:"reason"`
	Urgent       bool   `json:"urgent"`
	Reopen       *bool  `json:"reopen"`
	Continues    string `json:"continues"`
	Settled      any    `json:"settled"` // "replied" | "over"; anything else (false, null…) is ignored
}

// groupAnswer is one model reply: a tool call, or the answer.
type groupAnswer struct {
	Tool   string           `json:"tool"`
	Args   json.RawMessage  `json:"args"`
	Assign []groupAssign    `json:"assign"`
	Events []groupEventDesc `json:"events"`
}

// askGroup has the model relate the batch, calling tools at most groupCalls times, within groupTimeout. One invalid
// answer is handed back for correction, consuming one of those call allowances without adding a tool call. nil and why
// when the model can't or its answer still does not hold up (the fallback then groups it).
func (s *Service) askGroup(ctx context.Context, c assistantwire.InboxSource, t connector.InboxThing, events []groupEvent) (*source.GroupPlan, string) {
	ctx, cancel := context.WithTimeout(ctx, groupTimeout)
	defer cancel()
	rules := strings.TrimSpace(t.Rules)
	if rules == "" {
		rules = s.inboxConfig(ctx).Rules
	}
	hello := s.hello(ctx)
	system := prompts.RenderInboxGroup(prompts.InboxGroup{Owner: hello.Owner, Aliases: s.settings(ctx).OwnerAliases, MetaDescription: strings.TrimSpace(c.MetaDescription),
		Rules: rules, MaxCalls: groupCalls, NewMax: inboxreconcile.GroupNewMax, OpenMax: source.GroupOpenMax, DoneMax: source.GroupDoneMax,
		DoneDays: int(source.GroupDoneFor / (24 * time.Hour)), Language: answerLanguage(hello.Locale)})
	seen := map[string]groupEvent{} // every event the model was shown: the only ones its answer may name
	for _, e := range events {
		seen[e.ID] = e
	}
	in := prompts.InboxGroupInput{Language: answerLanguage(hello.Locale), Thread: t.Thread, New: t.Group.New, Context: t.Context, Events: jsonText(events)}
	if t.Kind == KindDM || t.Kind == KindBot { // a person or a bot on the other side: the batch's lines don't say which
		in.Kind = s.inbox.sources.KindWords(c.ID, t.Kind)
	}
	budget := inboxreconcile.GroupOutputBudget(len(t.Group.New), len(events))
	model := s.models().PurposeModelFor(assistantwire.PurposeInboxTriageGroup, "inbox_group")
	retried := false
	for {
		in.Left = groupCalls - len(in.Calls)
		if retried {
			in.Left-- // the correction spends an allowance, but is not a tool call in Calls
		}
		var out groupAnswer
		sctx, scancel := context.WithTimeout(ctx, groupStepTimeout)
		input := prompts.RenderInboxGroupInput(in)
		in.Problem = "" // a correction is shown on the immediately following request only
		err := model.JSONMax(sctx, system, input, budget, &out)
		scancel()
		paused, _ := modelPaused(err)
		var problem error
		why := "模型出错："
		switch {
		case modelUnconfigured(err):
			return nil, "没有配置分拣模型"
		case paused:
			return nil, "模型暂时不可用：" + err.Error()
		case err != nil && inboxreconcile.GroupJSONProblem(err, ai.ErrNoObject, ai.ErrUnterminated, ai.ErrTruncated):
			problem = err
		case err != nil:
			return nil, why + err.Error()
		case out.Tool == "":
			plan, checkErr := checkGroupAnswer(out, t.Group.New, seen)
			if checkErr == nil {
				return plan, ""
			}
			problem, why = checkErr, "模型的结果不合格："
		case in.Left == 0:
			return nil, fmt.Sprintf("模型查了 %d 次还要查", len(in.Calls))
		}
		if problem != nil {
			if retried {
				return nil, "模型重问后仍不合格：" + problem.Error()
			}
			if in.Left == 0 {
				return nil, why + problem.Error()
			}
			retried = true
			in.Problem = problem.Error()
			continue
		}
		result := s.groupTool(ctx, c.ID, t.Thread, out.Tool, out.Args, seen)
		in.Calls = append(in.Calls, prompts.InboxGroupCall{Tool: out.Tool, Args: inboxreconcile.ArgsText(out.Args), Result: result})
	}
}

// groupTool runs one tool for the model: events here, the conversation's through the connector (at the hub). A
// failure is the tool's answer ({"error": …}), the call counted.
func (s *Service) groupTool(ctx context.Context, connectorID, thread, name string, args json.RawMessage, seen map[string]groupEvent) string {
	fullCfg, configErr := s.inboxConfigFresh(ctx)
	if configErr != nil {
		return jsonText(map[string]string{"error": "Inbox visibility configuration is unavailable; no conversation read was performed"})
	}
	switch name {
	case "events":
		var a struct {
			Query string `json:"query"`
		}
		_ = json.Unmarshal(args, &a)
		events := s.groupEvents(connectorID, thread, a.Query, fullCfg.Visibility)
		for _, e := range events {
			seen[e.ID] = e
		}
		return jsonText(events)
	case connector.GroupMessagesBefore, connector.GroupMessagesAround, connector.GroupSearch:
		if source.ThingItem(connectorID, connector.InboxThing{Thread: thread}).IsVisibilityExcluded(fullCfg.Visibility) {
			return jsonText(map[string]string{"error": "This chat is excluded from AI conversation reads"})
		}
		if len(args) == 0 || string(args) == "null" {
			args = json.RawMessage(`{}`)
		}
		cctx, cancel := context.WithTimeout(ctx, groupCallTimeout)
		defer cancel()
		var res struct {
			Result string `json:"result"`
		}
		err := s.appCall(cctx, AppInbox, inboxGroupTool, map[string]any{"source": connectorID,
			"call": connector.GroupToolCall{Thread: thread, Name: name, Args: args}}, &res)
		if unsupported(err) {
			return jsonText(map[string]string{"error": "这个工具用不了：连接器没有它，别再调，用已有的信息判断"})
		}
		if err != nil {
			return jsonText(map[string]string{"error": err.Error()})
		}
		return res.Result
	}
	return jsonText(map[string]string{"error": "没有这个工具：" + name})
}

// checkGroupAnswer holds the model's answer to the rules: every new message in exactly one event; an existing event
// only one it was shown, whether open or done; a new one (new:<n>) may continue a done one it was shown; every event
// used described, with a known tier and a title. Reopen is retained only for an event shown done. The prompt's
// new-event limit is guidance, not a validation failure.
func checkGroupAnswer(out groupAnswer, fresh []string, seen map[string]groupEvent) (*source.GroupPlan, error) {
	events, err := inboxreconcile.ValidateGroupAnswer(fresh, out.Assign,
		func(a groupAssign) (string, string) { return a.Message, a.Event },
		out.Events, func(d groupEventDesc) string { return d.Event },
		seen, func(s groupEvent) bool { return s.Done },
		func(ev string, msgs []string, d groupEventDesc, isNew bool, s groupEvent, _ bool) (source.Planned, error) {
			if !connector.Tier(d.Tier).Known() {
				return source.Planned{}, fmt.Errorf("事件 %q 的分级 %q 不对", ev, d.Tier)
			}
			if strings.TrimSpace(d.Title) == "" {
				return source.Planned{}, fmt.Errorf("事件 %q 没有标题", ev)
			}
			id := ev
			if isNew {
				id = ""
			}
			pe := source.Plan(id, msgs...).Worded(d.Title, d.Summary, d.Reason).
				Ranked(d.Tier, inboxautoagent.NormalizeResponseTier(d.ResponseTier), d.Urgent && d.Tier == record.TierAction)
			if isNew && d.Continues != "" {
				if cs, ok := seen[d.Continues]; !ok || !cs.Done {
					return source.Planned{}, fmt.Errorf("事件 %q 接着的 %q 不是查到的已处理的事", ev, d.Continues)
				}
				pe = pe.Continuing(d.Continues)
			}
			if !isNew && s.Done {
				pe = pe.Reopening(d.Reopen)
			}
			if how, _ := d.Settled.(string); (how == source.SettledReplied || how == source.SettledOver) && d.Tier != record.TierAction && !isNew && !s.Done {
				pe = pe.Settling(how)
			}
			return pe, nil
		})
	if err != nil {
		return nil, err
	}
	return source.ModelPlan(events...), nil
}

// fallbackGroup has the connector group the batch by structure, with the same events the model would have seen,
// and holds its answer to the same rules (each new message once; an existing event a listed one, open or done).
func (s *Service) fallbackGroup(ctx context.Context, c assistantwire.InboxSource, t connector.InboxThing, events []groupEvent) (*source.GroupPlan, error) {
	listed := map[string]bool{}
	candidateIDs := make([]string, 0, len(events))
	in := connector.GroupFallback{Thread: t.Thread, Batch: t.Group.Batch, Events: []connector.GroupEvent{}}
	for _, e := range events {
		listed[e.ID] = true
		candidateIDs = append(candidateIDs, e.ID)
		in.Events = append(in.Events, connector.GroupEvent{ID: e.ID, Meta: e.Meta, Done: e.Done})
	}
	cctx, cancel := context.WithTimeout(ctx, groupCallTimeout)
	defer cancel()
	var res connector.GroupFallbackResult
	err := s.appCall(cctx, AppInbox, inboxGroupFallback, map[string]any{"source": c.ID, "fallback": in}, &res)
	if unsupported(err) {
		return nil, errNoFallback
	}
	if err != nil {
		return nil, err
	}
	planned, err := inboxreconcile.ValidateFallbackGroup(t.Group.New, listed, res.Assign,
		func(a connector.GroupAssign) (string, string) { return a.Message, a.Event },
		res.New, func(n connector.GroupNew) (string, []string) { return n.Key, n.Messages },
		func(ev string) source.Planned { return source.Plan(ev) },
		func(dst *source.Planned, msg string) { *dst = dst.With(msg) },
		func(n connector.GroupNew) source.Planned {
			pe := source.Plan("", n.Messages...).Worded(n.Title, "", "")
			if n.RuleTier.Known() {
				pe = pe.Ranked(string(n.RuleTier), "", false)
			}
			return pe
		})
	if err != nil {
		return nil, err
	}
	return source.RulePlan(candidateIDs, planned...), nil
}

// writeGroup writes each event of the plan and keeps it: through the connector when it keeps the events' meta (an event
// that failed is tried again, alone), else composed from the batch, without meta. It says whether an event could not be
// written (the model's word on it is lost).
func (s *Service) writeGroup(ctx context.Context, c assistantwire.InboxSource, t connector.InboxThing, plan *source.GroupPlan) (failed bool) {
	s.inbox.SyncRuleVisibility(ctx)
	g := s.inbox.sources.Grouping(c, t, plan, !s.inboxConfig(ctx).Agent.Enabled)
	g.Shape()
	for _, e := range plan.Events() {
		a := g.Append(e)
		var thing connector.InboxThing
		var err error
		if c.Meta {
			thing, err = s.appendEvent(ctx, c.ID, a)
		} else {
			thing = g.Compose(a)
		}
		if err != nil {
			s.logf("inbox: %s: batch %s: writing %s: %v", c.ID, t.Group.Batch, inboxreconcile.OrNewEvent(a.Event), err)
			failed = true
			continue
		}
		g.Put(e, a, thing)
	}
	saved := g.End(s.entityReconContext(ctx))
	s.prepareExternalInbox(ctx, saved)
	g.Publish()
	for id := range s.inbox.Save(ctx, saved) {
		s.logf("inbox: %s: event %s could not be saved; it stays in memory until its next save", c.ID, id)
	}
	if len(saved) > 0 {
		s.handInbox(ctx) // a new "Needs you" may be the AI twin's
	}
	return failed
}

// appendEvent is one group.append (at the hub), tried groupAttempts times; an answer without an id is a failure. The
// tries carry one append id: one whose answer was lost on the way (the plugin wrote it) is answered by the hub from
// what the plugin said, not written again.
func (s *Service) appendEvent(ctx context.Context, source string, a connector.GroupAppend) (connector.InboxThing, error) {
	raw, _ := json.Marshal(a)
	appendID := namedClientID("append\n" + source + "\n" + string(raw))
	var err error
	wait := groupRetryWait
	for try := range groupAttempts {
		if try > 0 {
			select {
			case <-ctx.Done():
				return connector.InboxThing{}, ctx.Err()
			case <-time.After(wait):
			}
			wait *= 2
		}
		cctx, cancel := context.WithTimeout(ctx, groupCallTimeout)
		var res struct {
			Thing connector.InboxThing `json:"thing"`
		}
		err = s.appCall(cctx, AppInbox, inboxGroupAppend, map[string]any{"source": source, "append": a, "append_id": appendID}, &res)
		cancel()
		thing := res.Thing
		if err == nil && thing.ID == "" {
			err = errors.New("the answer has no id")
		}
		if err == nil {
			return thing, nil
		}
	}
	return connector.InboxThing{}, err
}

func jsonText(v any) string { return inboxreconcile.JSONText(v) }
