package orcahost

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/journalwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A chat's controls (#17046, docs/integrations/orca.md "Structured sessions"): its permission mode, plan mode
// (Orca's interactionMode), effort and model (agentSession.setOption), its name (agentSession.rename), a rewind
// (agentSession.rewind) and its read mark (bridge_read.go). An Orca without the method a control
// needs (status.get's capabilities) refuses it, and says so in the user's words.

// orcaStatusMaxAge: the runtime's status (which controls its chats take) is read again at most this often.
const orcaStatusMaxAge = time.Minute

// orcaPermissionModes are the permission modes Orca's chats take, by provider, in Orca's words (Orca 1.4.277's own
// table); a provider not in it (pi, aug, one Orca adds later) takes none, as in Orca.
var orcaPermissionModes = map[string][]string{
	"claude": {"ask", "accept-edits", "auto", "full-access"}, "qwen-code": {"ask", "accept-edits", "auto", "full-access"},
	"devin": {"ask", "accept-edits", "auto", "full-access"}, "codebuddy": {"ask", "accept-edits", "auto", "full-access"},
	"codex": {"ask", "auto", "full-access"}, "kimi": {"ask", "auto", "full-access"}, "goose": {"ask", "auto", "full-access"},
	"droid": {"ask", "auto", "full-access"}, "antigravity": {"ask", "accept-edits", "full-access"},
	"hermes": {"ask", "accept-edits", "full-access"}, "grok": {"ask", "full-access"}, "opencode": {"ask", "full-access"},
	"opencode2": {"ask", "full-access"}, "omp": {"ask", "full-access"}, "copilot": {"ask", "full-access"},
	"cursor": {"ask", "full-access"}, "kiro": {"ask", "full-access"}, "kilo": {"ask", "full-access"},
	"mimo-code": {"ask", "full-access"}, "gemini": {"ask", "full-access"}, "cline": {"ask", "full-access"},
}

// orcaTakes: Orca's chats of provider agent take permission mode m (Orca's word).
func orcaTakes(agent, m string) bool {
	return m != "" && slices.Contains(orcaPermissionModes[agent], m)
}

// orcaTakesPlan: the chat takes plan mode, Orca's interaction mode: a Claude chat always, another provider's when its
// options report an interaction mode (Orca reports one only for a provider that takes it).
func orcaTakesPlan(agent string, o *orcart.Options) bool {
	return agent == "claude" || o != nil && o.InteractionMode != ""
}

// status is the runtime's status.get, read again at most every orcaStatusMaxAge; nil while it cannot be read.
func (b *Bridge) status(ctx context.Context) *orcart.Status {
	b.mu.Lock()
	st, at := b.st, b.stAt
	b.mu.Unlock()
	if st != nil && time.Since(at) < orcaStatusMaxAge {
		return st
	}
	got, err := b.c.Probe(ctx)
	b.mu.Lock()
	defer b.mu.Unlock()
	if err == nil {
		b.st, b.stAt = got, time.Now()
	}
	return b.st
}

// orcaControls adds to a chat's row what its controls are now (runtimes.md "What to implement", modes): a Claude chat
// takes Claude Code's chips, full access included at any time (bypass_available); another provider's chat lists the
// permission modes Orca takes for it (capabilities.permission_modes: its approval as default, full access as
// bypassPermissions, plan where it takes Orca's interaction mode) and the efforts its model has; a chat Orca cannot
// rewind says so, and one it can whether the files can go back too. An Orca that changes permission modes only in its
// own apps (takes false, answers.go) leaves a chat, Claude's too, the one it runs in and plan.
func orcaControls(row *orcawire.SessionRow, agent string, o *orcart.Options, st *orcart.Status, takes bool) {
	caps := &orcawire.SessionCaps{Rewind: st.Has(orcart.CapChatRewind) && o != nil && o.Rewind}
	caps.RewindCode = caps.Rewind && st.Has(orcart.CapChatRewindFiles)
	if agent != "claude" || !takes {
		for _, mode := range proto.PermissionModes {
			if mode == "plan" && orcaTakesPlan(agent, o) ||
				orcaTakes(agent, orcaModes[mode]) && (takes || o != nil && o.PermissionMode == orcaModes[mode]) {
				caps.PermissionModes = append(caps.PermissionModes, mode)
			}
		}
	}
	if agent == "claude" {
		row.BypassAvailable = true
	} else {
		if o != nil {
			var efforts []string
			for _, e := range o.Efforts[o.Model] {
				if slices.Contains(proto.EffortLevels, e) { // the levels session.modes takes (validModes)
					efforts = append(efforts, e)
				}
			}
			if len(efforts) > 0 {
				row.Efforts = efforts
			}
		}
	}
	row.Capabilities = caps
}

