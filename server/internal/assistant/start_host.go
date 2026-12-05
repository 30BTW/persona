package assistant

import (
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// Where an Agent the assistant starts opens (#13447). Non-interactive agy starts without an explicit host route to
// the computer's Antigravity companion when connected so Persona can read the conversation and enforce read-only
// capabilities; if the companion disconnects before start, writable starts retry on the default host while read-only
// starts fail with the node's reason. Explicit hosts (agy or engine hosts) are preserved.

// checkStartHostName refuses a host no start can name: agy, the Antigravity companion, or an engine host. "" is the
// computer's default host.
func checkStartHostName(host string) error {
	if host == "" || host == proto.HostAgy || proto.IsEngineHost(host) {
		return nil
	}
	return fmt.Errorf("host %q is not where an Agent can start: name agy (the Antigravity companion) or an engine host (%s), "+
		"or leave it out", host, strings.Join(proto.EngineHostIDs, ", "))
}

// checkHostLauncher refuses a start that names the companion for a launcher that does not start the Antigravity CLI:
// the companion runs nothing else. An agent the hub could not tell ("") is the node's to judge.
func checkHostLauncher(params map[string]any, fit startAgent) error {
	if host, _ := params["host"].(string); host != proto.HostAgy || fit.agent == "" || fit.agent == "agy" {
		return nil
	}
	launcher, _ := params["launcher"].(string)
	return fmt.Errorf("host agy (the Antigravity companion) runs only the Antigravity CLI, and launcher %s runs %s: "+
		"leave host out or pick an agy launcher", launcher, kindName(fit.agent))
}

// companionAway: err is the node's refusal of a start the hub sent to the companion by itself (chosen), because no
// companion is connected there now; the start then goes to the computer's default host without the host.
func companionAway(err error, chosen bool) bool {
	return chosen && refusedWith(err, proto.CodeAgyCompanionOffline)
}
