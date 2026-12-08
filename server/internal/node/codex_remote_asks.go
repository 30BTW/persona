package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type codexRemoteRequest struct {
	codexRequest
	ConversationID    string                     `json:"conversationId"`
	CallID            string                     `json:"callId"`
	Command           json.RawMessage            `json:"command"`
	FileChanges       map[string]json.RawMessage `json:"fileChanges"`
	ExecAmendment     json.RawMessage            `json:"proposedExecpolicyAmendment"`
	NetworkAmendments json.RawMessage            `json:"proposedNetworkPolicyAmendments"`
	RequestedSchema   json.RawMessage            `json:"requestedSchema"`
	Title             string                     `json:"title"`
	Description       string                     `json:"description"`
	URL               string                     `json:"url"`
	ElicitationID     string                     `json:"elicitationId"`
	Questions         []struct {
		proto.Question
		ID          string `json:"id"`
		IsOther     bool   `json:"isOther"`
		IsSecret    bool   `json:"isSecret"`
		MultiSelect bool   `json:"multiSelect"`
	} `json:"questions"`
	AvailableDecisions []json.RawMessage `json:"availableDecisions"`
}

type codexNetworkAmendment struct {
	Action string `json:"action"`
	Host   string `json:"host"`
}

type codexApprovalAmendments struct {
	exec        []string
	allow, deny codexNetworkAmendment
}

func codexPolicyHost(host string) bool {
	if net.ParseIP(host) != nil {
		return true
	}
	for label := range strings.SplitSeq(strings.TrimSuffix(host, "."), ".") {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") ||
			strings.ContainsFunc(label, func(r rune) bool {
				return r != '-' && !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9')
			}) {
			return false
		}
	}
	return len(host) <= 254
}

func (r codexRemoteRequest) offersDecision(decision any) bool {
	want := string(rawJSON(decision))
	return len(r.AvailableDecisions) == 0 || slices.ContainsFunc(r.AvailableDecisions, func(option json.RawMessage) bool {
		return compactJSON(option) == want
	})
}

func (r codexRemoteRequest) offersAlways(a codexApprovalAmendments, allow bool) bool {
	return r.offersDecision(a.approval(proto.Resolution{Allow: &allow, Always: true}, false))
}

func (r codexRemoteRequest) approvalAmendments(ix *proto.Interaction, home string, lang i18n.Lang) codexApprovalAmendments {
	var a codexApprovalAmendments
	var network []json.RawMessage
	if json.Unmarshal(r.NetworkAmendments, &network) == nil {
		for _, raw := range network {
			var rule codexNetworkAmendment
			if json.Unmarshal(raw, &rule) != nil || !codexPolicyHost(rule.Host) {
				continue
			}
			switch {
			case rule.Action == "allow" && a.allow.Host == "" && r.offersAlways(codexApprovalAmendments{allow: rule}, true):
				a.allow = rule
			case rule.Action == "deny" && a.deny.Host == "" && r.offersAlways(codexApprovalAmendments{deny: rule}, false):
				a.deny = rule
			}
		}
	}
	var details []string
	if a.allow.Host != "" {
		ix.AlwaysLabel = i18n.T(lang, "node-codex-approval.network_allow", i18n.Args{"host": a.allow.Host})
		details = append(details, ix.AlwaysLabel)
	} else {
		var prefix []string
		if json.Unmarshal(r.ExecAmendment, &prefix) == nil && len(prefix) != 0 &&
			!slices.ContainsFunc(prefix, func(arg string) bool {
				return strings.TrimSpace(arg) == "" || strings.ContainsFunc(arg, unicode.IsControl)
			}) && r.offersAlways(codexApprovalAmendments{exec: prefix}, true) {
			a.exec = prefix
			quoted := make([]string, len(prefix))
			for i, arg := range prefix {
				quoted[i] = shellQuote(arg)
			}
			ix.AlwaysLabel = i18n.T(lang, "node-codex-approval.exec_allow", i18n.Args{"prefix": strings.Join(quoted, " ")})
			details = append(details, ix.AlwaysLabel)
		}
	}
	if a.deny.Host != "" {
		details = append(details, i18n.T(lang, "node-codex-approval.network_deny", i18n.Args{"host": a.deny.Host}))
	}
	if len(details) > 0 {
		details = append(details, i18n.T(lang, "node-codex-approval.rule_scope", i18n.Args{"home": fmt.Sprintf("%q", home)}))
		ix.Reason = strings.TrimSpace(ix.Reason + "\n" + strings.Join(details, "\n"))
	}
	return a
}

