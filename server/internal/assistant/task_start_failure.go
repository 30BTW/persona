package assistant

import (
	"context"
	"maps"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// Why a task's Agent did not start, said by its code (#24265). The node refuses most starts with a code the hub words
// for people (models.CodedStartRefusal, startErrorText); two of its failures still come as fixed English words, and
// the hub names their code itself, so its sentence says what to do and no captured screen reaches the to-do, the feed
// or a notification. The raw words stay where they were kept (the plan task's error).

// startCodeDirectoryMissing: the start's directory is not on that computer (node/control.go "directory %s does not
// exist"). Choosing another directory or computer helps; a plain Retry starts in the same one and fails again.
const startCodeDirectoryMissing = "directory_missing"

// startDirectoryMissingWords is the node's words for a missing start directory; its group is the directory.
var startDirectoryMissingWords = lazyre.New(`^directory (.+?) does not exist(?::|$)`)

// startSignInScreenWords is the node's words for a start that met Claude Code's sign-in screen
// (node/claudeready.go firstRunScreen); a captured screen may follow them.
const startSignInScreenWords = "has not been set up yet: it is showing the sign-in screen"

// startWordsRefusal is the code (and its details) the node's uncoded words for a failed start name, or "" when they
// name none.
func startWordsRefusal(text string) (string, map[string]string) {
	text = strings.TrimSpace(text)
	if m := startDirectoryMissingWords.Regexp().FindStringSubmatch(text); m != nil {
		return startCodeDirectoryMissing, map[string]string{"directory": m[1]}
	}
	if strings.Contains(text, startSignInScreenWords) {
		return proto.CodeClaudeNotLoggedIn, nil
	}
	return "", nil
}

// startRefusalCode is err's coded refusal: the node's code (models.CodedStartRefusal), else the code its words name.
func startRefusalCode(err error) (string, map[string]string) {
	if code, args := models.CodedStartRefusal(err); code != "" {
		return code, args
	}
	return startWordsRefusal(err.Error())
}

// startWordsText is the hub's sentence for a failure whose words name a code (startWordsRefusal), in l, naming machine
// and the launcher the start ran; "" when the words name none.
func startWordsText(l i18n.Lang, machine, launcher, text string) string {
	code, args := startWordsRefusal(text)
	switch code {
	case "":
		return ""
	case startCodeDirectoryMissing:
		return i18n.T(l, "assistant-tasks.start_directory_missing", i18n.Args{"directory": args["directory"], "machine": machine})
	}
	if args == nil {
		args = map[string]string{}
	}
	if args["launcher"] == "" {
		args["launcher"] = launcher // the sign-in sentence names the launcher (profile) to sign in
	}
	return startErrorText(l, machine, proto.Session{StartError: text, StartErrorCode: code, StartErrorArgs: args})
}

// retryCannotHelp: a start refused with code fails the same way when started again as it was (its directory, its
// launcher's sign-in, a launcher or Claude Code that is not there); what helps is said by the code, and a launcher
// the hub suggests instead (retry_with) is a different start.
func retryCannotHelp(code string) bool {
	switch code {
	case startCodeDirectoryMissing, proto.CodeDirectoryUntypable, proto.CodeClaudeNotLoggedIn, proto.CodeCodexNotLoggedIn,
		proto.CodeClaudeMissing, proto.CodeLauncherMissing, proto.CodeLauncherIncompatible:
		return true
	}
	return false
}

// taskStartFailure is why a task's Agent did not start, for the task page (#24265): the refusal's code and details
// (its plan task's, else the code the words name, startWordsRefusal: a start before the hub named them), the computer
// it was for, and whether Retry can help (a failed start, not cancelled, from a conversation, whose code a plain retry
// can get past). Present whenever the task has a start_error, so a client tells an older hub by its absence.
type taskStartFailure struct {
	Code    string            `json:"code,omitempty"`
	Args    map[string]string `json:"args,omitempty"`
	Machine string            `json:"machine,omitempty"`
	Retry   bool              `json:"retry"`
}

// taskStartFailureOf is t's start failure and the launchers a retry may use instead (its plan task's retry_with);
// nil when t has no start_error.
func (s *Service) taskStartFailureOf(ctx context.Context, t Todo) (*taskStartFailure, []string) {
	if t.StartError == "" {
		return nil, nil
	}
	f := &taskStartFailure{}
	var retryWith []string
	if p, i, err := s.currentPlanAssignment(ctx, t); err == nil && p != nil && i >= 0 && i < len(p.Tasks) {
		pt := p.Tasks[i]
		f.Code, f.Args, retryWith = pt.ErrorCode, maps.Clone(pt.ErrorArgs), pt.RetryWith
		if pt.Machine != "" {
			f.Machine = s.machineName(pt.Machine)
		}
	}
	if f.Code == "" {
		if code, args := startWordsRefusal(t.StartError); code != "" {
			f.Code = code
			if f.Args == nil {
				f.Args = map[string]string{}
			}
			maps.Copy(f.Args, args)
		}
	}
	failed := t.failedStart()
	f.Retry = failed && t.Origin != "" && !retryCannotHelp(f.Code)
	if !failed {
		retryWith = nil
	}
	return f, retryWith
}

// queueWaitWords is how long a start waited in its queue, for people: "30 minutes", "2 hours", "1 hour 30 minutes";
// never Go's "30m0s" (#24265).
func queueWaitWords(l i18n.Lang, d time.Duration) string {
	total := max(1, int(d.Round(time.Minute)/time.Minute))
	h, m := total/60, total%60
	minutes := i18n.T(l, "assistant-tasks.queue_wait_minutes", i18n.Args{"count": m})
	if h == 0 {
		return minutes
	}
	hours := i18n.T(l, "assistant-tasks.queue_wait_hours", i18n.Args{"count": h})
	if m == 0 {
		return hours
	}
	return i18n.T(l, "assistant-tasks.queue_wait_hours_minutes", i18n.Args{"hours": hours, "minutes": minutes})
}
