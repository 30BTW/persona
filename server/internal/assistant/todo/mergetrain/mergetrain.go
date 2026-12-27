// Package mergetrain projects open PR observations for the legacy queue view.
package mergetrain

import (
	"cmp"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

type EntryState string

const (
	StateQueued           EntryState = "queued"
	StateActive           EntryState = "active"
	StateAwaitingApproval EntryState = "awaiting_approval"
)

// Entry is an observed open PR. QueuedAt orders the legacy view by when the PR was first seen open.
type Entry struct {
	TodoID      string
	RepoKey     string
	PRNumber    int
	PRURL       string
	QueuedAt    time.Time
	Approved    bool
	ChecksGreen bool
	Conflicts   bool
	HeadOID     string
	CheckedAt   time.Time
	State       EntryState
}

func compareEntries(a, b Entry) int {
	return cmp.Or(cmp.Compare(a.RepoKey, b.RepoKey), a.QueuedAt.Compare(b.QueuedAt),
		cmp.Compare(a.PRURL, b.PRURL), cmp.Compare(a.TodoID, b.TodoID))
}

type RepoSnapshot struct {
	RepoKey string
	Head    *Entry
	Queue   []Entry
}

type Snapshot struct {
	Repos []RepoSnapshot
}

func (s Snapshot) Head(repoKey string) (Entry, bool) {
	for _, repo := range s.Repos {
		if repo.RepoKey == repoKey && repo.Head != nil {
			return *repo.Head, true
		}
	}
	return Entry{}, false
}

// Project orders the legacy view for each repository. Each PR appears once.
func Project(entries []Entry) Snapshot {
	ordered := slices.Clone(entries)
	slices.SortFunc(ordered, compareEntries)
	var snap Snapshot
	seen := make(map[string]bool, len(ordered))
	for _, e := range ordered {
		if seen[e.PRURL] {
			continue
		}
		seen[e.PRURL] = true
		n := len(snap.Repos)
		if n == 0 || snap.Repos[n-1].RepoKey != e.RepoKey {
			e.State = StateActive
			if e.ChecksGreen && !e.Approved {
				e.State = StateAwaitingApproval
			}
			snap.Repos = append(snap.Repos, RepoSnapshot{RepoKey: e.RepoKey, Head: &e})
		} else {
			e.State = StateQueued
			snap.Repos[n-1].Queue = append(snap.Repos[n-1].Queue, e)
		}
	}
	return snap
}

// ParsePRURL returns the repository, number and canonical URL for a pull or merge request.
func ParsePRURL(raw string) (repoKey string, number int, canonical string, ok bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return "", 0, "", false
	}
	hostname := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "443" && u.Scheme == "https" || port == "80" && u.Scheme == "http" {
		port = ""
	}
	host := hostname
	if strings.Contains(hostname, ":") {
		host = "[" + hostname + "]"
	}
	if port != "" {
		host += ":" + port
	}
	if host == "github.com" {
		u.Scheme = "https"
	}
	cleanPath := strings.ToLower(strings.Trim(u.Path, "/"))
	if cleanPath == "" {
		return "", 0, "", false
	}
	parts := strings.Split(cleanPath, "/")
	for i := len(parts) - 1; i >= 3; i-- {
		n, goodNum := parsePRNumber(parts[i])
		if !goodNum {
			continue
		}
		var repoParts []string
		var delimiter string
		switch parts[i-1] {
		case "pull":
			repoParts = parts[:i-1]
			delimiter = "/pull/"
		case "merge_requests":
			if parts[i-2] == "-" {
				repoParts = parts[:i-2]
			} else {
				repoParts = parts[:i-1]
			}
			delimiter = "/-/merge_requests/"
		default:
			continue
		}
		if !validRepoSegments(repoParts) {
			continue
		}
		repo := strings.Join(repoParts, "/")
		link := url.URL{Scheme: u.Scheme, Host: host, Path: "/" + repo + delimiter + strconv.Itoa(n)}
		return host + "/" + repo, n, link.String(), true
	}
	return "", 0, "", false
}

func parsePRNumber(raw string) (int, bool) {
	if raw == "" || raw[0] == '0' {
		return 0, false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(raw)
	return n, err == nil && n > 0
}

func validRepoSegments(parts []string) bool {
	if len(parts) < 2 {
		return false
	}
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}
