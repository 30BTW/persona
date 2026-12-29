package codexstart

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/agentexec/light"
)

// HeaderBindingsEnv carries the header name to generated environment-variable
// binding table Codex's env_http_headers config is built from.
const HeaderBindingsEnv = "PERSONA_CODEX_HEADER_BINDINGS"

// OpenCodeSessionEnv names the environment variable holding the OpenCode
// session header value a gateway provider receives.
const OpenCodeSessionEnv = "PERSONA_OPENCODE_SESSION"

// ValueFlags are Codex's options that consume the next argument as their
// value, so that value is no option itself.
var ValueFlags = map[string]bool{"-m": true, "--model": true, "-c": true, "--config": true, "-p": true, "--profile": true,
	"-s": true, "--sandbox": true, "-a": true, "--ask-for-approval": true, "-C": true, "--cd": true, "-i": true, "--image": true,
	"--enable": true, "--disable": true, "--add-dir": true, "--local-provider": true, "--output-schema": true, "--color": true,
	"-o": true, "--output-last-message": true}

func envValue(env []string, key string) string {
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && k == key {
			return v
		}
	}
	return ""
}

func envNames(env []string) map[string]bool {
	names := make(map[string]bool, len(env))
	for _, kv := range env {
		if name, _, ok := strings.Cut(kv, "="); ok {
			names[name] = true
		}
	}
	return names
}

// WithCodexHeaders carries provider header values in generated environment
// variables. The separate bindings value contains only header and variable
// names; ManagedProviderArgs turns it into Codex's env_http_headers
// configuration.
func WithCodexHeaders(env []string, raw string) []string {
	headers := light.Headers(raw)
	if len(headers) == 0 {
		return env
	}
	used := envNames(env)
	env = slices.DeleteFunc(env, func(kv string) bool { return strings.HasPrefix(kv, HeaderBindingsEnv+"=") })
	names := make([]string, 0, len(headers))
	for name := range headers {
		names = append(names, name)
	}
	sort.Strings(names)
	bindings := make([]string, 0, len(names))
	for _, name := range names {
		sum := sha256.Sum256([]byte(strings.ToLower(name)))
		variable := fmt.Sprintf("PERSONA_CODEX_HEADER_%x", sum)
		for used[variable] {
			variable += "X"
		}
		used[variable] = true
		env = append(env, variable+"="+headers[name])
		bindings = append(bindings, name+"\t"+variable)
	}
	return append(env, HeaderBindingsEnv+"="+strings.Join(bindings, "\n"))
}

func headerBindings(env []string) map[string]string {
	bindings := map[string]string{}
	for _, line := range strings.Split(envValue(env, HeaderBindingsEnv), "\n") {
		if name, variable, ok := strings.Cut(line, "\t"); ok && name != "" && variable != "" {
			bindings[name] = variable
		}
	}
	return bindings
}

// ManagedProviderArgs point a managed Codex launcher's codex at its gateway:
// a model provider of Persona's own, read from the OPENAI_BASE_URL and
// OPENAI_API_KEY the launcher sets. Codex 0.16x no longer reads those two for
// its built-in OpenAI provider: it went to api.openai.com over a WebSocket,
// without the key, and every turn ended in "Reconnecting... 5/5". A provider
// of its own also talks plain HTTP, which a gateway answers. None when the
// launcher names no gateway, or its arguments choose a provider or profile
// themselves. With a key and catalog (the gateway's model catalog URL the
// node found, codex_catalog.go) the provider has its model_catalog_url too,
// so codex lists the gateway's models and runs them with the gateway's windows
// and thinking levels; without, the arguments are what they always were.
func ManagedProviderArgs(args, env []string, catalog string) []string {
	base := envValue(env, "OPENAI_BASE_URL")
	if base == "" || ChoosesProvider(args) {
		return nil
	}
	bindings := headerBindings(env)
	if modelhttp.OpenCodeGo(base) && envValue(env, OpenCodeSessionEnv) != "" {
		explicit := false
		for name := range bindings {
			if strings.EqualFold(name, modelhttp.OpenCodeSessionHeader) {
				explicit = true
				break
			}
		}
		if !explicit {
			bindings[modelhttp.OpenCodeSessionHeader] = OpenCodeSessionEnv
		}
	}
	return ProviderArgs(base, envValue(env, "OPENAI_API_KEY") != "", catalog, bindings)
}

// ChoosesProvider reports whether Codex's options in args pick a model provider
// or profile themselves (-c model_provider=…, in any spelling, -p / --profile,
// --oss). Options end at "--": what follows is the prompt, whatever it says.
func ChoosesProvider(args []string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return false
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			continue
		}
		flag, val, attached := a, "", false
		if strings.HasPrefix(a, "--") {
			flag, val, attached = strings.Cut(a, "=")
		} else if len(a) > 2 { // -cKEY=V, -pNAME: a short option with its value attached
			flag, val, attached = a[:2], strings.TrimPrefix(a[2:], "="), true
		}
		if !attached && ValueFlags[flag] && i+1 < len(args) {
			i++
			val = args[i]
		}
		key, _, _ := strings.Cut(val, "=")
		trimmedKey := strings.TrimSpace(key)
		switch {
		case flag == "--oss", flag == "-p", flag == "--profile":
			return true
		case (flag == "-c" || flag == "--config") && (trimmedKey == "model_provider" || trimmedKey == "profile"):
			return true
		}
	}
	return false
}
