package localext

import (
	"os"
	"strings"
)

// MemoryIndexName is the memory index file name.
const MemoryIndexName = "MEMORY.md"

// memoryIndexLinks says whether a MEMORY.md line points to the note name: a Markdown link whose destination is that
// file name exactly ("./name" and "<name>" too, a link title after it allowed). The name in a line's description, or
// as part of another file's name, is not a link to it.
func memoryIndexLinks(line, name string) bool {
	for rest := line; ; {
		i := strings.Index(rest, "](")
		if i < 0 {
			return false
		}
		escapeStart := i
		for escapeStart > 0 && rest[escapeStart-1] == '\\' {
			escapeStart--
		}
		rest = rest[i+2:]
		if (i-escapeStart)%2 != 0 {
			continue // A renamed label can itself contain a literal "](".
		}
		end := strings.IndexByte(rest, ')')
		if end < 0 {
			return false
		}
		target, _, _ := strings.Cut(strings.TrimSpace(rest[:end]), " ")
		target = strings.TrimPrefix(strings.TrimSuffix(strings.TrimPrefix(target, "<"), ">"), "./")
		if target == name {
			return true
		}
		rest = rest[end+1:]
	}
}

// memoryIndexHas says whether some line of index points to the note name.
func memoryIndexHas(index, name string) bool {
	_, ok := memoryIndexLineOf(index, name)
	return ok
}

// memoryIndexLineOf is index's line for the note name.
func memoryIndexLineOf(index, name string) (string, bool) {
	for _, l := range strings.Split(index, "\n") {
		if memoryIndexLinks(l, name) {
			return strings.TrimRight(l, "\r"), true
		}
	}
	return "", false
}

// MemoryIndexLinks is the exported form for the node root's index deletion.
func MemoryIndexLinks(line, name string) bool { return memoryIndexLinks(line, name) }

// MemoryIndexHas is the exported form for the node root and its white-box tests.
func MemoryIndexHas(index, name string) bool { return memoryIndexHas(index, name) }

// MemoryIndexLineOf is the exported form for the node root's card/index wiring.
func MemoryIndexLineOf(index, name string) (string, bool) { return memoryIndexLineOf(index, name) }

// DropIndexLine removes the MEMORY.md pointer to a deleted file.
func DropIndexLine(index, name string) error {
	b, err := os.ReadFile(index)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var keep []string
	for _, l := range strings.Split(string(b), "\n") {
		if !memoryIndexLinks(l, name) {
			keep = append(keep, l)
		}
	}
	return WriteAtomic(index, []byte(strings.Join(keep, "\n")))
}
