package larkgateport

import (
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

func CredentialExposure(gates []proto.CommandGate, command string) (gate proto.CommandGate, secret string, denied bool) {
	for _, gate := range gates {
		for _, name := range gate.Secret {
			if name != "" && strings.Contains(command, name) {
				return gate, name, true
			}
		}
	}
	return proto.CommandGate{}, "", strings.Contains(command, "/proc/") && strings.Contains(command, "environ")
}

func DirectTarget(gates []proto.CommandGate, text string) (proto.CommandGate, bool) {
	for _, gate := range gates {
		base := gate.Env[gate.BaseEnv]
		if _, address, found := strings.Cut(base, "://"); found {
			base = address
		}
		host, _, _ := strings.Cut(base, "/")
		if host != "" && strings.Contains(text, host) || gate.PathPrefix != "" && strings.Contains(text, gate.PathPrefix) {
			return gate, true
		}
	}
	return proto.CommandGate{}, false
}

func DeniedCurlFlag(flag string) bool {
	switch flag {
	case "-v", "--verbose", "--trace", "--trace-ascii", "--trace-time", "-K", "--config", "--libcurl", "-w", "--write-out", "-D", "--dump-header":
		return true
	}
	return false
}
