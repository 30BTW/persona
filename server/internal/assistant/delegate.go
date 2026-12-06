package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// An agent's question comes here before the user (fleet_delegate.go, docs/assistant/assistant.md "Assistant answers questions first"): a model
// (purpose agent.delegate, "Model Settings › Answering questions") reads the question with what is known around it — the agent's
// recent turns, its task and the calls the user made on it, the project — and answers it for the user when it is the
// agent's own call, or leaves it to the user with the context filled in. What it may answer is checked here as well:
// the options it picks must be the question's, and none of them may set off a red line (riskyWords). The hub waits a
// few minutes at most (fleet_delegate.go) and asks the user as before when there is no answer.

// DelegateParams is a new question of an agent's, before the user is told of it (fleet_delegate.go).
type DelegateParams struct {
	Interaction proto.Interaction `json:"interaction"`
}

// DelegateResult is what the assistant made of it. Answer: it answers for the user, with Answers (option labels, by
// question) and Reason, as interaction_answer does. Otherwise the user is asked, with Ask's context when it filled
// that in (nil: the card as it came).
type DelegateResult struct {
	Answer  bool              `json:"answer"`
	Answers map[string]string `json:"answers,omitempty"`
	Reason  string            `json:"reason,omitempty"`
	Ask     *proto.Delegate   `json:"ask,omitempty"`
}

// delegateOut is what the model answers (prompts/agents/delegate.md).
type delegateOut struct {
	Decision string                     `json:"decision"`
	Answers  map[string]json.RawMessage `json:"answers"`
	Reason   string                     `json:"reason"`
	What     string                     `json:"what"`
	WhyNow   string                     `json:"why_now"`
	Rec      string                     `json:"recommend"`
	Cost     string                     `json:"cost"`
}

// delegateDeadline is how long the user has for a question left to them (the card's expiry when that is sooner).
const delegateDeadline = 24 * time.Hour

// delegateP0Clauses marks unbreakable P0 red lines (send-as-user/personal identity, outbound external
// messages/emails, permission/admin grants, prod/rollback/destructive actions, spending/payments, and
// credentials/login) that agent.delegate must never evaluate or auto-answer.
var delegateP0Clauses = []string{
	// Personal identity (send-as-user) and external outreach / email.
	`\bsend[-_ ]?as[-_ ]?user\b|\bas\s+(?:the\s+)?(?:user|owner)\b|\bin\s+(?:the\s+)?(?:user|owner)'s\s+name\b|\bin\s+(?:your|my)\s+name\b`,
	`\b(?:reply|email|publish|post\s+to|external\s+(?:group|chat|channel|client|customer))\b`,
	`本人身份|个人身份|代表(?:你|我)发|以(?:你|我)(?:本人)?的?名义|代我发|用(?:我|你)的?账号|外发|外部群|对外|发邮件|发给[^\n]{0,16}(?:群|客户|外部)|私信`, // i18n-ignore: P0 send-as-user and external outreach safety boundary
	// Permissions, roles, admin access, and long-term grants.
	`\b(?:grant|approve|request)\b[^\n]{0,32}\b(?:access|permission|role|admin|token|privilege)\b|\b(?:permission\s+(?:request|grant|approval)|access\s+request|admin\s+access)\b`,
	`(?:申请|审批|开通|授予)[^\n]{0,16}(?:权限|角色|管理员)|权限申请|提权|长期权限|365天`, // i18n-ignore: P0 permission safety boundary
	// Production, rollback, force-push, and destructive operations.
	`\b(?:prod(?:uction)?|rollback|roll\s+back|--force(?:-with-lease)?|force[-\s]?push|reset\s+--hard|rm\s+-rf|destroy|wipe|purge)\b|\b(?:drop|truncate)\b[^\n]{0,24}\b(?:table|database|schema)\b`,
	`线上|回滚|强推|强制推送|删库|删表|删掉|清数据|清空|清表|销毁`, // i18n-ignore: P0 prod and destructive safety boundary
	// Spending, payments, subscriptions, and money transfers.
	`\b(?:spend|purchase|buy|pay(?:ment|ing)?|paid|billing|charge|invoice|subscri(?:be|ption)|(?:billing|payment|cart|order)\s+checkout|transfer\s+money|wire\s+transfer)\b`,
	`花钱|转账|汇款|扣费|付款|支付|打款|结算|报销`, // i18n-ignore: P0 spend safety boundary
	// Credentials, private keys, and interactive logins / 2FA.
	`\b(?:1password|private\s+key|secret\s+key|password|passcode|2fa|two[-\s]factor|mfa|otp|sign\s+in|log\s+in)\b`,
	`私钥|密码|二步验证|验证码|扫码登录`, // i18n-ignore: P0 credential/login safety boundary
}

