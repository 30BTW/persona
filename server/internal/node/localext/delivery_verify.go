package localext

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/node/workspace"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Delivery evidence is read-only and opt-in. The manager never sends a command: a repository matches one fixed
// executable registered in the node-local file named by PERSONA_DELIVERY_VERIFIER_CONFIG.
const deliveryVerifierConfigEnv = "PERSONA_DELIVERY_VERIFIER_CONFIG"

const (
	deliveryVerifierTimeout = 15 * time.Second
	deliveryVerifierOutput  = 4 << 10
	deliveryVerifyMaxConc   = 4
)

var deliveryVerifySlots = make(chan struct{}, deliveryVerifyMaxConc)

func acquireDeliveryVerifySlot(ctx context.Context) error {
	select {
	case deliveryVerifySlots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return errors.New("delivery verification is busy or timed out")
	}
}

func releaseDeliveryVerifySlot() { <-deliveryVerifySlots }

// DeliveryVerifiers is the fixed gate-status commands of this computer, by repository. A nil one has none.
type DeliveryVerifiers struct {
	dir       string
	verifiers []deliveryVerifier
}

type deliveryVerifier struct {
	repository string
	command    []string
	timeout    time.Duration
}

type deliveryVerifierConfig struct {
	Version   int                     `json:"version"`
	Verifiers []deliveryVerifierEntry `json:"verifiers"`
}

type deliveryVerifierEntry struct {
	Repository     string   `json:"repository"`
	Command        []string `json:"command"`
	TimeoutSeconds int      `json:"timeout_seconds"`
}

// LoadDeliveryVerifiers reads the registry named by the startup environment; without one it is nil.
func LoadDeliveryVerifiers() (*DeliveryVerifiers, error) {
	path := strings.TrimSpace(os.Getenv(deliveryVerifierConfigEnv))
	if path == "" {
		return nil, nil
	}
	return loadDeliveryVerifierRegistry(path)
}

func loadDeliveryVerifierRegistry(path string) (*DeliveryVerifiers, error) {
	if !externalAdapterPlatformSupported() {
		return nil, errors.New("trusted delivery verifier configuration is unavailable on this platform")
	}
	data, canonical, err := readExternalAdapterConfig(path)
	if err != nil {
		return nil, err
	}
	var config deliveryVerifierConfig
	if err := DecodeExternalAdapterJSON(data, &config); err != nil || config.Version != 1 {
		return nil, errors.New("delivery verifier configuration must be version 1")
	}
	if len(config.Verifiers) == 0 {
		return nil, nil
	}
	reg := &DeliveryVerifiers{dir: filepath.Dir(canonical)}
	for i, entry := range config.Verifiers {
		repository := repositorywire.Normalize(entry.Repository)
		if repository == "" {
			return nil, fmt.Errorf("verifier %d has an invalid repository", i+1)
		}
		if len(entry.Command) == 0 || len(entry.Command) > 32 {
			return nil, fmt.Errorf("verifier %d has an invalid command", i+1)
		}
		program, err := repoAdapterProgram(entry.Command[0])
		if err != nil {
			return nil, fmt.Errorf("verifier %d executable is not trusted", i+1)
		}
		timeout := deliveryVerifierTimeout
		if entry.TimeoutSeconds != 0 {
			if entry.TimeoutSeconds < 1 || entry.TimeoutSeconds > 20 {
				return nil, fmt.Errorf("verifier %d timeout must be 1..20 seconds", i+1)
			}
			timeout = time.Duration(entry.TimeoutSeconds) * time.Second
		}
		reg.verifiers = append(reg.verifiers, deliveryVerifier{
			repository: repository, command: append([]string{program}, entry.Command[1:]...), timeout: timeout,
		})
	}
	return reg, nil
}

func (r *DeliveryVerifiers) match(repository, repositoryURL string) *deliveryVerifier {
	if r == nil {
		return nil
	}
	requested := repositorywire.Requested(repository, repositoryURL)
	for i := range r.verifiers {
		configured := repositorywire.Split(r.verifiers[i].repository)
		if requested.Matches(configured) {
			return &r.verifiers[i]
		}
	}
	return nil
}

// GateStatus runs the one verifier registered for the claimed repository and returns its observation.
func (r *DeliveryVerifiers) GateStatus(ctx context.Context, p repositorywire.DeliveryEvidenceParams) (repositorywire.DeliveryGateStatusResult, error) {
	sha := strings.ToLower(strings.TrimSpace(string(p.Commit)))
	if !sessionexec.FullSHA(sha) {
		return repositorywire.DeliveryGateStatusResult{}, &rpc.Error{Code: "invalid_params", Message: "commit must be a full 40-character SHA-1"}
	}
	if err := acquireDeliveryVerifySlot(ctx); err != nil {
		return repositorywire.DeliveryGateStatusResult{}, &rpc.Error{Code: "busy", Message: err.Error()}
	}
	defer releaseDeliveryVerifySlot()
	verifier := r.match(p.Repository, p.RepositoryURL)
	if verifier == nil {
		return repositorywire.DeliveryGateStatusResult{}, &rpc.Error{Code: repositorywire.DeliveryGateNotConfigured, Message: "no delivery gate verifier is configured for this repository"}
	}
	repo := repositorywire.Requested(p.Repository, p.RepositoryURL)
	return verifier.run(ctx, r.dir, repo.Path(), sha)
}

