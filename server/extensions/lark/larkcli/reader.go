package larkcli

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/larkauth"
)

// Runner reads as one lark-cli profile. It never logs what the CLI prints.
type Runner struct {
	cfg Config

	// What a host that has its own errors and processes brings (Adapt). nil: this package's.
	mark     func(pid int) string
	shell    func(bin string) (func(context.Context) *exec.Cmd, error)
	newError func(kind ErrorKind, cause error) error
	known    func(Result) error

	mu   sync.Mutex
	path string

	cache *StatusCache[Chat, ChatMembers]
}

func New(cfg Config) *Runner {
	return &Runner{cfg: cfg, cache: NewStatusCache[Chat, ChatMembers](cfg.Now)}
}

// Adapt makes the runner a host's: startMark tells a process from another that took its ID, shell finds bin the way the
// user's own shell does, newError makes the host's errors, and classify those of a result, nil for one it does not know.
func (r *Runner) Adapt(startMark func(pid int) string, shell func(bin string) (func(context.Context) *exec.Cmd, error),
	newError func(kind ErrorKind, cause error) error, classify func(Result) error) *Runner {
	r.mark, r.shell, r.newError, r.known = startMark, shell, newError, classify
	return r
}

// Cache holds what the profile's status and chats were a moment ago.
func (r *Runner) Cache() *StatusCache[Chat, ChatMembers] { return r.cache }

func (r *Runner) fail(kind ErrorKind, cause error) error {
	if r.newError != nil {
		return r.newError(kind, cause)
	}
	return NewError(kind, nil, cause)
}

func (r *Runner) classify(result Result) error {
	if r.known != nil {
		return r.known(result)
	}
	if kind, scopes := ClassifyFailure(result, false); kind.Valid() {
		return NewError(ErrorKind(kind.String()), scopes, nil)
	}
	return nil
}

// Run executes a read-only user command and returns its JSON stdout. It is the
// generic escape hatch for adapter additions; typed methods below own the L2
// command shapes.
func (r *Runner) Run(ctx context.Context, args ...string) ([]byte, error) {
	return r.Execute(ctx, args, OutputJSON)
}

// RunAs executes a read or write command with an explicit lark-cli identity.
// Reads in this adapter use user by default; Inbox replies deliberately use bot
// because the default Lark app cannot send as the user.
func (r *Runner) RunAs(ctx context.Context, identity string, args ...string) ([]byte, error) {
	return r.ExecuteInput(ctx, args, OutputJSON, identity, nil)
}

func (r *Runner) now() time.Time {
	if r != nil && r.cfg.Now != nil {
		return r.cfg.Now()
	}
	return time.Now()
}

// ResolveProfile is the profile the next invocation runs under.
func (r *Runner) ResolveProfile(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", r.fail(KindTimeout, err)
	}
	if r.cfg.ResolveProfile != nil {
		return r.cfg.ResolveProfile(ctx)
	}
	return r.cfg.Profile, nil
}

// ProfileArgs are args under profile.
func ProfileArgs(profile string, args []string) []string {
	argv := make([]string, 0, len(args)+2)
	if profile != "" {
		argv = append(argv, "--profile", profile)
	}
	return append(argv, args...)
}

// Command is one invocation of bin.
func (r *Runner) Command(bin string, argv []string, input []byte) Command {
	return Bind(func(ctx context.Context) *exec.Cmd {
		cmd := exec.CommandContext(ctx, bin, argv...)
		cmd.Env = Env(bin)
		if input != nil {
			cmd.Stdin = bytes.NewReader(input)
		}
		return cmd
	}, r.startMark)
}

func (r *Runner) startMark(pid int) string {
	if r.mark == nil {
		return ""
	}
	return r.mark(pid)
}

// Execute runs a command as the user and returns what it printed.
func (r *Runner) Execute(ctx context.Context, args []string, mode OutputMode) ([]byte, error) {
	return r.ExecuteInput(ctx, args, mode, "", nil)
}

func (r *Runner) ExecuteInput(ctx context.Context, args []string, mode OutputMode, identity string, input []byte) ([]byte, error) {
	profile, err := r.ResolveProfile(ctx)
	if err != nil {
		return nil, err
	}
	return r.ExecuteProfile(ctx, profile, args, mode, identity, input)
}

