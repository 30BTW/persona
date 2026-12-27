package hubcli

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"strings"

	"github.com/nwverse/persona/server/internal/clitext"
	"github.com/nwverse/persona/server/internal/memguard"
)

func logHubMemoryProtection(ctx context.Context) {
	st := memguard.InspectProtection(ctx)
	if line := memguard.StartupLogLine("hub", st, commandName()+" "+Word+"protect"); line != "" {
		log.Printf("%s", line)
	}
}

func runHubProtect(ctx context.Context, args []string) error {
	return runHubProtectWith(ctx, args, os.Stdin, os.Stdout, os.Stderr, memguard.BuildProtectPlan, memguard.ApplyProtectPlan)
}

func runHubProtectWith(
	ctx context.Context,
	args []string,
	in io.Reader,
	out, errOut io.Writer,
	build func(context.Context, bool) (memguard.ProtectPlan, error),
	apply func(context.Context, memguard.ProtectPlan, func(context.Context, string) error) error,
) error {
	usage := fmt.Sprintf("usage: %s %sprotect [--yes] [--undo] [--dry-run]", commandName(), Word)
	fs := flag.NewFlagSet(Word+"protect", flag.ContinueOnError)
	fs.SetOutput(errOut)
	yes := fs.Bool("yes", false, "apply without asking for confirmation")
	undo := fs.Bool("undo", false, "remove Persona systemd memory protection drop-ins")
	dryRun := fs.Bool("dry-run", false, "print planned drop-ins and sudo script without changing anything")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return clitext.UsageError(usage)
	}
	if fs.NArg() > 0 {
		return clitext.UsageError(usage)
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
