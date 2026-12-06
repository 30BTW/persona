package webbundlereview

import (
	"cmp"
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

type Run = func(context.Context, extwire.WebBundleReviewRun) extwire.WebBundleReviewResult

type reviewer struct {
	option  extwire.WebBundleReviewOption
	machine wireids.MachineID
	run     Run
	open    func(extwire.WebBundleReviewerSelection) (wireids.MachineID, Run, error)
}

// Catalog contains the isolated reviewers available for this request, taking
// the owner's Assistant binding first, then direct APIs, then local launchers.
type Catalog struct {
	preferred assistantwire.ModelBinding
	reviewers []reviewer
}

func NewCatalog(preferred assistantwire.ModelBinding) Catalog {
	return Catalog{preferred: preferred}
}

func (c *Catalog) Offer(option extwire.WebBundleReviewOption, open func(extwire.WebBundleReviewerSelection) (wireids.MachineID, Run, error)) {
	if c.preferred.Provider == option.Provider && c.preferred.Orchestrator.Empty() {
		binding := extwire.WebBundleReviewerSelection{
			Provider: option.Provider, Model: cmp.Or(c.preferred.Model, option.Model), Effort: cmp.Or(c.preferred.Effort, option.Effort),
		}
		if machine, run, err := open(binding); err == nil {
			option.WebBundleReviewerSelection, option.Default = binding, true
			c.reviewers = append(c.reviewers, reviewer{option: option, machine: machine, run: run, open: open})
			return
		}
	}
	if machine, run, err := open(option.WebBundleReviewerSelection); err == nil {
		c.reviewers = append(c.reviewers, reviewer{option: option, machine: machine, run: run, open: open})
	}
}

func (c Catalog) defaultIndex() int {
	if i := slices.IndexFunc(c.reviewers, func(r reviewer) bool { return r.option.Default }); i >= 0 {
		return i
	}
	if i := slices.IndexFunc(c.reviewers, func(r reviewer) bool { return r.option.Direct }); i >= 0 {
		return i
	}
	return 0
}

func (c Catalog) Options() []extwire.WebBundleReviewOption {
	options := make([]extwire.WebBundleReviewOption, 0, len(c.reviewers))
	preferred := c.defaultIndex()
	for i, r := range c.reviewers {
		option := r.option
		option.Default = i == preferred
		modelID := extwire.WebBundleReviewModelID(option.Model)
		option.Models = slices.Clone(option.Models)
		for j := range option.Models {
			option.Models[j].Default = option.Models[j].ID == modelID
		}
		if len(option.Models) == 0 && proto.ValidModelID(option.Model) {
			option.Models = []extwire.WebBundleReviewModel{{ID: modelID, DefaultEffort: option.Effort, Default: true}}
		}
		options = append(options, option)
	}
	return options
}

func (c Catalog) Select(request *extwire.WebBundleReviewerSelection) (wireids.MachineID, Run, error) {
	if request == nil {
		if len(c.reviewers) == 0 {
			return "", nil, unavailableReviewer()
		}
		r := c.reviewers[c.defaultIndex()]
		return r.machine, r.run, nil
	}
	for _, r := range c.reviewers {
		if r.option.Provider != request.Provider {
			continue
		}
		selection := r.option.WebBundleReviewerSelection
		if request.Model != "" && request.Model != selection.Model {
			selection.Model, selection.Effort = request.Model, ""
		}
		selection.Effort = cmp.Or(request.Effort, selection.Effort)
		if selection == r.option.WebBundleReviewerSelection {
			return r.machine, r.run, nil
		}
		return r.open(selection)
	}
	return "", nil, invalidReviewer()
}

func unavailableReviewer() error {
	return &rpc.Error{Code: string(extwire.ReviewUnavailable), Message: "the isolated reviewer is unavailable"}
}

func invalidReviewer() error {
	return &rpc.Error{Code: extwire.CodeWebBundleInvalidReviewer, Message: "invalid isolated reviewer"}
}
