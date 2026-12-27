package main

import (
	"context"
	"encoding/json"
	"net/url"
	"reflect"
	"slices"
	"strings"
)

type folderWalk struct {
	owner *app
	cl    *client
}

func (w folderWalk) current(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if cl, _, _ := w.owner.snapshot(); cl != w.cl {
		return errFolderChanged
	}
	return nil
}

func (w folderWalk) list(ctx context.Context, folder string) (map[string]folderEntry, error) {
	if err := w.current(ctx); err != nil {
		return nil, err
	}
	if !validRemotePath(folder) {
		return nil, errFolderListing
	}
	path := "/remote.php/dav/files/" + url.PathEscape(w.cl.username) + "/" + escapePath(folder) + "/"
	var raw []byte
	if _, err := w.cl.send(ctx, "PROPFIND", path, "application/xml; charset=utf-8", strings.NewReader(folderProperties), maxDAVResponseBytes, &raw, true); err != nil {
		return nil, err
	}
	if err := w.current(ctx); err != nil {
		return nil, err
	}
	return w.cl.folderListing(folder, raw)
}

type folderVisit struct {
	relative string
	depth    int
}

// Walk only direct children, in deterministic order. A child listing
// must describe the same folder observed in its parent. The limit counts
// directories already visited and those waiting to be visited together.
func (w folderWalk) tree(ctx context.Context, root string, levels int) (folderTree, error) {
	var none folderTree
	queue := []folderVisit{{}}
	t := folderTree{Entries: map[string]folderEntry{}}
	ids := map[int64]bool{}
	for i := 0; i < len(queue); i++ {
		visit := queue[i]
		folder := root
		if visit.relative != "" {
			folder += "/" + visit.relative
		}
		listing, err := w.list(ctx, folder)
		if err != nil {
			return none, err
		}
		self := listing[""]
		if i == 0 {
			t.Root = self
			ids[self.ID] = true
		} else if !reflect.DeepEqual(self, t.Entries[visit.relative]) {
			return none, errFolderChanged
		}
		t.Listed++
		delete(listing, "")
		if len(listing) > maxFolderItems-len(t.Entries) {
			return none, errFolderLimit
		}
		names := make([]string, 0, len(listing))
		for name := range listing {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			entry := listing[name]
			key := name
			if visit.relative != "" {
				key = visit.relative + "/" + name
			}
			if ids[entry.ID] {
				return none, errFolderListing
			}
			ids[entry.ID] = true
			t.Entries[key] = entry
			if !entry.Directory {
				continue
			}
			if visit.depth+1 >= levels {
				t.Pending++
				continue
			}
			if len(queue) >= maxFolderListings {
				return none, errFolderLimit
			}
			queue = append(queue, folderVisit{relative: key, depth: visit.depth + 1})
		}
	}
	return t, nil
}

// Distinct path prefixes do not guarantee independent directories when
// a share is mounted twice. Refuse shared folder IDs. A file can resolve
// to the same resource, but cannot have conflicting facts on two sides.
func checkTreeIdentities(a, b folderTree) error {
	seen := map[int64]folderEntry{a.Root.ID: a.Root}
	for _, entry := range a.Entries {
		seen[entry.ID] = entry
	}
	if _, ok := seen[b.Root.ID]; ok {
		return errFolderArgs
	}
	for _, right := range b.Entries {
		left, ok := seen[right.ID]
		if !ok {
			continue
		}
		if left.Directory || right.Directory {
			return errFolderArgs
		}
		if !reflect.DeepEqual(left, right) {
			return errFolderChanged
		}
	}
	return nil
}

func (w folderWalk) compare(ctx context.Context, q folderArgs) (string, error) {
	a, err := w.tree(ctx, q.Source, q.Levels)
	if err != nil {
		return "", err
	}
	b, err := w.tree(ctx, q.Target, q.Levels)
	if err != nil {
		return "", err
	}
	if err := checkTreeIdentities(a, b); err != nil {
		return "", err
	}
	for _, source := range []struct {
		path     string
		original folderTree
	}{{q.Source, a}, {q.Target, b}} {
		again, err := w.tree(ctx, source.path, q.Levels)
		if err != nil {
			return "", err
		}
		if !reflect.DeepEqual(again, source.original) {
			return "", errFolderChanged
		}
	}
	if err := w.current(ctx); err != nil {
		return "", err
	}
	report, err := compareFolders(q, w.cl.base+"\x00"+w.cl.username, a, b)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(report)
	if err != nil || len(raw) > 48<<10 {
		return "", errFolderLimit
	}
	return string(raw), nil
}
