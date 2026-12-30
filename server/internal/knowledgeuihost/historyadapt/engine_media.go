package historyadapt

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func (r *session) next(result any) (engineOp, error) {
	if r.req.Seq == 0 {
		r.req = engineRequest{V: bridgeVersion, Round: rand.Text(), Kind: "start"}
	} else {
		r.req.Kind, r.req.Result = "reply", result
	}
	r.req.Now = r.now()
	op, err := r.req.send(r.ctx, r.slot)
	r.req.Seq++
	return op, err
}

func (r *session) run() error {
	defer r.close()
	if err := r.open(); err != nil || len(r.order) == 0 {
		return err
	}
	var result any
	for {
		op, err := r.next(result)
		cancel := err == nil || r.req.Seq > 1
		if err == nil {
			if op.Op == "done" {
				if len(op.Args) > 0 {
					return errStep
				}
				return nil
			}
			result, err = r.answer(op)
		}
		if err != nil {
			if cancel {
				r.req.Kind, r.req.Result = "cancel", nil
				_, _ = r.req.send(context.WithoutCancel(r.ctx), r.slot)
			}
			if errors.Is(err, errFrame) && len(r.order) > 0 {
				owner := r.leaseSource
				if owner == nil {
					owner = r.sources[r.order[0]]
				}
				return r.failedWrite(owner, "write_failed", err)
			}
			return err
		}
	}
}

func stagingPath(data, owner string, c *conversation, ref string) string {
	raw, _ := json.Marshal([]any{owner, true, c.read.Need, c.read.Source, c.id, c.read.Chat.ID, ref})
	key := sha256.Sum256(raw)
	return filepath.Join(data, "history", "media-staging", hex.EncodeToString(key[:]))
}

// Discard just the stale page. The engine will ask for the current listing
// on its next turn and use the checkpoint last published under consent.
func (r *session) changed(g *grant, c *conversation, err error, media bool) (any, error) {
	if c == nil || !consentError(err) || r.current(g) != nil || !r.sameApproval(g) {
		return nil, err
	}
	rules := r.assets.Selection()
	need := rules.Need(g.config.Name, c.read.Chat)
	if need.Wider(c.read.Need) || need == c.read.Need && !(media && !g.media) {
		return nil, err
	}
	g.selectChat(nil)
	g.response = nil
	if !need.Read {
		delete(g.chats, c.ref)
		g.listed[c.read.Chat.ID] = ""
	} else {
		c.read.Need, c.rules, c.cut = need, rules.Anchors(g.config.Name, c.filing), r.assets.CutoffFor(need.Days)
	}
	return "read_changed", nil
}

func consentError(err error) bool {
	return errors.Is(err, history.ErrHistoryNotApproved) || errors.Is(err, history.ErrHistoryReadChanged)
}

func (r *session) imageAllowed(g *grant, c *conversation) error {
	if _, err := r.authorize(g, c); err != nil {
		return err
	}
	if !r.sameApproval(g) {
		return history.ErrHistoryNotApproved
	}
	if !g.media {
		return history.ErrHistoryReadChanged
	}
	return nil
}

func (r *session) publish(g *grant, c *conversation, page assistantwire.KBHistoryCommit, media bool) error {
	if media && g.media {
		data := r.assets.DataDir()
		_ = pruneMediaStaging(data, r.now(), 2<<30)
		page.Window.Download = func(ctx context.Context, ref string) (history.Media, error) {
			if err := r.imageAllowed(g, c); err != nil {
				return history.Media{}, err
			}
			path := stagingPath(data, g.owner, c, ref)
			if m, ok := stagedImage(path); ok {
				return m, r.imageAllowed(g, c)
			}
			return r.download(g, c, ref, path)
		}
	}
	// Validate and resolve the page before discarding it, so an earlier
	// attempt's staged images are removed even if no download has begun.
	if media && !g.media {
		return history.ErrHistoryReadChanged
	}
	return r.assets.CommitPage(r.ctx, page)
}