func (a codexApprovalAmendments) approval(res proto.Resolution, legacy bool) any {
	accept, always, cancel := "accept", "acceptForSession", "cancel"
	execKey, execField, networkKey := "acceptWithExecpolicyAmendment", "execpolicy_amendment", "applyNetworkPolicyAmendment"
	var decline any = "decline"
	if legacy {
		accept, always, cancel = "approved", "approved_for_session", "abort"
		execKey, execField, networkKey = "approved_execpolicy_amendment", "proposed_execpolicy_amendment", "network_policy_amendment"
		decline = map[string]any{"denied": map[string]string{"rejection": res.Message}}
	}
	switch {
	case res.Cancel || (res.Action == "cancel" && res.Allow != nil && !*res.Allow):
		return cancel
	case res.Allow == nil:
		return nil
	}
	if res.Always {
		network := a.deny
		if *res.Allow {
			network = a.allow
		}
		if network.Host != "" {
			return map[string]any{networkKey: map[string]any{"network_policy_amendment": network}}
		}
		if *res.Allow && len(a.exec) > 0 {
			return map[string]any{execKey: map[string][]string{execField: a.exec}}
		}
		accept = always
	}
	if *res.Allow {
		return accept
	}
	return decline
}

// Shared-server observers answer only when the manager returns an explicit decision.
func (c *codexRemote) request(m codexMessage) {
	var r codexRemoteRequest
	if json.Unmarshal(m.Params, &r) != nil {
		return
	}
	r.ThreadID, r.ItemID = firstNonEmpty(r.ThreadID, r.ConversationID), firstNonEmpty(r.ItemID, r.CallID)
	if m.Method != "item/commandExecution/requestApproval" {
		r.AvailableDecisions = nil
	}
	key := codexRequestKey(m.ID)
	if key == "" {
		return
	}
	c.mu.Lock()
	t, ok := c.threads[r.ThreadID]
	if !c.ready || !ok || !t.joined || c.finished[key] || c.asks[key] != nil {
		c.mu.Unlock()
		return
	}
	paths := append([]string(nil), t.files[r.ItemID]...)
	c.mu.Unlock()
	c.n.mu.Lock()
	machineID := c.n.machineID
	c.n.mu.Unlock()
	ix := proto.Interaction{ID: remoteInteractionID(machineID, c.spec.ID, c.generation, r.ThreadID, m.ID), SessionID: t.publicID, Cwd: firstNonEmpty(r.Cwd, t.cwd), SessionTitle: t.title, CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(nodeclient.HookTimeout).UTC(), ToolUseID: r.ItemID,
		Agent: "codex", Reason: strings.TrimSpace(r.Reason)}
	if c.n.sessionBlocked(ix.SessionID, ix.Cwd) {
		return // a blocked Agent folder (agentdirs.go): no card; an observer never answers, Codex's own client decides
	}
	var response func(proto.Resolution) (any, bool)
	commandOrFileApproval := false
	switch m.Method {
	case "item/commandExecution/requestApproval", "execCommandApproval", "item/fileChange/requestApproval", "applyPatchApproval":
		ix.Kind = proto.IxPermission
		commandOrFileApproval = true
		legacy := m.Method == "execCommandApproval" || m.Method == "applyPatchApproval"
		var amendments codexApprovalAmendments
		if m.Method == "item/commandExecution/requestApproval" || m.Method == "execCommandApproval" {
			var command string
			if json.Unmarshal(r.Command, &command) != nil && len(r.Command) > 0 {
				var argv []string
				if json.Unmarshal(r.Command, &argv) != nil {
					return
				}
				for i, arg := range argv {
					argv[i] = shellQuote(arg)
				}
				command = strings.Join(argv, " ")
			}
			ix.ToolName, ix.Summary = "Bash", unwrapShell(command)
			if r.offersDecision("acceptForSession") {
				ix.AlwaysLabel = "本会话不再问这个命令"
			}
			amendments = r.approvalAmendments(&ix, c.spec.Home, i18n.From(c.ctx))
			ix.ToolInput, _ = json.Marshal(map[string]any{"command": ix.Summary})
		} else {
			paths = append(paths, slices.Sorted(maps.Keys(r.FileChanges))...)
			if r.GrantRoot != "" {
				paths = append(paths, r.GrantRoot)
			}
			ix.ToolName, ix.AlwaysLabel = "Edit", "本会话不再问这些文件"
			ix.Summary = firstNonEmpty(strings.Join(paths, "\n"), "修改文件")
			ix.ToolInput, _ = json.Marshal(map[string]any{"file_path": firstNonEmpty(paths...)})
		}
		response = func(res proto.Resolution) (any, bool) {
			decision := amendments.approval(res, legacy)
			return map[string]any{"decision": decision}, decision != nil && r.offersDecision(decision)
		}
	case "item/permissions/requestApproval":
		ix.Kind, ix.ToolName, ix.Summary, ix.ToolInput = proto.IxPermission, "权限", "Codex 要更多权限："+compactJSON(r.Permissions), r.Permissions
		ix.AlwaysLabel = "本会话都给这些权限"
		response = func(res proto.Resolution) (any, bool) {
			if res.Cancel || res.Allow == nil {
				return nil, false
			}
			var p map[string]any
			scope := "turn"
			if *res.Allow {
				_ = json.Unmarshal(r.Permissions, &p)
				maps.DeleteFunc(p, func(_ string, v any) bool { return v == nil })
				if res.Always {
					scope = "session"
				}
			}
			if p == nil {
				p = map[string]any{}
			}
			return map[string]any{"permissions": p, "scope": scope}, true
		}
	case "item/tool/requestUserInput":
		if !r.userInputCard(&ix) {
			return
		}
		response = func(res proto.Resolution) (any, bool) {
			answers := map[string]any{}
			if res.Cancel || res.Action == "cancel" || res.Action == "decline" ||
				(ix.Kind == proto.IxPermission && res.Allow != nil && !*res.Allow) {
				return map[string]any{"answers": answers}, true
			}
			if ix.Kind == proto.IxElicitation && res.Action != "accept" {
				return nil, false
			}
			for _, q := range r.Questions {
				a := res.Values[q.ID]
				if !q.IsSecret {
					if ix.Kind == proto.IxElicitation {
						a, _ = res.Content[q.ID].(string)
					} else if ix.Kind == proto.IxQuestion {
						a = firstNonEmpty(a, res.Answers[q.ID], res.Answers[q.Question.Question])
					}
				}
				values := []string{a}
				switch {
				case len(r.Questions) == 1 && len(q.Options) > 0 && !q.IsSecret && len(res.Options) > 0:
					values = res.Options
				case a == "":
					if q.IsOther && (q.IsSecret || len(q.Options) == 0) {
						continue
					}
					return nil, false
				case !q.IsSecret && (q.MultiSelect || q.Question.MultiSelect) && !slices.ContainsFunc(q.Options, func(o proto.QuestionOption) bool { return o.Label == a }):
					values = strings.FieldsFunc(a, func(ch rune) bool { return ch == ',' || ch == '\n' })
					for i := range values {
						values[i] = strings.TrimSpace(values[i])
					}
				}
				answers[q.ID] = map[string]any{"answers": values}
			}
			return map[string]any{"answers": answers}, len(answers) > 0 || res.Action == "accept" || (res.Allow != nil && *res.Allow)
		}
	case "mcpServer/elicitation/request":
		if r.Meta.Kind == "mcp_tool_call" {
			ix.Kind, ix.ToolName, ix.Summary = proto.IxPermission, "mcp__"+r.ServerName, r.Message
			ix.ToolInput, _ = json.Marshal(r.Meta.ToolParams)
		} else {
			switch r.Mode {
			case "form", "openai/form", "openaiForm":
				if !codexElicitationObject(r.RequestedSchema) {
					return
				}
				r.Mode = "form"
			case "url":
			default:
				return
			}
			ix.Kind, ix.MCPServerName, ix.CanCancel = proto.IxElicitation, r.ServerName, true
			ix.Elicitation = &proto.Elicitation{Mode: r.Mode, Message: firstNonEmpty(r.Message, r.Description, r.Title),
				RequestedSchema: r.RequestedSchema, URL: r.URL, ID: r.ElicitationID}
		}
		response = func(res proto.Resolution) (any, bool) {
			action := res.Action
			switch {
			case res.Cancel:
				action = "cancel"
			case action == "" && res.Allow != nil && *res.Allow:
				action = "accept"
			case action == "" && res.Allow != nil:
				action = "decline"
			}
			var content map[string]any
			if action == "accept" {
				content = res.Content
				if content == nil {
					content = map[string]any{}
				}
			} else if action != "decline" && action != "cancel" {
				return nil, false
			}
			return map[string]any{"action": action, "content": content, "_meta": nil}, true
		}
	default:
		return
	}
	ctx, cancel := context.WithCancel(c.ctx)
	ask := &remoteAsk{cancel: cancel, thread: r.ThreadID, interaction: ix.ID}
	c.mu.Lock()
	if !c.ready || c.finished[key] || c.asks[key] != nil {
		c.mu.Unlock()
		cancel()
		return
	}
	c.asks[key] = ask
	c.mu.Unlock()
	if ix.ToolName == "Bash" {
		c.noteChildApproval(codexApprovalRequest{thread: r.ThreadID, id: key}, ix.Summary)
	}
	go func() {
		defer func() {
			c.mu.Lock()
			if c.asks[key] == ask {
				delete(c.asks, key)
			}
			c.mu.Unlock()
			cancel()
		}()
		parentSession := ""
		if commandOrFileApproval {
			parentSession = c.approvalParentSession(t)
		}
		res, ok := c.askRemote(ctx, ix, parentSession)
		if !ok {
			return
		}
		c.mu.Lock()
		waitReady := c.threads[r.ThreadID].ready
		c.mu.Unlock()
		if waitReady != nil {
			select {
			case <-waitReady:
			case <-ctx.Done():
				return
			}
		}
		owner, _, err := c.n.codexOwner(t.publicID)
		result, valid := response(res)
		if err != nil || owner != c || !valid {
			return
		}
		c.mu.Lock()
		cur := c.threads[r.ThreadID]
		if c.asks[key] != ask || c.finished[key] || !c.ready || !cur.joined || cur.provisional || ctx.Err() != nil {
			c.mu.Unlock()
			return
		}
		c.finished[key] = true
		delete(c.asks, key)
		c.mu.Unlock()
		c.wire.reply(m.ID, result)
		// Legacy denials carry their own feedback.
		if m.Method != "execCommandApproval" && m.Method != "applyPatchApproval" && !res.Cancel && res.Action != "cancel" &&
			m.Method != "item/tool/requestUserInput" &&
			ix.Kind == proto.IxPermission && res.Allow != nil && !*res.Allow && strings.TrimSpace(res.Message) != "" {
			sctx, stop := context.WithTimeout(c.ctx, 20*time.Second)
			defer stop()
			c.sendDecision(sctx, t.publicID, prompts.RenderRefused(strings.TrimSpace(res.Message)))
		}
	}()
}

