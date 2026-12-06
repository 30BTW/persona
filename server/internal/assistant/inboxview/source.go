package inboxview

import (
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/repositorywire"
)

func ExternalNode(kind, id string) assistantwire.ExternalRefNode {
	if id == "" {
		return assistantwire.ExternalRefNode{}
	}
	return assistantwire.ExternalRefNode{Kind: assistantwire.ExternalRefKind(kind), ID: assistantwire.ExternalRefID(id)}
}

func LarkRef(feed string, account int, thing connector.InboxThing) assistantwire.ExternalRef {
	ref := assistantwire.ExternalRef{Provider: "lark"}
	chat, topic := feed, ""
	if account > 1 {
		ref.Channel = assistantwire.ExternalChannelID(strconv.Itoa(account))
	}
	if rest, ok := strings.CutPrefix(thing.Thread, "larkcli:chat:"); ok {
		rest, _, _ = strings.Cut(rest, ":release:")
		chat, topic, _ = strings.Cut(rest, ":thread:")
	}
	if u, err := url.Parse(thing.OpenURL); err == nil && u.Scheme == "https" && u.User == nil &&
		(u.Host == "applink.feishu.cn" || u.Host == "applink.larksuite.com") && u.Path == "/client/thread/open" {
		q := u.Query()
		if linkedChat := q.Get("open_chat_id"); linkedChat != "" && (chat == "" || chat == linkedChat) {
			chat, topic = linkedChat, q.Get("open_thread_id")
		}
	}
	if tagged := ThingTag(thing.Tags, connector.TagChat); tagged != "" && (chat == "" || !strings.HasPrefix(chat, "oc_")) {
		chat = tagged
	}
	if chat == "" {
		if raw, ok := strings.CutPrefix(thing.Thread, "chat:"); ok {
			if account, feed, found := strings.Cut(raw, ":"); found {
				if n, err := strconv.Atoi(account); err == nil && n > 1 {
					ref.Channel, raw = assistantwire.ExternalChannelID(account), feed
				}
			}
			chat = raw
		}
	}
	ref.Container, ref.Item = ExternalNode("chat", chat), ExternalNode("thread", topic)
	return ref
}

// LarkReplayMessage identifies the source message for a thread in the requested chat.
func LarkReplayMessage(base, thread, last string) string {
	if strings.HasPrefix(thread, base+":release:") {
		message, _, _ := strings.Cut(last, ":release:")
		return message
	}
	if thread == base || strings.HasPrefix(thread, base+":thread:") || strings.HasPrefix(thread, base+":handoff:") {
		return last
	}
	return ""
}

func GitHubRef(thing connector.InboxThing) assistantwire.ExternalRef {
	// The notification's own object, or the PR associated with its CI
	// branch, comes from source metadata. A URL in the message is just text.
	raw := ThingTag(thing.Tags, connector.TagExternalObject)
	if raw == "" {
		raw = thing.URL
	}
	if raw == "" {
		raw = thing.OpenURL
	}
	ref := assistantwire.ExternalRef{Provider: "github"}
	u, err := url.Parse(raw)
	if err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.User == nil && u.Host != "" && u.RawPath == "" {
		ref.Channel = assistantwire.ExternalChannelID(u.Scheme + "://" + u.Host)
		path := strings.Trim(u.Path, "/")
		if strings.EqualFold(u.Hostname(), "api.github.com") {
			path = strings.TrimPrefix(path, "repos/")
		}
		parts := strings.Split(path, "/")
		if len(parts) >= 2 {
			ref.Container = ExternalNode("repository", parts[0]+"/"+parts[1])
		}
		if len(parts) >= 4 {
			switch parts[2] {
			case "pull", "pulls":
				ref.Item = ExternalNode("pull_request", parts[3])
			case "issues":
				ref.Item = ExternalNode("issue", parts[3])
			}
		}
	}
	if ref.Container == (assistantwire.ExternalRefNode{}) {
		repo := ThingTag(thing.Tags, connector.TagRepo)
		if repo == "" {
			repo, _, _ = strings.Cut(thing.Thread, "#")
			if _, err := repositorywire.Parse("https://github.com/"+repo, "github"); err != nil {
				repo = ""
			}
		}
		ref.Container = ExternalNode("repository", repo)
	}
	return ref
}

// GitLabRef uses a connector's source object URL, which can describe a project in nested groups
// or point to a GitLab MR review subpage (/diffs, /commits, /pipelines, /notes, etc.).
func GitLabRef(thing connector.InboxThing) assistantwire.ExternalRef {
	for _, raw := range [...]string{ThingTag(thing.Tags, connector.TagExternalObject), thing.URL, thing.OpenURL} {
		identity, link, ok := parseGitLabTaskLink(raw)
		if ok {
			return assistantwire.ExternalRef{Provider: "gitlab", Channel: assistantwire.ExternalChannelID(identity.InstanceURL),
				Container: ExternalNode("repository", identity.Path), Item: ExternalNode(link.Kind, link.Number)}
		}
	}
	return assistantwire.ExternalRef{}
}