func (v *deliveryVerifier) run(parent context.Context, dir, repository, sha string) (repositorywire.DeliveryGateStatusResult, error) {
	var out repositorywire.DeliveryGateStatusResult
	input, err := sessionexec.MarshalDeliveryVerifierInput(repository, sha)
	if err != nil {
		return out, err
	}
	program, err := repoAdapterProgram(v.command[0])
	if err != nil || program != v.command[0] {
		return out, errors.New("delivery gate verifier executable is unavailable")
	}
	ctx, cancel := context.WithTimeout(parent, v.timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, v.command[1:]...)
	cmd.Dir = dir
	cmd.Stdin = bytes.NewReader(append(input, '\n'))
	cmd.SysProcAttr = osproc.GroupAttr()
	cmd.Cancel = func() error { return osproc.StopGroup(cmd.Process.Pid, true) }
	cmd.WaitDelay = externalAdapterPipeGrace
	stdout := &externalAdapterBuffer{limit: 64 << 10, cancel: cancel}
	stderr := &externalAdapterBuffer{limit: externalAdapterStderrLimit}
	defer func() { clear(stderr.data) }()
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Start(); err != nil {
		return out, errors.New("delivery gate verifier could not start")
	}
	waitErr := cmd.Wait()
	swept := osproc.SweepGroup(cmd.Process.Pid, externalAdapterGroupSweep)
	switch {
	case stdout.overflow:
		return out, errors.New("delivery gate verifier returned too much output")
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return out, errors.New("delivery gate verifier timed out")
	case ctx.Err() != nil:
		return out, errors.New("delivery gate verifier was canceled")
	case waitErr != nil:
		return out, errors.New("delivery gate verifier exited unsuccessfully")
	case !swept:
		return out, errors.New("delivery gate verifier process group could not be cleaned up")
	}
	var answer struct {
		State   repositorywire.DeliveryGateState `json:"state"`
		Summary string                           `json:"summary"`
		Output  string                           `json:"output"`
		URL     string                           `json:"url"`
	}
	if DecodeExternalAdapterJSON(stdout.data, &answer) != nil || !answer.State.Valid() {
		return out, errors.New("delivery gate verifier returned an invalid response")
	}
	out.State = answer.State
	out.Summary = sessionexec.ClipDeliveryText(answer.Summary, 300)
	out.Output = sessionexec.ClipDeliveryText(answer.Output, deliveryVerifierOutput)
	out.URL = sessionexec.SafeDeliveryURL(answer.URL)
	out.Verifier = filepath.Base(program)
	return out, nil
}

// CheckoutResolver is the computer's path guard for a task checkout: the real path, or the refusal the manager's
// delivery report shows.
type CheckoutResolver func(path string) (string, error)

// DeliveryCommitExists reads whether the claimed commit is in the task checkout. It only reads: the checkout is reached
// through resolve, and a relative path or another repository's checkout is refused.
func DeliveryCommitExists(ctx context.Context, home string, resolve CheckoutResolver, p repositorywire.DeliveryEvidenceParams) (repositorywire.DeliveryCommitExistsResult, error) {
	var out repositorywire.DeliveryCommitExistsResult
	sha := strings.ToLower(strings.TrimSpace(string(p.Commit)))
	if !sessionexec.SHAPrefix(sha) {
		return out, &rpc.Error{Code: "invalid_params", Message: "commit must be 7 to 40 hexadecimal characters"}
	}
	if err := acquireDeliveryVerifySlot(ctx); err != nil {
		return out, &rpc.Error{Code: "busy", Message: err.Error()}
	}
	defer releaseDeliveryVerifySlot()
	root, err := deliveryCheckoutRoot(ctx, home, resolve, p.Cwd)
	if err != nil {
		return out, err
	}
	if origin, err := localws.Git(ctx, root, "config", "--get", "remote.origin.url"); err == nil {
		canonical := workspace.CanonicalGitOrigin(strings.TrimSpace(origin), root)
		if !strings.HasPrefix(canonical, "file:") {
			out.Origin = canonical
		}
		requested := repositorywire.Requested(p.Repository, p.RepositoryURL)
		if out.Origin != "" && requested.Path() != "" && !requested.MatchesOrigin(out.Origin) {
			return out, &rpc.Error{Code: "repository_mismatch", Message: "the task checkout belongs to a different repository"}
		}
	}
	if _, err := localws.Git(ctx, root, "cat-file", "-e", sha+"^{commit}"); err != nil {
		if sessionexec.GitMissingObject(err) {
			return out, nil
		}
		return out, errors.New("the commit could not be read from the task checkout")
	}
	out.Exists = true
	if full, err := localws.Git(ctx, root, "rev-parse", sha+"^{commit}"); err == nil {
		out.FullSHA = repositorywire.CommitOID(strings.TrimSpace(full))
	}
	if head, err := localws.Git(ctx, root, "rev-parse", "HEAD"); err == nil {
		out.HeadSHA = repositorywire.CommitOID(strings.TrimSpace(head))
	}
	return out, nil
}

// deliveryCheckoutRoot is the repository root of the task checkout at cwd. Each way it refuses the checkout is an
// *rpc.Error with a code and a sentence of its own, so the manager's delivery report can say which it was.
func deliveryCheckoutRoot(ctx context.Context, home string, resolve CheckoutResolver, cwd string) (string, error) {
	cwd = strings.TrimSpace(cwd)
	if cwd == "~" {
		cwd = home
	} else if strings.HasPrefix(cwd, "~/") {
		cwd = filepath.Join(home, strings.TrimPrefix(cwd, "~/"))
	}
	if !filepath.IsAbs(cwd) {
		return "", &rpc.Error{Code: repositorywire.DeliveryCheckoutNotAbsolute, Message: "the task checkout path is not absolute"}
	}
	dir, err := resolve(filepath.Clean(cwd))
	if err != nil {
		return "", err
	}
	rootText, err := localws.Git(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", &rpc.Error{Code: proto.CodeNotGit, Message: "the task checkout is not a readable Git repository"}
	}
	return resolve(strings.TrimSpace(rootText))
}
