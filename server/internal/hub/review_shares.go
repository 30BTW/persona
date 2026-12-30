package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/publicshare"
	"github.com/nwverse/persona/server/internal/hub/reviewshares"
	"github.com/nwverse/persona/server/internal/hub/taskcaps"
)

type reviewShareStore interface {
	publicshare.Store
	reviewshares.Store
	ListReviewSnapshotsScoped(ctx context.Context, sourceMachine, sourceSession string, scope db.ReviewSnapshotListScope) ([]db.ReviewSnapshot, error)
}

var _ reviewShareStore = (*db.DB)(nil)

func (h *Hub) reviewStore() reviewShareStore {
	s, _ := h.store.(reviewShareStore)
	return s
}

func (h *Hub) reviewOwnerDeps() reviewshares.OwnerDeps {
	return reviewshares.OwnerDeps{
		Store:    func() reviewshares.Store { return h.reviewStore() },
		Host:     reviewHost{h},
		Digests:  &h.review.digests,
		Disabled: func() bool { return h.externalReviewDisabledFor("") },
		Caller: func(r *http.Request) (string, bool) {
			p := principalOf(r.Context())
			if p.Role != roleFull || p.PairHash != "" || p.Extension != "" {
				return "", false
			}
			return p.ID, true
		},
	}
}

func (h *Hub) externalReviewDisabledFor(id string) bool {
	if id == "" {
		id = h.defaultOwner(context.Background())
	}
	for _, m := range h.busRoster() {
		if m.ID == id {
			return !taskcaps.ExternalReviewModuleAllowed(true, m.Features, h.managerModuleFeatures(m))
		}
	}
	return true
}

type reviewRuntimeState struct {
	ingress       publicshare.Ingress
	access        publicshare.Access
	inviteKeyOnce sync.Once
	inviteKey     []byte
	digests       reviewshares.Digests
}

// reviewInviteKey derives a persistent 32-byte HMAC key for per-reviewer signed invite links.
func (h *Hub) reviewInviteKey() []byte {
	h.review.inviteKeyOnce.Do(func() {
		var derive func(string, int) ([]byte, error)
		var token string
		if h.cfg != nil {
			token = h.cfg.Token
			if h.cfg.dir != "" {
				derive = h.secretBox().Derive
			}
		}
		h.review.inviteKey = reviewshares.DeriveInviteKey(derive, token)
	})
	return h.review.inviteKey
}

func (host reviewHost) PublicURL(rawToken string) string {
	h := host.hub
	if origin := h.sharing().SharingOrigin(); origin != "" {
		return origin + publicshare.PagePrefix + rawToken
	}
	if h.cfg != nil && strings.TrimSpace(h.cfg.PublicURL) != "" {
		return strings.TrimRight(strings.TrimSpace(h.cfg.PublicURL), "/") + publicshare.PagePrefix + rawToken
	}
	return publicshare.PagePrefix + rawToken
}

func (h *Hub) handlePublicReviewAPI(w http.ResponseWriter, r *http.Request) {
	reviewshares.ServePublicAPI(h.externalReviewDisabledFor(""), &h.review.access, w, r, h.reviewStore(), reviewHost{h})
}

func (h *Hub) serveReviewSite(w http.ResponseWriter, r *http.Request) {
	var dir string
	if h.cfg != nil {
		dir = h.cfg.dir
	}
	reviewshares.ServePublicSite(h.externalReviewDisabledFor(""), w, r, dir, webDist, func() bool {
		origin, dedicated := h.sharing().SharingDispatchTarget()
		return dedicated && origin != "" && publicshare.MatchesOriginHost(r, origin)
	})
}

type reviewHost struct{ hub *Hub }

func (host reviewHost) Admit(w http.ResponseWriter, r *http.Request, tokenHash string, now time.Time) (string, func(), bool) {
	sourceKey, release, admitted := publicshare.AdmitReviewIngress(sharingHost{h: host.hub}.Config(), &host.hub.review.ingress, w, r, tokenHash, now)
	ipHash := host.hub.review.access.IPHash(sourceKey, host.hub.hubID)
	return ipHash, release, admitted
}

func (host reviewHost) InviteKey() []byte { return host.hub.reviewInviteKey() }
func (reviewHost) CheckPasscode(encoded, password string) bool {
	return httpauth.CheckAdminPassword(encoded, password)
}
func (host reviewHost) WakeDigest() {
	if !host.hub.externalReviewDisabledFor("") {
		host.hub.review.digests.Wake()
	}
}

func (reviewHost) HashPasscode(password string) (string, error) {
	return httpauth.HashAdminPassword(password)
}

func (host reviewHost) BeginDigest(ctx context.Context) (func(), bool) {
	if host.hub.externalReviewDisabledFor("") {
		return nil, false
	}
	if quiesceHeld(ctx) {
		return func() {}, true
	}
	if !host.hub.quiesce.begin() {
		return nil, false
	}
	return host.hub.quiesce.end, true
}

func (host reviewHost) Notify(request extwire.NotifyRequest) (string, bool, error) {
	request.Body = fitBody(request, "")
	result, err := host.hub.deliverNotify(request, "", "", "")
	return request.Body, result.Sent, err
}

func (host reviewHost) Manager(ctx context.Context, machine, session string) string {
	target := host.hub.defaultOwner(ctx)
	if machine != "" && session != "" {
		if owned := host.hub.sessionOwner(machine, session); owned != "" {
			target = owned
		}
	}
	if target == "" || host.hub.busConnOf(target) == nil || host.hub.busConnOf(target).peer == nil {
		return ""
	}
	return target
}

func (host reviewHost) Inbox(ctx context.Context, target string, round assistantwire.InboxRound) error {
	_, err := callAssistant(ctx, host.hub.asstOf(target), assistantwire.InboxCollectedMethod, round)
	return err
}

func (host reviewHost) QuietMessage(ctx context.Context, target, session string, message assistantwire.QuietMessageRequest) {
	payload, err := json.Marshal(message)
	if err != nil {
		return
	}
	_, _ = callAssistant(ctx, host.hub.asstOf(target), assistantwire.HTTPMethod, assistantwire.HTTPRequest{
		Method: http.MethodPost,
		Path:   "/api/v1/assistant/conversations/" + url.PathEscape(session) + "/quiet-messages",
		Header: map[string][]string{
			"Content-Type":           {"application/json"},
			assistantwire.RoleHeader: {roleFull},
		},
		Body: payload,
	})
}

func (host reviewHost) Logf(format string, args ...any) { host.hub.logf(format, args...) }