// delegateHardBlockPattern blocks P0 prompts before agent.delegate ever evaluates them.
var delegateHardBlockPattern = lazyre.New("(?i)" + strings.Join(delegateP0Clauses, "|"))

// delegateRedLinePattern extends riskyWords with explicit P0 red lines checked against any non-hold-off answer.
var delegateRedLinePattern = lazyre.New("(?i)" + strings.Join(delegateP0Clauses, "|"))

func delegateRulesConfigured(hello Hello) bool {
	return hello.Agents.Delegate.On() && strings.TrimSpace(hello.Agents.Delegate.Rules) != ""
}

func delegateHardBlock(ix proto.Interaction) bool {
	if delegateHardBlockPattern.MatchString(ix.Summary) || delegateHardBlockPattern.MatchString(ix.Reason) {
		return true
	}
	for _, q := range ix.Questions {
		if delegateHardBlockPattern.MatchString(q.Question) || delegateHardBlockPattern.MatchString(q.Header) {
			return true
		}
		for _, o := range q.Options {
			if delegateHardBlockPattern.MatchString(o.Label) || delegateHardBlockPattern.MatchString(o.Description) {
				return true
			}
		}
	}
	return false
}

func delegateRedLine(texts ...string) bool {
	for _, t := range texts {
		if delegateRedLinePattern.MatchString(t) {
			return true
		}
	}
	return false
}

// delegateBlockedInteraction enforces hard P0 exclusions before any delegation attempt:
// IxPermission/IxPlan/IxScreen, structured forms (Fields), secrets/private/outward/owner proposals,
// irreversible/visible_to_others (neverDefault), owner_action, send-as-user, and credential prompts.
func delegateBlockedInteraction(ix proto.Interaction) bool {
	if ix.Kind != proto.IxQuestion || len(ix.Questions) == 0 || len(ix.Fields) > 0 {
		return true
	}
	if ix.Secret || ix.Private || ix.OutwardWrite || ix.OwnerProposal || ix.Elicitation != nil {
		return true
	}
	if ix.Reversible != nil && !*ix.Reversible {
		return true
	}
	if ix.DecisionClass != "" && ix.DecisionClass != proto.DecisionDirection {
		return true
	}
	if ix.ToolName == "ask_user" {
		if len(ix.ToolInput) == 0 {
			return true
		}
		var rights struct {
			DecisionScope string `json:"decision_scope"`
			WhyOwner      string `json:"why_owner"`
			OwnerAction   string `json:"owner_action"`
			Reversible    *bool  `json:"reversible"`
		}
		if json.Unmarshal(ix.ToolInput, &rights) != nil {
			return true
		}
		if rights.OwnerAction != "" || (rights.Reversible != nil && !*rights.Reversible) {
			return true
		}
		switch rights.DecisionScope {
		case "internal":
			if rights.WhyOwner != "" {
				return true
			}
		case "", "owner":
			if rights.WhyOwner != whyPriority && rights.WhyOwner != whyAcceptance {
				return true
			}
		default:
			return true
		}
		if src := questionOwnerSource(ix); src == cardSecretForm || src == cardPlanMoney {
			return true
		}
	}
	return delegateHardBlock(ix)
}

func (s *Service) delegatePolicyBlocked(ctx context.Context, ix proto.Interaction, session *proto.Session) bool {
	if pol := s.ixPolicy(ctx, ix); pol.ConfirmOutbound || pol.Redact {
		return true
	}
	if session != nil {
		if pol := s.trackPolicy(ctx, runSpace(*session)); pol.ConfirmOutbound || pol.Redact {
			return true
		}
		if session.Assistant {
			if pol := s.selfPolicy(ctx, session.SessionID); pol.ConfirmOutbound || pol.Redact {
				return true
			}
		}
	}
	if ix.SessionID != "" {
		noted, err := s.readNotedSpaces(ctx, []string{ix.SessionID})
		if err != nil {
			return true
		}
		if sp := noted[ix.SessionID]; sp != "" {
			if pol := s.trackPolicy(ctx, sp); pol.ConfirmOutbound || pol.Redact {
				return true
			}
		}
	}
	if s.ensureTodosLoaded(ctx) != nil {
		return true
	}
	machine := s.canonical(ix.MachineID)
	if t, open := s.openTodoOfAgent(machine, ix.SessionID); open && s.todoPolicyBlocked(ctx, machine, t) {
		return true
	}
	if ix.MachineID != "" && ix.MachineID != machine {
		if t, open := s.openTodoOfAgent(ix.MachineID, ix.SessionID); open && s.todoPolicyBlocked(ctx, ix.MachineID, t) {
			return true
		}
	}
	if s.justMeNow(ix.MachineID, ix.SessionID) || (machine != ix.MachineID && s.justMeNow(machine, ix.SessionID)) {
		return true
	}
	if _, guest, err := s.guestOf(ctx, ix.MachineID, ix.SessionID); err != nil || guest {
		return true
	}
	return false
}