func (r codexRemoteRequest) userInputCard(ix *proto.Interaction) bool {
	ix.ToolName, ix.CanCancel = "request_user_input", true
	hasSecret, hasChoices, hasOptionalText := false, false, false
	ids := make(map[string]bool, len(r.Questions))
	for _, q := range r.Questions {
		if strings.TrimSpace(q.ID) == "" || ids[q.ID] || strings.TrimSpace(q.Question.Question) == "" {
			return false
		}
		ids[q.ID] = true
		hasSecret = hasSecret || q.IsSecret
		hasChoices = hasChoices || len(q.Options) > 0
		hasOptionalText = hasOptionalText || (len(q.Options) == 0 && q.IsOther)
	}
	switch {
	case len(ids) == 0 || hasChoices && (hasSecret || hasOptionalText):
		// No card combines secure fields or skippable text with native question choices.
		return false
	case hasSecret:
		ix.Kind, ix.CanCancel = proto.IxPermission, false
		for _, q := range r.Questions {
			ix.Fields = append(ix.Fields, proto.Field{Key: q.ID, Label: q.Question.Question, Secret: q.IsSecret, Optional: q.IsOther})
		}
	case !hasChoices:
		properties := make(map[string]any, len(r.Questions))
		var required []string
		for _, q := range r.Questions {
			field := map[string]any{"type": "string", "title": q.Question.Question}
			if !q.IsOther {
				field["minLength"] = 1
				required = append(required, q.ID)
			}
			properties[q.ID] = field
		}
		schema := map[string]any{"type": "object", "properties": properties}
		if len(required) > 0 {
			schema["required"] = required
		}
		raw, _ := json.Marshal(schema)
		ix.Kind, ix.Elicitation = proto.IxElicitation, &proto.Elicitation{Mode: "form", RequestedSchema: raw}
	default:
		ix.Kind = proto.IxQuestion
		for _, q := range r.Questions {
			q.Question.MultiSelect = q.MultiSelect || q.Question.MultiSelect
			ix.Questions = append(ix.Questions, q.Question)
		}
		return !proto.HasDuplicateQuestionText(ix.Questions)
	}
	return true
}

