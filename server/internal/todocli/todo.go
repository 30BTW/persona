// Package todocli provides terminal access to the owner's to-dos.
//
//persona:layer application
package todocli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/clitext"
	"github.com/nwverse/persona/server/internal/hubclient"
	"github.com/nwverse/persona/server/internal/i18n"
)

const Usage = "  personad todo ls|show|new|note|decide|done|bind|unbind|bindings  (personad todo -h)"

const usage = `usage: personad todo ls [query] [--all] [--direction <name>]
       personad todo show [<id>] [--rounds N]
       personad todo new <title> [--note <text>] [--bind]
       personad todo note [<id>] (<text> | --stdin) [--replace]
       personad todo decide [<id>] <question> <decision> [--reason <text>]
       personad todo done [<id>] [--reopen]
       personad todo bind <id>
       personad todo unbind
       personad todo bindings
       [--json] [--hub URL] [--token-file PATH]
`

type options struct {
	command, hub, token, tokenFile, direction, note, reason, id string
	all, bind, replace, stdin, reopen, json                     bool
	rounds                                                      int
	args                                                        []string
}

var errArguments = errors.New("invalid arguments")

func (o *options) parse(args []string) error {
	f := flag.NewFlagSet(o.command, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.BoolVar(&o.json, "json", false, "")
	f.StringVar(&o.hub, "hub", os.Getenv("PERSONA_TODO_HUB"), "")
	f.StringVar(&o.tokenFile, "token-file", "", "")
	optionalID := false
	n := 0
	switch o.command {
	case "ls":
		f.BoolVar(&o.all, "all", false, "")
		f.StringVar(&o.direction, "direction", "", "")
	case "show":
		optionalID = true
		f.IntVar(&o.rounds, "rounds", 3, "")
	case "new":
		n = 1
		f.StringVar(&o.note, "note", "", "")
		f.BoolVar(&o.bind, "bind", false, "")
	case "note":
		optionalID = true
		f.BoolVar(&o.replace, "replace", false, "")
		f.BoolVar(&o.stdin, "stdin", false, "")
	case "decide":
		optionalID = true
		n = 2
		f.StringVar(&o.reason, "reason", "", "")
	case "done":
		optionalID = true
		f.BoolVar(&o.reopen, "reopen", false, "")
	case "bind":
		n = 1
	case "unbind", "bindings":
	default:
		return errArguments
	}
	// Resume flag parsing after each positional argument, respecting a literal --.
	for len(args) > 0 {
		if err := f.Parse(args); err != nil {
			return err
		}
		consumed := len(args) - f.NArg()
		if consumed > 0 && args[consumed-1] == "--" {
			o.args = append(o.args, f.Args()...)
			break
		}
		if f.NArg() == 0 {
			break
		}
		o.args = append(o.args, f.Arg(0))
		args = f.Args()[1:]
	}
	for _, a := range o.args {
		if strings.TrimSpace(a) == "" {
			return errArguments
		}
	}
	if o.command == "note" && !o.stdin {
		n = 1
	}
	if optionalID && len(o.args) == n+1 {
		o.id, o.args = o.args[0], o.args[1:]
	}
	if o.command == "ls" && len(o.args) == 1 {
		n = 1
	}
	if len(o.args) != n || o.rounds < 0 {
		return errArguments
	}
	if o.command == "bind" {
		o.id = o.args[0]
	}
	return nil
}

func Run(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	lang := i18n.Terminal()
	help := clitext.Named(usage) + i18n.T(lang, "todo-cli.help")
	if len(args) == 0 {
		return clitext.UsageError(help)
	}
	o := options{command: args[0]}
	if len(args) == 1 && (clitext.IsHelpArg(args[0]) || args[0] == "help") {
		_, err := fmt.Fprintln(out, help)
		return err
	}
	if err := o.parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) && len(args) == 2 && clitext.IsHelpArg(args[1]) {
			_, err = fmt.Fprintln(out, help)
			return err
		}
		return clitext.UsageError(help)
	}
	if o.command == "bindings" || o.command == "unbind" {
		return local(o, out)
	}
	base, err := hubclient.BaseURL(o.hub)
	if err != nil {
		return clitext.UsageError(help)
	}
	token, err := hubclient.Token(o.tokenFile, "PERSONA_TODO_TOKEN")
	if err != nil {
		return errors.New(i18n.T(lang, "todo-cli.token"))
	}
	if o.stdin {
		b, err := io.ReadAll(io.LimitReader(in, maxBytes+1))
		if err != nil || len(b) > maxBytes || strings.TrimSpace(string(b)) == "" {
			return clitext.UsageError(help)
		}
		o.args = []string{strings.TrimRight(string(b), "\r\n")}
	}
	o.token = token
	client := hubclient.New(base, token, lang, 20*time.Second)
	var result strings.Builder
	err = o.execute(ctx, client, &result)
	if err != nil {
		return err
	}
	if strings.Contains(result.String(), token) {
		return hubclient.ErrResponse
	}
	_, err = io.WriteString(out, result.String())
	return err
}

func (o options) print(out io.Writer, value any, lines ...string) error {
	if o.json {
		return json.NewEncoder(out).Encode(value)
	}
	for _, line := range lines {
		if _, err := fmt.Fprintln(out, clitext.Inert(line)); err != nil {
			return err
		}
	}
	return nil
}
