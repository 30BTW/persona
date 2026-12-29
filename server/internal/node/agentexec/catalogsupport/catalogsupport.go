// Package catalogsupport runs a CLI for its model list and reads what it prints. Which CLI, which command and what the
// rows mean are each family's own source.
//
//persona:layer library
package catalogsupport

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Framed runs a one-shot catalog command that prints 0x1e (Record Separator) first, isolating the CLI's output from
// ~/.zshrc banners. A non-zero exit is summarized by detail.
func Framed(ctx context.Context, name string, cmd *exec.Cmd, detail func(...string) string) ([]byte, error) {
	var stderr osproc.TailBuffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("%s models: %w", name, ctx.Err())
	}
	if err != nil {
		_, afterMarker, hasMarker := bytes.Cut(out, []byte{0x1e})
		if !hasMarker {
			afterMarker = out
		}
		if text := detail(stderr.String(), string(afterMarker)); text != "" {
			return nil, fmt.Errorf("%s models failed: %w (%s)", name, err, text)
		}
		return nil, fmt.Errorf("%s models failed: %w", name, err)
	}
	_, catalog, ok := bytes.Cut(out, []byte{0x1e})
	if !ok {
		return nil, fmt.Errorf("%s model catalog: missing catalog marker", name)
	}
	return catalog, nil
}

// Dialog starts a CLI that is asked for its models over stdin and stdout, and stops it once ask has its answer: the
// CLI would sit waiting for a message.
func Dialog(ctx context.Context, name string, cmd *exec.Cmd, detail func(...string) string,
	ask func(io.Writer, io.Reader) ([]proto.AgentModel, error)) ([]proto.AgentModel, error) {
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var stderr osproc.TailBuffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", name, err)
	}
	defer func() {
		_ = cmd.Cancel() // the whole group
		_ = cmd.Wait()
	}()
	type result struct {
		models []proto.AgentModel
		err    error
	}
	done := make(chan result, 1)
	go func() {
		models, err := ask(stdin, stdout)
		done <- result{models, err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			if text := detail(stderr.String()); text != "" {
				return nil, fmt.Errorf("%s 没有给出模型列表：%w（%s）", name, r.err, text)
			}
			return nil, fmt.Errorf("%s 没有给出模型列表：%w", name, r.err)
		}
		return r.models, nil
	case <-ctx.Done():
		return nil, agentexec.ErrCatalogSilent
	}
}

// WithModelCheck lists while passes asks whether the launcher takes a model at all. One that does not keeps its list
// and is locked with the reason.
func WithModelCheck(passes func() error, list func() (proto.LauncherModels, error)) (proto.LauncherModels, error) {
	var locked error
	var wg sync.WaitGroup
	wg.Go(func() { locked = passes() })
	res, err := list()
	wg.Wait()
	if err != nil {
		return proto.LauncherModels{}, err
	}
	if locked != nil {
		res.Locked = locked.Error()
	}
	return res, nil
}

// JSONLines calls fn with each line of r that looks like a JSON object (an interactive zsh may print banners first)
// until fn says it is done.
func JSONLines(r io.Reader, fn func([]byte) (bool, error)) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 16<<20) // a gateway's whole catalogue arrives on one line
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) > 0 && line[0] != '{' && bytes.IndexByte(line, '{') > 0 {
			line = []byte(strings.TrimSpace(textfmt.StripTerminalEscapes(string(line))))
		}
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		if done, err := fn(line); done || err != nil {
			return err
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}

// DefaultRow is the row of the model a configuration names (its id, else what an alias resolves to), else the row
// marked default; nil without either.
func DefaultRow(models []proto.AgentModel, model string) *proto.AgentModel {
	if model != "" {
		for i := range models {
			if models[i].ID == model {
				return &models[i]
			}
		}
		for i := range models {
			if models[i].Resolved == model {
				return &models[i]
			}
		}
	}
	for i := range models {
		if models[i].Default {
			return &models[i]
		}
	}
	return nil
}