// orcaRowMode is a row's permission mode in Persona's words: plan while Orca's interaction mode is, else Orca's
// permission mode; "" for one Persona has no word for.
func orcaRowMode(o *orcart.Options) string {
	if o == nil {
		return ""
	}
	if o.InteractionMode == "plan" {
		return "plan"
	}
	for mode, theirs := range orcaModes {
		if theirs == o.PermissionMode {
			return mode
		}
	}
	return ""
}

// setModes is session.modes on chat orca of provider agent: the model first (the effort chosen with it is the new
// model's), then the effort, then the permission mode. Plan is Orca's interaction mode; any other mode leaves plan
// first. A mode Orca does not take for the chat, or not from here, is refused before anything changes; the permission
// mode the chat has already is not set again then, only left plan for.
func (b *Bridge) setModes(ctx context.Context, orca, agent, mode, effort, model string) error {
	var o *orcart.Options
	b.mu.Lock()
	if h := b.heads[orca]; h != nil {
		o = h.opts
	}
	b.mu.Unlock()
	theirs, change := "", true // the permission mode in Orca's words, and whether it is to be set
	switch {
	case mode == "plan":
		if !orcaTakesPlan(agent, o) {
			return orcaChatErr("unsupported", "orca_mode_unsupported", nil, mode)
		}
	case mode != "":
		if theirs = orcaModes[mode]; !orcaTakes(agent, theirs) {
			return orcaChatErr("unsupported", "orca_mode_unsupported", nil, mode)
		}
		if !b.takesAnswers(ctx) {
			if o == nil || o.PermissionMode != theirs {
				return orcaChatErr("unsupported", "orca_mode_in_orca", nil, "")
			}
			change = false
		}
	}
	set := func(key, value string) error { return b.c.SetOption(ctx, b.write(orca, ""), key, value) }
	var err error
	if model != "" {
		err = set("model", model)
	}
	if err == nil && effort != "" {
		err = set("effort", effort)
	}
	if err == nil && mode != "" {
		switch {
		case mode == "plan":
			err = set("interactionMode", "plan")
		case o != nil && o.InteractionMode == "plan":
			if err = set("interactionMode", "default"); err == nil && change {
				err = set("permissionMode", theirs)
			}
		case change:
			err = set("permissionMode", theirs)
		}
	}
	if orcart.PersonOnly(err) {
		b.answersInOrca()
		err = orcaChatErr("unsupported", "orca_mode_in_orca", nil, "")
	}
	b.reread(orca, false)
	return err
}

// reread has the next refresh read a chat's options again (a change from Persona shows at once), and its head too when
// head is set (a rewind moves a Claude chat to another Claude session). What was read stays meanwhile.
func (b *Bridge) reread(orca string, head bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if h := b.heads[orca]; h != nil {
		c := *h
		c.optsAt, c.optsRev = time.Time{}, -1
		if head && !c.readAt.IsZero() {
			c.readAt, c.readRev = time.Now().Add(-orcaHeadRetry), -1
		}
		b.heads[orca] = &c
	}
}

// rename is session.rename: agentSession.rename, on an Orca that has it.
func (b *Bridge) rename(ctx context.Context, orca, title string) error {
	if !b.status(ctx).Has(orcart.CapChatRename) {
		return orcaChatErr("unsupported", "orca_rename_unsupported", nil, "")
	}
	if err := b.c.Rename(ctx, orca, title); err != nil {
		return err
	}
	trimmed := strings.TrimSpace(title)
	b.mu.Lock()
	b.treesID, b.tabsAt = "", time.Time{} // the next refresh reads the new name
	b.tabsGen++
	next := maps.Clone(b.tabCustomTitles)
	if next == nil {
		next = map[string]string{}
	}
	if trimmed == "" {
		delete(next, orca)
	} else {
		next[orca] = trimmed
	}
	b.tabCustomTitles = next
	b.mu.Unlock()
	b.bots.noteRename(orca, trimmed)
	b.local.NameChat(orca, trimmed)
	return nil
}

// orcaRewindPages bounds how far back a rewind looks for the user's message: Orca's pages are 200 rows.
const orcaRewindPages = 10

