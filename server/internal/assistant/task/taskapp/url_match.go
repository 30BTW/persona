package taskapp

import (
	"cmp"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/lazyre"
)

var (
	inboxTaskURLRe        = lazyre.New(`https?://[^\s<>"\x60]+`)
	inboxRepoRefRe        = lazyre.New(`(?:^|[^\w./-])([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)#([1-9][0-9]*)\b`)
	inboxBareRefRe        = lazyre.New(`(?:^|[^\w./#&-])#([1-9][0-9]*)\b`)
	inboxRepoThreadRe     = lazyre.New(`^([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)#[0-9]+$`)
	inboxClosesRe         = lazyre.New(`(?i)\b(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?)\s*:?\s+(?:https://github\.com/([\w.-]+/[\w.-]+)/issues/|([\w.-]+/[\w.-]+)?#)([1-9][0-9]*)\b`)
	githubMailMessageIDRe = lazyre.New(`(?i)([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/(pull|issues)/([1-9][0-9]*)(?:[/+@]|$)`)
)

// ExtractClosingIssues returns canonical GitHub issue refs in repo that pull request pr says it closes.
func ExtractClosingIssues(repo string, pr uint64, text string) []string {
	var out []string
	for _, m := range inboxClosesRe.FindAllStringSubmatch(text, -1) {
		if r := cmp.Or(m[1], m[2], repo); !strings.EqualFold(r, repo) {
			continue
		}
		n, err := strconv.ParseUint(m[3], 10, 64)
		if err != nil || n == pr {
			continue
		}
		if ref := GitHubRef(repo, n); !slices.Contains(out, ref) {
			out = append(out, ref)
		}
	}
	return out
}

// GitHubRef builds the canonical shared-sequence identifier for a GitHub issue or pull request.
func GitHubRef(repo string, n uint64) string {
	return "github.com/" + strings.ToLower(repo) + "#" + strconv.FormatUint(n, 10)
}

// InboxLinkRef normalizes a URL for deterministic Inbox-to-Task matching.
func InboxLinkRef(raw string) (string, string) {
	u, err := url.Parse(strings.TrimRight(raw, ".,;:!?)]}，。；：！）》」』")) // i18n-ignore: URL punctuation, not displayed text
	if err != nil || u.Host == "" || u.User != nil || u.Scheme != "http" && u.Scheme != "https" {
		return "", ""
	}
	path := strings.Trim(u.EscapedPath(), "/")
	parts := strings.Split(path, "/")
	github := strings.EqualFold(u.Hostname(), "github.com")
	if (len(parts) == 4 || github && len(parts) > 4) && parts[0] != "" && parts[1] != "" && (parts[2] == "pull" || parts[2] == "issues") {
		if n, err := strconv.ParseUint(parts[3], 10, 64); err == nil && n != 0 {
			kind := "issue"
			if parts[2] == "pull" {
				kind = "pull_request"
			}
			if github {
				return GitHubRef(parts[0]+"/"+parts[1], n), kind
			}
			return strings.ToLower(u.Host) + "/" + strings.Join(parts[:3], "/") + "/" + strconv.FormatUint(n, 10), kind
		}
	}
	if canonical, kind, ok := NormalizeTaskLinkURL(raw); ok {
		return canonical, kind
	}
	return u.Scheme + "://" + strings.ToLower(u.Host) + "/" + path, ""
}

// InboxRefs reads normalized task references from prose.
func InboxRefs(text string, issuesOnly bool) []string {
	var refs []string
	for _, raw := range inboxTaskURLRe.FindAllString(text, -1) {
		if ref, kind := InboxLinkRef(raw); ref != "" && (!issuesOnly || kind == "issue") {
			refs = append(refs, ref)
		}
	}
	for _, m := range inboxRepoRefRe.FindAllStringSubmatch(text, -1) {
		if n, err := strconv.ParseUint(m[2], 10, 64); err == nil {
			refs = append(refs, GitHubRef(m[1], n))
		}
	}
	return refs
}

