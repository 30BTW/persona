package assistant

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Muting (docs/assistant/inbox.md "Muting", docs/extensions/connectors.md "Structured Inbox attributes"): the user mutes a repository, a chat or a sender from an
// item's menu; the inbox keeps the mute (settings "inbox_mutes", only it reads and writes them) and, the same for every source, files
// the open items it covers as done and the ones that come in later as soon as they do. What an item can be muted by (its `mutes`) is a
// connector's tags (InboxThing.Tags) or, for Feishu and mail, read off the item.

//go:fix inline
type InboxMute = ledger.InboxMute

// mutedBy is the mute that covers it, nil when none does. Extension-created mutes never cover AI-hidden items. Under b.mu.
func (b *inboxBook) mutedBy(it *InboxItem) *InboxMute {
	skipSender := it.Source == "larkcli" && it.Connector != nil && it.Connector.OwnerAssigned
	return inboxcontext.MatchMute(b.Held().Mutes(), record.MutesOf(it), it.Source, skipSender,
		func(o MuteOption) (string, string) { return o.Tag, o.Value },
		func(m *InboxMute) (string, string, string, string) {
			return m.Source, m.Tag, m.Value, m.CreatedByExtension
		},
		func() bool { return inboxExtRuleAllowsLocked(b, it) })
}

// applyMutes files the open items the mutes cover as done (read), saying which mute; under b.mu. The writes are
// settled (inbox/ledger/rollback.go): a filing whose row fails reopens the item, and the next round files it again.
func (b *inboxBook) applyMutes(now time.Time, only map[string]bool) []*ledger.Write {
	if len(b.Held().Mutes()) == 0 {
		return nil
	}
	var changed []*ledger.Write
	for _, it := range b.Held().Items() {
		if only != nil && !only[it.ID] {
			continue
		}
		if !it.Open() {
			continue
		}
		if m := b.mutedBy(it); m != nil {
			w := ledger.BeginWrite(it)
			b.fileMuted(it, now, m.Name)
			b.Settle(w)
			changed = append(changed, w)
		}
	}
	return changed
}

// fileMuted keeps done_by=read for compatibility, but records the mute as the cause. Under b.mu.
func (b *inboxBook) fileMuted(it *InboxItem, at time.Time, name string) {
	it.Done(at, "read")
	b.ChainAdd(it, InboxChainEntry{Kind: ChainDone, At: at.UTC(), Text: i18n.T(b.UserLang(), "assistant-inbox_chain.done_muted"), By: DoneByMuted})
	it.Reason = b.mutedReason(name)
}

// addMute adds a mute (the same one twice is one) and files what it covers; it returns the mute and how many
// items it filed.
func (s *Service) addMute(ctx context.Context, m InboxMute) (InboxMute, int, error) {
	b := &s.inbox
	b.HoldMutes()
	defer b.ReleaseMutes()
	b.Hold()
	next, m, persist := inboxcontext.UpsertMute(b.Held().Mutes(), m,
		InboxMute.SameTarget,
		func(x InboxMute) string { return x.CreatedByExtension },
		func(x *InboxMute) { x.CreatedByExtension = "" },
		func(x *InboxMute) {
			if x.ID == "" {
				x.ID = fmt.Sprintf("m%d", time.Now().UnixNano())
			}
			if x.CreatedAt.IsZero() {
				x.CreatedAt = time.Now().UTC()
			}
		})
	b.Release()
	if persist {
		if err := b.KeepMutes(ctx, next); err != nil {
			return m, 0, err
		}
	}
	syncExtRuleVis(ctx, s)
	b.Hold()
	changed := b.applyMutes(time.Now(), inboxVisibleOnlyLocked(b, ctx))
	b.Release()
	// The mute stays kept; only the items whose rows failed reopen, so the answer is an error and a retry (the same
	// mute, idempotent) files them again.
	if failed := s.saveWrites(ctx, changed, "its filing by a mute"); len(failed) > 0 {
		return m, 0, errInboxNotPersisted
	}
	return m, len(changed), nil
}

// removeMutes takes the mutes drop says yes to away; what they covered stays done. The mutes stay live until the
// removal is persisted (a failed removal changes nothing); unmuting never reopens what a mute filed anyway.
func (s *Service) removeMutes(ctx context.Context, drop func(InboxMute) bool) error {
	b := &s.inbox
	b.HoldMutes()
	defer b.ReleaseMutes()
	b.Hold()
	next := slices.DeleteFunc(slices.Clone(b.Held().Mutes()), drop)
	removed := len(next) != len(b.Held().Mutes())
	b.Release()
	// Persist the smaller set first: on failure the mutes in memory stay, so a retry removes them cleanly.
	if !removed {
		return nil
	}
	return b.KeepMutes(ctx, next)
}

// ---- a source's muted repositories ----
//
// GitHub's settings page (and older apps) keep muted repositories in its options ("muted_repos"). They are the
// mutes of source github, tag repo: the hub lists them in its options from here, sets them through here, and moves
// the ones kept in its options before over once (InboxRepoMutes).

// repoMute is the mute of a source's repository.
func repoMute(source, repo string) InboxMute {
	return InboxMute{Source: source, Tag: connector.TagRepo, Value: strings.ToLower(repo), Name: repo}
}