func (r *Runner) ExecuteNoProfile(ctx context.Context, args []string, mode OutputMode) ([]byte, error) {
	if _, err := r.ResolveProfile(ctx); err != nil {
		return nil, err
	}
	return r.ExecuteProfile(ctx, "", args, mode, "", nil)
}

func (r *Runner) ExecuteProfile(ctx context.Context, profile string, args []string, mode OutputMode, identity string, input []byte) ([]byte, error) {
	result, err := r.Invoke(ctx, profile, args, mode, identity, input)
	if err != nil {
		if !result.Started() || KindOf(err) == KindTimeout {
			return nil, err
		}
		if classified := r.classify(result); classified != nil {
			if mode != OutputAuth && SignedOut(KindOf(classified)) {
				r.InvalidateAuth()
			}
			return nil, classified
		}
		return nil, r.fail(KindOther, err)
	}
	if result.Truncated() {
		return nil, r.fail(KindOther, errors.New("lark-cli output exceeded limit"))
	}
	return result.Stdout(), nil
}

// Invoke runs a command and leaves its failure to the caller.
func (r *Runner) Invoke(ctx context.Context, profile string, args []string, mode OutputMode, identity string, input []byte) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, r.fail(KindTimeout, err)
	}
	bin, err := r.Binary(ctx)
	if err != nil {
		return Result{}, err
	}
	argv := ProfileArgs(profile, args)
	switch mode {
	case OutputAuth:
		argv = append(argv, "--json")
	case OutputJSON:
		if identity == "" {
			identity = "user"
		}
		argv = append(argv, "--as", identity, "--format", "json")
	}
	result, err := r.Command(bin, argv, input).Run(ctx, r.cfg.Timeout)
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return result, r.fail(KindTimeout, err)
	}
	if err != nil && !result.Started() {
		return result, r.fail(KindOther, err)
	}
	return result, err
}

// Binary is the executable's path.
func (r *Runner) Binary(ctx context.Context) (string, error) {
	r.mu.Lock()
	if r.path != "" {
		path := r.path
		r.mu.Unlock()
		return path, nil
	}
	r.mu.Unlock()
	bin := r.cfg.Bin
	if bin == "" {
		bin = "lark-cli"
	}
	if HasControlChar(bin) {
		return "", r.fail(KindNotInstalled, errors.New("invalid lark-cli binary path"))
	}
	if filepath.IsAbs(bin) {
		fi, err := os.Stat(bin)
		switch {
		case err == nil && !fi.IsDir():
			r.mu.Lock()
			r.path = bin
			r.mu.Unlock()
			return bin, nil
		case err == nil || !errors.Is(err, fs.ErrNotExist):
			return "", r.fail(KindNotInstalled, err)
		}
		// The configured path is not on this machine (a manager.json restored from another computer, #21482):
		// find the command by its name, as when bin is unset.
		bin = filepath.Base(bin)
	}
	path, err := exec.LookPath(bin)
	if err != nil {
		// npm global installs are often visible only in an interactive login shell.
		var prepare func(context.Context) *exec.Cmd
		if r.shell != nil {
			var shellErr error
			if prepare, shellErr = r.shell(bin); shellErr != nil {
				return "", r.fail(KindNotInstalled, shellErr)
			}
		} else {
			prepare = func(ctx context.Context) *exec.Cmd {
				return exec.CommandContext(ctx, loginShell(), "-lc", "command -v -- "+ShellQuote(bin))
			}
		}
		if out, lookupErr := Bind(prepare, r.startMark).Lookup(ctx, r.cfg.Timeout); lookupErr == nil {
			lines := strings.Split(strings.TrimSpace(string(out)), "\n")
			cand := strings.TrimSpace(lines[len(lines)-1])
			if !HasControlChar(cand) && filepath.IsAbs(cand) {
				if fi, statErr := os.Stat(cand); statErr == nil && !fi.IsDir() {
					path = cand
				}
			}
		}
	}
	if path == "" {
		return "", r.fail(KindNotInstalled, err)
	}
	r.mu.Lock()
	r.path = path
	r.mu.Unlock()
	return path, nil
}

