package office

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
)

const compareUsage = "usage: office compare old.xlsx new.xlsx [--sheet NAME] [--values] [--limit 1..100] [--offset N --revision ID]"

var errChangedBooks = errors.New("workbook or comparison options changed, start again from the first page")

func parseComparison(args []string) ([]string, compareOptions, bool) {
	opt := compareOptions{limit: 20}
	var paths []string
	seen := map[string]bool{}
	for len(args) > 0 {
		arg := args[0]
		args = args[1:]
		if arg == "--" {
			paths = append(paths, args...)
			break
		}
		if !strings.HasPrefix(arg, "-") {
			paths = append(paths, arg)
			continue
		}
		if seen[arg] {
			return nil, opt, false
		}
		seen[arg] = true
		if arg == "--values" {
			opt.values = true
			continue
		}
		if len(args) == 0 {
			return nil, opt, false
		}
		value := args[0]
		args = args[1:]
		switch arg {
		case "--sheet":
			if strings.TrimSpace(value) == "" || excelLen(value) > 31 {
				return nil, opt, false
			}
			opt.sheet = value
		case "--revision":
			if _, err := hex.DecodeString(value); err != nil || len(value) != 64 {
				return nil, opt, false
			}
			opt.revision = value
		case "--offset", "--limit":
			n, err := strconv.ParseUint(value, 10, 32)
			if err != nil || n > 2*maxComparisonCells {
				return nil, opt, false
			}
			if arg == "--offset" {
				opt.offset = int(n)
			} else {
				opt.limit = int(n)
			}
		default:
			return nil, opt, false
		}
	}
	if len(paths) != 2 || opt.limit < 1 || opt.limit > 100 || opt.offset > 0 && opt.revision == "" {
		return nil, opt, false
	}
	for _, p := range paths {
		if !strings.EqualFold(filepath.Ext(p), ".xlsx") {
			return nil, opt, false
		}
	}
	return paths, opt, true
}

func compareCommand(args []string, stdout, stderr io.Writer) int {
	files, opt, ok := parseComparison(args)
	if !ok {
		fmt.Fprintln(stderr, compareUsage)
		return 2
	}
	old, err := readComparedBook(files[0], opt)
	if err != nil {
		fmt.Fprintln(stderr, "first workbook:", err)
		return 1
	}
	newer, err := readComparedBook(files[1], opt)
	if err != nil {
		fmt.Fprintln(stderr, "second workbook:", err)
		return 1
	}
	revision := fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("workbook-v1/%s/%s/%t/%s", old.digest, newer.digest, opt.values, opt.sheet))))
	if opt.revision != "" && opt.revision != revision {
		fmt.Fprintln(stderr, errChangedBooks)
		return 1
	}
	if len(old.order)+len(newer.order) == 0 {
		fmt.Fprintln(stderr, "no worksheet with the requested name")
		return 1
	}
	result := compareBooks(old, newer, opt)
	if opt.offset > 0 && opt.offset >= result.Totals.Changed {
		fmt.Fprintln(stderr, "offset is past the last changed cell")
		return 1
	}
	result.Revision = revision
	return printJSON(stdout, stderr, result)
}
