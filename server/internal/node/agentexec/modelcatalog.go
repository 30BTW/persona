package agentexec

import (
	"context"
	"errors"
	"os/exec"

	"github.com/nwverse/persona/server/internal/proto"
)

// ModelCatalog says which models one CLI family offers on this computer. The node picks the source once, by the
// launcher's family, and then only keeps the answer: its cache, its deadline and who is told. What to run, which
// configuration the list belongs to and what a start uses by default are the source's. A list grants nothing: a model
// runs through ModelInvoker.
type ModelCatalog interface {
	// Models asks the CLI. ctx carries the node's deadline.
	Models(ctx context.Context, ask CatalogAsk) (CatalogAnswer, error)
}

// ScopedCatalog is a source whose list depends on more than the launcher.
type ScopedCatalog interface {
	// Scope reads, once per ask, which configuration launcher's list belongs to.
	Scope(ctx context.Context, launcher string) CatalogScope
}

// DefaultingCatalog is a source whose CLI has a configuration on this computer that names a default model.
type DefaultingCatalog interface {
	// LocalDefault completes a list, a kept one too, with what that configuration selects now.
	LocalDefault(ctx context.Context, listed CatalogListed) proto.LauncherModels
}

// CatalogScope is the configuration a list belongs to. Two launchers, accounts or directories whose lists can differ
// have different keys. The zero value is a list that depends on the launcher alone.
type CatalogScope struct {
	Key string
	// Home, Model and Effort are the CLI's configuration directory and what it selects there.
	Home, Model, Effort string
	// Unkept: the answer holds for this request only (its start host or purpose), so it is not cached.
	Unkept bool
}

// CatalogAsk is one question to a source.
type CatalogAsk struct {
	Launcher string
	Refresh  bool
	Scope    CatalogScope
}

// CatalogAnswer is what a source found. Notify: sessions of this CLI that run now show what the list says, so the node
// tells the clients once it has stored it.
type CatalogAnswer struct {
	Models proto.LauncherModels
	Notify bool
}

// CatalogListed is a list about to be answered. Connected: a connected runtime gave it, not the CLI on this computer.
type CatalogListed struct {
	Launcher  string
	Connected bool
	Models    proto.LauncherModels
}

// CatalogFallback is a source with a second place that holds the same account's list, read when the CLI did not answer.
type CatalogFallback interface {
	// Fallback checks that place before anything is asked of it; nil when it may be another account's.
	Fallback(ctx context.Context, ask CatalogAsk, failed error) CatalogRetry
}

// CatalogRetry is one such read. Asks with the same key share it. Models fails when the account changed meanwhile.
type CatalogRetry interface {
	Key() string
	Models(context.Context) (CatalogAnswer, error)
}

// ErrCatalogSilent: the CLI was still running without an answer at the deadline.
var ErrCatalogSilent = errors.New("agentexec: no model list before the deadline")

// CatalogCommand is one run of a launcher's CLI for its list.
type CatalogCommand struct {
	// Managed is the managed launcher to run with Args through personad itself, without a shell. Empty: Script runs in
	// the user's login shell with Args as its parameters.
	Managed string
	Script  string
	Args    []string
	// Env replaces the process's variables of the same names.
	Env []string
	Dir string
}

// LauncherShell runs a launcher the way the user's own terminal does. It knows no CLI.
type LauncherShell interface {
	// Launcher is the command that starts launcher name in a script.
	Launcher(name string) string
	// Direct: program and its interpreter are found without the user's shell.
	Direct(program string) bool
	Command(context.Context, CatalogCommand) (*exec.Cmd, error)
	// ErrorDetail is what a failed run printed, redacted and cut to its error line.
	ErrorDetail(parts ...string) string
}

// LauncherFacts is what this computer's configuration says of a launcher.
type LauncherFacts interface {
	Managed(name string) (proto.ManagedLauncher, bool)
	// OwnConfig: name runs its CLI on the user's own configuration here, not on a managed launcher's.
	OwnConfig(name string) bool
	// PassesModel is nil when name passes a --model given to it on to its CLI.
	PassesModel(ctx context.Context, name string) error
	// Run is what name would run; false when that cannot be told. fresh skips the kept answer.
	Run(ctx context.Context, name string, fresh bool) (LauncherRun, bool)
}

// LauncherRun is the program a launcher starts: its CLI, arguments and environment. Shell is the environment it
// inherits, nil when unseen; Unset are the variables of it the CLI does not get. EnvUnknown: a wrapper's effective
// environment could not be read.
type LauncherRun struct {
	Agent      string
	Args       []string
	Env, Shell map[string]string
	Unset      []string
	EnvUnknown bool
}
