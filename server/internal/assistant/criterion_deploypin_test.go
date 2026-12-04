//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestCriterionDeploymentPinValidation(t *testing.T) {
	for _, pin := range []string{"", strings.Repeat("A", 40), "short", "not-a-commit"} {
		got, err := cleanCriterionArtifacts(Todo{}, []assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindDeploy, Build: "checked-build", HeadOid: pin, CurrentBuild: "forged"}})
		valid := pin == "" || len(pin) == 40
		if (err == nil) != valid {
			t.Fatalf("pin=%q: %v", pin, err)
		}
		if valid && (got[0].HeadOid != strings.ToLower(pin) || got[0].CurrentBuild != "") {
			t.Fatalf("checked pin or forged observation: %+v", got)
		}
	}
}