func codexElicitationObject(raw json.RawMessage) bool {
	var schema struct {
		Type       string                    `json:"type"`
		Properties map[string]map[string]any `json:"properties"`
		Required   []string                  `json:"required"`
	}
	if json.Unmarshal(raw, &schema) != nil || schema.Type != "object" || len(schema.Properties) == 0 {
		return false
	}
	for _, property := range schema.Properties {
		if property == nil {
			return false
		}
	}
	return !slices.ContainsFunc(schema.Required, func(key string) bool { return schema.Properties[key] == nil })
}

// approvalParentSession resolves the parent in this app-server's Codex home. The app-server's parent-managed
// status alone names no thread. The registered rollout can supply ancestry when the server omits the parent ID.
func (c *codexRemote) approvalParentSession(t remoteThread) string {
	src, ok := c.n.codexSource(t.publicID)
	if !ok || src.home != c.spec.Home || src.thread != t.id {
		return ""
	}
	parent := t.parent
	if !rolloutUUID(parent) {
		if !codexAssistantRolloutIn(src.home, src.path) || rolloutThreadID(src.home, src.path) != src.thread {
			return ""
		}
		origin := readCodexOrigin(src.path)
		if origin.guardian {
			return ""
		}
		parent = origin.parent
	}
	if !rolloutUUID(parent) || parent == t.id {
		return ""
	}
	return c.n.registerCanonicalCodex(src.home, parent, "")
}

