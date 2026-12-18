package telemetry

import (
	"fmt"
	"slices"
	"strings"
)

// The kinds of value an attribute key takes. A value that does not fit its key's kind is not sent.
const (
	kindEnum  = iota + 1 // one of the key's closed set
	kindInt              // an integer
	kindFloat            // a number
	kindBool             // true or false
	kindRoute            // a route template as a mux has it ("GET /api/v1/x/{id}") or a word naming a route; no id
	kindToken            // a short ASCII word naming no machine: a version, an environment's name
	kindID               // the random id of one run of a program (hex)
)

var kindNames = map[int]string{kindEnum: "enum", kindInt: "int", kindFloat: "float", kindBool: "bool",
	kindRoute: "route", kindToken: "token", kindID: "id"}

// key is one attribute key telemetry may send, and the kind of value it takes.
type key struct {
	name   string
	kind   int
	values []string // kindEnum: the closed set
}

// keys are all the attribute keys, by name; listed fills it.
var keys = map[string]key{}

func listed(k key) key {
	if _, dup := keys[k.name]; dup {
		panic("telemetry: attribute key " + k.name + " listed twice")
	}
	keys[k.name] = k
	return k
}

// The resource: what a program says of itself, on everything it sends. Nothing else about the machine, the process or
// the user is (no host.name, process.command_args or process.owner).
var (
	keyServiceName = listed(key{name: "service.name", kind: kindEnum,
		values: []string{"persona-hub", "persona-manager", "persona-node"}})
	keyServiceVersion = listed(key{name: "service.version", kind: kindToken})
	keyEnvironment    = listed(key{name: "deployment.environment.name", kind: kindToken})
	keyInstance       = listed(key{name: "service.instance.id", kind: kindID})
)

// resourceKeys are the resource's, in the order the allowlist shows them.
var resourceKeys = []key{keyServiceName, keyServiceVersion, keyEnvironment, keyInstance}

// spanNames are the span names telemetry may send besides "<METHOD> <route>" for a served route.
var spanNames = map[string]bool{}

// allowlist is every name telemetry may send, one per line, sorted within its section: the file
// testdata/allowlist.txt holds it.
func allowlist() string {
	var b strings.Builder
	b.WriteString("# Every name Persona's telemetry may send (server/internal/telemetry/allowlist.go). Anything else is\n" +
		"# dropped before it leaves. Regenerate: go test ./internal/telemetry -run TestAllowlistFile -update\n")
	b.WriteString("\n[resource]\n")
	for _, k := range resourceKeys {
		b.WriteString(keyLine(k))
	}
	b.WriteString("\n[attributes]\n")
	var names []string
	for name := range keys {
		if !slices.ContainsFunc(resourceKeys, func(k key) bool { return k.name == name }) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		b.WriteString(keyLine(keys[name]))
	}
	b.WriteString("\n[spans]\n")
	b.WriteString("<METHOD> <route>\n")
	var spans []string
	for name := range spanNames {
		spans = append(spans, name)
	}
	slices.Sort(spans)
	for _, s := range spans {
		b.WriteString(s + "\n")
	}
	return b.String()
}

func keyLine(k key) string {
	line := fmt.Sprintf("%s %s", k.name, kindNames[k.kind])
	if k.kind == kindEnum {
		line += " " + strings.Join(k.values, "|")
	}
	return line + "\n"
}