func parseGitLabTaskLink(raw string) (repositorywire.Identity, repositorywire.TaskLink, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return repositorywire.Identity{}, repositorywire.TaskLink{}, false
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Host == "" {
		return repositorywire.Identity{}, repositorywire.TaskLink{}, false
	}
	u.RawQuery, u.Fragment, u.RawFragment, u.ForceQuery = "", "", "", false
	if strings.EqualFold(u.Hostname(), "www.gitlab.com") && u.Port() == "" {
		u.Host = "gitlab.com"
	}
	u.Path = strings.TrimRight(u.Path, "/")
	if u.RawPath != "" {
		u.RawPath = strings.TrimRight(u.RawPath, "/")
	}
	if identity, link, err := repositorywire.ParseTaskLink(u.String()); err == nil && identity.Provider == "gitlab" {
		return identity, link, true
	}
	if u.RawPath != "" {
		return repositorywire.Identity{}, repositorywire.TaskLink{}, false
	}
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	for i := len(parts) - 1; i >= 3; i-- {
		if !strings.EqualFold(parts[i-1], "merge_requests") {
			continue
		}
		if _, err := strconv.ParseUint(parts[i], 10, 64); err != nil {
			continue
		}
		if i+1 < len(parts) {
			switch strings.ToLower(parts[i+1]) {
			case "diffs", "diff", "commits", "pipelines", "checks", "changes", "files", "overview", "activity", "notes":
				u.Path = "/" + strings.Join(parts[:i+1], "/")
				if identity, link, err := repositorywire.ParseTaskLink(u.String()); err == nil && identity.Provider == "gitlab" {
					return identity, link, true
				}
			}
		}
		break
	}
	return repositorywire.Identity{}, repositorywire.TaskLink{}, false
}

func ThingTag(tags []connector.Tag, key string) string {
	for _, tag := range tags {
		if tag.Key == key {
			return tag.Value
		}
	}
	return ""
}

// ReadErrorsAfterRound retains the read errors still applicable after a collection
// round and reports whether the set changed. Mail account errors are tracked separately.
func ReadErrorsAfterRound(previous map[string]string, r assistantwire.InboxRound) (map[string]string, bool) {
	next := map[string]string{}
	for id, code := range previous {
		if _, there := r.Names[id]; r.Names == nil || there {
			next[id] = code
		}
	}
	for _, src := range r.Sources {
		if src.ReadError != "" {
			next[src.ID] = src.ReadError
		} else {
			delete(next, src.ID)
		}
	}
	if r.MailReadError != "" {
		next["mail"] = string(r.MailReadError)
	} else if r.Round == assistantwire.RoundFull {
		delete(next, "mail")
	}
	changed := len(next) != len(previous)
	for id, code := range next {
		changed = changed || previous[id] != code
	}
	return next, changed
}

// MailReadNotices computes the visible notices and legacy failure counts for a
// completed mail read. A nil read clears the notices and counts when mail is removed.
func MailReadNotices(mail *assistantwire.InboxMailRead, previousNotices map[string]assistantwire.InboxMailFailed,
	previousFailures map[string]int, failureLimit int,
) (map[string]assistantwire.InboxMailFailed, map[string]int) {
	notices := map[string]assistantwire.InboxMailFailed{}
	failures := map[string]int{}
	if mail != nil {
		for _, f := range mail.Failed {
			if f.ID == "" || f.ReadError == "" {
				continue
			}
			switch f.Notice {
			case assistantwire.MailReadVisible:
				notices[f.ID] = f
				continue
			case assistantwire.MailReadPending:
				continue
			}
			n := min(previousFailures[f.ID]+1, failureLimit)
			failures[f.ID] = n
			_, alreadyShown := previousNotices[f.ID]
			if f.ReadError == assistantwire.ReadLoginRefused || n == failureLimit || alreadyShown {
				notices[f.ID] = f
			}
		}
	}
	return notices, failures
}

// WithoutCounts clears extra.count for a source that does not define it
// (InboxSource.Counts), so each move counts once.
func WithoutCounts(things []connector.InboxThing) []connector.InboxThing {
	var out []connector.InboxThing
	for i, t := range things {
		if t.Extra == nil || t.Extra.Count == 0 {
			continue
		}
		if out == nil {
			out = slices.Clone(things)
		}
		x := *t.Extra
		x.Count = 0
		out[i].Extra = &x
	}
	if out == nil {
		return things
	}
	return out
}