// InboxBareRefs extracts unique bare #N issue/PR numbers from text.
func InboxBareRefs(text string) []uint64 {
	var out []uint64
	for _, m := range inboxBareRefRe.FindAllStringSubmatch(text, -1) {
		if n, err := strconv.ParseUint(m[1], 10, 64); err == nil && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// IsValidGitHubSegment reports whether a decoded GitHub owner or repository segment is safe and valid.
func IsValidGitHubSegment(s string) bool {
	if s == "" || s == "." || s == ".." {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' {
			continue
		}
		return false
	}
	return true
}

// NormalizeGitHubTaskURL normalizes a GitHub PR or Issue URL to canonical form.
func NormalizeGitHubTaskURL(raw string) (canonical, kind string, ok bool) {
	trimmed := strings.TrimSpace(raw)
	trimmed = strings.TrimRight(trimmed, ".,;:!?)]}>\"'，。；：！）》」』") // i18n-ignore: URL punctuation, not displayed text
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil {
		return "", "", false
	}
	host := strings.ToLower(u.Hostname())
	if host != "github.com" && host != "www.github.com" {
		return "", "", false
	}
	rawParts := strings.Split(strings.Trim(u.EscapedPath(), "/"), "/")
	if len(rawParts) < 4 {
		return "", "", false
	}
	parts := make([]string, len(rawParts))
	for i, rawSeg := range rawParts {
		dec, err := url.PathUnescape(rawSeg)
		if err != nil || dec == "" || strings.ContainsAny(dec, "/\\\x00") {
			return "", "", false
		}
		parts[i] = dec
	}
	owner, repo := strings.ToLower(parts[0]), strings.ToLower(parts[1])
	if !IsValidGitHubSegment(owner) || !IsValidGitHubSegment(repo) {
		return "", "", false
	}
	seg := strings.ToLower(parts[2])
	n, err := strconv.ParseUint(parts[3], 10, 64)
	if err != nil || n == 0 {
		return "", "", false
	}
	switch seg {
	case "pull":
		if len(parts) > 4 {
			switch strings.ToLower(parts[4]) {
			case "files", "commits", "checks", "changes":
			default:
				return "", "", false
			}
		}
		return fmt.Sprintf("https://github.com/%s/%s/pull/%d", owner, repo, n), "pull_request", true
	case "issues":
		if len(parts) != 4 {
			return "", "", false
		}
		return fmt.Sprintf("https://github.com/%s/%s/issues/%d", owner, repo, n), "issue", true
	default:
		return "", "", false
	}
}

// GitHubCanonicalRepoNum extracts "owner/repo#num" from a canonical GitHub PR/Issue URL.
func GitHubCanonicalRepoNum(canonical string) string {
	rest, ok := strings.CutPrefix(canonical, "https://github.com/")
	if !ok {
		return ""
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 4 {
		return ""
	}
	return parts[0] + "/" + parts[1] + "#" + parts[3]
}

// NormalizeTaskLinkURL normalizes a PR, MR, or Issue URL across supported code hosts.
func NormalizeTaskLinkURL(raw string) (canonical, kind string, ok bool) {
	if canonical, kind, ok := NormalizeGitHubTaskURL(raw); ok {
		return canonical, kind, true
	}
	trimmed := strings.TrimSpace(raw)
	trimmed = strings.TrimRight(trimmed, ".,;:!?)]}>\"'，。；：！）》」』") // i18n-ignore: URL punctuation, not displayed text
	if trimmed == "" || len(trimmed) > 2048 {
		return "", "", false
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.Host == "" {
		return "", "", false
	}
	u.RawQuery, u.ForceQuery = "", false
	u.Fragment, u.RawFragment = "", ""
	if strings.EqualFold(u.Hostname(), "www.gitlab.com") && u.Port() == "" {
		u.Host = "gitlab.com"
	}
	u.Path = strings.TrimRight(u.Path, "/")
	if u.RawPath != "" {
		u.RawPath = strings.TrimRight(u.RawPath, "/")
	}
	if _, link, err := repository.ParseTaskLink(u.String()); err == nil {
		return link.CanonicalURL, link.Kind, true
	}
	if u.RawPath != "" {
		return "", "", false
	}
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	for i := len(parts) - 1; i >= 3; i-- {
		seg := strings.ToLower(parts[i-1])
		switch seg {
		case "merge_requests", "pulls", "pull-requests", "pull":
		default:
			continue
		}
		if _, err := strconv.ParseUint(parts[i], 10, 64); err != nil {
			continue
		}
		if i+1 < len(parts) {
			switch strings.ToLower(parts[i+1]) {
			case "diffs", "diff", "commits", "pipelines", "checks", "changes", "files", "overview", "activity", "notes":
				u.Path = "/" + strings.Join(parts[:i+1], "/")
				if _, link, err := repository.ParseTaskLink(u.String()); err == nil {
					return link.CanonicalURL, link.Kind, true
				}
			}
		}
		break
	}
	return "", "", false
}

// NormalizePRURL canonicalizes a pull-request or merge-request URL for triage and status comparisons,
// delegating supported code-host URLs (including GitLab MR subpaths and legacy gitlab.com routes) to
// NormalizeTaskLinkURL and falling back to a lowercase query/fragment/slash strip.
func NormalizePRURL(raw string) string {
	if canonical, _, ok := NormalizeTaskLinkURL(raw); ok {
		return strings.ToLower(canonical)
	}
	return PRObjectURL(raw)
}

// PRObjectURL is raw as written, lowercased, without its query, fragment and trailing slash. Unlike NormalizePRURL it
// keeps any path below the PR (…/pull/12/files stays that), for a link that must name the PR itself: the evidence a
// park records (#24499).
func PRObjectURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if i := strings.IndexAny(raw, "#?"); i >= 0 {
		raw = raw[:i]
	}
	return strings.ToLower(strings.TrimRight(raw, "/"))
}

// ForwardLink canonicalizes an object URL for deterministic forwarding registration and matching.
func ForwardLink(raw string) string {
	if link, _, ok := NormalizeTaskLinkURL(raw); ok {
		return link
	}
	if raw = SourceURL(strings.TrimSpace(raw)); raw != "" {
		if _, link, err := repository.ParseTaskLink(raw); err == nil {
			return link.CanonicalURL
		}
		u, _ := url.Parse(raw)
		u.Host = strings.ToLower(u.Host)
		u.Fragment, u.RawFragment = "", ""
		return u.String()
	}
	return ""
}

// ExtractInboxTaskURLs deterministically extracts canonical PR/MR and Issue URLs and fallback GitHub owner/repo#N refs.
func ExtractInboxTaskURLs(directURLs []string, mailMessageID string, texts []string, githubThread string, githubOnly bool) (prs, issues, fallbackRepoNums []string) {
	seenPR := map[string]bool{}
	seenIssue := map[string]bool{}
	seenFallback := map[string]bool{}
	normalize := NormalizeTaskLinkURL
	if githubOnly {
		normalize = NormalizeGitHubTaskURL
	}
	addURL := func(raw string) {
		canonical, kind, ok := normalize(raw)
		if !ok {
			return
		}
		switch kind {
		case "pull_request":
			if !seenPR[canonical] {
				seenPR[canonical] = true
				prs = append(prs, canonical)
			}
		case "issue":
			if !seenIssue[canonical] {
				seenIssue[canonical] = true
				issues = append(issues, canonical)
			}
		}
	}
	for _, raw := range directURLs {
		addURL(raw)
	}
	if mailMessageID != "" {
		if m := githubMailMessageIDRe.FindStringSubmatch(mailMessageID); m != nil {
			addURL(fmt.Sprintf("https://github.com/%s/%s/%s", m[1], strings.ToLower(m[2]), m[3]))
		}
	}
	for _, text := range texts {
		if text == "" {
			continue
		}
		for _, raw := range inboxTaskURLRe.FindAllString(text, -1) {
			addURL(raw)
		}
	}
	if thread := strings.TrimSpace(githubThread); thread != "" && inboxRepoThreadRe.MatchString(thread) {
		if repo, num, ok := strings.Cut(thread, "#"); ok && repo != "" {
			if n, err := strconv.ParseUint(num, 10, 64); err == nil && n > 0 {
				repoNum := fmt.Sprintf("%s#%d", strings.ToLower(repo), n)
				if !seenFallback[repoNum] {
					seenFallback[repoNum] = true
					fallbackRepoNums = append(fallbackRepoNums, repoNum)
				}
			}
		}
	}
	return prs, issues, fallbackRepoNums
}
