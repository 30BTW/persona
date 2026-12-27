package nodecmd

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/nwverse/persona/server/internal/memguard"
)

// runNodeProtect implements `personad node protect [--yes] [--undo] [--dry-run]`.
func runNodeProtect(ctx context.Context, args []string) error {
	return runProtectCommand(ctx, args, os.Stdin, os.Stdout, os.Stderr, memguard.BuildProtectPlan, memguard.ApplyProtectPlan)
}

func runProtectCommand(
	ctx context.Context,
	args []string,
	in io.Reader,
	out, errOut io.Writer,
	build func(context.Context, bool) (memguard.ProtectPlan, error),
	apply func(context.Context, memguard.ProtectPlan, func(context.Context, string) error) error,
) error {
	fs := flag.NewFlagSet("node protect", flag.ContinueOnError)
	fs.SetOutput(errOut)
	yes := fs.Bool("yes", false, "apply without asking for confirmation")
	undo := fs.Bool("undo", false, "remove Persona systemd memory protection drop-ins")
	dryRun := fs.Bool("dry-run", false, "print planned drop-ins and sudo script without changing anything")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return UsageError(fmt.Sprintf("usage: %s node protect [--yes] [--undo] [--dry-run]", CommandName()))
	}
	if fs.NArg() > 0 {
		return UsageError(fmt.Sprintf("usage: %s node protect [--yes] [--undo] [--dry-run]", CommandName()))
	}
	plan, err := build(ctx, *undo)
	if err != nil {
		return err
	}
	fmt.Fprint(out, plan.RenderSummary())
	if *dryRun {
		return nil
	}
	if !*yes {
		action := "Apply"
		if *undo {
			action = "Remove"
		}
		fmt.Fprintf(out, "\n%s these drop-ins now? [y/N]: ", action)
		line, readErr := bufio.NewReader(in).ReadString('\n')
		ans := strings.ToLower(strings.TrimSpace(line))
		if (readErr != nil && ans == "") || (ans != "y" && ans != "yes") {
			fmt.Fprintln(out, "Cancelled; no files were modified.")
			return nil
		}
	}
	if err := apply(ctx, plan, nil); err != nil {
		return err
	}
	if *undo {
		fmt.Fprintln(out, "Removed Persona systemd memory protection drop-ins and reloaded systemd.")
	} else {
		fmt.Fprintln(out, "Installed Persona systemd memory protection drop-ins and reloaded systemd.")
		fmt.Fprintln(out, "Restart Persona services (or run `systemctl --user restart ...`) so updated OOMScoreAdjust and MemoryLow take effect on running processes.")
	}
	return nil
}

// initLinuxMemoryProtection configures the dedicated Agent slice on Linux startup and logs a single-line status summary.
func initLinuxMemoryProtection(ctx context.Context, role string, logf func(string, ...any)) {
	st, err := memguard.ConfigureAgentSlice(ctx)
	if err != nil && logf != nil {
		logf("memory protection (%s): failed to configure %s: %v", role, memguard.AgentSlice, err)
	}
	if line := memguard.StartupLogLine(role, st, CommandName()+" node protect"); line != "" && logf != nil {
		logf("%s", line)
	}
}
