package assistant

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// startFailureProc implements only the StartProc surface StartFailure reads;
// the embedded interface supplies the remaining methods and fails if a
// future change reaches one of them on this path.
type startFailureProc struct {
	StartProc

	exited     chan struct{}
	stderrDone chan struct{}
	lines      []string
	id         string
	launcher   string
	born       time.Time

	redactCalls int
	redactInput string
	redactOut   string
}

func newStartFailureProc(id string, lines []string) *startFailureProc {
	exited := make(chan struct{})
	close(exited)
	stderrDone := make(chan struct{})
	close(stderrDone)
	return &startFailureProc{
		exited:     exited,
		stderrDone: stderrDone,
		lines:      lines,
		id:         id,
		launcher:   "mycc",
		born:       time.Now(),
	}
}

func (p *startFailureProc) Exited() <-chan struct{}     { return p.exited }
func (p *startFailureProc) StderrDone() <-chan struct{} { return p.stderrDone }
func (p *startFailureProc) StderrTail() []string        { return p.lines }
func (p *startFailureProc) Launcher() string            { return p.launcher }
func (p *startFailureProc) ID() string                  { return p.id }
func (p *startFailureProc) Born() time.Time             { return p.born }
func (p *startFailureProc) RedactSecrets(s string) string {
	p.redactCalls++
	p.redactInput = s
	// Mirror the node redactor for the synthetic token in the fixture.
	p.redactOut = strings.ReplaceAll(s, startFailureToken, "<redacted>")
	return p.redactOut
}

const startFailureToken = "sk-synthetic-4406-000111222333444555666777888999"

func TestStartFailureRedactsSecretsAndRestoresConversationID(t *testing.T) {
	const id = "a4406000-0000-4000-8000-000000000016"
	proc := newStartFailureProc(id, []string{
		"+ export ANTHROPIC_AUTH_TOKEN=" + startFailureToken,
		"session " + id + " gone",
	})

	err := StartFailure(proc)
	if err == nil {
		t.Fatal("StartFailure returned nil error")
	}
	msg := err.Error()

	if strings.Contains(msg, startFailureToken) {
		t.Fatalf("start failure leaks the secret: %q", msg)
	}
	if !strings.Contains(msg, "ANTHROPIC_AUTH_TOKEN=<redacted>") {
		t.Fatalf("redacted secret line missing from error: %q", msg)
	}
	// The conversation id is protected from the masker via the NUL placeholder
	// while redaction runs, then restored verbatim into the client error.
	if proc.redactCalls != 1 {
		t.Fatalf("RedactSecrets calls = %d, want 1", proc.redactCalls)
	}
	if strings.Contains(proc.redactInput, id) {
		t.Fatalf("conversation id reached the redactor unprotected: %q", proc.redactInput)
	}
	if !strings.Contains(proc.redactInput, "\x00") {
		t.Fatalf("redactor input missing the id placeholder: %q", proc.redactInput)
	}
	if !strings.Contains(msg, id) {
		t.Fatalf("conversation id was not restored into the error: %q", msg)
	}
}

func TestStartFailureRedactsWithoutConversationID(t *testing.T) {
	proc := newStartFailureProc("", []string{
		"export ANTHROPIC_AUTH_TOKEN=" + startFailureToken,
	})

	err := StartFailure(proc)
	if err == nil {
		t.Fatal("StartFailure returned nil error")
	}
	if strings.Contains(err.Error(), startFailureToken) {
		t.Fatalf("start failure leaks the secret: %q", err.Error())
	}
	if proc.redactCalls != 1 {
		t.Fatalf("RedactSecrets calls = %d, want 1", proc.redactCalls)
	}
	// With no id the placeholder is the id itself, so nothing is substituted;
	// the redactor still receives and masks the raw tail.
	if !strings.Contains(proc.redactInput, startFailureToken) {
		t.Fatalf("redactor should receive the raw tail for masking: %q", proc.redactInput)
	}
}

type watchStderrProc struct {
	StartProc

	id       string
	launcher string
	born     time.Time
	tail     []string
}

func (p *watchStderrProc) ID() string                    { return p.id }
func (p *watchStderrProc) Launcher() string              { return p.launcher }
func (p *watchStderrProc) Born() time.Time               { return p.born }
func (p *watchStderrProc) StderrDone() <-chan struct{}   { return nil }
func (p *watchStderrProc) RedactSecrets(s string) string { return s }
func (p *watchStderrProc) StripANSI(s string) string     { return s }
func (p *watchStderrProc) TailLimit() int                { return 5 }
func (p *watchStderrProc) SetStderrTail(lines []string)  { p.tail = append([]string(nil), lines...) }
func (p *watchStderrProc) StopReason() string            { return "" }
func (p *watchStderrProc) EarlyExit() time.Duration      { return 30 * time.Second }

