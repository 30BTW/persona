// Package webbundlereview dispatches a bound custom Web page review to the
// owner's isolated reviewer and accepts its structured completion.
//
//persona:layer application
package webbundlereview

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Fleet is the manager's inventory, live node connections and fresh Hub trust list.
type Fleet interface {
	Summary(string) (devices.Summary, bool)
	ConnectedNodeIDs() []string
	PendingMachineIDs(context.Context) ([]string, error)
	CallNode(context.Context, string, string, json.RawMessage) (json.RawMessage, error)
}

// LocalReviewer builds a one-shot request to the trusted node selected for
// this launcher. The node still verifies the launcher and its isolation.
func LocalReviewer(fleet Fleet, manager, machine, agent string, models []proto.ProviderModel, selection extwire.WebBundleReviewerSelection, lang i18n.Lang) (wireids.MachineID, Run, error) {
	launcher, ok := strings.CutPrefix(selection.Provider, "launcher.")
	efforts, noEffort := ai.ProviderModelCapabilities(models, selection.Model)
	if !ok || launcher == "" || !validModel(selection.Model) || !proto.ValidModelRunEffort(agent, selection.Effort) ||
		selection.Effort != "" && selection.Effort != "auto" && (noEffort || len(efforts) > 0 && !slices.Contains(efforts, selection.Effort)) ||
		agent == "agy" && proto.IsOrchestratorModelID(selection.Model) {
		return "", nil, invalidReviewer()
	}
	mid := wireids.MachineID(machine)
	return mid, boundReview(manager, mid, func(ctx context.Context, run extwire.WebBundleReviewRun) extwire.WebBundleReviewResult {
		return dispatch(ctx, fleet, machine, extwire.WebBundleNodeReview{
			Run: run, Launcher: launcher, Model: selection.Model, Effort: selection.Effort, Lang: string(lang),
		})
	}), nil
}

// APIReviewer binds a direct API connection. A configured HTTP relay uses
// its own trusted computer binding; otherwise the manager owns the whole run.
func APIReviewer(ctx context.Context, fleet Fleet, manager string, selection extwire.WebBundleReviewerSelection, lang i18n.Lang,
	resolve func(context.Context) (ai.Config, error), client func(ai.Config) *ai.Client,
) (wireids.MachineID, Run, error) {
	if !validModel(selection.Model) || !validAPIEffort(selection.Effort) {
		return "", nil, invalidReviewer()
	}
	cfg, err := resolve(ctx)
	if err != nil || cfg.RunLauncher != "" || !cfg.Configured() {
		return "", nil, unavailableReviewer()
	}
	if selection.Effort != "" && !SupportsAPIEffort(cfg, selection.Effort) {
		return "", nil, invalidReviewer()
	}
	if cfg.ViaMachine != "" {
		machine, ok := TrustedMachine(ctx, fleet, cfg.ViaMachine)
		if !ok {
			return "", nil, unavailableReviewer()
		}
		cfg.ViaMachine = machine.ID
	}
	mid := wireids.MachineID(cfg.ViaMachine)
	return mid, boundReview(manager, mid, func(ctx context.Context, run extwire.WebBundleReviewRun) extwire.WebBundleReviewResult {
		if mid != "" && !trusted(ctx, fleet, cfg.ViaMachine) {
			return extwire.IncompleteWebBundleReview(extwire.ReviewUnavailable)
		}
		result := reviewViaAPI(ctx, client(cfg), run, lang)
		if mid != "" && !trusted(ctx, fleet, cfg.ViaMachine) {
			return extwire.IncompleteWebBundleReview(extwire.ReviewUnavailable)
		}
		return result
	}), nil
}

func validModel(model string) bool {
	return model == "" || proto.ValidModelID(model)
}

func validAPIEffort(effort string) bool {
	return effort == "" || effort == "off" || slices.Contains(proto.EffortWords, effort)
}

