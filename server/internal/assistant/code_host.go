package assistant

import (
	"context"
	"slices"
	"strconv"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/repositorywire"
)

// Code hosts (#11584) are where a task's review requests live. The link's host picks one (codeHostFor): built-in
// GitHub for github.com pull requests, otherwise the Node adapter or extension that claims the host, then
// built-in GitLab (code_host_gitlab.go). A code host has three
// layers, kept apart:
//
//   - read: ReviewStatus, what the delivery gate asks (supervise_review_delivery.go). GitHub's deploy check
//     (deploy_check.go, prForge.Contains) stays GitHub's own.
//   - events: none are pushed; the minute status sweep (pr_status.go) polls.
//   - writes (comments, reviews, creating and merging requests) are connector tools behind the write gate and the
//     node's git.pr, never a code host's.
//
// A host no code host can read never holds a task: the supervisor's evidence stands, and its reply says so.

// codeHost reads review requests on one host.
type codeHost interface {
	// Name is the host's name for the supervisor (GitHub, a provider's name).
	Name() string
	// ReviewStatus is url's review request as the host says. errReviewUnsupported means the host cannot tell.
	// errNotReviewRequest means url is not a review request there.
	ReviewStatus(ctx context.Context, url string) (repository.ReviewStatus, error)
}

var (
	errReviewUnsupported = repository.ErrReviewUnsupported
	errNotReviewRequest  = repository.ErrNotReviewRequest
)

func (h managedWorkspaceHost) ObserveWorkspaceMerge(ctx context.Context, todo, url string) {
	s := h.s
	forge, github := s.forge().(prStatusForge)
	if observed := s.observeFollowupPR(ctx, url, forge, github); observed.outcome == followupObserved {
		observed.status.URL = url
		s.observeWorkspaceMerge(ctx, todo, observed.status)
	}
}

// codeHostFor finds the review reader for a URL. Node adapters can identify review links with host-specific paths.
func (s *Service) codeHostFor(ctx context.Context, url string) (codeHost, string) {
	if ciPRURL.MatchString(url) {
		return githubHost{forge: s.forge()}, "github.com"
	}
	host, ok := repository.RemoteHost(url)
	if !ok {
		return nil, ""
	}
	registry := s.repositoryRegistry()
	call, cancel := providerCall(ctx)
	defer cancel()
	if info, ok, _ := registry.Provider(call, url, ""); ok {
		return providerHost{registry: registry, info: info}, host
	}
	if h, ok := s.gitlabHostFor(host); ok {
		return h, host
	}
	return nil, host
}

// otherReviewCandidate also admits plain web links so a Node adapter can confirm their kind.
func otherReviewCandidate(url string) bool {
	return otherReviewLink(url) || repository.CheckLinkInput(repository.LinkInput{URL: url}) == nil
}

// githubHost is built-in GitHub: the deploy check's forge, read the way it always was (one merge read per check).
type githubHost struct{ forge prForge }

func (githubHost) Name() string { return "GitHub" }

func (g githubHost) ReviewStatus(ctx context.Context, url string) (repository.ReviewStatus, error) {
	m := ciPRURL.FindStringSubmatch(url)
	if m == nil {
		return repository.ReviewStatus{}, errNotReviewRequest
	}
	number, err := strconv.Atoi(m[2])
	if err != nil {
		return repository.ReviewStatus{}, errNotReviewRequest
	}
	merged, sha, err := g.forge.PRMerge(ctx, m[1], number)
	if err != nil || !merged {
		return repository.ReviewStatus{}, err
	}
	return repository.ReviewStatus{State: repository.ReviewMerged, MergeCommit: sha}, nil
}

// providerHost finds the repository and the review link, then reads its state within one provider budget.
type providerHost struct {
	registry repository.Registry
	info     repository.ProviderInfo
}

func (p providerHost) Name() string { return p.info.Name }

func (p providerHost) ReviewStatus(ctx context.Context, url string) (repository.ReviewStatus, error) {
	call, cancel := providerCall(withProviderBudget(ctx))
	defer cancel()
	parsed, err := p.registry.ParseProvider(call, p.info, url, false)
	if err != nil {
		return repository.ReviewStatus{}, err
	}
	if repositorywire.IsNodeAdapterProvider(p.info.ID) {
		return p.registry.NodeReviewStatus(call, parsed.Identity, url)
	}
	link, err := p.registry.Link(call, parsed.Identity, repository.LinkInput{URL: url})
	if err != nil {
		return repository.ReviewStatus{}, err
	}
	if link.Kind != "pull_request" {
		return repository.ReviewStatus{}, errNotReviewRequest
	}
	if r, ok := p.registry.Extensions.(repository.ReviewReader); ok && slices.Contains(p.info.Capabilities, wire.RepositoryCapabilityPrStatus) {
		return r.RepositoryPRStatus(call, p.info.ID, link.CanonicalURL)
	}
	d, err := p.registry.Describe(call, parsed.Identity, link.CanonicalURL)
	if err != nil {
		return repository.ReviewStatus{}, err
	}
	if d.State == "" {
		return repository.ReviewStatus{}, errReviewUnsupported
	}
	return repository.ReviewStatus{State: d.State}, nil
}