// rewind is session.rewind: the chat goes back to before one of the user's messages (rewindTarget), and the files of its
// folder to what they were then where p asks for that (agentSession.rewind). Files Orca kept no checkpoint of are refused
// with nothing changed. Orca puts the files back after the conversation: when they do not follow, the error says so. When
// its answer gets lost it is asked once more, as the same operation, which Orca does once.
func (b *Bridge) rewind(ctx context.Context, orca string, p orcaControlParams) (any, error) {
	st, files := b.status(ctx), p.Restore == restoreCodeAndConversation
	if !st.Has(orcart.CapChatRewind) {
		return nil, rewindError(rewindUnsupported, "This Orca cannot rewind chats.")
	}
	if p.Restore != "" && p.Restore != restoreConversation && (!files || !st.Has(orcart.CapChatRewindFiles)) {
		return nil, rewindError(rewindUnsupported, "This Orca rewinds the conversation only.")
	}
	to, err := b.rewindTarget(ctx, orca, p)
	if err != nil {
		return nil, err
	}
	if files {
		why, err := b.c.RewindCheckpoint(ctx, orca, to.id)
		if err != nil {
			return nil, orcaWriteErr(err)
		}
		if err := orcaFilesRefusal(why); err != nil {
			return nil, err
		}
	}
	w := b.write(orca, "")
	restored, partly, err := b.c.Rewind(ctx, w, to.id, to.epoch, files)
	if answerLost(err) {
		if r, p, e := b.c.Rewind(ctx, w, to.id, to.epoch, files); !errors.Is(e, orcart.ErrNotRunning) {
			restored, partly, err = r, p, e
		}
	}
	switch reason := orcart.RewindRefusal(err); {
	case err == nil:
		b.reread(orca, true)
		switch {
		case partly:
			return nil, orcaChatErr(rewindFailed, "orca_rewind_files_partly", nil, "")
		case files && !restored:
			return nil, orcaChatErr(rewindFilesFailed, "orca_rewind_files_failed", nil, "")
		}
		// The app puts the message back in its own input box: nothing of it is left in one the next message from
		// Persona goes through.
		reply := rewindReply{Prompt: to.text, Restore: restoreConversation, InputCleared: true}
		if restored {
			reply.Restore, reply.CodeRestored = restoreCodeAndConversation, true
		}
		return reply, nil
	case answerLost(err): // also Orca's "outcome-unknown"
		b.reread(orca, true)
		return nil, rewindError(rewindFailed, "Orca did not say whether the chat went back. Reload it to see its history.")
	case files && (reason == "workspace-busy" || reason == "checkpoint-unavailable"): // since it was asked for
		return nil, orcaFilesRefusal(reason)
	case reason == "stale-epoch":
		return nil, rewindError(rewindMismatch, "The conversation changed meanwhile. Nothing was changed.")
	case reason == "busy":
		return nil, rewindError(rewindBusy, "Wait for the chat to stop before rewinding it.")
	case reason != "":
		return nil, rewindError(rewindFailed, "Orca did not rewind the chat (%s). Nothing was changed.", reason)
	}
	return nil, orcaWriteErr(err)
}

// rewindPoint is the message a chat goes back to before: its row in the journal of an epoch, and its whole text.
type rewindPoint struct{ id, epoch, text string }

// rewindTarget finds the message p names in Orca's journal, from the newest back: by its text, whole or as a page shows it
// (a long one is cut there), its occurrence counting from the end and how many of the user's messages came after it (when
// given). A message not where the app saw it, another one with its words there (the item and the history the app shows,
// when it names them), or a journal that moved on meanwhile, is refused (rewind_mismatch).
func (b *Bridge) rewindTarget(ctx context.Context, orca string, p orcaControlParams) (rewindPoint, error) {
	want, users, seen := orcaSquash(p.Prompt), 0, 0
	elsewhere := rewindError(rewindMismatch, "The message is not where the app saw it. Reload the chat and try again. Nothing was changed.")
	direction, cursor := "tail", (*orcart.HistoryCursor)(nil)
	for range orcaRewindPages {
		page, err := b.c.Journal(ctx, orca, direction, cursor, journalRows)
		if errors.Is(err, journalwire.ResetEpochChanged) {
			return rewindPoint{}, rewindError(rewindMismatch, "The conversation changed while it was read. Nothing was changed.")
		}
		if err != nil {
			return rewindPoint{}, orcaWriteErr(err)
		}
		rows := page.Items
		slices.SortFunc(rows, func(a, b orcart.JournalItem) int { // the newest first
			return cmp.Or(cmp.Compare(b.Sequence, a.Sequence), cmp.Compare(b.SequenceIndex, a.SequenceIndex))
		})
		for _, row := range rows {
			text, ok := promptText(row, true)
			if !ok {
				continue
			}
			after := users
			users++
			if orcaSquash(text) == want {
				text = p.Prompt
			} else if shown, _ := promptText(row, false); orcaSquash(shown) != want {
				continue
			}
			if seen++; seen < p.Occurrence {
				continue
			}
			if p.PromptsAfter != nil && *p.PromptsAfter != after || !orcaShows(p.TargetItemID, p.ExpectedHistory, row, page.Epoch) {
				return rewindPoint{}, elsewhere
			}
			return rewindPoint{row.ItemID, page.Epoch, text}, nil
		}
		if !page.HasOlder || len(rows) == 0 {
			break
		}
		direction, cursor = "before", &orcart.HistoryCursor{Epoch: page.Epoch, Sequence: rows[len(rows)-1].Sequence}
	}
	return rewindPoint{}, elsewhere
}

