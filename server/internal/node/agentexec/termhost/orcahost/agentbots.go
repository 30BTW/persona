package orcahost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/nwverse/persona/server/internal/agents"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/journalwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

// acceptedResult is agentbot.send's {"accepted":true} receipt (agents.BotSendReceipt).
type acceptedResult struct {
	Accepted bool `json:"accepted"`
}

// Registered bot endpoints use the same Orca client as the structured-session bridge. The manager supplies an exact
// session ID, or a bot ID whose open Home Chat this node resolves (bots.chats) on every call; this node never selects a
// first/default bot or another chat, and the manager never dials Orca. agentbot.roster and agentbot.items list the
// computer's bots and a bot's open items for the manager's discovery and the assistant's tools (#16891).
func HandleAgentBot(ctx context.Context, method string, raw json.RawMessage, orcaClient func() *Runtime) (any, error) {
	switch method {
	case "agentbot.roster":
		return new(BotRoster).Read(ctx, orcaClient(), nil, nil) // the node's own answer remembers and names sessions (roster.go)
	case "agentbot.items":
		var req struct {
			BotID    string                 `json:"bot_id"`
			Statuses []proto.OrcaItemStatus `json:"statuses"`
		}
		if err := json.Unmarshal(raw, &req); err != nil || !validBotRef(req.BotID) {
			return nil, agentBotRPCError("invalid", "invalid bot items request")
		}
		items, err := orcaClient().BotItems(ctx, proto.OrcaRef(req.BotID), req.Statuses...)
		if err != nil {
			return nil, agentBotRosterError(err)
		}
		return items, nil
	case "agentbot.describe", "agentbot.history":
		var req agents.BotHistoryRequest
		if err := json.Unmarshal(raw, &req); err != nil || (req.SessionID == "") == (req.BotID == "") ||
			req.BotID != "" && !validBotRef(req.BotID) {
			return nil, agentBotRPCError("invalid", "invalid bot history request")
		}
		limit := req.Limit
		if method == "agentbot.describe" {
			limit = 1
		}
		c := orcaClient()
		session := req.SessionID
		if req.BotID != "" {
			home, err := agentBotHome(ctx, c, req.BotID)
			if err != nil {
				return nil, err
			}
			session = home
		}
		page, err := agentBotRead(ctx, c, session, req.Cursor, limit)
		if err != nil {
			return nil, agentBotReadError(err)
		}
		return page, nil
	case "agentbot.send":
		var req agents.BotSendRequest
		if err := json.Unmarshal(raw, &req); err != nil || req.SessionID == "" || req.OperationID == "" || req.Text == "" ||
			req.BotID != "" && !validBotRef(req.BotID) {
			return nil, agentBotRPCError("invalid", "invalid bot send request")
		}
		c := orcaClient()
		if req.BotID != "" {
			// The operation was fixed for this chat: a bot that has started another Home Chat since is not followed with
			// it (the user reads the new chat first and sends again), and nothing is written.
			home, err := agentBotHome(ctx, c, req.BotID)
			if err != nil {
				return nil, err
			}
			if home != req.SessionID {
				return nil, agentBotRPCError("conflict", "bot started a new Home Chat")
			}
		}
		page, err := agentBotRead(ctx, c, req.SessionID, "", 1)
		if err != nil {
			return nil, agentBotReadError(err)
		}
		if !page.CanSend {
			return nil, agentBotRPCError("not_found", "bot session is not active")
		}
		// The operation ID and exact payload fingerprint were fixed before this call. No retryUnknown/auto-repost is used.
		err = c.SendSession(ctx, orcart.Write{SessionID: req.SessionID, Fence: page.Fence, OperationID: req.OperationID}, req.Text, nil)
		if err != nil {
			return nil, agentBotSendError(err)
		}
		return acceptedResult{Accepted: true}, nil
	default:
		return nil, agentBotRPCError("invalid", "unsupported bot method")
	}
}

// validBotRef: an Orca bot id as a request may carry one.
func validBotRef(id string) bool { return id != "" && len(id) <= 200 && strings.TrimSpace(id) == id }

// agentBotHome is the bot's open Home Chat (bots.chats); not_found when the bot is gone or has none open.
func agentBotHome(ctx context.Context, c *orcart.Client, botID string) (string, error) {
	home, _, _, err := c.BotHome(ctx, proto.OrcaRef(botID))
	switch {
	case err != nil && (orcart.IsCode(err, "bot_not_found") || orcart.IsCode(err, "invalid_argument")):
		return "", agentBotRPCError("not_found", "bot is not on this computer")
	case err != nil:
		return "", agentBotReadError(err)
	case home == "":
		return "", agentBotRPCError("not_found", "bot has no open Home Chat")
	}
	return string(home), nil
}

func agentBotRosterError(err error) error {
	switch {
	case orcart.IsCode(err, "bot_not_found"):
		return agentBotRPCError("not_found", "bot is not on this computer")
	case errors.Is(err, orcart.ErrNotRunning):
		return agentBotRPCError("unavailable", "bot runtime is unavailable")
	}
	return agentBotRPCError("unavailable", "bots are unavailable")
}

