package office

import (
	"os/exec"
	"strings"
	"testing"
)

func TestOfficeCommandIsStandalone(t *testing.T) {
	deps, err := exec.Command("go", "list", "-f", `{{join .Deps "\n"}}`, "./office").CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v: %s", err, deps)
	}
	for _, dep := range strings.Fields(string(deps)) {
		if strings.HasPrefix(dep, "github.com/nwverse/persona/server/internal/") {
			t.Errorf("standalone Office command depends on %s", dep)
		}
	}
}
