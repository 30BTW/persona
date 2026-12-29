package extension

import (
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/extwire"
)

type lookFileStat struct {
	rel     string
	exists  bool
	size    int64
	modNano int64
	mode    os.FileMode
}

type cachedLookRef struct {
	digest string
	tiered bool
	stats  []lookFileStat
}

// LookRefCache memoizes validated look package digests and tiered markers keyed by extension/look metadata,
// re-validating whenever any referenced file changes on disk or falls within the coarse mtime race window.
type LookRefCache struct {
	mu    sync.Mutex
	items map[string]cachedLookRef
}

const lookStatRacyWindow = 2 * time.Second

// ReadRef returns the validated content digest and whether the look ships a tiered persona.json,
// reusing the cached entry when every referenced look file's stat metadata is unchanged and outside the mtime window.
func (c *LookRefCache) ReadRef(cacheKey, root string, l LookItem) (digest string, tiered bool, err error) {
	now := time.Now()
	c.mu.Lock()
	cached, ok := c.items[cacheKey]
	c.mu.Unlock()
	if ok && lookStatsFresh(root, cached.stats, now) {
		return cached.digest, cached.tiered, nil
	}
	files, err := ReadLookPackageFiles(l, root)
	if err != nil {
		c.mu.Lock()
		delete(c.items, cacheKey)
		c.mu.Unlock()
		return "", false, err
	}
	digest = LookPackageDigest(files)
	tiered = files["persona.json"] != nil
	if stats, snapOK := snapshotLookStats(root, l, files); snapOK {
		c.mu.Lock()
		if c.items == nil {
			c.items = map[string]cachedLookRef{}
		} else if len(c.items) > 256 {
			clear(c.items)
		}
		c.items[cacheKey] = cachedLookRef{digest: digest, tiered: tiered, stats: stats}
		c.mu.Unlock()
	}
	return digest, tiered, nil
}

// BuildLookPackages reads and validates every declared look of p with inline files (for older hubs without
// assistantwire.Hello.LookBundles).
func BuildLookPackages(p *Extension, logf func(string, ...any)) []extwire.LookPackage {
	if p == nil || p.Dir == "" {
		return nil
	}
	var out []extwire.LookPackage
	for _, l := range p.Manifest.Looks() {
		files, err := ReadLookPackageFiles(l, p.Dir)
		if err != nil {
			if logf != nil {
				logf("look %s of %s left out: %v", l.ID, p.Record.ID, err)
			}
			continue
		}
		item, _ := json.Marshal(l)
		out = append(out, extwire.LookPackage{Extension: p.Record.ID, ExtensionName: p.Full.Name, Version: p.Record.Version, Item: item, Files: files})
	}
	return out
}

// BuildLookRefs reads and caches lightweight validated LookRefs (metadata + SHA-256 digest + tiered marker) of p.
func (c *LookRefCache) BuildLookRefs(p *Extension, logf func(string, ...any)) []extwire.LookRef {
	if p == nil || p.Dir == "" {
		return nil
	}
	var out []extwire.LookRef
	for _, l := range p.Manifest.Looks() {
		item, _ := json.Marshal(l)
		key := p.Record.ID + "\x00" + p.Full.Name + "\x00" + p.Record.Version + "\x00" + p.Dir + "\x00" + l.ID + "\x00" + string(item)
		digest, tiered, err := c.ReadRef(key, p.Dir, l)
		if err != nil {
			if logf != nil {
				logf("look %s of %s left out: %v", l.ID, p.Record.ID, err)
			}
			continue
		}
		out = append(out, extwire.LookRef{Extension: p.Record.ID, ExtensionName: p.Full.Name, Version: p.Record.Version, Item: item, Digest: digest, Tiered: tiered})
	}
	return out
}

