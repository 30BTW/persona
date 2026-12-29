package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Folders (docs/assistant/inbox.md "Folders", #2463): each item can be filed under a "/"-separated path
// ("work/alerts/engine"), every segment a folder level, so the inbox can be browsed as a tree. A step of the triage
// pass (fileFolders) asks the small-task model, in batches, where the items without a folder go: it sees the folders
// in use (to reuse them, so the tree stays stable), the user's folder rules and the moves the user made by hand. An
// item the model filed keeps its folder when new messages come in; one the user filed (FolderBy "user", even into no
// folder) is never touched again. Off until the user turns it on (setting inbox_folders): it spends model calls.

// inboxFoldersKey is where the folder settings are kept.
const inboxFoldersKey = "inbox_folders"

// Who filed an item (InboxItem.FolderBy).
const (
	FolderByUser = "user"
)

// The classifier's budget: items per model call, items per pass, folders and examples it is shown.
const (
	folderBatch    = 20
	folderPerPass  = 60
	folderShown    = 80
	folderExamples = 12
	folderWait     = 90 * time.Second
)

// InboxFolder is one folder in use: items filed exactly there (Count) and how many of them are open.
type InboxFolder struct {
	Path  string `json:"path"`
	Count int    `json:"count"`
	Open  int    `json:"open"`
}

var errBadFolder = i18n.ErrEnglish("inbox-errors.bad_folder")

// loadInboxFolders reads the folder settings; false when the database could not be read.
func (s *Service) loadInboxFolders(ctx context.Context) bool {
	return s.inbox.LoadPathConfig(ctx)
}

// setFolderConfig changes what is given (nil: as it is), keeping it before memory changes; turning folders on starts
// a pass.
func (s *Service) setFolderConfig(ctx context.Context, enabled *bool, rules *string) error {
	_, turnedOn, err := s.inbox.SetPathConfig(ctx, enabled, rules)
	if err != nil {
		return err
	}
	if turnedOn {
		s.fileFoldersSoon(ctx)
	}
	return nil
}

// fileFoldersSoon starts a folder pass in the background when folders are on and one is not running already.
func (s *Service) fileFoldersSoon(ctx context.Context) {
	b := &s.inbox
	on := b.PathConfigSnapshot().Enabled()
	if !on || !b.foldering.TryLock() {
		return
	}
	ctx = context.WithoutCancel(ctx)
	go func() {
		defer b.foldering.Unlock()
		s.fileFolders(ctx)
	}()
}

// fileFolders asks the model where the listed items without a folder go, newest first and open ones before done
// ones, folderBatch at a time, at most folderPerPass a pass. It stops at the first call that fails (the next pass
// asks again). The caller holds b.foldering.
func (s *Service) fileFolders(ctx context.Context) {
	b := &s.inbox
	if !b.PathConfigSnapshot().Enabled() {
		return
	}
	todo := b.Unplaced(folderPerPass)
	for len(todo) > 0 && ctx.Err() == nil {
		n := min(folderBatch, len(todo))
		if err := s.fileBatch(ctx, todo[:n]); err != nil {
			s.logf("inbox: folders: %v", err)
			return
		}
		todo = todo[n:]
	}
}

// fileBatch asks the model about one batch and files what it answered; an item it gave no usable folder is marked
// as asked (FolderOf) so the same content is not asked about again.
func (s *Service) fileBatch(ctx context.Context, batch []string) error {
	fullCfg, err := s.inboxConfigFresh(ctx)
	if err != nil {
		return err
	}
	s.quarantineInboxVisibility(ctx, fullCfg.Visibility)
	b := &s.inbox
	cfg := b.PathConfigSnapshot()
	q := b.AskPaths(batch, fullCfg.Visibility, folderExamples)
	in := prompts.InboxFoldersInput{Folders: folderLinesOf(q.Paths())}
	for _, it := range q.Placed() {
		in.Examples = append(in.Examples, prompts.InboxFolderExample{Title: clip(oneLine(it.Title), 60), Sender: oneLine(it.Sender), Folder: it.Folder})
	}
	for _, it := range q.Items() {
		in.Items = append(in.Items, folderItemOf(b, it, 300))
	}
	if len(in.Items) == 0 {
		return nil
	}
	hello := s.hello(ctx)
	in.Language = answerLanguage(hello.Locale)
	system := prompts.RenderInboxFolders(prompts.InboxFolders{Owner: hello.Owner, FolderRules: cfg.Rules(),
		Rules: fullCfg.Rules, Language: answerLanguage(hello.Locale), MaxDepth: 4})
	var out struct {
		Folders map[string]string `json:"folders"`
	}
	cctx, cancel := context.WithTimeout(ctx, folderWait)
	err = s.inboxModelJSON(cctx, purposeTriage, system, prompts.RenderInboxFoldersInput(in), 0, &out)
	cancel()
	if err != nil {
		return err
	}
	q.Answer(ctx, out.Folders, "its folder")
	return nil
}

func folderLinesOf(all []ledger.PathStat) []prompts.InboxFolderUse {
	if len(all) > folderShown {
		all = all[:folderShown]
	}
	out := make([]prompts.InboxFolderUse, len(all))
	for i, f := range all {
		out[i] = prompts.InboxFolderUse{Path: f.Path(), Count: f.Count()}
	}
	return out
}

// folderItemOf is an item as a model reads it, with preview characters of its preview.
func folderItemOf(b *inboxBook, it record.InboxItem, preview int) prompts.InboxFolderItem {
	return prompts.InboxFolderItem{ID: it.ID, Kind: it.Kind, Source: b.sourceName(it.Source), Title: oneLine(it.Title),
		Sender: oneLine(it.Sender), Summary: oneLine(it.Summary), Preview: clip(oneLine(it.Preview), preview)}
}

// setInboxFolder is the user's move: folder files the item there ("" in no folder), nil hands it back to the model.
// A failed write puts the item back as it was.
func (s *Service) setInboxFolder(ctx context.Context, id string, folder *string) (record.InboxItem, int, error) {
	it, err := s.inbox.MovePath(ctx, id, folder)
	if err != nil {
		switch {
		case errors.Is(err, ledger.ErrBadPath):
			return record.InboxItem{}, http.StatusBadRequest, errBadFolder
		case errors.Is(err, ledger.ErrNoItem):
			return record.InboxItem{}, http.StatusNotFound, err
		case errors.Is(err, ledger.ErrNotPersisted):
			return record.InboxItem{}, http.StatusInternalServerError, ledger.ErrNotPersisted
		default:
			return record.InboxItem{}, http.StatusInternalServerError, err
		}
	}
	if folder == nil {
		s.fileFoldersSoon(ctx)
	}
	return it, http.StatusOK, nil
}

// ---- the assistant's tools: inbox_folders, inbox_move (prompts/mcp/inbox, #3099) ----

// folderToolItems is how many items inbox_folders lists at most.
const folderToolItems = 50

// toolInboxFolders lists the folders in use (every source's) and, given a folder (that folder and below) or unfiled
// (items in no folder), the items there, open first and then newest first, with the ids inbox_move takes.
func (s *Service) toolInboxFolders(ctx context.Context, args json.RawMessage) (string, error) {
	req, err := inboxreconcile.ParseFoldersRequest(args)
	if err != nil {
		return "", err
	}
	cfg, err := s.inboxConfigFresh(ctx)
	if err == nil {
		err = s.inboxReady(ctx)
	}
	if err != nil {
		return "", err
	}
	data := s.inbox.PathTool(cfg.Visibility, req.WantsItems())
	folders := make([]inboxreconcile.FolderStat, len(data.Paths()))
	for i, x := range data.Paths() {
		folders[i] = inboxreconcile.NewFolderStat(x.Path(), x.Count(), x.Open())
	}
	return inboxreconcile.FormatFolders(data.Enabled(), folders, data.Items(), req, folderToolItems), nil
}

func (s *Service) toolInboxMove(ctx context.Context, args json.RawMessage) (string, error) {
	return inboxreconcile.RunMove(args, func() error { return s.inboxReady(ctx) }, s.inbox.ExistingIDs, func(id string, f *string) error { _, _, err := s.setInboxFolder(ctx, id, f); return err })
}

func (s *Service) inboxFolderRoutes() {
	state := func(all bool, visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool, ext bool) map[string]any {
		cfg, rows := s.inbox.PathState(all, visCfg, allowed, ext)
		folders := make([]InboxFolder, len(rows))
		for i, x := range rows {
			folders[i] = InboxFolder{Path: x.Path(), Count: x.Count(), Open: x.Open()}
		}
		return map[string]any{"enabled": cfg.Enabled(), "rules": cfg.Rules(), "folders": folders}
	}
	s.handle("GET /api/v1/inbox/folders", func(w http.ResponseWriter, r *http.Request) {
		inboxcontext.ServeInboxFolders(inboxVisGate(s), w, r, state)
	})
	// {"enabled"?, "rules"?}: what is given changes.
	s.handle("PUT /api/v1/inbox/folders", func(w http.ResponseWriter, r *http.Request) {
		inboxcontext.ServeInboxFoldersPut(inboxVisGate(s), w, r, func(ctx context.Context, enabled *bool, rules *string) error {
			return s.setFolderConfig(ctx, enabled, rules)
		}, state)
	})
	// {"folder": "a/b"} files the item there by hand, {"folder": ""} in no folder (the model leaves it alone too),
	// {"folder": null} hands it back to the model.
	s.handle("PUT /api/v1/inbox/{id}/folder", func(w http.ResponseWriter, r *http.Request) {
		if !inboxItemUp(s, w, r) {
			return
		}
		var in struct {
			Folder *string `json:"folder"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		it, code, err := s.setInboxFolder(r.Context(), r.PathValue("id"), in.Folder)
		if err != nil {
			apierr.Write(w, code, err)
			return
		}
		apierr.WriteJSON(w, it)
	})
}