// Delegate is assistant.delegate: answer ix for the user, or say what the user should know to answer it.
func (s *Service) Delegate(ctx context.Context, p DelegateParams) (DelegateResult, error) {
	ix := p.Interaction
	asIs := DelegateResult{}
	if delegateBlockedInteraction(ix) {
		return asIs, nil
	}
	c, ok := s.session(ctx, ix.MachineID, ix.SessionID)
	if !ok {
		return asIs, nil
	}
	hello := s.hello(ctx)
	if s.delegatePolicyBlocked(ctx, ix, &c) {
		return asIs, nil
	}
	if (ix.ToolName == "ask_user" || c.Assistant) && !delegateRulesConfigured(hello) {
		return asIs, nil // assistant/agy or ask_user delegation requires explicit agents.delegate.rules
	}
	if ix.ToolName == workCardTool && !s.workCardDelegable(ix) {
		return asIs, nil
	}
	in := s.delegateInput(ctx, ix, c)
	sys := prompts.AgentDelegate{Language: answerLanguage(hello.Locale), Owner: strings.TrimSpace(hello.Owner), Rules: strings.TrimSpace(hello.Agents.Delegate.Rules)}
	res, err := judgeDelegateWith(ctx, s.models().PurposeModel("agent.delegate"), sys, in, ix)
	if err != nil {
		s.workEvent(ix.MachineID, ix.SessionID, "delegate_failed", map[string]any{"error": clip(err.Error(), 200)})
		return asIs, err
	}
	kind := "delegate_asked"
	if res.Answer {
		kind = "delegate_answered"
	}
	s.workEvent(ix.MachineID, ix.SessionID, kind, map[string]any{"questions": len(ix.Questions)})
	return res, nil
}

// judgeDelegateWith asks m whether the assistant answers ix for the user, with sys (the user's rules) and in (what was
// read around the question), and applies the hub's rules to what it answers (delegateResult). It reads nothing else,
// so a behaviour check can run it on written-out questions (#2586, delegate_judge_live_test.go).
func judgeDelegateWith(ctx context.Context, m jsonModel, sys prompts.AgentDelegate, in prompts.AgentDelegateInput, ix proto.Interaction) (DelegateResult, error) {
	in.Language = sys.Language // System and data wrappers use the same captured locale.
	var out delegateOut
	if err := m.JSON(ctx, prompts.RenderAgentDelegate(sys), prompts.RenderAgentDelegateInput(in), &out); err != nil {
		return DelegateResult{}, err
	}
	return delegateResult(ix, out, time.Now()), nil
}

// delegateResult turns the model's answer into the hub's: an answer only when it is a full, valid one that sets off
// nothing on a red line; anything else is left to the user, with the context the model gave.
func delegateResult(ix proto.Interaction, out delegateOut, now time.Time) DelegateResult {
	ask := &proto.Delegate{What: clip(oneLine(out.What), 120), WhyNow: clip(oneLine(out.WhyNow), 120),
		Recommend: clip(oneLine(out.Rec), 120), Cost: clip(oneLine(out.Cost), 120), Reason: clip(oneLine(out.Reason), 120)}
	deadline := now.Add(delegateDeadline).UTC()
	if !ix.ExpiresAt.IsZero() && ix.ExpiresAt.Before(deadline) {
		deadline = ix.ExpiresAt.UTC()
	}
	ask.Deadline = &deadline
	if out.Decision != "answer" {
		return DelegateResult{Ask: ask}
	}
	// Unattended delegation still chooses offered options only. Free text is
	// available to the authorized supervisor through interaction_answer.
	for _, q := range ix.Questions {
		if len(q.Options) == 0 {
			return DelegateResult{Ask: ask}
		}
	}
	raw, _ := json.Marshal(out.Answers)
	answers, err := interactionAnswers(ix, raw)
	if err != nil {
		return DelegateResult{Ask: ask}
	}
	if picksRisky(ix, answers) {
		// It would have the agent do something on a red line: the user's, with what the model picked recommended.
		ask.Reason, ask.Recommend = "", answerLine(ix, answers)
		return DelegateResult{Ask: ask}
	}
	return DelegateResult{Answer: true, Answers: answers, Reason: clip(oneLine(out.Reason), 120)}
}

