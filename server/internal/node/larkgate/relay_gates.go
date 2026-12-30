package larkgate

import "github.com/nwverse/persona/server/internal/proto"

// RelayGates makes each relayed gate (proto.CommandGate.Relay, #12904) one the gate proxy stands in for: an Auth of
// its own (no header: the manager puts the credentials on the call), so that everything that holds a gate with Auth to
// the proxy holds this one too. Its socket and token stay out of the assistant's process.
func RelayGates(cfg *proto.AssistantLark) {
	for i := range cfg.Gates {
		if g := &cfg.Gates[i]; g.Relay && g.BaseEnv != "" && g.Auth == nil {
			g.Auth = &proto.GateAuth{}
		}
	}
}
