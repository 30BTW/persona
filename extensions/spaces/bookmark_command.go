package main

import (
	"encoding/json"
	"flag"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/bookmarks"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
)

const bookmarkHelp = `Usage:
  spaces bookmarks preview --space ID [--offset N --revision VALUE] < bookmarks.html
  spaces bookmarks apply --space ID --revision VALUE --select 1,3 < bookmarks.html

Preview the original UTF-8 bookmark export first. Apply adds only selected new
links as unread clips. Review the URLs before saving. Existing clips are unchanged.
Both commands accept --data DIR. Neither command opens the links.
`

type bookmarkCommand struct {
	action, space, dir, revision string
	offset                       int
	rows                         []int
}

func parseBookmarkCommand(args []string) (bookmarkCommand, error) {
	invalid := bookmarks.ErrInput
	if len(args) == 0 || args[0] != "preview" && args[0] != "apply" {
		return bookmarkCommand{}, invalid
	}
	c := bookmarkCommand{action: args[0]}
	fs := flag.NewFlagSet("bookmarks", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&c.dir, "data", "", "")
	fs.StringVar(&c.space, "space", "", "")
	fs.StringVar(&c.revision, "revision", "", "")
	var selection string
	if c.action == "apply" {
		fs.StringVar(&selection, "select", "", "")
	} else {
		fs.IntVar(&c.offset, "offset", 0, "")
	}
	// Refuse repeated flags rather than allowing a later destination or
	// selection to silently replace what was reviewed.
	seen := map[string]bool{}
	for i := 1; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "--") {
			return bookmarkCommand{}, invalid
		}
		key, _, equals := strings.Cut(strings.TrimPrefix(arg, "--"), "=")
		if seen[key] || fs.Lookup(key) == nil {
			return bookmarkCommand{}, invalid
		}
		seen[key] = true
		if !equals {
			i++
		}
	}
	if fs.Parse(args[1:]) != nil || fs.NArg() != 0 || strings.TrimSpace(c.space) == "" || c.offset < 0 || seen["data"] && strings.TrimSpace(c.dir) == "" ||
		(c.action == "apply" || c.offset > 0 || seen["revision"]) && strings.TrimSpace(c.revision) == "" {
		return bookmarkCommand{}, invalid
	}
	if c.action == "apply" {
		picked := map[int]bool{}
		for s := range strings.SplitSeq(selection, ",") {
			n, err := strconv.ParseUint(s, 10, 32)
			if err != nil || n == 0 || n > bookmarks.MaxRows || len(c.rows) >= bookmarks.MaxSelected || picked[int(n)] {
				return bookmarkCommand{}, bookmarks.ErrSelection
			}
			picked[int(n)] = true
			c.rows = append(c.rows, int(n))
		}
	}
	return c, nil
}

func runBookmarks(args []string, in io.Reader, out io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" {
		_, err := io.WriteString(out, bookmarkHelp)
		return err
	}
	cmd, err := parseBookmarkCommand(args)
	if err != nil {
		return err
	}
	raw, err := io.ReadAll(io.LimitReader(in, bookmarks.MaxBytes+1))
	if err != nil {
		return bookmarks.ErrInput
	}
	if len(raw) > bookmarks.MaxBytes {
		return bookmarks.ErrLimit
	}
	source := string(raw)
	dir, err := store.DataDir(cmd.dir)
	if err != nil {
		return err
	}
	st := store.Open(dir)
	var response any
	if cmd.action == "preview" {
		err = st.View(func(b *kernel.Base) error {
			page, readErr := bookmarks.Preview(b, cmd.space, source, cmd.revision, cmd.offset)
			response = page
			return readErr
		})
	} else {
		err = st.Update(func(b *kernel.Base, now time.Time) error {
			receipt, saveErr := bookmarks.Apply(b, cmd.space, source, cmd.revision, cmd.rows, now)
			response = receipt
			return saveErr
		})
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(response)
}