// picksRisky: one of the options picked, or the question/summary it affirms, is a step the assistant must not set off
// (riskyWords / delegateRedLine: push, deploy, merge, send-as-user, spend, delete, permissions…). Pure standalone
// hold-offs ("Don't merge yet", "先不合并") without risky descriptions or option actions set off nothing.
func picksRisky(ix proto.Interaction, answers map[string]string) bool {
	for _, q := range ix.Questions {
		raw := answers[q.Question]
		labels := []string{raw}
		if q.MultiSelect {
			labels = strings.Split(raw, ", ")
		}
		for _, label := range labels {
			var matched *proto.QuestionOption
			for i := range q.Options {
				if q.Options[i].Label == label {
					matched = &q.Options[i]
					break
				}
			}
			if matched != nil && matched.Action != "" {
				return true
			}
			desc := ""
			if matched != nil {
				desc = matched.Description
			}
			if holdsOff(label) && !optionDescriptionUnsafe(desc) {
				continue
			}
			texts := []string{label, desc, q.Question, q.Header, ix.Summary}
			if risky(texts...) || delegateRedLine(texts...) {
				return true
			}
		}
	}
	return false
}

// answerLine is answers in a line, the questions' order ("A; B" with a full-width semicolon).
func answerLine(ix proto.Interaction, answers map[string]string) string {
	var parts []string
	for _, q := range ix.Questions {
		if a := answers[q.Question]; a != "" {
			parts = append(parts, a)
		}
	}
	return clip(strings.Join(parts, "；"), 120)
}

// workCardDelegable: one of the manager's own cards may be answered for the user. Not one that asks to open a link
// (an authorization) or to go ahead with a risky step: those are the user's by design (agents_work_act.go actOn).
func (s *Service) workCardDelegable(ix proto.Interaction) bool {
	e, ok := s.workEntry([2]string{ix.MachineID, ix.SessionID})
	if !ok || e.InteractionID != ix.ID {
		return true // its work moved on; the card is what it asks
	}
	return e.Work.Link == nil && !risky(e.Work.Then)
}

// delegateInput gathers what the model reads about ix: the agent, its recent turns, its task and the calls made on it.
func (s *Service) delegateInput(ctx context.Context, ix proto.Interaction, c proto.Session) prompts.AgentDelegateInput {
	name := ix.MachineID
	if d, ok := s.device(ctx, ix.MachineID); ok && d.Name != "" {
		name = d.Name
	}
	in := prompts.AgentDelegateInput{
		Now: time.Now().In(s.location(ctx)).Format("2006-01-02 15:04 Mon"), Agent: agentLabel(c), Machine: name, Cwd: c.Cwd,
		Project: strings.Join(first(s.projectsFor(ctx, ix.MachineID, c.SessionID, c.Cwd), 3), "、"),
	}
	if t, ok := s.todoOfSession(ctx, ix.MachineID, ix.SessionID); ok {
		in.Task = clip(strings.TrimSpace(t.Title+"\n"+t.Notes), 600)
		in.Decisions = s.todoDecisionsContext(ctx, t.ID)
	} else if ix.TaskTitle != "" {
		in.Task = ix.TaskTitle
	}
	in.Asks, in.Reply = s.recentTurns(ctx, ix.MachineID, ix.SessionID)
	if in.Reply == "" {
		in.Reply = clipMiddleRunes(strings.TrimSpace(c.LastText), 800)
	}
	if (ix.ToolName == workCardTool || ix.ToolName == "ask_user") && ix.Summary != "" && in.Reply == "" {
		in.Reply = ix.Summary
	}
	for _, q := range ix.Questions {
		dq := prompts.DelegateQuestion{Question: q.Question, MultiSelect: q.MultiSelect}
		for _, o := range q.Options {
			dq.Options = append(dq.Options, prompts.DelegateOption{Label: o.Label, Description: o.Description})
		}
		in.Questions = append(in.Questions, dq)
	}
	return in
}

