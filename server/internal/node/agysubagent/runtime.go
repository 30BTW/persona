package agysubagent

import (
	"slices"
	"strings"
	"time"

	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/proto"
)

// ChildMeta carries the child transcript summary used to enrich an Antigravity ACP
// embedded subagent entry when its sibling session row is absent or incomplete.
type ChildMeta struct {
	model    string
	tokens   int
	modTime  time.Time
	lastText string
	activity string
}

// NewChildMeta constructs a ChildMeta snapshot.
func NewChildMeta(model string, tokens int, modTime time.Time, lastText, activity string) ChildMeta {
	return ChildMeta{
		model:    model,
		tokens:   tokens,
		modTime:  modTime,
		lastText: lastText,
		activity: activity,
	}
}

// ChildMetaFromUsage projects a parsed Antigravity transcript usage summary into ChildMeta.
func ChildMetaFromUsage(u agytranscript.AgyTranscriptUsage) ChildMeta {
	return NewChildMeta(u.Model(), u.ContextTokens()+u.OutputTokens(), u.ModTime(), u.Turn().LastText(), u.Turn().Activity())
}

// StepsFromTranscript projects parsed Antigravity transcript steps into agysubagent Steps.
func StepsFromTranscript(steps []agytranscript.AgyStep) []Step {
	out := make([]Step, len(steps))
	for i, s := range steps {
		var calls []*ToolCall
		if len(s.ToolCalls()) > 0 {
			calls = make([]*ToolCall, len(s.ToolCalls()))
			for k, tc := range s.ToolCalls() {
				if tc != nil {
					calls[k] = NewToolCall(tc.Name(), tc.Args())
				}
			}
		}
		out[i] = NewStep(
			s.Seq(), s.Index(), s.Type(), s.Status(), s.CreatedAt(), s.UpdatedAt(),
			s.Content(), s.Error(), s.Key(), s.Branch(),
			slices.Contains(s.TruncatedFields(), "content"), calls,
		)
	}
	return out
}