func TestAnAssistantThatDoesNotStartSaysWhy(t *testing.T) {
	var buf bytes.Buffer
	logger := log.New(&buf, "", 0)
	const id = "0c000000-0000-4000-8000-000000000021"
	lines := "Welcome\nopen terminal failed: not a terminal\n"
	WatchStderr(&watchStderrProc{id: id, launcher: "claude", born: time.Now()}, logger, io.NopCloser(strings.NewReader(lines)))
	if out := buf.String(); !strings.Contains(out, "assistant 0c000000: claude exited") || !strings.Contains(out, "Welcome | open terminal failed: not a terminal") {
		t.Fatalf("log: %q", out)
	}

	buf.Reset()
	WatchStderr(&watchStderrProc{id: id, launcher: "claude", born: time.Now().Add(-time.Hour)}, logger, io.NopCloser(strings.NewReader("bye\nAPI Error: overloaded\n")))
	if out := buf.String(); out != "assistant 0c000000: API Error: overloaded\n" {
		t.Fatalf("log: %q", out)
	}

	buf.Reset()
	WatchStderr(&watchStderrProc{id: id, launcher: "claude", born: time.Now()}, logger, io.NopCloser(strings.NewReader("")))
	if buf.Len() != 0 {
		t.Fatalf("log: %q", buf.String())
	}
}

var testStderrANSI = regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`)

type waitStderrProc struct {
	StartProc
	mu         sync.Mutex
	id         string
	launcher   string
	born       time.Time
	exited     chan struct{}
	stderrDone chan struct{}
	tail       []string
}

func (p *waitStderrProc) ID() string                    { return p.id }
func (p *waitStderrProc) ShortID() string               { return firstN(p.id, 8) }
func (p *waitStderrProc) Launcher() string              { return p.launcher }
func (p *waitStderrProc) Born() time.Time               { return p.born }
func (p *waitStderrProc) Exited() <-chan struct{}       { return p.exited }
func (p *waitStderrProc) StderrDone() <-chan struct{}   { return p.stderrDone }
func (p *waitStderrProc) CloseStderrDone()              { close(p.stderrDone) }
func (p *waitStderrProc) RedactSecrets(s string) string { return s }
func (p *waitStderrProc) StripANSI(s string) string     { return testStderrANSI.ReplaceAllString(s, "") }
func (p *waitStderrProc) TailLimit() int                { return 5 }
func (p *waitStderrProc) StopReason() string            { return "" }
func (p *waitStderrProc) EarlyExit() time.Duration      { return 30 * time.Second }
func (p *waitStderrProc) StderrTail() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.tail...)
}
func (p *waitStderrProc) SetStderrTail(lines []string) {
	p.mu.Lock()
	p.tail = append([]string(nil), lines...)
	p.mu.Unlock()
}

func TestAssistantStderrWaitHelper(t *testing.T) {
	switch os.Getenv("PERSONA_TEST_STDERR_WAIT_HELPER") {
	case "1":
		fmt.Fprint(os.Stderr, "launcher setup failed\n\x1b[31mERROR\x1b[0m: last startup diagnostic")
		os.Exit(1)
	case "long":
		fmt.Fprintln(os.Stderr, strings.Repeat("x", 128*1024))
		os.Exit(0)
	}
}

func TestAssistantStderrSurvivesWait(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestAssistantStderrWaitHelper$")
	home := t.TempDir()
	cmd.Env = []string{"PERSONA_TEST_STDERR_WAIT_HELPER=1", "GOMAXPROCS=1", "HOME=" + home, "TMPDIR=" + home}
	stderr, closeWriter, err := StderrPipe(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer stderr.Close()
	startErr := cmd.Start()
	closeWriter()
	if startErr != nil {
		t.Fatal(startErr)
	}
	var exit *exec.ExitError
	if err := cmd.Wait(); !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("helper exit: %v", err)
	}
	p := &waitStderrProc{id: "stderr-test-session", launcher: "test-launcher", born: time.Now(),
		exited: make(chan struct{}), stderrDone: make(chan struct{})}
	close(p.exited)
	go WatchStderr(p, log.New(io.Discard, "", 0), stderr)
	select {
	case <-p.stderrDone:
	case <-time.After(2 * time.Second):
		t.Fatal("stderr reader did not finish after the process exited")
	}
	msg := StartFailure(p).Error()
	if !strings.Contains(msg, "launcher setup failed | ERROR: last startup diagnostic") || strings.Contains(msg, "\x1b") {
		t.Fatalf("startup diagnostic was lost after Wait: %q", msg)
	}
	if _, err := stderr.Read(make([]byte, 1)); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("stderr reader did not close its pipe: %v", err)
	}
}

func TestAssistantStderrLongLineDoesNotBlockWait(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestAssistantStderrWaitHelper$")
	home := t.TempDir()
	cmd.Env = []string{"PERSONA_TEST_STDERR_WAIT_HELPER=long", "GOMAXPROCS=1", "HOME=" + home, "TMPDIR=" + home}
	stderr, closeWriter, err := StderrPipe(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer stderr.Close()
	startErr := cmd.Start()
	closeWriter()
	if startErr != nil {
		t.Fatal(startErr)
	}
	p := &waitStderrProc{id: "stderr-test-session", launcher: "test-launcher", born: time.Now(), stderrDone: make(chan struct{})}
	go WatchStderr(p, log.New(io.Discard, "", 0), stderr)
	if err := cmd.Wait(); err != nil {
		t.Fatalf("long stderr line blocked or broke the process: %v", err)
	}
	select {
	case <-p.stderrDone:
	case <-time.After(2 * time.Second):
		t.Fatal("stderr reader did not drain the long line")
	}
}
