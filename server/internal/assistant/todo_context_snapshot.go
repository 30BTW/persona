package assistant

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todohandoff"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	todoHandoffMaxRunes          = todohandoff.MaxSummaryRunes
	todoHandoffTranscriptLimit   = 200
	todoHandoffTranscriptTimeout = 10 * time.Second
	todoHandoffDiffTimeout       = 15 * time.Second
)

type todoHandoffBuildInput struct {
	todo           Todo
	source         todoPredecessorInfo
	brief          *TaskBrief
	targetMachine  string
	targetLauncher string
	targetAgent    string
	targetCwd      string
	operationID    string
	supersedesID   string
}

func handoffBriefRevision(brief *TaskBrief) string {
	if brief == nil {
		return ""
	}
	return brief.ID + "@" + brief.scopeRevision().UTC().Format(time.RFC3339Nano)
}

// buildTodoContextHandoff reads a point-in-time snapshot. Transcript and workspace reads
// enrich the brief and decisions when available, and record gaps otherwise.
func (s *Service) buildTodoContextHandoff(ctx context.Context, in todoHandoffBuildInput) TodoContextHandoff {
	now := time.Now().UTC()
	h := TodoContextHandoff{
		ID:             "handoff_" + randomHex(8),
		OperationID:    in.operationID,
		TodoID:         in.todo.ID,
		SourceMachine:  in.source.agent.MachineID,
		SourceSession:  in.source.agent.SessionID,
		SourceLauncher: in.source.launcher(),
		SourceAgent:    in.source.agentKind(),
		TargetMachine:  in.targetMachine,
		TargetLauncher: in.targetLauncher,
		TargetAgent:    in.targetAgent,
		BriefRevision:  handoffBriefRevision(in.brief),
		Strategy:       handoffStrategyFreshFull,
		Generator:      handoffGeneratorDeterministicV1,
		SupersedesID:   in.supersedesID,
		DeliveryStatus: handoffDeliveryPending,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	data := prompts.TodoContextHandoff{
		HandoffID: h.ID, OperationID: h.OperationID, TodoID: h.TodoID,
		TodoTitle: clip(oneLine(in.todo.Title), 140),
		Strategy:  h.Strategy, Generator: h.Generator, SupersedesID: h.SupersedesID,
		SourceMachine: h.SourceMachine, SourceSession: h.SourceSession, SourceLauncher: h.SourceLauncher, SourceAgent: h.SourceAgent,
		TargetMachine: h.TargetMachine, TargetLauncher: h.TargetLauncher, TargetAgent: h.TargetAgent,
		BriefRevision: h.BriefRevision, KnownFailure: clip(oneLine(in.source.session.TurnError), 240),
		DiffScope: proto.ReviewUncommitted,
	}
	goal := in.todo.Title
	if brief := in.brief; brief != nil {
		goal, data.Criteria, data.OutOfBounds = brief.Goal, brief.Criteria, brief.OutOfBounds
		if brief.Request != nil {
			data.Request = strings.TrimSpace(brief.Request.Text)
		}
	} else {
		h.MissingSources = append(h.MissingSources, HandoffGap{"brief", "no task brief is recorded for this to-do"})
	}
	data.Goal = clip(oneLine(goal), 300)
	data.Decisions = s.readHandoffDecisions(ctx, &h)
	transcriptTruncated := s.enrichHandoffTranscript(ctx, &h, &data)
	initialPrompt, initialSource, remainingTurns, preserveOpening := todohandoff.ResolveInitialPrompt(
		in.todo.Notes, h.TodoID, h.SourceMachine, h.SourceSession, data.RecentTurns, transcriptTruncated,
	)
	data.InitialPrompt = initialPrompt
	data.RecentTurns = remainingTurns
	s.enrichHandoffWorkspace(ctx, &h, &data, cmp.Or(in.targetMachine, h.SourceMachine), cmp.Or(in.targetCwd, in.source.cwd()))
	for _, gap := range h.MissingSources {
		data.MissingSources = append(data.MissingSources, prompts.TodoContextGap(gap))
	}
	summary, extraGaps := todohandoff.RenderSnapshot(
		data,
		initialSource,
		todohandoff.TranscriptSourceHint(h.SourceMachine, h.SourceSession),
		preserveOpening,
	)
	h.Summary = summary
	for _, gap := range extraGaps {
		h.MissingSources = append(h.MissingSources, HandoffGap(gap))
	}
	h.SourceRanges, h.MissingSources = nonNilSlice(h.SourceRanges), nonNilSlice(h.MissingSources)
	return h
}

func (s *Service) readHandoffDecisions(ctx context.Context, h *TodoContextHandoff) []prompts.TodoContextDecision {
	st := s.todoDB()
	if st == nil {
		return nil
	}
	var rows []db.TodoDecisionRow
	for _, id := range s.continuationTodos(h.TodoID) {
		part, err := st.ListTodoDecisions(ctx, id, false)
		if err != nil {
			h.MissingSources = append(h.MissingSources, HandoffGap{
				"decisions", fmt.Sprintf("could not read decisions for %s: %s", id, clip(oneLine(err.Error()), 120)),
			})
			continue
		}
		rows = append(rows, part...)
	}
	slices.SortFunc(rows, func(a, b db.TodoDecisionRow) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), strings.Compare(a.ID, b.ID))
	})
	decisions := make([]prompts.TodoContextDecision, 0, len(rows))
	for _, r := range rows {
		by := "user"
		if r.Source == db.DecisionAgent || r.Source == db.DecisionOutcome {
			by = "agent"
		}
		decisions = append(decisions, prompts.TodoContextDecision{
			By: by, Question: clip(oneLine(r.Question), 160), Choice: clip(oneLine(r.Choice), 200), Reason: clip(oneLine(r.Reason), 160),
		})
	}
	return decisions
}

