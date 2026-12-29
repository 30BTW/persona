package assistant

import (
	"context"
	"net/http"
	"strings"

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

// ---- a source's muted repositories ----
//
// GitHub's settings page (and older apps) keep muted repositories in its options ("muted_repos"). They are the
// mutes of source github, tag repo: the hub lists them in its options from here, sets them through here, and moves
// the ones kept in its options before over once (InboxRepoMutes).

// repoMute is the mute of a source's repository.
func repoMute(source, repo string) ledger.InboxMute {
	return ledger.InboxMute{Source: source, Tag: connector.TagRepo, Value: strings.ToLower(repo), Name: repo}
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
			if err := s.inbox.RemoveMutes(ctx, func(m ledger.InboxMute) bool {
				return m.Source == p.Source && m.Tag == connector.TagRepo && !keep[m.Value]
			}); err != nil {
				return nil, err
			}
		}
		for _, r := range p.Repos {
			if _, _, err := s.inbox.AddMute(ctx, repoMute(p.Source, r)); err != nil {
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
func (s *Service) listedMutes() []ledger.InboxMute {
	mutes := s.inbox.ListedMutes()
	for i := range mutes {
		mutes[i].SourceName = s.inbox.sourceName(mutes[i].Source)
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
	return s.inbox.RemoveMutes(ctx, func(m ledger.InboxMute) bool { return m.ID == id })
}

var errNoMuteOption = i18n.ErrEnglish("inbox-errors.cannot_mute")

func (s *Service) inboxMuteRoutes() {
	s.handle("GET /api/v1/inbox/mutes", func(w http.ResponseWriter, r *http.Request) {
		inboxcontext.ServeInboxRuleList(inboxVisGate(s), w, r, "mutes", s.listedMutes, s.inbox.VisibleGroupChats,
			func(m *ledger.InboxMute) (string, string, string) { return m.Source, m.Tag, m.Value },
			func(m *ledger.InboxMute) *string { return &m.CreatedByExtension })
	})
	// Mute what an item has under a tag ({"item_id", "tag"}): the value is read off the item.
	s.handle("POST /api/v1/inbox/mutes", func(w http.ResponseWriter, r *http.Request) {
		type muteIn struct {
			ItemID string `json:"item_id"`
			Tag    string `json:"tag"`
		}
		inboxcontext.ServeInboxItemRule(inboxVisGate(s), w, r,
			func(in muteIn) string { return in.ItemID }, nil,
			func(in muteIn) (string, record.MuteOption, bool, bool) {
				return s.inbox.MuteOptionFor(in.ItemID, in.Tag)
			},
			func(opt record.MuteOption) string { return opt.Tag }, errNoMuteOption,
			func(ctx context.Context, _ muteIn, src string, opt record.MuteOption) (any, error) {
				m, settled, err := s.inbox.AddMute(ctx, ledger.InboxMute{Source: src, Tag: opt.Tag, Value: opt.Value, Name: opt.Name, CreatedByExtension: inboxcontext.RuleCreator(ctx)})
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
				return s.inbox.RemoveMutes(ctx, func(m ledger.InboxMute) bool {
					return m.ID == id && (!ext || s.inbox.RuleVisibleLocked(m.Source, m.Tag, m.Value, visCfg, allowed))
				})
			})
	})
}