// The Codex observer forwards permission and elicitation cancellations as runtime decisions.
func (c *codexRemote) askRemote(ctx context.Context, ix proto.Interaction, parentSession string) (proto.Resolution, bool) {
	n := c.n
	if n.peer == nil || ctx.Err() != nil {
		return proto.Resolution{}, false
	}
	defer n.enterActiveAsk(ctx, ix)()
	ctx, cancel := context.WithDeadline(ctx, ix.ExpiresAt)
	defer cancel()
	args := struct {
		Interaction          proto.Interaction `json:"interaction"`
		Origin               string            `json:"origin"`
		CodexParentSessionID string            `json:"codex_parent_session_id,omitempty"`
	}{ix, n.assistantOrigin(ix.SessionID), parentSession}
	var reply struct {
		proto.Resolution
		SupervisorDecision bool `json:"supervisor_decision"`
	}
	err := n.peer.Call(ctx, "interaction.create", args, &reply)
	if err != nil {
		method := "interaction.cancel"
		if ix.Kind == proto.IxPlan && errors.Is(ctx.Err(), context.Canceled) {
			method = "interaction.dismiss"
		}
		_ = n.peer.Notify(method, map[string]any{"id": ix.ID, "created_at": ix.CreatedAt})
	}
	res := reply.Resolution
	fromSupervisor := reply.SupervisorDecision && parentSession != "" && ix.Kind == proto.IxPermission &&
		res.AnsweredBy == proto.AnsweredByAssistant && res.Allow != nil && !res.Always && !res.Cancel
	validCancel := ix.Kind != proto.IxQuestion || (ix.CanCancel && res.IsQuestionCancel())
	return res, err == nil && ctx.Err() == nil && !res.Dismiss && !res.Remembered && (res.AnsweredBy == "" || fromSupervisor) &&
		!res.Late && (!res.Cancel || validCancel)
}

