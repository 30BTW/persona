package ownerwords

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ownerwords/source"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords/utterance/utteranceadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The queue's backfill (`personad assistant owner-utterances backfill`, docs/assistant/owner-utterances.md): the
// owner's lines of a fixed window, read from what the manager already stores, through the same rules and the same
// checks as the writers at arrival (words.go). It is also the queue's measurement: with --dry-run it opens the
// database read-only, writes nothing, and prints what it would keep, per channel, source and rule, and with --sample a
// spread of those lines for a hand check.
//
// What it reads: the chat search index's user lines (assistant_search_items, kept as the owner's by
// chatsearch.IndexText when the index read them; their client message ids are not stored there, and conversation
// titles live on the computers, so neither is filled in) and the owner-input record (session_work_events of kind
// owner_input, kept 30 days; only the app's sends to an Agent, never the assistant's own conversations). Lines the
// index or the record never had (a conversation the index has not read yet, a send from before #22076) are not found.

// backfillMax is the most lines read from each store in one run: a window holding more says so.
const backfillMax = 200_000

// BackfillStore is what the backfill reads, and writes without --dry-run (Tables: whether it has the queue's table).
type BackfillStore interface {
	SearchUserItemsBetween(ctx context.Context, from, to time.Time, limit int) ([]db.SearchHitRow, error)
	OwnerInputEventsBetween(ctx context.Context, kind string, from, to time.Time) ([]db.WorkEvent, error)
	PutOwnerUtterance(ctx context.Context, r db.OwnerUtteranceRow) (bool, error)
	Tables(ctx context.Context) ([]string, error)
}

var _ BackfillStore = (*db.DB)(nil)

// Open opens the manager's database for the backfill: read-only for a dry run (which needs no owner_utterances table
// yet), else for writing. Its close lets it go.
type Open func(ctx context.Context, dryRun bool) (st BackfillStore, close func(), err error)

// Command is `assistant owner-utterances backfill --since T --until T [--dry-run] [--sample N]`, on the database open
// opens.
func Command(ctx context.Context, args []string, stdout, stderr io.Writer, open Open) error {
	if len(args) == 0 || args[0] != "backfill" {
		return errors.New("usage: assistant owner-utterances backfill --since RFC3339 --until RFC3339 [--dry-run] [--sample N]")
	}
	flags := flag.NewFlagSet("assistant owner-utterances backfill", flag.ContinueOnError)
	flags.SetOutput(stderr)
	sinceRaw := flags.String("since", "", "the window's start, RFC 3339 (inclusive)")
	untilRaw := flags.String("until", "", "the window's end, RFC 3339 (exclusive)")
	dryRun := flags.Bool("dry-run", false, "open the database read-only and only print what would be kept")
	sample := flags.Int("sample", 0, "also print this many of the lines kept, spread over the window, for a hand check")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("assistant owner-utterances backfill takes no arguments")
	}
	since, err := time.Parse(time.RFC3339, *sinceRaw)
	if err != nil {
		return fmt.Errorf("--since: %w", err)
	}
	until, err := time.Parse(time.RFC3339, *untilRaw)
	if err != nil {
		return fmt.Errorf("--until: %w", err)
	}
	if !since.Before(until) {
		return errors.New("--until must be after --since")
	}
	if *sample < 0 {
		return errors.New("--sample cannot be negative")
	}
	st, closeStore, err := open(ctx, *dryRun)
	if err != nil {
		return err
	}
	defer closeStore()
	if !*dryRun {
		tables, err := st.Tables(ctx)
		if err == nil && !slices.Contains(tables, "owner_utterances") {
			err = errors.New("it has no owner_utterances yet: run a build with the queue first")
		}
		if err != nil {
			return fmt.Errorf("the manager's database: %w", err)
		}
	}
	return Backfill(ctx, st, since.UTC(), until.UTC(), *dryRun, *sample, stdout)
}

// backfillKey groups the lines a backfill counts.
type backfillKey struct{ channel, source, rule string }

// backfillCount is what a backfill did with one group's lines: read, kept (the rules and the core took them), left out
// (the core refused them, or they could not be masked), the same place again within the run, and, writing, stored or
// already there.
type backfillCount struct{ read, kept, refused, again, stored, present int }