// agentBotPageWithFence carries the write fence out of band; it is not exposed in personal-Agent messages.
type agentBotPageWithFence struct {
	agents.BotPage
	Fence  int64  `json:"-"`
	folder string // where the chat runs
}

func agentBotRead(ctx context.Context, c *orcart.Client, sessionID, cursor string, limit int) (*agentBotPageWithFence, error) {
	if limit == 0 {
		limit = 40
	}
	trees, _, _, err := c.Worktrees(ctx, "")
	if err != nil {
		return nil, err
	}
	var bound *orcart.AgentRow
	folder := ""
	for _, tree := range trees {
		if tree.HostID != "" && tree.HostID != "local" {
			continue
		}
		for i := range tree.Agents {
			row := &tree.Agents[i]
			orcaID, ok := orcart.SessionOf(row.PaneKey)
			if !ok || orcaID != sessionID {
				continue
			}
			if bound != nil {
				return nil, agentBotRPCError("conflict", "bot session binding is ambiguous")
			}
			bound, folder = row, tree.Path
		}
	}
	if bound == nil {
		return nil, agentBotRPCError("not_found", "bot session is not active")
	}
	history, err := c.History(ctx, sessionID, cursor, limit)
	if err != nil {
		return nil, err
	}
	rows, older, next := ownRows(history.Items), history.HasOlder, history.NextCursor
	// The bot's steps are told with the words before them, and a change with its call, so a page goes back to those.
	for reads := 1; limit > 1 && reads < agentBotReads && older && (!startsWithWords(rows) || lacksCallOf(rows, nil)); reads++ {
		more, err := c.History(ctx, sessionID, next, limit)
		if err != nil {
			return nil, err
		}
		rows, older, next = append(ownRows(more.Items), rows...), more.HasOlder, more.NextCursor
	}
	page := &agentBotPageWithFence{BotPage: agents.BotPage{CanSend: true, Working: history.Working, RankTimeMs: bound.UpdatedAt,
		Messages: botMessages(rows, older), HasMore: older, NextCursor: next, SessionID: sessionID}, Fence: history.Fence, folder: folder}
	for _, m := range page.Messages {
		page.RankTimeMs = max(page.RankTimeMs, m.CreateTimeMs)
	}
	return page, nil
}

const (
	agentBotReads = 5   // the most reads one page of a bot's chat takes
	agentBotSteps = 100 // the most steps a line of them lists
)

// startsWithWords: the first of rows Agents → Bots shows is something said, not a step of the bot's work.
func startsWithWords(rows []orcart.JournalItem) bool {
	for _, row := range rows {
		if _, words := botWords(row.Body); len(words) > 0 {
			return true
		}
		if len(botSteps(row, false)) > 0 {
			return false
		}
	}
	return false
}

// botMessages are a chat's rows as Agents → Bots shows them: what the owner and the bot said, and the bot's work between
// one and the next as a single line the apps keep closed. Everything else stays in the chat itself: thinking, Orca's
// notes, and what a schedule, another agent or anyone else but the owner wrote to the bot, which would stand there as the
// owner's words. older: the chat goes on before rows, so work before their first words began on the page before.
func botMessages(rows []orcart.JournalItem, older bool) []agents.Message {
	out := []agents.Message{}
	var steps []botStep
	// The line goes with the bot's words before it, else on its own under the id of the owner's: work that goes on renews it.
	line := func() {
		var said agents.Message
		if len(out) > 0 {
			said = out[len(out)-1]
		}
		switch {
		case len(steps) == 0 || said.ExternalID == "" && older:
		case said.Role == journalwire.RoleAssistant:
			out[len(out)-1].Blocks = append(said.Blocks, botLine(steps))
		default:
			out = append(out, agents.Message{ExternalID: "steps:" + said.ExternalID, Role: journalwire.RoleAssistant,
				CreateTimeMs: steps[len(steps)-1].at, Position: steps[0].place, Blocks: []agents.Block{botLine(steps)}})
		}
		steps = nil
	}
	rows = ownRows(rows)
	_, taken := callChanges(rows)
	for i, row := range rows {
		if role, words := botWords(row.Body); len(words) > 0 && row.ItemID != "" {
			line()
			out = append(out, agents.Message{ExternalID: row.ItemID, Role: role, CreateTimeMs: row.ObservedAt, Position: row.Sequence, Blocks: words})
		}
		steps = append(steps, botSteps(row, taken[i])...)
	}
	line()
	return out
}