func (s *Service) enrichHandoffTranscript(ctx context.Context, h *TodoContextHandoff, data *prompts.TodoContextHandoff) bool {
	if h.SourceMachine == "" || h.SourceSession == "" {
		h.MissingSources = append(h.MissingSources, HandoffGap{"transcript", "no predecessor session was linked to this to-do"})
		return true
	}
	read, cancel := context.WithTimeout(ctx, todoHandoffTranscriptTimeout)
	defer cancel()
	var page struct {
		Items   []proto.Item `json:"items"`
		HasMore bool         `json:"has_more"`
	}
	err := s.call(read, h.SourceMachine, DeviceSessionItems, map[string]any{
		"session_id": h.SourceSession, "limit": todoHandoffTranscriptLimit, "lazy_images": true,
	}, &page)
	if err != nil {
		h.MissingSources = append(h.MissingSources, HandoffGap{
			"transcript", fmt.Sprintf("could not read predecessor transcript %s/%s: %s", h.SourceMachine, short(h.SourceSession), clip(oneLine(err.Error()), 120)),
		})
		return true
	}
	if len(page.Items) == 0 {
		h.MissingSources = append(h.MissingSources, HandoffGap{
			"transcript", fmt.Sprintf("predecessor transcript %s/%s had no readable items", h.SourceMachine, short(h.SourceSession)),
		})
		return true
	}
	r := HandoffSourceRange{
		MachineID: h.SourceMachine, SessionID: h.SourceSession, Agent: h.SourceAgent,
		FromSeq: page.Items[0].Seq, ToSeq: page.Items[len(page.Items)-1].Seq, ItemCount: len(page.Items), Truncated: page.HasMore,
	}
	for _, item := range page.Items {
		if item.Seq > 0 && (r.FromSeq == 0 || item.Seq < r.FromSeq) {
			r.FromSeq = item.Seq
		}
		r.ToSeq = max(r.ToSeq, item.Seq)
	}
	h.SourceRanges = append(h.SourceRanges, r)
	data.SourceRanges = append(data.SourceRanges, prompts.TodoContextSourceRange(r))
	if page.HasMore {
		h.MissingSources = append(h.MissingSources, HandoffGap{
			"transcript", fmt.Sprintf("earlier transcript items before seq %d were omitted (capped at latest %d items)", r.FromSeq, r.ItemCount),
		})
	}
	data.Files, data.Commands, data.Failed, data.RecentTurns = todohandoff.ExtractTranscript(page.Items)
	return page.HasMore
}

func (s *Service) enrichHandoffWorkspace(ctx context.Context, h *TodoContextHandoff, data *prompts.TodoContextHandoff, machine, cwd string) {
	if machine == "" || cwd == "" {
		h.MissingSources = append(h.MissingSources, HandoffGap{"git_diff", "no workspace directory is recorded for this to-do"})
		return
	}
	read, cancel := context.WithTimeout(ctx, todoHandoffDiffTimeout)
	defer cancel()
	var rev proto.GitReview
	if err := s.call(read, machine, "git.review", proto.GitReviewRequest{Cwd: cwd, Scope: proto.ReviewUncommitted}, &rev); err != nil {
		h.MissingSources = append(h.MissingSources, HandoffGap{
			"git_diff", fmt.Sprintf("could not read workspace diff at %s on %s: %s", cwd, machine, clip(oneLine(err.Error()), 120)),
		})
		return
	}
	h.DiffRef = &HandoffDiffRef{
		Scope: cmp.Or(rev.Scope, proto.ReviewUncommitted), Root: rev.Root, FileCount: len(rev.Files), Truncated: rev.Truncated,
		BaseHash: rev.Base.Hash, BaseShort: rev.Base.Short, BaseRef: rev.Base.Ref,
	}
	if rev.Head != nil {
		h.DiffRef.HeadHash, h.DiffRef.HeadShort, h.DiffRef.Branch = rev.Head.Hash, rev.Head.Short, rev.Head.Branch
		data.DiffHead, data.DiffBranch = cmp.Or(rev.Head.Short, rev.Head.Hash), rev.Head.Branch
	}
	data.DiffBase = handoffDiffBase(rev.Base)
	for _, f := range rev.Files {
		path := f.Path
		if f.OldPath != "" && f.OldPath != f.Path {
			path = f.OldPath + " -> " + path
		}
		line := f.Status + " " + path
		switch {
		case f.Refused:
			line += " [refused]"
		case f.Binary:
			line += " [binary]"
		case f.Added > 0 || f.Deleted > 0:
			line += fmt.Sprintf(" (+%d/-%d)", f.Added, f.Deleted)
		}
		data.DiffFiles = append(data.DiffFiles, line)
	}
	data.DiffTruncated = rev.Truncated
	if rev.Truncated {
		h.MissingSources = append(h.MissingSources, HandoffGap{
			"git_diff", fmt.Sprintf("workspace diff was truncated at %d files", len(rev.Files)),
		})
	}
}

func handoffDiffBase(base proto.GitReviewBase) string {
	switch {
	case base.Empty:
		return "empty tree"
	case base.Short != "":
		return base.Short + " (" + cmp.Or(base.Ref, "HEAD") + ")"
	case base.Hash != "":
		return clip(base.Hash, 12) + " (HEAD)"
	default:
		return "HEAD"
	}
}
