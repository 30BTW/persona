package autofresh

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
)

// The rotation's test hooks: what only the root's tests take of the component, because those tests still run it
// through the whole Service (the policy from the manager's config, the switch book). Each goes when the last root
// test that uses it moves into this package (docs/server/architecture.md "The assistant root package"). The
// component's own code and tests keep its unexported names; a hook production code could name by accident can never
// be deleted.

// PersistedCoolingDown says whether the settled automatic batches saved in state still hold machine's conversation sid
// in its cooldown or failure backoff at now, as a restarted manager reads them. It is a method so the root's test
// reaches it through the Service's component without importing this package.
func (*Component) PersistedCoolingDown(state convswitch.ConversationSwitchState, machine, sid string, now time.Time, policy segmentrotate.Policy) bool {
	return autoFreshPersistedCoolingDown(state, machine, sid, now, policy, nil)
}
