package webbundlereview

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/isolatedreview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

type Run = func(context.Context, extwire.WebBundleReviewRun) extwire.WebBundleReviewResult

// Catalog contains the isolated reviewers available for this request, taking
// the owner's Assistant binding first, then direct APIs, then local launchers.
type Catalog = isolatedreview.Catalog[Run]

func NewCatalog(preferred assistantwire.ModelBinding) Catalog {
	return isolatedreview.NewCatalog[Run](preferred, unavailableReviewer, invalidReviewer)
}

func unavailableReviewer() error {
	return &rpc.Error{Code: string(extwire.ReviewUnavailable), Message: "the isolated reviewer is unavailable"}
}

func invalidReviewer() error {
	return &rpc.Error{Code: extwire.CodeWebBundleInvalidReviewer, Message: "invalid isolated reviewer"}
}