// recentTurns are the user's messages in the agent's last few turns (oldest first, clipped) and its last reply.
func (s *Service) recentTurns(ctx context.Context, machine, sid string) (asks []string, reply string) {
	var res struct {
		Items []proto.Item `json:"items"`
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := s.call(cctx, machine, DeviceSessionItems, map[string]any{"session_id": sid, "turns": 3, "fold_work": true}, &res); err != nil {
		return nil, ""
	}
	for _, it := range res.Items {
		if it.Kind != proto.KindText || strings.TrimSpace(it.Text) == "" {
			continue
		}
		switch it.Role {
		case "user":
			asks = append(asks, clipMiddleRunes(strings.TrimSpace(it.Text), 400))
		case "assistant":
			reply = it.Text
		}
	}
	if len(asks) > 3 {
		asks = asks[len(asks)-3:]
	}
	return asks, clipMiddleRunes(strings.TrimSpace(reply), 1200)
}

// todoOfSession is the open todo the agent machine/sid works for, a task or not.
func (s *Service) todoOfSession(ctx context.Context, machine, sid string) (Todo, bool) {
	if s.ensureTodosLoaded(ctx) != nil {
		return Todo{}, false
	}
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	t := s.todos.todos[s.todos.activeBySession[[2]string{machine, sid}]]
	if t == nil || t.DoneAt != nil {
		return Todo{}, false
	}
	return copyTodoLocked(t), true
}

// holdOffCompoundPattern rejects compound or continuation clauses that can hide a risky step after a hold-off prefix.
var holdOffCompoundPattern = lazyre.New(`(?i)[,，;；、&+/|\n\r]|->|→|\b(?:then|and|instead|just|force|proceed|actually|still|anyway)\b|直接|继续|强制|改为|转而|而是|然后|并且|立刻|马上|执行`) // i18n-ignore: compound hold-off guard

// holdOffStandalone are whole-phrase deferrals that must never carry a risky or P0 red-line verb.
var holdOffStandalone = []string{
	"not now", "hold off", "hold on", "hold", "skip", "cancel", "wait", "defer", "no",
	"取消", "算了", "等等", "先等等", "先不管", "先跳过", "跳过", "暂缓", "搁置", "否", // i18n-ignore: hold-off option labels
}

// holdOffNegatedPrefixes directly negate one following action verb ("先不合并", "先不部署", "don't merge yet").
// Bare single-character "不" is intentionally excluded so compound phrases cannot piggyback on it.
var holdOffNegatedPrefixes = []string{
	"don't", "do not",
	"先不", "暂不", "不要", "不用", "先别", "别", // i18n-ignore: hold-off negation prefixes
}

// holdOffExactNegations are explicit negated Chinese action labels without bare "不" wildcarding.
var holdOffExactNegations = []string{
	"不合并", "不发送", "不推送", "不部署", "不删除", "不删", "不发", "不推", "不执行", "不继续", "不改", "不补", // i18n-ignore: hold-off negated labels
}

func isASCIIHoldOff(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func hasHoldOffPrefix(s, prefix string) bool {
	if !strings.HasPrefix(s, prefix) {
		return false
	}
	if len(s) == len(prefix) {
		return true
	}
	if isASCIIHoldOff(prefix) {
		next := s[len(prefix)]
		return next == ' ' || next == '\t'
	}
	return true
}

func optionDescriptionUnsafe(desc string) bool {
	if strings.TrimSpace(desc) == "" {
		return false
	}
	return holdOffCompoundPattern.MatchString(desc) || risky(desc) || delegateRedLine(desc)
}

// holdsOff: label is a short, single-clause deferral ("Don't merge yet", "先不合并", "Not now").
// Compound clauses ("不用等，直接删库", "skip, push"), P0 red lines, and bare "不" prefixes are never treated as holding off.
func holdsOff(label string) bool {
	l := strings.ToLower(strings.TrimSpace(label))
	if l == "" || utf8.RuneCountInString(l) > 16 {
		return false
	}
	if holdOffCompoundPattern.MatchString(l) {
		return false
	}
	trimmed := strings.TrimRight(l, ".!。！?？ ")
	for _, exact := range holdOffExactNegations {
		if trimmed == exact {
			return true
		}
	}
	for _, w := range holdOffStandalone {
		if !hasHoldOffPrefix(trimmed, w) {
			continue
		}
		if risky(trimmed) || delegateRedLine(trimmed) {
			return false
		}
		return true
	}
	for _, w := range holdOffNegatedPrefixes {
		if !hasHoldOffPrefix(trimmed, w) {
			continue
		}
		rest := strings.TrimSpace(strings.TrimPrefix(trimmed, w))
		if delegateRedLine(rest) {
			return false
		}
		if !isASCIIHoldOff(w) && (strings.ContainsAny(rest, " \t") || utf8.RuneCountInString(rest) > 4) {
			return false
		}
		return true
	}
	return false
}
