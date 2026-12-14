//go:build !persona_core_only && !persona_without_github

package connector_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/connector/conformance"
	"github.com/nwverse/persona/server/internal/extmgr/githubport"
	_ "github.com/nwverse/persona/server/internal/modules/all"
	"github.com/nwverse/persona/server/internal/modules/github/githubtest"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// GitHub is one implementation of the connector protocol: what it gives directly, it gives through the wire.
func TestGitHubConformance(t *testing.T) {
	api, _ := githubtest.ArchiveServer(t, githubtest.Yesterday())
	c := githubtest.Open(t, githubport.Factory(moduleswitch.Set{}), api)
	conformance.Check(t, c)
}