// ApplyRuntime projects extracted Antigravity subagents onto an ACP companion parent row:
//   - aligns ToolUseID with the companion's item mapping (created_at + branch, without conversation ID),
//   - reconciles live running/ended state and freshness against sibling runtime rows and child transcripts,
//   - enriches model, token count, latest reply preview, and live activity.
func ApplyRuntime(
	parentSessionID, sourceInstanceID string,
	parentStopped bool,
	extracted Result,
	rows []proto.Session,
	readChild func(subID string) (ChildMeta, bool),
	now time.Time,
) []proto.Subagent {
	if parentSessionID == "" || len(extracted.subagents) == 0 {
		return nil
	}
	byUUID := indexSiblingRows(parentSessionID, sourceInstanceID, rows)
	out := make([]proto.Subagent, 0, len(extracted.subagents))
	for _, s := range extracted.subagents {
		s.SessionID = parentSessionID + "@" + s.ID
		if call := extracted.companionToolUseIDs[s.ID]; call != "" {
			s.ToolUseID = call
		}
		extractUpdated := s.UpdatedAt
		if extractUpdated.IsZero() {
			extractUpdated = s.StartedAt
		}
		child, hasChild := byUUID[strings.ToLower(s.ID)]
		childActivity := ""
		childResolved := false
		if hasChild {
			if !child.UpdatedAt.IsZero() && (s.UpdatedAt.IsZero() || child.UpdatedAt.After(s.UpdatedAt)) {
				s.UpdatedAt = child.UpdatedAt
			}
			if s.Model == "" && child.Model != "" {
				s.Model = child.Model
			}
			if s.Tokens == 0 {
				if tok := int(child.ContextTokens) + int(child.OutputTokensValue()); tok > 0 {
					s.Tokens = tok
				}
			}
			if child.LastText != "" && (s.LastText == "" || child.UpdatedAt.After(extractUpdated)) {
				if clipped := clipSubagentLine(child.LastText); clipped != "" {
					s.LastText = clipped
				}
			}
			childActivity = child.Activity
		}
		if parentStopped {
			s.Running = false
			childResolved = true
		} else if hasChild {
			switch {
			case child.Status == proto.StatusWorking || child.Status == proto.StatusBlocked:
				s.Running = true
				childResolved = true
			case childRowEnded(*child, extractUpdated):
				s.Running = false
				childResolved = true
			}
		}
		var cm ChildMeta
		if readChild != nil && (!hasChild || s.Model == "" || s.Tokens == 0 || s.LastText == "" || (s.Running && childActivity == "")) {
			if loaded, ok := readChild(s.ID); ok {
				cm = loaded
				if !cm.modTime.IsZero() && (s.UpdatedAt.IsZero() || cm.modTime.After(s.UpdatedAt)) {
					s.UpdatedAt = cm.modTime
				}
				if s.Model == "" && cm.model != "" {
					s.Model = cm.model
				}
				if s.Tokens == 0 && cm.tokens > 0 {
					s.Tokens = cm.tokens
				}
				if cm.lastText != "" && (s.LastText == "" || cm.modTime.After(extractUpdated)) {
					if clipped := clipSubagentLine(cm.lastText); clipped != "" {
						s.LastText = clipped
					}
				}
			}
		}
		refTime := s.UpdatedAt
		if refTime.IsZero() {
			refTime = s.StartedAt
		}
		if !childResolved && s.Running && !now.IsZero() && !refTime.IsZero() && now.Sub(refTime) > StaleRunningAfter {
			s.Running = false
		}
		if s.Running && s.LastTool == nil {
			if activity := firstNonEmpty(childActivity, cm.activity); activity != "" {
				s.LastTool = &proto.WorkflowTool{Summary: strings.Clone(activity)}
			}
		}
		if !s.Running && !now.IsZero() && !refTime.IsZero() && now.Sub(refTime) > endedRetainFor {
			continue
		}
		out = append(out, s)
	}
	if len(out) == 0 {
		return nil
	}
	sortSubagents(out)
	return out
}

func indexSiblingRows(parentSessionID, sourceInstanceID string, rows []proto.Session) map[string]*proto.Session {
	if len(rows) == 0 {
		return nil
	}
	var byUUID map[string]*proto.Session
	for i := range rows {
		row := &rows[i]
		if row.SessionID == parentSessionID {
			continue
		}
		if sourceInstanceID != "" && row.SourceInstanceID != sourceInstanceID {
			continue
		}
		conv := conversationUUID(row.SessionID)
		if conv == "" {
			continue
		}
		if byUUID == nil {
			byUUID = make(map[string]*proto.Session)
		}
		byUUID[conv] = row
	}
	return byUUID
}

func conversationUUID(sessionID string) string {
	const uuidLen = 36
	if len(sessionID) <= uuidLen {
		return ""
	}
	sep := sessionID[len(sessionID)-uuidLen-1]
	if sep != '-' && sep != '_' {
		return ""
	}
	tail := sessionID[len(sessionID)-uuidLen:]
	if !uuidExactRe.MatchString(tail) {
		return ""
	}
	return strings.ToLower(tail)
}

func childRowEnded(child proto.Session, since time.Time) bool {
	switch child.Status {
	case proto.StatusDone, proto.StatusOffline, proto.StatusInterrupted:
		return true
	case proto.StatusIdle:
		if child.TurnError != "" {
			return true
		}
		if child.LastText != "" && (since.IsZero() || !child.UpdatedAt.Before(since)) {
			return true
		}
	}
	return false
}

func clipSubagentLine(text string) string {
	for line := range strings.SplitSeq(strings.TrimSpace(text), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		runes := []rune(line)
		if len(runes) > lastTextMaxRunes {
			return strings.Clone(string(runes[:lastTextMaxRunes-1]) + "…")
		}
		return strings.Clone(line)
	}
	return ""
}