func (r *session) finishCommit(g *grant, c *conversation, media bool, rows map[string]history.SourceMessage, err error) (any, error) {
	// The download abort prevents partial publication. Let run handle the frame limit.
	if errors.Is(err, errFrame) {
		return nil, errFrame
	}
	// Let the engine act on the halt it saved before aborting the image.
	if errors.Is(err, history.ErrDownloadAborted) && r.current(g) == nil {
		return struct{}{}, nil
	}
	if consentError(err) {
		// A stopped or lost session can resume from its staged images.
		if _, stop := r.assets.ReadStop(); stop || r.ctx.Err() != nil || r.ctl.closed.Load() || g.fence(nil) != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return nil, err
		}
	}
	// The old scope is part of the staging key. A text-only retry can
	// still own images from an interrupted attempt under that scope.
	if err == nil || consentError(err) {
		for _, row := range rows {
			for _, ref := range row.Media {
				_ = os.Remove(stagingPath(r.assets.DataDir(), g.owner, c, ref))
			}
		}
	}
	if consentError(err) {
		if reply, fail := r.changed(g, c, err, media); fail == nil {
			return reply, nil
		}
		if errors.Is(err, history.ErrHistoryNotApproved) && r.current(g) == nil && r.sameApproval(g) {
			return "not_approved", nil
		}
		return nil, err
	}
	return r.published(g, c, err)
}

// The archive writer calls back before it takes the publication lock.
// During a wait, a resume command can also release deferred chats.
func (r *session) download(g *grant, c *conversation, ref, path string) (history.Media, error) {
	token := rand.Text()
	var result any = map[string]string{"NeedMedia": token}
	var m history.Media
	for {
		op, err := r.next(result)
		if errors.Is(err, errFrame) {
			return history.Media{}, errors.Join(history.ErrDownloadAborted, err)
		}
		if err != nil {
			return history.Media{}, errors.Join(history.ErrDownloadAborted, err)
		}
		switch op.Op {
		case "mediaDone":
			if err := r.imageAllowed(g, c); err != nil {
				return history.Media{}, err
			}
			var q struct {
				Token      string
				Use, Abort bool
			}
			if unpack(op.Args, &q) != nil || q.Token != token || q.Use && q.Abort {
				return history.Media{}, errors.Join(errStep, history.ErrHistoryNotApproved)
			}
			if q.Abort {
				return history.Media{}, history.ErrDownloadAborted
			}
			if !q.Use {
				return history.Media{}, errors.New("image unavailable")
			}
			return m, nil
		case "fetch":
			var id string
			if unpack(op.Args, &id) != nil || id != token || r.method != "archive_media" || r.callChat != c.ref {
				return history.Media{}, history.ErrHistoryNotApproved
			}
			// Finish the callback exchange before rescheduling the outer commit.
			check := r.imageAllowed(g, c)
			if check == nil {
				m, err = r.ctl.host.ArchiveMedia(r.ctx, g.config.Name, ref)
				check = r.imageAllowed(g, c)
			}
			if check != nil {
				if r.current(g) != nil || !r.sameApproval(g) {
					return history.Media{}, check
				}
				result = "read_changed"
				continue
			}
			resp := map[string]any{}
			if err != nil {
				resp["Failure"] = g.code(errCode(err))
			} else if history.HistoryImageAllowed(m) {
				raw, _ := json.Marshal(m)
				if writeFileAtomic(path, raw) != nil {
					r.ctl.host.Logf("cannot stage history image")
				}
			}
			result = resp
		case "gate", "check", "checkpoint", "commit", "chatHits", "lease", "statusGet", "statusPatch", "pressure", "wait", "log", "beginCall", "endCall":
			if result, err = r.answer(op); err != nil {
				return history.Media{}, err
			}
		default:
			return history.Media{}, history.ErrHistoryNotApproved
		}
	}
}