// InboxRepoMutes is inbox.repo_mutes: the source's muted repositories, after making p.Repos its repository mutes (the
// others unmuted) or adding them (p.Add) when p.Set.
func (s *Service) InboxRepoMutes(ctx context.Context, p assistantwire.InboxRepoMutes) ([]string, error) {
	if err := s.inboxReady(ctx); err != nil { // the mutes kept are not known: neither listed nor set
		return nil, err
	}
	if p.Set {
		keep, err := inboxcontext.ParseRepoMutes(p.Repos)
		if err != nil {
			return nil, err
		}
		if !p.Add {
			if err := s.removeMutes(ctx, func(m InboxMute) bool { return m.Source == p.Source && m.Tag == connector.TagRepo && !keep[m.Value] }); err != nil {
				return nil, err
			}
		}
		for _, r := range p.Repos {
			if _, _, err := s.addMute(ctx, repoMute(p.Source, r)); err != nil {
				return nil, err
			}
		}
	}
	repos := []string{}
	for _, m := range s.listedMutes() {
		if m.Source == p.Source && m.Tag == connector.TagRepo {
			repos = append(repos, m.Name)
		}
	}
	return repos, nil
}

// listedMutes are the mutes with their source's name.
func (s *Service) listedMutes() []InboxMute {
	b := &s.inbox
	b.Hold()
	mutes := slices.Clone(b.Held().Mutes())
	b.Release()
	for i := range mutes {
		mutes[i].SourceName = b.sourceName(mutes[i].Source)
	}
	return mutes
}

// InboxSourceMutes is inbox.mutes: the mutes as GET /api/v1/inbox/mutes lists them, only source's when it is set.
func (s *Service) InboxSourceMutes(ctx context.Context, source string) ([]assistantwire.InboxMute, error) {
	if err := s.inboxReady(ctx); err != nil { // the mutes kept are not known
		return nil, err
	}
	out := []assistantwire.InboxMute{}
	for _, m := range s.listedMutes() {
		if source == "" || m.Source == source {
			out = append(out, assistantwire.InboxMute{ID: m.ID, Source: m.Source, SourceName: m.SourceName, Tag: m.Tag,
				Value: m.Value, Name: m.Name, CreatedAt: m.CreatedAt})
		}
	}
	return out, nil
}

// InboxUnmute is inbox.unmute: the mute goes, as DELETE /api/v1/inbox/mutes/{id}; what it filed stays done.
func (s *Service) InboxUnmute(ctx context.Context, id string) error {
	if err := s.inboxReady(ctx); err != nil {
		return err
	}
	return s.removeMutes(ctx, func(m InboxMute) bool { return m.ID == id })
}

var errNoMuteOption = i18n.ErrEnglish("inbox-errors.cannot_mute")

func inboxItemMuteOpt(b *inboxBook, itemID, tag string) (string, MuteOption, bool, bool) {
	b.Hold()
	defer b.Release()
	it, ok := b.Held().Items()[itemID]
	if !ok {
		return "", MuteOption{}, false, false
	}
	opt, has := inboxcontext.FindMuteOption(record.MutesOf(it), tag, func(o MuteOption) string { return o.Tag })
	return it.Source, opt, true, has
}

func (s *Service) inboxMuteRoutes() {
	s.handle("GET /api/v1/inbox/mutes", func(w http.ResponseWriter, r *http.Request) {
		inboxcontext.ServeInboxRuleList(inboxVisGate(s), w, r, "mutes", s.listedMutes, inboxHold{&s.inbox}, s.inbox.visibleGroupChatsLocked,
			func(m *InboxMute) (string, string, string) { return m.Source, m.Tag, m.Value },
			func(m *InboxMute) *string { return &m.CreatedByExtension })
	})
	// Mute what an item has under a tag ({"item_id", "tag"}): the value is read off the item.
	s.handle("POST /api/v1/inbox/mutes", func(w http.ResponseWriter, r *http.Request) {
		type muteIn struct {
			ItemID string `json:"item_id"`
			Tag    string `json:"tag"`
		}
		inboxcontext.ServeInboxItemRule(inboxVisGate(s), w, r,
			func(in muteIn) string { return in.ItemID }, nil,
			func(in muteIn) (string, MuteOption, bool, bool) { return inboxItemMuteOpt(&s.inbox, in.ItemID, in.Tag) },
			func(opt MuteOption) string { return opt.Tag }, errNoMuteOption,
			func(ctx context.Context, _ muteIn, src string, opt MuteOption) (any, error) {
				m, settled, err := s.addMute(ctx, InboxMute{Source: src, Tag: opt.Tag, Value: opt.Value, Name: opt.Name, CreatedByExtension: inboxcontext.RuleCreator(ctx)})
				if err != nil {
					return nil, err
				}
				m.SourceName, m.CreatedByExtension = s.inbox.sourceName(m.Source), inboxcontext.ShownCreator(ctx, m.CreatedByExtension)
				return map[string]any{"mute": m, "settled": settled}, nil
			})
	})
	s.handle("DELETE /api/v1/inbox/mutes/{id}", func(w http.ResponseWriter, r *http.Request) {
		inboxcontext.ServeInboxRuleDelete(inboxVisGate(s), w, r,
			func(ctx context.Context, id string, visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool, ext bool) error {
				return s.removeMutes(ctx, func(m InboxMute) bool {
					return m.ID == id && (!ext || inboxRuleVisibleLocked(&s.inbox, m.Source, m.Tag, m.Value, visCfg, allowed))
				})
			})
	})
}