// confirmPlan waits off the app-server read loop.
func (c *codexRemote) confirmPlan(ctx context.Context, t remoteThread, plan *remotePlan) {
	defer func() {
		plan.cancel()
		c.mu.Lock()
		if current := c.threads[t.id]; current.plan == plan {
			current.plan = nil
			c.threads[t.id] = current
		}
		c.mu.Unlock()
	}()
	if ctx.Err() != nil || c.n.sessionBlocked(t.publicID, t.cwd) {
		return
	}
	now := time.Now().UTC()
	afterMode := firstNonEmpty(proto.PlanAfterMode(c.n.planThen(t.publicID)), "default")
	ix := proto.Interaction{ID: codexInteractionID(t.publicID, "plan", plan.item, "", ""), SessionID: t.publicID,
		Cwd: t.cwd, SessionTitle: t.title, Kind: proto.IxPlan, Agent: "codex", ToolName: "ExitPlanMode", ToolUseID: plan.item,
		Plan: plan.text, PlanThen: afterMode, CreatedAt: now, ExpiresAt: now.Add(nodeclient.HookTimeout)}
	res, ok := c.askRemote(ctx, ix, "")
	if !ok || res.Cancel || res.Approve == nil {
		return
	}
	ctx, done := context.WithTimeout(ctx, 20*time.Second)
	defer done()
	err := c.continuePlan(ctx, t, plan, res, afterMode)
	if err == nil || errors.Is(err, errCodexPlanSuperseded) || errors.Is(err, context.Canceled) {
		return
	}
	c.n.logf("codex %s: continue plan: %v", t.publicID, err)
	c.mu.Lock()
	current, loaded := c.threads[t.id]
	if loaded && current.ended == plan.turn && current.turn == "" && !current.startingPersonaTurn &&
		(current.plan == plan || current.plan == nil) {
		current.failure = err.Error()
		current.failureKind = ""
		current.revision++
		c.threads[t.id] = current
	}
	c.mu.Unlock()
	c.n.notifyCodex()
}

