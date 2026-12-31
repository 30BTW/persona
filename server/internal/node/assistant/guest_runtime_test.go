package assistant_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/assistant"
)

type codexVisitorFlags struct {
	listed                     bool
	state, direct, provisional assistant.W122GuestFlagView
}

func (f codexVisitorFlags) StateFlagView(string) (assistant.W122GuestFlagView, bool) {
	return f.state, f.state != (assistant.W122GuestFlagView{})
}
func (f codexVisitorFlags) ProcFlagView(id string) (assistant.W122GuestFlagView, assistant.W122GuestFlagView, bool, bool, bool) {
	empty := assistant.W122GuestFlagView{}
	return f.direct, f.provisional, f.direct != empty, f.provisional != empty, f.listed && id == "reserved"
}

func TestCodexVisitorPrebindingOnlyIdentifiesVisitor(t *testing.T) {
	visitor := assistant.NewW122GuestFlagView(true, false)
	router := assistant.NewW122GuestFlagView(false, true)
	for _, tc := range []struct {
		name                    string
		flags                   codexVisitorFlags
		wantVisitor, wantRouter bool
	}{
		{"prebound", codexVisitorFlags{listed: true}, true, false},
		{"bound visitor", codexVisitorFlags{listed: true, state: visitor}, true, false},
		{"owner", codexVisitorFlags{}, false, false},
		{"stored visitor", codexVisitorFlags{state: visitor}, true, false},
		{"active visitor", codexVisitorFlags{direct: visitor}, true, false},
		{"provisional visitor", codexVisitorFlags{provisional: visitor}, true, false},
		{"stored router", codexVisitorFlags{state: router}, false, true},
		{"active router", codexVisitorFlags{direct: router}, false, true},
		{"provisional router", codexVisitorFlags{provisional: router}, false, true},
		{"explicit router with visitor id", codexVisitorFlags{listed: true, provisional: router}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, id := range []string{"reserved", "reserved/child"} {
				v := assistant.W122GuestSessionFlag(tc.flags, "/", id, true)
				r := assistant.W122GuestSessionFlag(tc.flags, "/", id, false)
				if v != tc.wantVisitor || r != tc.wantRouter {
					t.Errorf("%q visitor=%v router=%v, want visitor=%v router=%v", id, v, r, tc.wantVisitor, tc.wantRouter)
				}
			}
		})
	}
}
