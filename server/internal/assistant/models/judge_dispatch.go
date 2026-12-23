package models

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/dispatchmatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// dispatchAnswerFor is how long an overlap check's answer is used again for the same question. A plan is checked when it
// is made and again when it starts, and agent_start checks before and after its approval, usually within seconds
// (#39847); a start long after the plan asks again.
const dispatchAnswerFor = 10 * time.Minute

// dispatchAnswer is an overlap check's usable answer: the candidate it took (matched), or that none fits.
type dispatchAnswer struct {
	todo    string
	matched bool
	at      time.Time
}

// dispatchAnswers keeps the overlap checks' answers by everything the model was asked with (dispatchQuestion), each for
// dispatchAnswerFor.
type dispatchAnswers struct {
	mu   sync.Mutex
	kept map[string]dispatchAnswer
}

func (d *dispatchAnswers) get(question string, now time.Time) (dispatchAnswer, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	a, ok := d.kept[question]
	return a, ok && now.Sub(a.at) < dispatchAnswerFor
}

func (d *dispatchAnswers) put(question string, a dispatchAnswer) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.kept == nil {
		d.kept = map[string]dispatchAnswer{}
	}
	for q, old := range d.kept {
		if a.at.Sub(old.at) >= dispatchAnswerFor {
			delete(d.kept, q)
		}
	}
	d.kept[question] = a
}

// dispatchQuestion identifies an overlap check: the instructions, the proposal, the candidates (a task made meanwhile is
// one more, so it is always asked about), the model it is set to run on (binding) and that model's fallbacks. "" when no
// answer may stand in for it: the check is switched off, its model cannot be told, or it runs on a chain of models
// (a fallback provider, the user's own candidates), where a call does not tell which of them answered.
func (s *Component) dispatchQuestion(ctx context.Context, system, proposed string, candidates []dispatchmatch.SimilarityCandidate) (question string, binding assistantwire.ModelBinding) {
	if s.PurposeDisabled(ctx, judgePurpose) {
		return "", binding
	}
	binding, record, err := s.resolveModelRecord(ctx, judgePurpose, nil)
	if err != nil || record.Candidates != nil && record.Candidates.Mode == CandidatesCustom {
		return "", binding
	}
	if name, ok := strings.CutPrefix(binding.Provider, "launcher."); ok && slices.ContainsFunc(s.StoredLaunchers(ctx),
		func(l StoredLauncher) bool { return l.Name == name && l.Kind == proto.KindFallback }) {
		return "", binding
	}
	question = system + "\x00" + dispatchmatch.SimilarityKey(proposed, candidates)
	for _, b := range append([]assistantwire.ModelBinding{binding}, s.purposeFallbackBindings(ctx, judgePurpose)...) {
		question += "\x00" + s.ModelBindingFingerprint(ctx, b)
	}
	sum := sha256.Sum256([]byte(question))
	return hex.EncodeToString(sum[:]), binding
}

// answersFor reports whether cfg, what a call was routed to, is binding's own model and not a fallback standing in for
// it while it is held or failing: once it is back, it is asked itself.
func (s *Component) answersFor(ctx context.Context, binding assistantwire.ModelBinding, cfg ai.Config) bool {
	own, err := s.ApiConfig(ctx, binding)
	return err == nil && own.Model == cfg.Model && own.API == cfg.API && own.BaseURL == cfg.BaseURL &&
		own.RunLauncher == cfg.RunLauncher && own.ViaMachine == cfg.ViaMachine && own.ReasoningEffort == cfg.ReasoningEffort
}

// JudgeDispatch keeps resolution inside the existing end-to-end deadline. The same question within dispatchAnswerFor
// takes the answer it had. Never kept: a failed call, an answer that names no candidate or whose quotes do not hold, and
// a fallback model's.
func (s *Component) JudgeDispatch(ctx context.Context, proposed string, candidates []dispatchmatch.SimilarityCandidate, background bool, resolveTimeout time.Duration, budget func(bool, string) time.Duration, maxTokens int) (string, bool, error) {
	start := time.Now()
	system := prompts.RenderDispatchReuse()
	resolveCtx, resolveCancel := context.WithTimeout(ctx, resolveTimeout)
	defer resolveCancel()
	question, binding := s.dispatchQuestion(resolveCtx, system, proposed, candidates)
	if question != "" {
		if a, ok := s.dispatch.get(question, start); ok {
			s.host.Logf("dispatch reuse: nothing changed since the check %s ago: its answer stands", start.Sub(a.at).Round(time.Second))
			return a.todo, a.matched, nil
		}
	}
	ctx, j := s.BeginJudge(ctx, "dispatch_reuse", "first")
	j.asked = true
	model, cfg, err := s.ResolvePurposeClient(j.Context(resolveCtx), judgePurpose, j.sample.Operation)
	resolveCancel()
	if err != nil {
		j.Finish(err, "unjudged", false)
		return "", false, err
	}
	judgeCtx, cancel := context.WithDeadline(ctx, start.Add(budget(background, cfg.RunLauncher)))
	defer cancel()
	model = j.observe(model)
	payload := dispatchmatch.MarshalSimilarityInput(proposed, candidates)
	var result struct {
		Candidate        *int   `json:"candidate"`
		ProposedEvidence string `json:"proposed_evidence"`
		ExistingEvidence string `json:"existing_evidence"`
	}
	if cfg.RunLauncher != "" {
		err = model.JSONMaxNoThinking(judgeCtx, system, string(payload), maxTokens, &result)
	} else {
		err = model.JSON(judgeCtx, system, string(payload), &result)
	}
	if err != nil {
		j.Finish(err, "unjudged", false)
		return "", false, err
	}
	choice := 0
	if result.Candidate != nil {
		choice = *result.Candidate
	}
	matchedID, matched := dispatchmatch.VerifySimilarityMatch(proposed, candidates, choice, result.ProposedEvidence, result.ExistingEvidence)
	j.Finish(nil, "judged", choice != 0 && !matched)
	if question != "" && result.Candidate != nil && (choice == 0 || matched) && s.answersFor(ctx, binding, cfg) {
		s.dispatch.put(question, dispatchAnswer{todo: matchedID, matched: matched, at: time.Now()})
	}
	return matchedID, matched, nil
}
