package nodeslots_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/nodeslots"
	"github.com/nwverse/persona/server/internal/node/localext/program"
	"github.com/nwverse/persona/server/internal/proto"
)

// The model runs the real statements on PostgreSQL, the real planning and the real node's directory rules. The owner's
// actions fall anywhere in a sync, and any answer of the node may be lost. It keeps its own account of whose each file
// is: a line is one run of data, begun by a new installation, carried on by a compatible reinstall, ended by a removal.

type line int

// world is one owner, one computer and what the model knows of its files.
type world struct {
	t     *rapid.T
	d     *db.DB
	dir   string
	moved int
	host  *program.Host
	older bool // the node

	now       time.Time
	installed map[string]*extension.Extension // by public ID, under development too
	lines     map[string]line                 // of an installation, by its slot and InstalledAt
	kept      map[string]line                 // by slot
	keptID    map[string]string               // the public ID of what is kept, by slot
	newest    line
	read      map[string]line // the slots when the sync under way read them
	files     map[string]line // on the computer, by "<slot>/<name>", as written
	unproven  map[string]bool // files whose binding the computer lost: whose they are cannot be known
	// crossing is a line's last reinstall that an older manager made: it kept no word of what the data continues from,
	// and the next reinstall counts from the one it made. What an earlier installation wrote may go.
	crossing map[line]time.Time
	writer   map[string]time.Time // the installation that wrote a file
	written  int

	lost, renamed, olderInstalled bool // whether these ever happened: a program may then be held
	inSync, quiet, disturbed      bool // disturbed: something happened during this sync
}

func (w *world) must(err error) {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) exec(sql string) {
	w.must(w.d.Transaction(context.Background(), func(tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), sql)
		return err
	}))
}

func (w *world) tick() time.Time {
	w.now = w.now.Add(time.Second)
	return w.now
}

func generation(p *extension.Extension) string {
	return p.Record.StorageKey() + "@" + p.Record.InstalledAt.String()
}

func newExtension(r extension.Record) *extension.Extension {
	m := &extension.Manifest{ID: r.ID, Version: r.Version, Node: &extension.NodeRuntime{Command: extension.Command{ByPlatform: map[string]string{"linux-amd64": "run"}}}}
	return &extension.Extension{Record: r, Manifest: m, Full: m}
}

var names = []string{"alpha", "beta"}

// owner does one thing the owner can do; what the hub refuses changes nothing.
func (w *world) owner() {
	id := rapid.SampledFrom(names).Draw(w.t, "id")
	p := w.installed[id]
	development := p != nil && p.Record.Source == extension.SourceDev
	can := []string{"keep", "keep", "keep", "remove", "remove", "pack", "rename", "touch", "switch"}
	if p == nil {
		can = []string{"install", "install", "install", "install", "discard and install", "older install", "remove all kept", "develop"}
	} else if development {
		can = []string{"develop", "stop developing", "stop developing"}
	}
	action := rapid.SampledFrom(can).Draw(w.t, "owner")
	if w.inSync {
		w.disturbed = true
	}
	switch action {
	case "install", "discard and install", "older install":
		if p == nil {
			w.install(id, rapid.SampledFrom([]string{"one", "two"}).Draw(w.t, "source"), action)
		}
	case "keep", "remove":
		if p != nil && !development {
			w.uninstall(p, action == "keep")
		}
	case "pack":
		keep := rapid.Bool().Draw(w.t, "keep")
		for _, id := range names {
			if p := w.installed[id]; p != nil && p.Record.Source == extension.SourceInstalled {
				w.uninstall(p, keep)
			}
		}
	case "remove all kept":
		if p != nil {
			return
		}
		if _, err := w.d.PurgeExtensionRetention(context.Background(), id, nil, func(string) error { return nil }); err != nil {
			if !errors.Is(err, extension.ErrIdentity) {
				w.t.Fatal(err)
			}
			return
		}
		w.forget(id)
	case "rename":
		to := names[(slices.Index(names, id)+1)%len(names)]
		if p == nil || development || w.installed[to] != nil {
			return
		}
		row := p.Record
		row.StorageID, row.PreviousID, row.ID = p.Record.StorageKey(), id, to
		row.Aliases = slices.Compact(slices.Sorted(slices.Values(append(slices.Clone(row.Aliases), id))))
		if w.update(p, row) {
			delete(w.installed, id)
			w.renamed = true
		}
	case "touch", "switch":
		if p == nil || development {
			return
		}
		row := p.Record
		row.Enabled = row.Enabled != (action == "switch")
		w.update(p, row)
	case "develop": // or a reload
		if p != nil && !development {
			return
		}
		now := w.tick()
		dev := newExtension(extension.Record{ID: id, Source: extension.SourceDev, Version: "1.0.0", Enabled: true, InstalledAt: now, UpdatedAt: now})
		dev.DevelopedSince = now
		if p != nil {
			dev.DevelopedSince = p.DevelopedSince
		}
		w.installed[id] = dev
		if p == nil {
			w.begin(dev)
		}
	case "stop developing":
		if development {
			delete(w.installed, id)
		}
	}
}

