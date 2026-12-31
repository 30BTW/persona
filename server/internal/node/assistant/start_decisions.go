// Wave 12-3 startup helpers that need no Node state: stderr pipe setup,
// fixed-effort validation and the final model/resume argv fragment.
package assistant

import (
	"errors"
	"io"
	"os"
	"os/exec"

	"github.com/nwverse/persona/server/internal/i18n"
)

// StderrPipe connects a fresh command's stderr to a pipe and returns the
// reader and a closer for the write end. It mirrors exec.Cmd.StderrPipe but
// keeps the error preconditions explicit for the assistant start path.
func StderrPipe(cmd *exec.Cmd) (io.ReadCloser, func(), error) {
	if cmd.Stderr != nil {
		return nil, nil, errors.New("exec: Stderr already set")
	}
	if cmd.Process != nil {
		return nil, nil, errors.New("exec: StderrPipe after process started")
	}
	r, w, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	cmd.Stderr = w
	return r, func() { _ = w.Close() }, nil
}

// CheckFixedAssistantEffort refuses a launcher that forces an effort the
// conversation's mode cannot take.
func CheckFixedAssistantEffort(fixed, want string) error {
	if fixed != "" && want != "" && fixed != want {
		return i18n.Err("assistant-models.err_effort_unsupported")
	}
	return nil
}

// ClaudeStartArgs appends the model, permission-mode and session/resume
// arguments for a Claude Code spawn. permissionMode is empty when the mode is
// not bypass; anchor is the resume-session-at anchor for a supervision round.
func ClaudeStartArgs(model, permissionMode string, resume bool, id, anchor string) []string {
	var args []string
	if model != "" {
		args = append(args, "--model", model)
	}
	if permissionMode != "" {
		args = append(args, "--permission-mode", permissionMode)
	}
	if resume {
		args = append(args, "--resume", id)
		if anchor != "" {
			args = append(args, "--resume-session-at", anchor)
		}
	} else {
		args = append(args, "--session-id", id)
	}
	return args
}
