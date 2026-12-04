// Package webbundlereview dispatches a bound custom Web page review to the
// owner's configured Agent and accepts its structured completion.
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

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Fleet is the manager's inventory, live node connections and fresh Hub trust list.
type Fleet interface {
	Summary(string) (devices.Summary, bool)
	PendingMachineIDs(context.Context) ([]string, error)
	CallNode(context.Context, string, string, json.RawMessage) (json.RawMessage, error)
}

// Select chooses the configured main computer and model for a restricted review.
func Select(ctx context.Context, fleet Fleet, manager, configuredMachine string,
	resolve func(context.Context, string) (assistantwire.ModelBinding, error), lang i18n.Lang,
) (string, func(context.Context, extwire.WebBundleReviewRun) extwire.WebBundleReviewResult, error) {
	m, ok := fleet.Summary(configuredMachine)
	if !ok || !trusted(ctx, fleet, m.ID) {
		return "", nil, i18n.Err("web-bundle.review_unavailable")
	}
	model, err := resolve(ctx, "assistant")
	launcher, isLauncher := strings.CutPrefix(model.Provider, "launcher.")
	if err != nil || !isLauncher || launcher == "" {
		return "", nil, i18n.Err("web-bundle.review_unavailable")
	}
	return m.ID, func(ctx context.Context, run extwire.WebBundleReviewRun) extwire.WebBundleReviewResult {
		// Leave time for the manager to persist the terminal outcome.
		ctx, cancel := context.WithTimeout(ctx, time.Until(run.Job.ExpiresAt)-5*time.Second)
		defer cancel()
		result := dispatch(ctx, fleet, manager, m.ID, extwire.WebBundleNodeReview{
			Run: run, Launcher: launcher, Model: model.Model, Effort: model.Effort, Lang: string(lang),
		})
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return extwire.IncompleteWebBundleReview(extwire.ReviewTimeout)
		}
		return result
	}, nil
}

func dispatch(ctx context.Context, fleet Fleet, manager, machine string, request extwire.WebBundleNodeReview) extwire.WebBundleReviewResult {
	b := request.Run.Job.Binding
	unavailable := extwire.IncompleteWebBundleReview(extwire.ReviewUnavailable)
	if ctx.Err() != nil || string(b.MachineID) != machine || b.Identity.Manager != manager || !trusted(ctx, fleet, machine) {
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

func trusted(ctx context.Context, fleet Fleet, machine string) bool {
	if machine == "" {
		return false
	}
	if _, ok := fleet.Summary(machine); !ok {
		return false
	}
	pending, err := fleet.PendingMachineIDs(ctx)
	return err == nil && !slices.Contains(pending, machine)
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