func (w *world) install(id, source, how string) {
	ctx := context.Background()
	now := w.tick()
	row := extension.Record{ID: id, Source: extension.SourceInstalled, Origin: "market:" + source, MarketKey: "key", Version: "1.0.0",
		Manifest: json.RawMessage(`{"id":"` + id + `"}`), Enabled: true, InstalledAt: now, UpdatedAt: now, NewInstallation: true}
	var err error
	if how == "discard and install" {
		_, err = w.d.PurgeExtensionRetention(ctx, id, []extension.Record{row}, func(string) error { return nil })
	} else if err = w.d.PrepareExtensionReinstall(ctx, &row); err == nil {
		err = w.d.PutExtension(ctx, row)
	}
	if errors.Is(err, extension.ErrIdentity) {
		return
	}
	w.must(err)
	if how == "discard and install" {
		w.forget(id)
	}
	row.NewInstallation = false
	p := newExtension(row)
	key := row.StorageKey()
	if kept, ok := w.kept[key]; ok {
		w.lines[generation(p)] = kept
		if how == "older install" {
			w.crossing[kept] = now
		}
		delete(w.kept, key)
		delete(w.keptID, key)
	} else {
		w.newest++
		w.lines[generation(p)] = w.newest
	}
	w.installed[id] = p
	if how == "older install" {
		w.olderInstalled = true
		w.exec(`UPDATE plugins SET node_data_since = NULL WHERE id = '` + key + `'`)
	}
}

func (w *world) uninstall(p *extension.Extension, keep bool) {
	err := w.d.DeleteExtensionRecordRetainingData(context.Background(), p.Record, keep)
	var refused *pgconn.PgError
	if errors.As(err, &refused) && refused.Code == "23505" {
		return // renamed to a name that keeps another slot's data: one name keeps one
	}
	w.must(err)
	delete(w.installed, p.Record.ID)
	if keep {
		w.kept[p.Record.StorageKey()], w.keptID[p.Record.StorageKey()] = w.lines[generation(p)], p.Record.ID
	}
}

// forget is a removal of what id keeps.
func (w *world) forget(id string) {
	for slot, of := range w.keptID {
		if of == id {
			delete(w.kept, slot)
			delete(w.keptID, slot)
		}
	}
}

func (w *world) update(p *extension.Extension, row extension.Record) bool {
	row.UpdatedAt = w.tick()
	row.ExpectedID, row.ExpectedVersion = p.Record.ID, p.Record.Version
	if err := w.d.PutExtension(context.Background(), row); err != nil {
		if !errors.Is(err, extension.ErrIdentity) {
			w.t.Fatal(err)
		}
		return false
	}
	row.ExpectedID, row.ExpectedVersion = "", ""
	w.installed[row.ID] = newExtension(row)
	return true
}

// development is one from its first load until it is stopped.
func development(p *extension.Extension) string {
	return "dev " + p.Record.ID + p.DevelopedSince.String()
}

// begin has p, under development, own nothing.
func (w *world) begin(p *extension.Extension) {
	w.newest++
	w.lines[development(p)] = w.newest
}

// slots are whose files belong to what is installed or kept, by slot.
func (w *world) slots() map[string]line {
	out := maps.Clone(w.kept)
	for _, p := range w.installed {
		if p.Record.Source == extension.SourceInstalled {
			out[p.Record.StorageKey()] = w.lines[generation(p)]
		}
	}
	return out
}

// lineOf is whose files p may use. Under development it is what its slot has in slots, and otherwise what it has used or
// written since it was first loaded.
func (w *world) lineOf(p *extension.Extension, slots map[string]line) line {
	if p.Record.Source == extension.SourceInstalled {
		return w.lines[generation(p)]
	}
	if of, ok := slots[p.Record.StorageKey()]; ok {
		return of
	}
	return w.lines[development(p)]
}

// living are the lines whose files must be on the computer when it has them.
func (w *world) living() map[string]line {
	slots := w.slots()
	out := maps.Clone(slots)
	for _, p := range w.installed {
		if p.Record.Source == extension.SourceDev { // an installation keeps its slot from one developed under its first name
			out[p.Record.StorageKey()] = w.lineOf(p, slots)
		}
	}
	return out
}

func (w *world) path(parts ...string) string {
	return filepath.Join(append([]string{w.dir, program.DirName}, parts...)...)
}

