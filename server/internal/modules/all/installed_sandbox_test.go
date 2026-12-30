package all

import (
	"testing"

	"github.com/nwverse/persona/server/internal/extension/sandbox"
)

func TestInstalledHistoryRequiresSandbox(t *testing.T) {
	const id = "knowledge-history"
	if !sandbox.Required(id) || sandbox.CheckUnwrapped(id, true) == nil {
		t.Fatal("an installed history program could start outside the sandbox")
	}
	if err := sandbox.CheckUnwrapped(id, false); err != nil {
		t.Fatal("the policy blocked a built-in program", err)
	}
}