// Backfill reads the window [since, until) from st, keeps the owner's lines as the writers at arrival
// would, writes them unless dryRun, and prints the counts and a sample of sample lines to out.
func Backfill(ctx context.Context, st BackfillStore, since, until time.Time, dryRun bool, sample int, out io.Writer) error {
	type candidate struct {
		key      backfillKey
		record   utteranceadapt.Record
		evidence modapi.OwnerUtteranceEvidence
	}
	var candidates []candidate
	lines, err := st.SearchUserItemsBetween(ctx, since, until, backfillMax)
	if err != nil {
		return fmt.Errorf("read the chat search index: %w", err)
	}
	chatKey := backfillKey{string(modapi.OwnerUtteranceChannelPersona), string(modapi.OwnerUtteranceSourceOwnerApp), string(modapi.OwnerUtteranceRuleChatSearch)}
	counts := map[backfillKey]*backfillCount{}
	count := func(k backfillKey) *backfillCount {
		c := counts[k]
		if c == nil {
			c = &backfillCount{}
			counts[k] = c
		}
		return c
	}
	for _, l := range lines {
		count(chatKey).read++
		text, ok := ownerWordsLine(l.Body)
		if !ok || l.TS.IsZero() {
			count(chatKey).refused++
			continue
		}
		candidates = append(candidates, candidate{key: chatKey, record: utteranceadapt.Record{
			At: l.TS, Channel: chatKey.channel, Source: chatKey.source, Machine: l.MachineID, Session: l.SessionID,
			Item: l.ItemID, Text: text,
		}, evidence: modapi.OwnerUtteranceEvidence{Rule: modapi.OwnerUtteranceRuleChatSearch, Backfill: true}})
	}
	events, err := st.OwnerInputEventsBetween(ctx, source.OwnerInputEvent, since, until)
	if err != nil {
		return fmt.Errorf("read the owner-input record: %w", err)
	}
	inputKey := backfillKey{string(modapi.OwnerUtteranceChannelPersona), string(modapi.OwnerUtteranceSourceOwnerApp), string(modapi.OwnerUtteranceRuleOwnerInput)}
	for _, e := range events {
		count(inputKey).read++
		text := source.OwnerInputText(e.Detail)
		if text == "" {
			count(inputKey).refused++
			continue
		}
		id := OwnerInputClientMsgID(e.Detail)
		candidates = append(candidates, candidate{key: inputKey, record: utteranceadapt.Record{
			At: e.At, Channel: inputKey.channel, Source: inputKey.source, Machine: e.MachineID, Session: e.SessionID,
			Item: agentSendItem(id, e.At), Text: text,
		}, evidence: modapi.OwnerUtteranceEvidence{Rule: modapi.OwnerUtteranceRuleOwnerInput, Route: assistantwire.OwnerInputApp,
			Principal: principalFullDevice, ClientMsgID: wireids.ClientMsgID(id), Backfill: true}})
	}

	type kept struct {
		key backfillKey
		row db.OwnerUtteranceRow
	}
	var all []kept
	seen := map[[3]string]bool{}
	for _, c := range candidates {
		row, err := arrival(c.record, c.evidence)
		if err != nil {
			count(c.key).refused++
			continue
		}
		place := [3]string{row.MachineID, row.SessionID, row.ItemID}
		if seen[place] {
			count(c.key).again++
			continue
		}
		seen[place] = true
		count(c.key).kept++
		all = append(all, kept{key: c.key, row: row})
		if dryRun {
			continue
		}
		stored, err := st.PutOwnerUtterance(ctx, row)
		if err != nil {
			return fmt.Errorf("store a line of %s: %w", row.MachineID, err)
		}
		if stored {
			count(c.key).stored++
		} else {
			count(c.key).present++
		}
	}

	mode := "written"
	if dryRun {
		mode = "dry run: read-only, nothing written"
	}
	fmt.Fprintf(out, "owner utterances in [%s, %s) (%s)\n", since.Format(time.RFC3339), until.Format(time.RFC3339), mode)
	if len(lines) >= backfillMax {
		fmt.Fprintf(out, "warning: the chat search index has more than %d lines in this window; only the first %d were read: narrow it\n",
			backfillMax, backfillMax)
	}
	keys := []backfillKey{chatKey, inputKey}
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "channel\tsource\trule\tread\tkept\tleft out\tsame place\tstored\talready there")
	var total backfillCount
	for _, k := range keys {
		c := count(k)
		total.read, total.kept, total.refused, total.again = total.read+c.read, total.kept+c.kept, total.refused+c.refused, total.again+c.again
		total.stored, total.present = total.stored+c.stored, total.present+c.present
		fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%d\t%d\t%d\t%s\t%s\n", k.channel, k.source, k.rule, c.read, c.kept, c.refused, c.again,
			backfillWritten(c.stored, dryRun), backfillWritten(c.present, dryRun))
	}
	fmt.Fprintf(w, "total\t\t\t%d\t%d\t%d\t%d\t%s\t%s\n", total.read, total.kept, total.refused, total.again,
		backfillWritten(total.stored, dryRun), backfillWritten(total.present, dryRun))
	if err := w.Flush(); err != nil {
		return err
	}
	if sample <= 0 || len(all) == 0 {
		return nil
	}
	// A spread over the window: the lines kept in time order, every len/n-th of them.
	slices.SortStableFunc(all, func(a, b kept) int {
		return cmp.Or(a.row.At.Compare(b.row.At), strings.Compare(a.row.ItemID, b.row.ItemID))
	})
	n := min(sample, len(all))
	fmt.Fprintf(out, "\nsample: %d of %d lines kept, spread over the window (text masked, cut to 160 characters)\n", n, len(all))
	for i := range n {
		k := all[i*len(all)/n]
		fmt.Fprintf(out, "%d. %s  %s  %s  %s/%s  item %s\n   %s\n", i+1, k.row.At.Format(time.RFC3339), k.key.rule, k.row.Source,
			k.row.MachineID, k.row.SessionID, k.row.ItemID, strings.Join(strings.Fields(textfmt.Clip(k.row.Text, 160)), " "))
	}
	return nil
}

// backfillWritten is a count of writes, "-" in a dry run.
func backfillWritten(n int, dryRun bool) string {
	if dryRun {
		return "-"
	}
	return fmt.Sprint(n)
}