// ReadLookBundle locates lookID in p, validates its files under p.Dir, and returns a LookBundle with digest.
func ReadLookBundle(p *Extension, lookID string, logf func(string, ...any)) (extwire.LookBundle, bool) {
	if p == nil || p.Dir == "" {
		return extwire.LookBundle{}, false
	}
	for _, l := range p.Manifest.Looks() {
		if l.ID != lookID {
			continue
		}
		files, err := ReadLookPackageFiles(l, p.Dir)
		if err != nil {
			if logf != nil {
				logf("look %s of %s left out: %v", l.ID, p.Record.ID, err)
			}
			return extwire.LookBundle{}, false
		}
		item, _ := json.Marshal(l)
		return extwire.LookBundle{Extension: p.Record.ID, ExtensionName: p.Full.Name, Version: p.Record.Version, Item: item, Digest: LookPackageDigest(files), Files: files}, true
	}
	return extwire.LookBundle{}, false
}

// BuildWebShellRefs returns lightweight validated Web/Desktop shell descriptors of p.
func BuildWebShellRefs(p *Extension, logf func(string, ...any)) []extwire.WebShellRef {
	if p == nil || p.Dir == "" {
		return nil
	}
	var out []extwire.WebShellRef
	for _, ws := range p.Manifest.WebShells() {
		files, err := ReadWebShellFiles(ws, p.Dir)
		if err != nil {
			if logf != nil {
				logf("web_shell %s of %s left out: %v", ws.ID, p.Record.ID, err)
			}
			continue
		}
		out = append(out, extwire.WebShellRef{Extension: p.Record.ID, ExtensionName: p.Full.Name, Version: p.Record.Version, Item: ws, Digest: WebShellDigest(files)})
	}
	return out
}

// ReadWebShellBundle reads one validated static Web Shell bundle of p on demand.
func ReadWebShellBundle(p *Extension, shellID string, logf func(string, ...any)) (extwire.WebShellBundle, bool) {
	if p == nil || p.Dir == "" {
		return extwire.WebShellBundle{}, false
	}
	for _, ws := range p.Manifest.WebShells() {
		if string(ws.ID) != shellID {
			continue
		}
		files, err := ReadWebShellFiles(ws, p.Dir)
		if err != nil {
			if logf != nil {
				logf("web_shell %s of %s left out: %v", ws.ID, p.Record.ID, err)
			}
			return extwire.WebShellBundle{}, false
		}
		return extwire.WebShellBundle{Extension: p.Record.ID, ExtensionName: p.Full.Name, Version: p.Record.Version, Item: ws, Digest: WebShellDigest(files), Files: files}, true
	}
	return extwire.WebShellBundle{}, false
}

func lookStatsFresh(root string, stats []lookFileStat, now time.Time) bool {
	for _, s := range stats {
		fi, err := os.Lstat(filepath.Join(root, filepath.FromSlash(s.rel)))
		if !s.exists {
			if !os.IsNotExist(err) {
				return false
			}
			continue
		}
		if err != nil || fi.Mode() != s.mode || fi.Size() != s.size || fi.ModTime().UnixNano() != s.modNano {
			return false
		}
		age := now.Sub(fi.ModTime())
		if age < lookStatRacyWindow && age > -lookStatRacyWindow {
			return false
		}
	}
	return true
}

func snapshotLookStats(root string, l LookItem, files map[string][]byte) ([]lookFileStat, bool) {
	seen := map[string]bool{}
	var rels []string
	addRel := func(rel string) {
		if rel == "" || seen[rel] {
			return
		}
		seen[rel] = true
		rels = append(rels, rel)
	}
	for _, f := range l.Files() {
		addRel(f)
	}
	lookDir := path.Join("looks", l.ID)
	addRel(path.Join(lookDir, "persona.json"))
	addRel(path.Join(lookDir, "pet", "pet.json"))
	for k := range files {
		if strings.HasPrefix(k, "tiers/") || strings.HasPrefix(k, "pet/") {
			addRel(path.Join(lookDir, k))
		}
	}
	slices.Sort(rels)
	stats := make([]lookFileStat, 0, len(rels))
	for _, rel := range rels {
		fi, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel)))
		if os.IsNotExist(err) {
			stats = append(stats, lookFileStat{rel: rel, exists: false})
			continue
		}
		if err != nil {
			return nil, false
		}
		stats = append(stats, lookFileStat{
			rel:     rel,
			exists:  true,
			size:    fi.Size(),
			modNano: fi.ModTime().UnixNano(),
			mode:    fi.Mode(),
		})
	}
	return stats, true
}
