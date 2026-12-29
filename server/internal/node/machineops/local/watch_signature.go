package local

import (
	"fmt"
	"hash/fnv"
	"os"
)

// DirSignature is a hash of what a listing of path shows: the entry count and
// the name, type, size and time of the entries the listing keeps.
func (f *Files) DirSignature(path, cwd string) string {
	_, real, err := f.paths.ResolveDir(path, cwd)
	if err != nil {
		return "err"
	}
	ents, err := os.ReadDir(real)
	if err != nil {
		return "err"
	}
	shown := ents
	if len(ents) > MaxDirEntries {
		ordered := OrderDirEntries(real, ents, f.paths.StatSafe, f.listing.IsLinkLoop)
		shown = make([]os.DirEntry, MaxDirEntries)
		for i, t := range ordered[:MaxDirEntries] {
			shown[i] = t.Entry()
		}
	}
	h := fnv.New64a()
	for _, e := range shown {
		fmt.Fprintf(h, "%s\x00%d\x00", e.Name(), e.Type())
		if info, err := e.Info(); err == nil {
			fmt.Fprintf(h, "%d\x00%d\x00", info.Size(), info.ModTime().UnixNano())
		}
	}
	return fmt.Sprintf("%d:%x", len(ents), h.Sum64())
}