// orcaShows reports whether what the app says it shows can be a row of the journal of that epoch: its item's id, and the
// history it saw it in, each when it is one of the journal's (bridge_items.go). A Claude chat's are its transcript's, and
// an older app names none.
func orcaShows(item, history string, row orcart.JournalItem, epoch string) bool {
	if strings.HasPrefix(history, orcaHistory) && history != journalHistory(epoch) {
		return false
	}
	place, nth, _ := strings.Cut(item, "#")
	if strings.HasPrefix(place, sentItemPrefix) {
		return slices.ContainsFunc(chatItems([]orcart.JournalItem{row}, itemOptions{}), func(it proto.Item) bool {
			return it.ID == item
		})
	}
	sequence, err := strconv.ParseInt(place, 10, 64)
	n, err2 := strconv.ParseInt(nth, 10, 64)
	return err != nil || err2 != nil || sequence == row.Sequence && n/rowItemsMost == row.SequenceIndex
}

// answerLost reports whether err leaves open what Orca did: the call got through, and no answer came back that says.
func answerLost(err error) bool {
	return err != nil && !orcart.Refused(err) && !errors.Is(err, orcart.ErrNotRunning)
}

// orcaFilesRefusal is why the files cannot go back with the conversation, from Orca's word for it
// (orcart.RewindCheckpoint; nil for ""): nothing was changed, and the conversation can still go back alone.
func orcaFilesRefusal(why string) error {
	code, reason := rewindNoCheckpoint, "orca_rewind_no_checkpoint"
	switch why {
	case "":
		return nil
	case "non-git":
		code, reason = rewindUnsupported, "orca_rewind_not_git"
	case "workspace-busy":
		code, reason = rewindBusy, "orca_rewind_folder_busy"
	}
	return orcaChatErr(code, reason, &chatErrorData{Delivered: "none"}, "")
}

// promptText is the message to the agent a user row is, its texts one after another as the chat shows them: whole, or with
// a long one cut as on a page. ok is false for a row that is none and that the apps do not count either: a command, a
// compaction Orca ran on its own, a subagent's row. A picture alone is a message without words.
func promptText(row orcart.JournalItem, whole bool) (text string, ok bool) {
	if row.Body.Role != journalwire.RoleUser || row.AgentID != "" {
		return "", false
	}
	var parts []string
	for _, it := range chatItems([]orcart.JournalItem{row}, itemOptions{whole: whole}) {
		if it.Role == "user" && it.Kind == proto.KindText {
			parts = append(parts, it.Text)
		}
	}
	picture := slices.ContainsFunc(row.Body.Blocks, func(b orcart.JournalBlock) bool { return b.Type == journalwire.BlockImage })
	return strings.Join(parts, "\n"), picture || len(parts) > 0
}

// orcaSquash is text with each run of white space as one space: a message as the app shows it (its transcript's or
// Codex's words) and as Orca's journal keeps it compare alike.
func orcaSquash(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// orcaControlParams are the params of the calls about a chat's controls.
type orcaControlParams struct {
	Title           string `json:"title"`
	Model           string `json:"model"`
	Prompt          string `json:"prompt"`
	Occurrence      int    `json:"occurrence"`
	PromptsAfter    *int   `json:"prompts_after"`
	Restore         string `json:"restore"`
	TargetItemID    string `json:"target_item_id"`
	ExpectedHistory string `json:"expected_history"`
}

const (
	restoreConversation        = "conversation"
	restoreCodeAndConversation = "code_and_conversation"

	rewindBusy        = "rewind_busy"
	rewindUnsupported = "rewind_unsupported"
	rewindMismatch    = "rewind_mismatch"
	rewindFailed      = "rewind_failed"
	// As the hub's own checkpoints say it (hub/rewind): there is none of that moment, and the conversation went back
	// without the files.
	rewindNoCheckpoint = "checkpoint_not_found"
	rewindFilesFailed  = "checkpoint_restore_failed"
)

func rewindError(code, format string, args ...any) error {
	return &rpc.Error{Code: code, Message: fmt.Sprintf(format, args...)}
}
