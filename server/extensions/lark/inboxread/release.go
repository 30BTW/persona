package inboxread

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode"

	"github.com/nwverse/persona/sdk/go/wire"
	cli "github.com/nwverse/persona/server/extensions/lark/larkcli"
)

func releaseRulePathRE(r ReleaseCardRule) (*regexp.Regexp, error) {
	if r.BotID == "" || (r.BotIDType != "app_id" && r.BotIDType != "open_id") || r.Host == "" || strings.ToLower(r.Host) != r.Host || strings.ContainsAny(r.Host, "/:@?#") || !strings.HasPrefix(r.Path, "/") || strings.Count(r.Path, "{scope}") != 1 || strings.Count(r.Path, "{id}") != 1 {
		return nil, fmt.Errorf("invalid release card rule")
	}
	if releaseKey(&wire.ConnectorReleaseEntity{Platform: r.Platform, Site: r.Site, Scope: "scope", ID: "id"}) == "" {
		return nil, fmt.Errorf("invalid release identity")
	}
	pattern := regexp.QuoteMeta(r.Path)
	pattern = strings.ReplaceAll(pattern, regexp.QuoteMeta("{scope}"), `(?P<scope>[^/]+)`)
	pattern = strings.ReplaceAll(pattern, regexp.QuoteMeta("{id}"), `(?P<id>[^/]+)`)
	return regexp.Compile("^" + pattern + "$")
}

var releaseLinks = lazy(`https://[^\s<>\[\]()"']+`)

func releaseFromMessage(m cli.Message, rules []ReleaseCardRule) *wire.ConnectorReleaseEntity {
	if m.Deleted || m.ChatType != "p2p" || m.MsgType != "interactive" || (!senderIsBot(m.Sender) || m.Sender.SenderType != "app") {
		return nil
	}
	var entity *wire.ConnectorReleaseEntity
	for _, rule := range rules {
		if m.Sender.ID != string(rule.BotID) || m.Sender.IDType != string(rule.BotIDType) {
			continue
		}
		re, err := releaseRulePathRE(rule)
		if err != nil {
			continue
		}
		for _, link := range releaseLinks.FindAllString(messageText(m), -1) {
			u, err := url.Parse(link)
			if err != nil || u.Scheme != "https" || u.User != nil || u.Host != rule.Host || u.Fragment != "" || strings.Contains(u.EscapedPath(), "%") {
				continue
			}
			queryOK := true
			for key, value := range rule.Query {
				if values := u.Query()[key]; len(values) != 1 || values[0] != value {
					queryOK = false
				}
			}
			if !queryOK {
				continue
			}
			match := re.FindStringSubmatch(u.Path)
			if match == nil {
				continue
			}
			e := &wire.ConnectorReleaseEntity{Platform: rule.Platform, Site: rule.Site, Scope: match[re.SubexpIndex("scope")], ID: wire.ConnectorReleaseID(match[re.SubexpIndex("id")])}
			if releaseKey(e) == "" {
				continue
			}
			if entity != nil && releaseKey(entity) != releaseKey(e) {
				return nil
			}
			entity = e
		}
	}
	return entity
}

func (c *Collector) messageRelease(m cli.Message) *wire.ConnectorReleaseEntity {
	c.inboxMu.Lock()
	rules := c.releaseCardRules
	c.inboxMu.Unlock()
	return releaseFromMessage(m, rules)
}

func releaseSuffix(e *wire.ConnectorReleaseEntity) string {
	sum := sha256.Sum256([]byte(releaseKey(e)))
	return hex.EncodeToString(sum[:])
}

func (c *Collector) releaseMessageKey(m cli.Message) string {
	key := messageKey(m)
	if e := c.messageRelease(m); e != nil {
		key += ":release:" + releaseSuffix(e)
	}
	return key
}

// releaseSeenKey keeps card edits distinct while retaining the original message as the reply target.
func releaseSeenKey(m cli.Message, rules []ReleaseCardRule) string {
	if releaseFromMessage(m, rules) == nil {
		return m.MessageID
	}
	sum := sha256.Sum256([]byte(messageText(m)))
	return m.MessageID + ":release:" + hex.EncodeToString(sum[:])
}

// ReleaseMessageID recovers the original opaque source message ID at the reply boundary.
func ReleaseMessageID(last string) string {
	id, digest, ok := strings.Cut(last, ":release:")
	if ok && len(digest) == 64 {
		if _, err := hex.DecodeString(digest); err == nil {
			return id
		}
	}
	return last
}

// releaseKey is a release's identity, "" for one that names none: the host's ReleaseEntity.Key, which the threads kept
// since hold.
func releaseKey(e *wire.ConnectorReleaseEntity) string {
	if e == nil {
		return ""
	}
	for _, s := range []string{e.Platform, e.Site, e.Scope, string(e.ID)} {
		if s == "" || len(s) > 256 || strings.TrimSpace(s) != s || strings.ContainsAny(s, "/\\?#") {
			return ""
		}
		for _, c := range s {
			if unicode.IsControl(c) || unicode.IsSpace(c) {
				return ""
			}
		}
	}
	raw, _ := json.Marshal([4]string{e.Platform, e.Site, e.Scope, string(e.ID)})
	return string(raw)
}
