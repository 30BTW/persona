// Command bookshelf is a Persona extension that shows the e-books in a folder on the hub's machine (default
// ~/Books; .epub and .txt, UTF-8 or GBK) in the apps: a page on the main navigation (the shelf, a book's table of
// contents, its pages one screen at a time) and a card on the overview with the book being read. It only reads
// the book files; where each book was left is kept in the extension's own data directory.
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sync"

	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/ext"
)

// configMu serializes re-initialization writes with the per-request field
// copies in App.in, so a settings change cannot race with a rendered page.
var configMu sync.RWMutex

//go:embed persona-extension.json
var authorManifest []byte

// manifest is what the program answers: the author manifest without its source-only fields (icon, tags).
var manifest = pluginkit.PackagedManifest(authorManifest)

var version = func() string {
	var m struct {
		Version string `json:"version"`
	}
	_ = json.Unmarshal(manifest, &m)
	return m.Version
}()

// Config is the extension's settings (the hub fills in the defaults).
type Config struct {
	BooksDir  string `json:"books_dir"`
	PageChars int    `json:"page_chars"`
	// PanelLines: the side panel's lines to a page.
	PanelLines int `json:"panel_lines"`
}

const defaultPageChars = 600

// applyConfig installs a successfully built configuration atomically with
// respect to in() snapshots.
func (app *App) applyConfig(lib *Library, store *Store, pageChars, panelLines int) {
	configMu.Lock()
	defer configMu.Unlock()
	app.Lib = lib
	app.Store = store
	app.PageChars = pageChars
	app.PanelLines = panelLines
}

// resetConfig clears the installed state, so a failed re-initialization leaves
// the UI on the safe not-configured page instead of a half-built or stale app.
func (app *App) resetConfig() {
	configMu.Lock()
	defer configMu.Unlock()
	app.Lib = nil
	app.Store = nil
	app.PageChars = 0
	app.PanelLines = 0
}

// configure builds the app from initialize: the settings, and the data directory for the progress file.
func configure(app *App, init *ext.Init) error {
	var c Config
	if err := init.Config(&c); err != nil {
		app.resetConfig()
		return err
	}
	if c.PageChars < 200 || c.PageChars > 1500 {
		c.PageChars = defaultPageChars
	}
	data := init.Info().DataDir
	if data == "" {
		data = os.Getenv("PERSONA_EXTENSION_DATA")
	}
	if data == "" {
		data, _ = os.UserConfigDir()
		data = filepath.Join(data, "persona-bookshelf")
	}
	lib := &Library{Dir: ExpandDir(c.BooksDir)}
	store := &Store{Path: filepath.Join(data, "progress.json")}
	app.applyConfig(lib, store, c.PageChars, c.PanelLines)
	// Log the local values, never app fields, so a concurrent re-initialization
	// cannot race with this read after the config lock is released.
	log.Printf("bookshelf %s: books in %s, progress in %s", version, lib.Dir, store.Path)
	return nil
}

func program(app *App) ext.Program {
	return ext.Program{
		ID: "bookshelf", Version: version, Manifest: manifest,
		Init: func(_ context.Context, init *ext.Init, _ *ext.Hub) (map[string]any, error) {
			return nil, configure(app, init)
		},
		UI: map[string]ext.Page{
			pageShelf: {Render: app.Render, Action: app.Action},
			panelID:   {Render: app.PanelRender, Action: app.PanelAction},
			cardID:    {Render: app.Card},
		},
	}
}

func main() {
	log.SetFlags(0)
	ext.Main(program(&App{}))
}