// restart is the node's program starting again: nothing it held in memory is left.
func (w *world) restart() {
	next := fmt.Sprintf("%s-%d", strings.TrimSuffix(w.dir, fmt.Sprintf("-%d", w.moved)), w.moved+1)
	w.moved++
	w.must(os.Rename(w.dir, next))
	w.dir = next
	w.host = program.Acquire(next, func(string, ...any) {}, nil, noBuiltins{})
}

// nodeslots.Manager and the store it reads, with the world around them.

func (w *world) handle(method string, params, out any) error {
	raw, err := json.Marshal(params)
	w.must(err)
	if w.older {
		raw = without(raw, "retained")
	}
	reply, err := w.host.Handle(context.Background(), method, raw, nil)
	if err != nil {
		return err
	}
	if bound, ok := params.(proto.PluginNodeIdentityRequest); ok {
		for _, slot := range bound.Slots { // another took over the directory of the one under development
			if dev := w.installed[slot.StorageID.String()]; dev != nil && dev.Record.Source == extension.SourceDev && slot.ID.String() != dev.Record.ID {
				w.begin(dev)
			}
		}
	}
	raw, err = json.Marshal(reply)
	w.must(err)
	if w.older {
		raw = without(raw, "owned_slots")
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// during is what happens at one point of a sync.
func (w *world) during(point string, what ...string) string {
	if w.quiet || rapid.IntRange(0, 2).Draw(w.t, "disturb "+point) != 0 {
		return ""
	}
	return rapid.SampledFrom(what).Draw(w.t, point)
}

func (w *world) Call(_ context.Context, method string, params, out any) error {
	switch w.during(method, "owner", "owner", "dropped", "answer lost", "answer lost, node restarted") {
	case "owner":
		w.owner()
	case "dropped":
		w.disturbed = true
		return errors.New("disconnected")
	case "answer lost":
		w.disturbed = true
		_ = w.handle(method, params, nil)
		return errors.New("disconnected")
	case "answer lost, node restarted":
		w.disturbed = true
		_ = w.handle(method, params, nil)
		w.restart()
		return errors.New("disconnected")
	}
	return w.handle(method, params, out)
}

func (w *world) ExtensionNodeSlots(ctx context.Context) (map[string]db.ExtensionNodeSlot, error) {
	during := w.during("read", "before", "after", "failed")
	if during == "before" {
		w.owner()
	}
	if during == "failed" {
		w.disturbed = true
		return nil, errors.New("the database is away")
	}
	slots, err := w.d.ExtensionNodeSlots(ctx)
	w.read = w.slots()
	if during == "after" {
		w.owner()
	}
	return slots, err
}

func (w *world) Current(all []*extension.Extension) bool {
	return len(all) == len(w.installed) && !slices.ContainsFunc(all, func(p *extension.Extension) bool {
		cur := w.installed[p.Record.ID]
		return cur == nil || generation(cur) != generation(p) || !cur.Record.UpdatedAt.Equal(p.Record.UpdatedAt)
	})
}

func (w *world) Withdrawn(id string) bool {
	return w.installed[id] == nil || !w.installed[id].Record.Enabled
}

// sync is one connection of the computer, in the order the extension manager works.
func (w *world) sync() {
	w.inSync, w.disturbed, w.quiet = true, false, rapid.Bool().Draw(w.t, "quiet")
	defer func() { w.inSync = false }()
	ctx := context.Background()
	all := slices.Collect(maps.Values(w.installed))
	slices.SortFunc(all, func(a, b *extension.Extension) int { return strings.Compare(a.Record.ID, b.Record.ID) })
	before := w.living()
	var node proto.PluginNodeIdentityReply
	if w.Call(ctx, "plugin.node.identity", proto.PluginNodeIdentityRequest{}, &node) != nil {
		return
	}
	plan, err := nodeslots.Prepare(ctx, w, w, node, all)
	if err != nil {
		if !w.disturbed {
			w.t.Fatalf("a quiet sync failed: %v", err)
		}
		return
	}
	var programs []proto.PluginNodeProgram
	held := map[string]bool{}
	for _, p := range plan.Extensions() {
		key := p.Record.StorageKey()
		if err := plan.Held(p); err != nil {
			held[key] = true
			if !w.disturbed && !w.lost && !w.renamed && !w.olderInstalled {
				w.t.Fatalf("%s does not run after ordinary use: %v", p.Record.ID, err)
			}
			continue
		}
		if !p.Record.Enabled {
			continue
		}
		identity := nodeslots.Identity(p)
		var st proto.PluginNodeState
		if err := w.handle("plugin.node.start", proto.PluginNodeStart{ID: identity.ID, StorageID: identity.StorageID, Revision: identity.Revision,
			Version: "1.0.0", Command: "run", Keep: extension.KeepAlways}, &st); err != nil && p.Record.StorageID == "" {
			continue // under development by the first name of a renamed extension: TestDevelopingUnderAnEarlierName
		} else if err != nil {
			w.t.Fatalf("%s is not held, and the node refuses it: %v", p.Record.ID, err)
		}
		w.run(p, before)
		programs = append(programs, proto.PluginNodeProgram{ID: identity.ID, StorageID: identity.StorageID, Revision: identity.Revision, Version: "1.0.0", Digest: strings.Repeat("0", 64)})
	}
	if !w.Current(plan.Extensions()) {
		return
	}
	err = w.Call(ctx, "plugin.node.sync", plan.Sync(programs), nil)
	if w.disturbed {
		return
	}
	w.must(err)
	// Nothing happened meanwhile, so what the owner removed is gone.
	living := w.living()
	for file, of := range w.files {
		slot := filepath.Dir(file)
		alive, there := living[slot]
		if (!there || alive != of) && w.exists(file) && !held[slot] && !w.unproven[file] && !w.olderInstalled {
			w.t.Fatalf("%s was removed by the owner and is still on the computer", file)
		}
	}
}

// run is p's program starting: it reads what is there and writes a file of its own.
func (w *world) run(p *extension.Extension, before map[string]line) {
	key := p.Record.StorageKey()
	mine := w.lineOf(p, w.read)
	found, err := os.ReadDir(w.path(key, "data"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		w.t.Fatal(err)
	}
	for _, e := range found {
		file := key + "/" + e.Name()
		if w.files[file] != mine && w.files[file] != before[key] && !w.unproven[file] {
			w.t.Fatalf("%s of %s reads %s, which the owner removed", p.Record.ID, p.Record.InstalledAt, file)
		}
	}
	if p.Record.Source == extension.SourceDev {
		w.lines[development(p)] = mine // removed while it runs on them, they stay until it is stopped
	}
	w.written++
	name := fmt.Sprint("file", w.written)
	w.must(os.MkdirAll(w.path(key, "data"), 0o700))
	w.must(os.MkdirAll(w.path(key, "1.0.0"), 0o700))
	w.must(os.WriteFile(w.path(key, ".persona-node"), nil, 0o600))
	w.must(os.WriteFile(w.path(key, "data", name), nil, 0o600))
	w.files[key+"/"+name], w.writer[key+"/"+name] = mine, p.Record.InstalledAt
}

func (w *world) exists(file string) bool {
	slot, name := filepath.Split(file)
	_, err := os.Stat(w.path(slot, "data", name))
	return err == nil
}

// check is the first promise: a file of what is installed or kept is never lost.
func (w *world) check() {
	living := w.living()
	for file, of := range w.files {
		if alive, ok := living[filepath.Dir(file)]; ok && alive == of && !w.exists(file) && !w.writer[file].Before(w.crossing[of]) {
			w.t.Fatalf("%s is lost: its extension is installed or its data kept", file)
		}
	}
	for file := range w.files {
		if !w.exists(file) {
			delete(w.files, file)
		}
	}
}

func TestComputersKeepWhatTheOwnerKeeps(t *testing.T) {
	h := newDatabase(t)
	rapid.Check(t, func(rt *rapid.T) {
		dir, err := os.MkdirTemp("", "nm")
		if err != nil {
			rt.Fatal(err)
		}
		w := &world{t: rt, d: h, dir: dir, now: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), older: rapid.Bool().Draw(rt, "older node"),
			installed: map[string]*extension.Extension{}, lines: map[string]line{}, kept: map[string]line{}, keptID: map[string]string{},
			files: map[string]line{}, unproven: map[string]bool{}, crossing: map[line]time.Time{}, writer: map[string]time.Time{}}
		defer func() { _ = os.RemoveAll(w.dir) }()
		w.exec(`DELETE FROM plugins; DELETE FROM extension_retained_settings`)
		w.host = program.Acquire(w.dir, func(string, ...any) {}, nil, noBuiltins{})
		rt.Repeat(map[string]func(*rapid.T){
			"":        func(*rapid.T) { w.check() },
			"owner":   func(*rapid.T) { w.owner() },
			"connect": func(*rapid.T) { w.sync() },
			"change and connect": func(*rapid.T) {
				w.owner()
				w.sync()
			},
			"restart": func(*rapid.T) { w.restart() },
			"update the node": func(*rapid.T) {
				w.older = false
			},
			"lose the bindings": func(rt *rapid.T) {
				if rapid.IntRange(0, 5).Draw(rt, "rarely") != 0 {
					rt.Skip()
				}
				_ = os.Remove(w.path(".identities.json"))
				w.lost = true
				for file := range w.files {
					w.unproven[file] = true
				}
				w.restart()
			},
		})
	})
}