func (c *codexRemote) continuePlan(ctx context.Context, t remoteThread, plan *remotePlan, res proto.Resolution, afterMode string) error {
	var next struct{ Prompt string }
	decision := codexPlanDecision{owner: c, plan: plan}
	if *res.Approve {
		decision.afterMode = afterMode
		if _, err := c.verifyPlan(ctx, t, plan); err != nil {
			return fmt.Errorf("verify approved plan: %w", err)
		}
		params := map[string]string{"threadId": t.id, "markdown": plan.text}
		// Fresh-thread prep can reject a plan that is already in this thread's history.
		if err := c.wire.call(ctx, "thread/prepareApprovedPlan", params, &next); err != nil || strings.TrimSpace(next.Prompt) == "" {
			next.Prompt = "Implement the plan."
		}
	} else if feedback := strings.TrimSpace(res.Feedback); feedback != "" {
		next.Prompt = prompts.RenderRefused(feedback)
	}
	if next.Prompt != "" {
		unlock, err := c.n.inputTurn(ctx, t.publicID)
		if err != nil {
			return err
		}
		defer unlock()
		return c.n.sendCodex(context.WithValue(ctx, codexPlanDecisionKey{}, decision), t.publicID, next.Prompt, nil)
	}
	return nil
}

var errCodexPlanSuperseded = errors.New("Codex plan is no longer pending")

// The caller holds c.mu.
func (c *codexRemote) planCurrent(t remoteThread, plan *remotePlan) bool {
	return c.ready && t.joined && !t.provisional && t.plan == plan && t.ended == plan.turn &&
		t.turn == "" && !t.startingPersonaTurn && (t.status == proto.StatusDone || t.status == proto.StatusIdle)
}

func (c *codexRemote) verifyPlan(ctx context.Context, t remoteThread, plan *remotePlan) (remoteThreadData, error) {
	owner, _, err := c.n.codexOwner(t.publicID)
	if err != nil || owner != c {
		return remoteThreadData{}, errCodexPlanSuperseded
	}
	c.mu.Lock()
	current := c.planCurrent(c.threads[t.id], plan)
	c.mu.Unlock()
	if !current || ctx.Err() != nil {
		return remoteThreadData{}, errCodexPlanSuperseded
	}
	var reply struct{ Thread remoteThreadData }
	params := map[string]any{"threadId": t.id, "includeTurns": true}
	err = c.wire.call(ctx, "thread/read", params, &reply)
	if codexMethodMissing(err) {
		// Paginated history may require reading turns through its own endpoint.
		params["includeTurns"] = false
		err = c.wire.call(ctx, "thread/read", params, &reply)
	}
	if err != nil {
		return remoteThreadData{}, err
	}
	d := reply.Thread
	if d.ID != t.id || d.Status.Type != "idle" {
		return remoteThreadData{}, errCodexPlanSuperseded
	}
	var latestID, latestStatus string
	if len(d.Turns) != 0 {
		latest := d.Turns[len(d.Turns)-1]
		latestID, latestStatus = latest.ID, latest.Status
	} else if d.HistoryMode == "paginated" {
		var page struct{ Data []codexRewindTurn }
		params := map[string]any{"threadId": t.id, "sortDirection": "desc", "itemsView": "notLoaded", "limit": 1}
		if err := c.wire.call(ctx, "thread/turns/list", params, &page); err != nil {
			return remoteThreadData{}, err
		}
		if len(page.Data) != 0 {
			latestID, latestStatus = page.Data[0].ID, page.Data[0].Status
		}
	}
	c.mu.Lock()
	current = c.planCurrent(c.threads[t.id], plan)
	c.mu.Unlock()
	if !current || ctx.Err() != nil || latestID != plan.turn || latestStatus != "completed" {
		return remoteThreadData{}, errCodexPlanSuperseded
	}
	return d, nil
}

func (c *codexRemote) sendDecision(ctx context.Context, id, text string) {
	if ctx.Err() == nil {
		if err := c.n.sendCodex(ctx, id, text, nil); err != nil {
			c.n.logf("codex %s: send decision follow-up: %v", id, err)
		}
	}
}

// compactJSON is a raw JSON value on one line ("" for none).
func compactJSON(raw json.RawMessage) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return ""
	}
	b, _ := json.Marshal(v)
	return string(b)
}