// Env is the environment bin runs in: its own directory first on PATH, for a script that needs its neighbors.
func Env(bin string) []string {
	env := make([]string, 0, len(os.Environ())+1)
	for _, kv := range os.Environ() {
		if len(kv) >= 5 && strings.EqualFold(kv[:5], "PATH=") {
			continue
		}
		env = append(env, kv)
	}
	pathVal := filepath.Dir(bin)
	if cur := os.Getenv("PATH"); cur != "" {
		pathVal += string(os.PathListSeparator) + cur
	}
	return append(env, "PATH="+pathVal)
}

func loginShell() string {
	if shell := os.Getenv("SHELL"); shell != "" {
		return shell
	}
	return "/bin/sh"
}

// Version always checks the host's profile gate, even for a cache hit.
func (r *Runner) Version(ctx context.Context) (string, error) {
	profile, err := r.ResolveProfile(ctx)
	if err != nil {
		return "", err
	}
	version, err := ReadVersion(ctx, r.cache, r.Binary, func(ctx context.Context) ([]byte, error) {
		return r.ExecuteProfile(ctx, profile, []string{"--version"}, OutputVersion, "", nil)
	})
	return version, r.CacheError(err)
}

func (r *Runner) AuthStatus(ctx context.Context) (AuthStatus, error) { return r.authStatus(ctx, false) }

func (r *Runner) FreshAuthStatus(ctx context.Context) (AuthStatus, error) {
	return r.authStatus(ctx, true)
}

func (r *Runner) authStatus(ctx context.Context, live bool) (AuthStatus, error) {
	profile, err := r.ResolveProfile(ctx)
	if err != nil {
		return AuthStatus{}, err
	}
	out, err := ReadAuth(ctx, r.cache, profile, live, func(ctx context.Context) ([]byte, error) {
		return r.ExecuteProfile(ctx, profile, []string{"auth", "status"}, OutputAuth, "", nil)
	})
	if err != nil {
		return AuthStatus{}, r.CacheError(err)
	}
	auth, err := DecodeAuth(out, r.now())
	if err != nil {
		return AuthStatus{}, r.fail(KindOther, err)
	}
	return auth, nil
}

// CacheError is the failure of a cached read, whose wait can end with the caller's.
func (r *Runner) CacheError(err error) error {
	if err == nil {
		return nil
	}
	var failure Failure
	if errors.As(err, &failure) {
		return err
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return r.fail(KindTimeout, err)
	}
	return r.fail(KindOther, err)
}

func (r *Runner) InvalidateAuth() {
	if r == nil || r.cache == nil {
		return
	}
	Invalidate(r.cache)
}

// InvalidateChatCache drops cached chat metadata and member rosters for chatID
// across profiles and identities (or all chats when chatID is empty) so
// callers can re-query immediately after membership changes such as inviting
// the bot into a group.
func (r *Runner) InvalidateChatCache(chatID string) {
	if r == nil || r.cache == nil {
		return
	}
	InvalidateChat(r.cache, strings.TrimSpace(chatID))
}

// SignedOut reports a failure that ends what the cached status said.
func SignedOut(kind ErrorKind) bool { return kind == KindNotLoggedIn || kind == KindExpired }

// DecodeAuth reads what `lark-cli auth status` prints.
func DecodeAuth(data []byte, now time.Time) (AuthStatus, error) {
	a, err := larkauth.DecodeCLI(data, now)
	if err != nil {
		return AuthStatus{}, errors.New("invalid auth status JSON")
	}
	return AuthStatus{
		AppID: string(a.AppID), Brand: a.Brand, UserName: a.UserName, OpenID: string(a.OpenID),
		LoggedIn: a.LoggedIn, Expired: a.Expired, TokenStatus: string(a.TokenStatus),
		ExpiresAt: a.ExpiresAt, RefreshExpiresAt: a.RefreshExpiresAt,
		GrantedScopes: a.GrantedScopes, MissingScopes: a.MissingScopes,
	}, nil
}