// botWords are who says a message and its words, as blocks every app draws: none for a message of anyone but the owner
// and the bot, nor for a reply that only says there is nothing to say.
func botWords(body orcart.JournalBody) (role string, blocks []agents.Block) {
	ofBot := body.Role == journalwire.RoleAssistant
	if body.Kind != journalwire.KindMessage || !ofBot && (body.Role != journalwire.RoleUser || !fromOwner(body)) ||
		body.Command != nil && body.Command.Idle {
		return "", nil
	}
	for _, b := range body.Blocks {
		switch b.Type {
		case journalwire.BlockText:
			var text string
			if ofBot {
				words, pages := transcript.OrcaVisuals(b.Text)
				words, _ = transcript.ReadOrcaReply(words)
				text = words
				if len(pages) > 0 {
					text = strings.TrimSpace(words + "\n\n" + visualNames(pages))
				}
			} else {
				text = rowInput(body, b.Text).Text
			}
			if strings.TrimSpace(text) != "" {
				blocks = append(blocks, agents.Block{Type: b.Type, Text: text})
			}
		case journalwire.BlockImage:
			blocks = append(blocks, agents.Block{Type: "attachment", Name: path.Base(firstOf(b.Path, b.URL))})
		}
	}
	return body.Role, blocks
}

// botStep is one tool call: the tool, how far it is, what it is about, and where it stands.
type botStep struct {
	tool, about string
	state       journalwire.CallState
	place, at   int64
}

// botSteps are the tool calls a row holds, or the changes it does (taken: the call that made them tells of them).
func botSteps(row orcart.JournalItem, taken bool) (steps []botStep) {
	add := func(tool, about string, state journalwire.CallState) {
		steps = append(steps, botStep{tool: tool, about: firstLine(about), state: state, place: row.Sequence, at: row.ObservedAt})
	}
	call := func(name string, input journalwire.CallInput, mcp *journalwire.JournalMCP, state journalwire.CallState) {
		tool, in := chatCall(name, input, mcp)
		add(tool, in.text("command", "file_path", "url", "query", "pattern", "description", "prompt", "path"), state)
	}
	switch body := row.Body; body.Kind {
	case journalwire.KindToolCall:
		call(body.Name, body.Input, body.MCP, body.State)
	case journalwire.KindDiff:
		if !taken {
			for _, c := range changesOf(body) {
				add(toolEdit, c.path, journalwire.CallCompleted)
			}
		}
	case journalwire.KindMessage:
		for _, b := range body.Blocks {
			if b.Type == journalwire.BlockToolCall && b.Name != codexAsyncQuestion {
				call(b.Name, b.Input, nil, journalwire.CallState(b.State))
			}
		}
	}
	return steps
}

// botLine is some work as one step the apps draw closed: which tools how often, how far the last one is, and what each
// was about.
func botLine(steps []botStep) agents.Block {
	var tools, list []string
	times := map[string]int{}
	last := steps[len(steps)-1]
	state := last.state
	for _, s := range steps {
		if times[s.tool]++; times[s.tool] == 1 {
			tools = append(tools, s.tool)
		}
		if s.state == journalwire.CallRunning {
			state = s.state
		}
		list = append(list, strings.TrimSuffix(s.tool+": "+s.about, ": "))
	}
	for i, tool := range tools {
		if times[tool] > 1 {
			tools[i] = fmt.Sprintf("%s ×%d", tool, times[tool])
		}
	}
	b := agents.Block{Type: journalwire.BlockToolCall, Name: strings.Join(tools, ", "), Status: string(state), Summary: last.about}
	if len(steps) > 1 {
		b.Input, _ = json.Marshal(list[max(0, len(list)-agentBotSteps):])
	}
	return b
}

func agentBotRPCError(code, message string) *rpc.Error {
	return &rpc.Error{Code: code, Message: message}
}

func agentBotErrorIs(err error, code string) bool {
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == code
}

func agentBotReadError(err error) error {
	var re *rpc.Error
	if errors.As(err, &re) {
		return err
	}
	if orcart.IsCode(err, "agent_session_identity_required") || orcart.IsCode(err, "agent_session_not_found") {
		return agentBotRPCError("not_found", "bot session is not active")
	}
	if errors.Is(err, orcart.ErrNotRunning) {
		return agentBotRPCError("unavailable", "bot runtime is unavailable")
	}
	return agentBotRPCError("unavailable", "bot history is unavailable")
}

func agentBotSendError(err error) error {
	switch {
	case orcart.IsCode(err, "agent_session_operation_unknown"):
		return agentBotRPCError("unknown", "bot send outcome is unknown")
	case orcart.IsCode(err, "agent_session_payload_mismatch"):
		return agentBotRPCError("conflict", "bot operation payload changed")
	case orcart.IsCode(err, "agent_session_identity_required"), orcart.IsCode(err, "agent_session_not_found"):
		return agentBotRPCError("not_found", "bot session is not active")
	case errors.Is(err, orcart.ErrNotRunning):
		return agentBotRPCError("unavailable", "bot runtime is unavailable")
	case orcart.Refused(err):
		return agentBotRPCError("refused", "bot refused the send")
	default:
		// A transport/decode failure after a write may leave its outcome unknown. Never turn it into a fresh send.
		return agentBotRPCError("unknown", "bot send outcome is unknown")
	}
}
