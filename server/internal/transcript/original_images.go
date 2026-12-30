package transcript

import (
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	attachedImagesOpen  = "<attached_images>"
	attachedImagesClose = "</attached_images>"
)

var attachedImagesBlockRe = lazyre.New(`(?s)<attached_images>(.*?)</attached_images>`)

// IsOriginalImageLine reports whether line is an indexed original-image metadata entry
// ("original[<n>]:<path>") inside an <attached_images> block.
func IsOriginalImageLine(line string) bool {
	_, _, ok := ParseOriginalImageLine(line)
	return ok
}

// ParseOriginalImageLine parses one "original[<n>]:<path>" line from an <attached_images> block.
// There is intentionally no space after the colon so Claude Code's paste parser never splits
// the line into a duplicate image attachment (#4361).
func ParseOriginalImageLine(line string) (idx int, path string, ok bool) {
	line = strings.TrimSpace(line)
	rest, found := strings.CutPrefix(line, "original[")
	if !found {
		return 0, "", false
	}
	numStr, after, found := strings.Cut(rest, "]:")
	if !found || numStr == "" {
		return 0, "", false
	}
	n, err := strconv.Atoi(numStr)
	if err != nil || n < 0 {
		return 0, "", false
	}
	p := strings.TrimSpace(after)
	if !validOriginalPathValue(p) {
		return 0, "", false
	}
	return n, p, true
}

func validOriginalPathValue(p string) bool {
	if p == "" {
		return false
	}
	if !strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "~") && !filepath.IsAbs(p) {
		return false
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// ParseAttachedImageOriginals extracts all valid original[<n>]:<path> entries from every
// bare <attached_images>...</attached_images> block in text.
func ParseAttachedImageOriginals(text string) map[int]string {
	if !strings.Contains(text, attachedImagesOpen) || !strings.Contains(text, "original[") {
		return nil
	}
	var out map[int]string
	for _, m := range attachedImagesBlockRe.FindAllStringSubmatch(text, -1) {
		if len(m) < 2 {
			continue
		}
		for line := range strings.SplitSeq(m[1], "\n") {
			idx, p, ok := ParseOriginalImageLine(line)
			if !ok {
				continue
			}
			if out == nil {
				out = map[int]string{}
			}
			out[idx] = p
		}
	}
	return out
}

// FormatOriginalImageLines renders sorted "original[<n>]:<path>" lines for valid entries in originals.
func FormatOriginalImageLines(originals map[int]string) []string {
	if len(originals) == 0 {
		return nil
	}
	keys := make([]int, 0, len(originals))
	for k, p := range originals {
		if k >= 0 && validOriginalPathValue(p) {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	slices.Sort(keys)
	lines := make([]string, 0, len(keys))
	for _, k := range keys {
		lines = append(lines, fmt.Sprintf("original[%d]:%s", k, strings.TrimSpace(originals[k])))
	}
	return lines
}

// AppendAttachedImageLines merges lines into a trailing <attached_images> block if text already
// ends with one, or appends a new block after text. Leading bare paths (when prepend is true)
// stay ahead of existing metadata lines so clients that only scan the first block keep working.
func AppendAttachedImageLines(text string, lines []string, prepend bool) string {
	if len(lines) == 0 {
		return text
	}
	trimmedRight := strings.TrimRight(text, " \t\r\n")
	if rest, ok := strings.CutSuffix(trimmedRight, attachedImagesClose); ok {
		if openAt := strings.LastIndex(rest, attachedImagesOpen); openAt >= 0 {
			existing := strings.TrimSpace(rest[openAt+len(attachedImagesOpen):])
			var merged []string
			if prepend {
				merged = append(merged, lines...)
				if existing != "" {
					merged = append(merged, existing)
				}
			} else {
				if existing != "" {
					merged = append(merged, existing)
				}
				merged = append(merged, lines...)
			}
			return rest[:openAt+len(attachedImagesOpen)] + "\n" + strings.Join(merged, "\n") + "\n" + attachedImagesClose
		}
	}
	block := attachedImagesOpen + "\n" + strings.Join(lines, "\n") + "\n" + attachedImagesClose
	if strings.TrimSpace(text) == "" {
		return block
	}
	return strings.TrimSpace(text) + "\n\n" + block
}

// AppendAttachedImageOriginals appends "original[<n>]:<path>" metadata lines to text's
// <attached_images> block (creating one when absent).
func AppendAttachedImageOriginals(text string, originals map[int]string) string {
	return AppendAttachedImageLines(text, FormatOriginalImageLines(originals), false)
}

// FormatAttachedImagesBlock builds one <attached_images> block containing bare model-image paths
// followed by any indexed original-image metadata lines.
func FormatAttachedImagesBlock(paths []string, originals map[int]string) string {
	lines := make([]string, 0, len(paths)+len(originals))
	lines = append(lines, paths...)
	lines = append(lines, FormatOriginalImageLines(originals)...)
	if len(lines) == 0 {
		return ""
	}
	return attachedImagesOpen + "\n" + strings.Join(lines, "\n") + "\n" + attachedImagesClose
}

// isOriginalImageNotesOnly reports whether s contains only <attached_images> blocks
// whose non-empty lines are all original[<n>]:<path> metadata entries (no user prose
// and no bare image paths).
func isOriginalImageNotesOnly(s string) bool {
	if !strings.Contains(s, attachedImagesOpen) || !strings.Contains(s, "original[") {
		return false
	}
	foundOriginal := false
	rest := attachedImagesBlockRe.ReplaceAllStringFunc(s, func(block string) string {
		inner := strings.TrimSuffix(strings.TrimPrefix(block, attachedImagesOpen), attachedImagesClose)
		for line := range strings.SplitSeq(inner, "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" {
				continue
			}
			if !IsOriginalImageLine(trimmed) {
				return block
			}
			foundOriginal = true
		}
		return ""
	})
	return foundOriginal && strings.TrimSpace(rest) == ""
}

// applyAttachedImageOriginals populates Image.OriginalPath on user-authored KindImage items
// (skipping tool-result images) using the indexed original[<n>]:<path> lines collected from the
// same transcript message. imageIndexByItem maps an item's index in items to its original 0-based
// user image block position in the request (counting image blocks dropped by imageOf, and never
// counting tool_result images) so dropping an earlier oversized image never shifts later originals.
func applyAttachedImageOriginals(items []proto.Item, originals map[int]string, imageIndexByItem map[int]int) {
	if len(originals) == 0 || len(imageIndexByItem) == 0 {
		return
	}
	for i := range items {
		if items[i].Role != "user" || items[i].Kind != proto.KindImage || items[i].ToolUseID != "" || items[i].Image == nil {
			continue
		}
		imgIdx, ok := imageIndexByItem[i]
		if !ok {
			continue
		}
		if items[i].Image.OriginalPath == "" {
			if p, ok := originals[imgIdx]; ok {
				items[i].Image.OriginalPath = p
			}
		}
	}
}
