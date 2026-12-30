package extension

import (
	"bytes"
	"context"
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/channel"
)

// chatChannel makes the package "lark" with an ordinary channel beside channel id.
func chatChannel(id string) func(map[string]any) {
	return func(m map[string]any) {
		item := func(id string) map[string]any {
			return map[string]any{"id": id, "name": "Example", "kind": "im", "capabilities": map[string]any{}}
		}
		m["id"] = "lark"
		m["activation_events"] = []any{"on_startup"}
		m["contributes"] = map[string]any{"channel": []any{item(id), item("examplechat")}}
	}
}

// reserveChannels sets r up as a hub does: successor says whether the build declares one for Feishu.
func reserveChannels(r *Registry, successor bool) {
	r.Reserve("channel", channel.Reserved...)
	r.HostClaim = func(m *Manifest, source Source, official bool, point, id string) bool {
		return successor && point == "channel" && id == channel.Feishu && m.ID == "lark" && source.Kind == "market" && official
	}
}

func channelIDs(m *Manifest) []string {
	var ids []string
	for _, c := range m.Channels() {
		ids = append(ids, c.ID)
	}
	return ids
}

// The hub's channel ids are refused on every way in: an install, a stored row and an attached program. The declared
// successor's signed package is the one exception, for Feishu only and never attached; a build without a declaration
// has no exception.
func TestReservedChannelsOnEveryWayIn(t *testing.T) {
	for _, build := range []struct {
		name      string
		successor bool
	}{{"full", true}, {"trimmed", false}} {
		for _, id := range channel.Reserved {
			t.Run(build.name+"/"+id, func(t *testing.T) {
				ctx := t.Context()
				admitted := build.successor && id == channel.Feishu

				// Stored before anything was reserved, so that every build has the row to read.
				open, store, _ := newTestRegistry(t)
				pv, err := officialTestMarket(t).preview(t, open, "", chatChannel("placeholder"))
				if err != nil {
					t.Fatal(err)
				}
				p, err := open.Install(ctx, pv.ID, pv.Digest, "test")
				if err != nil {
					t.Fatal(err)
				}

				t.Run("install", func(t *testing.T) {
					r, _, _ := newTestRegistry(t)
					reserveChannels(r, build.successor)
					dir := t.TempDir()
					writePackage(t, dir, chatChannel(id))
					raw, err := os.ReadFile(ManifestPath(dir))
					if err != nil {
						t.Fatal(err)
					}
					// Only Feishu gets past the manifest: the others are refused whoever signed the package.
					if _, err := Parse(raw); (err == nil) != (id == channel.Feishu) {
						t.Fatalf("parsed: %v", err)
					}
					if id == channel.Feishu {
						if _, err := officialTestMarket(t).preview(t, r, "", chatChannel(id)); (err == nil) != admitted {
							t.Fatalf("signed: %v", err)
						}
					}
					if _, err := r.Preview(ctx, "dir:"+dir, ""); err == nil {
						t.Fatal("a local package took it")
					}
				})

				load := func(t *testing.T, edit func(*Record)) *Registry {
					t.Helper()
					row := p.Record
					row.Manifest = bytes.Replace(row.Manifest, []byte(`"placeholder"`), []byte(`"`+id+`"`), 1)
					if edit != nil {
						edit(&row)
					}
					if err := store.PutExtension(ctx, row); err != nil {
						t.Fatal(err)
					}
					next := NewRegistry(open.dir, store, rot13{}, 202611100000)
					reserveChannels(next, build.successor)
					if err := next.Load(ctx); err != nil {
						t.Fatal(err)
					}
					return next
				}
				t.Run("stored", func(t *testing.T) {
					for name, c := range map[string]struct {
						edit func(*Record)
						ok   bool
					}{
						"signed":          {nil, admitted},
						"local":           {func(row *Record) { row.Origin = "dir:/packages/lark" }, false},
						"another signer":  {func(row *Record) { row.MarketKey = "ed25519:another" }, false},
						"attached before": {func(row *Record) { row.Remote = &Remote{RPCSocket: "/run/example.sock", Package: true} }, false},
					} {
						got := load(t, c.edit).Get("lark")
						want := []string{"examplechat"}
						if c.ok {
							want = []string{id, "examplechat"}
						}
						if (got.Problem == "") != c.ok || !slices.Equal(channelIDs(got.Manifest), want) {
							t.Errorf("%s: problem %q, channels %v, want %v", name, got.Problem, channelIDs(got.Manifest), want)
						}
					}
				})
				t.Run("attach", func(t *testing.T) {
					r := load(t, nil)
					full := r.Get("lark").Full
					r.RemoteManifest = func(context.Context, Remote) (*Manifest, error) { return full, nil }
					_, err := r.Attach(ctx, "lark", "remote:rpc=/run/example.sock", "test")
					// A row the load refused holds no such channel any more; it stays broken once attached.
					if admitted && !errors.Is(err, ErrIdentity) {
						t.Fatalf("attached: %v", err)
					}
					if got := r.Get("lark"); slices.Contains(channelIDs(got.Manifest), id) != admitted || (got.Problem == "") != admitted {
						t.Fatalf("after: problem %q, channels %v", got.Problem, channelIDs(got.Manifest))
					}
				})
			})
		}
	}
}

// The installed package has no such channel, but the program that says it is that package does.
func TestAttachReadsTheProgramsOwnChannels(t *testing.T) {
	r, store, _ := newTestRegistry(t)
	reserveChannels(r, true)
	installNotes(t, r)
	for _, c := range []struct {
		id string
		ok bool
	}{{channel.Feishu, false}, {"examplechat", true}} {
		r.RemoteManifest = func(context.Context, Remote) (*Manifest, error) {
			return Parse(with(t, func(m map[string]any) {
				chatChannel(c.id)(m)
				m["id"], m["version"] = "example-notes", "1.2.0"
				m["contributes"] = map[string]any{"channel": []any{m["contributes"].(map[string]any)["channel"].([]any)[0]}}
			}))
		}
		_, err := r.Attach(t.Context(), "example-notes", "remote:rpc=/run/example.sock", "test")
		if (err == nil) != c.ok {
			t.Fatalf("%s: %v", c.id, err)
		}
		if got := store.rows["example-notes"].Remote != nil; got != c.ok || (r.Get("example-notes").Record.Remote != nil) != c.ok {
			t.Fatalf("%s: the row was attached: %v", c.id, got)
		}
	}
}
