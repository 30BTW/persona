package office

import (
	"encoding/hex"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
)

var errReviewChanged = errors.New("the document or review options changed, start from the first page")

func parseWordReview(args []string) (reviewOptions, bool) {
	opt := reviewOptions{section: "all", limit: 20}
	set := map[string]bool{}
	for len(args) > 0 {
		arg := args[0]
		args = args[1:]
		if !strings.HasPrefix(arg, "-") {
			if opt.file != "" {
				return opt, false
			}
			opt.file = arg
			continue
		}
		if set[arg] {
			return opt, false
		}
		set[arg] = true
		if arg == "--excerpts" {
			opt.excerpts = true
			continue
		}
		if len(args) == 0 {
			return opt, false
		}
		value := args[0]
		args = args[1:]
		switch arg {
		case "--section":
			switch value {
			case "all", "comments", "changes", "hidden", "fields":
				opt.section = value
			default:
				return opt, false
			}
		case "--revision":
			if len(value) != 64 {
				return opt, false
			}
			if _, err := hex.DecodeString(value); err != nil {
				return opt, false
			}
			opt.revision = value
		case "--limit", "--offset":
			n, err := strconv.ParseUint(value, 10, 32)
			if err != nil || n > maxWordFindings {
				return opt, false
			}
			if arg == "--limit" {
				opt.limit = int(n)
			} else {
				opt.offset = int(n)
			}
		default:
			return opt, false
		}
	}
	ok := strings.EqualFold(filepath.Ext(opt.file), ".docx") && opt.limit >= 1 && opt.limit <= 100 && (opt.offset == 0 || opt.revision != "")
	return opt, ok
}

func (r *wordReport) page(opt reviewOptions) error {
	if opt.revision != "" && opt.revision != r.Revision {
		return errReviewChanged
	}
	r.HasFindings = len(r.Findings) > 0
	r.Section = opt.section
	matches := r.Findings[:0]
	for _, f := range r.Findings {
		category := "changes"
		switch f.Kind {
		case "field", "field_marker":
			category = "fields"
		case "comment":
			category = "comments"
		case "hidden_run":
			category = "hidden"
		}
		if opt.section == "all" || opt.section == category {
			matches = append(matches, f)
		}
	}
	r.Matches = len(matches)
	if opt.offset > 0 && opt.offset >= len(matches) {
		return errReviewChanged
	}
	end := min(opt.offset+opt.limit, len(matches))
	r.Findings = matches[opt.offset:end]
	if end < len(matches) {
		r.Next = end
	}
	return nil
}