// SupportsAPIEffort checks an explicit review effort against the config resolved for that selection.
func SupportsAPIEffort(cfg ai.Config, effort string) bool {
	if !validAPIEffort(effort) || cfg.ModelNoEffort || cfg.ReasoningEffort == "" {
		return false
	}
	// Older provider inventories list only positive efforts, with off
	// available separately. apiConfig already maps it to their protocol.
	if len(cfg.ModelEfforts) > 0 && !slices.Contains(cfg.ModelEfforts, effort) && !ai.ChatNoThinking(effort) {
		return false
	}
	return ai.ApplyReasoningEffort(map[string]any{}, cfg.API, cfg.Model, cfg.ReasoningEffort)
}

func boundReview(manager string, machine wireids.MachineID, review Run) Run {
	return func(ctx context.Context, run extwire.WebBundleReviewRun) extwire.WebBundleReviewResult {
		b := run.Job.Binding
		if b.Identity.Manager != manager || b.MachineID != machine || !run.Valid() {
			return extwire.IncompleteWebBundleReview(extwire.ReviewUnavailable)
		}
		// Leave time for the manager to persist the terminal outcome.
		ctx, cancel := context.WithDeadline(ctx, run.Job.ExpiresAt.Add(-5*time.Second))
		defer cancel()
		if ctx.Err() != nil {
			return extwire.IncompleteWebBundleReview(extwire.ReviewTimeout)
		}
		result := review(ctx, run)
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return extwire.IncompleteWebBundleReview(extwire.ReviewTimeout)
		}
		return result
	}
}

func reviewViaAPI(ctx context.Context, client *ai.Client, run extwire.WebBundleReviewRun, lang i18n.Lang) extwire.WebBundleReviewResult {
	evidence, failure := extwire.WebBundleReviewData(run.Snapshot)
	if failure != "" {
		return extwire.IncompleteWebBundleReview(failure)
	}
	reply, err := client.Chat(ctx, ai.Request{
		System:    prompts.RenderWebBundleReview(prompts.WebBundleReview{Language: string(lang)}),
		Messages:  []ai.Message{{Role: ai.RoleUser, Content: string(evidence)}},
		MaxTokens: 8192, BoundOutput: true, SessionID: string(run.Job.Binding.SessionID),
	})
	switch {
	case reply.Truncated || ai.IsContextTooLong(err) || errors.Is(err, ai.ErrRefused):
		return extwire.IncompleteWebBundleReview(extwire.ReviewTruncated)
	case err != nil:
		return extwire.IncompleteWebBundleReview(extwire.ReviewUnavailable)
	default:
		return extwire.DecodeWebBundleReviewResult([]byte(reply.Text))
	}
}

func dispatch(ctx context.Context, fleet Fleet, machine string, request extwire.WebBundleNodeReview) extwire.WebBundleReviewResult {
	b := request.Run.Job.Binding
	unavailable := extwire.IncompleteWebBundleReview(extwire.ReviewUnavailable)
	if !trusted(ctx, fleet, machine) {
		return unavailable
	}
	raw, err := json.Marshal(request)
	if err != nil {
		return unavailable
	}
	res, err := fleet.CallNode(ctx, machine, extwire.DeviceWebBundleReview, raw)
	var done extwire.WebBundleReviewCompletion
	if err != nil || json.Unmarshal(res, &done) != nil || done.Binding != b || !done.Result.Valid() || !trusted(ctx, fleet, machine) {
		return unavailable
	}
	return done.Result
}

// TrustedMachine finds an online computer that the Hub confirms is trusted.
func TrustedMachine(ctx context.Context, fleet Fleet, machine string) (devices.Summary, bool) {
	if fleet == nil || machine == "" {
		return devices.Summary{}, false
	}
	s, ok := fleet.Summary(machine)
	if !ok || !slices.Contains(fleet.ConnectedNodeIDs(), s.ID) {
		return devices.Summary{}, false
	}
	pending, err := fleet.PendingMachineIDs(ctx)
	return s, err == nil && !slices.Contains(pending, s.ID)
}

func trusted(ctx context.Context, fleet Fleet, machine string) bool {
	s, ok := TrustedMachine(ctx, fleet, machine)
	return ok && s.ID == machine
}

// CheckSessions keeps a review's session identities out of ordinary conversation operations.
func CheckSessions(ids ...string) error {
	for _, id := range ids {
		if extwire.IsWebBundleReviewSession(id) {
			return i18n.Err("web-bundle.restricted_session")
		}
	}
	return nil
}
