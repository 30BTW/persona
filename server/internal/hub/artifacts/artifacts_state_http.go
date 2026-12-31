package artifacts

import (
	artifactapp "github.com/nwverse/persona/server/internal/hub/artifacts/app"
)

// The owner page-session and page-data handlers live in artifacts/app/state_routes.go. This file keeps the Hub's
// narrow token/quota adapters and the response alias the root's white-box mesh test decodes.

type artifactOwnerSessionResponse = artifactapp.OwnerSessionResponse

func (h *Service) artifactStateRoutesDeps() artifactapp.StateDeps {
	return artifactapp.StateDeps{
		Admit:       h.admitArtifactHumanOrWriteErr,
		Err:         h.artifactErr,
		Origin:      h.artifactsOrigin,
		PublicURL:   h.artifactPublicURL,
		OpenLink:    h.openArtifactLinkToken,
		HashToken:   hashToken,
		RandomHex:   randomHex,
		StateLimits: h.artifactStateLimits,
	}
}
