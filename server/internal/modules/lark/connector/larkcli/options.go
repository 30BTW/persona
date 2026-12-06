package larkcli

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// InboxOptions is the complete lark-cli connector settings object. Chat and
// document Inbox settings share one object so options.get/options.set can
// round-trip them without one poller overwriting the other.
type InboxOptions struct {
	ReleaseCardRules   []ReleaseCardRule `json:"release_card_rules,omitempty"`
	InboxAllChats      []string          `json:"inbox_all_chats"`
	OwnerPromiseGroups []string          `json:"owner_promise_groups,omitempty"`
	OwnerPromiseModel  bool              `json:"owner_promise_model,omitempty"`
	// InboxExcludeChats and InboxExcludeDirectChats remove matching chats from AI collection and read tools. Both
	// controls are independent, and their zero values preserve the legacy behavior.
	InboxExcludeChats       []string `json:"inbox_exclude_chats"`
	InboxExcludeDirectChats bool     `json:"inbox_exclude_direct_chats"`
	Documents               []string `json:"documents"`
	WikiSpaces              []string `json:"wiki_spaces"`
	// OwnedAllComments: every comment on a watched document the user owns (DocumentOptions).
	OwnedAllComments bool `json:"owned_all_comments"`
	// TriageRules: what counts as Needs you / FYI / Collapsed for lark-cli's items, in the user's words.
	TriageRules string `json:"triage_rules"`
}

func (c *Connector) Options() json.RawMessage {
	c.ensureDocuments()
	c.inboxMu.Lock()
	ids := make([]string, 0, len(c.inboxAllChats))
	for id := range c.inboxAllChats {
		ids = append(ids, id)
	}
	excluded := make([]string, 0, len(c.inboxExcludeChats))
	for id := range c.inboxExcludeChats {
		excluded = append(excluded, id)
	}
	var promiseGroups []string
	for id := range c.ownerPromiseGroups {
		promiseGroups = append(promiseGroups, id)
	}
	promiseModel := c.ownerPromiseModel
	excludeDirect := c.inboxExcludeDirectChats
	rules := c.triageRules
	releaseRules := c.releaseCardRules
	c.inboxMu.Unlock()
	sort.Strings(ids)
	sort.Strings(excluded)
	sort.Strings(promiseGroups)

	c.docs.mu.Lock()
	documents := c.docs.options.normalized()
	c.docs.mu.Unlock()
	if documents.Documents == nil {
		documents.Documents = []string{}
	}
	if documents.WikiSpaces == nil {
		documents.WikiSpaces = []string{}
	}
	b, _ := json.Marshal(InboxOptions{
		ReleaseCardRules:        releaseRules,
		InboxAllChats:           ids,
		OwnerPromiseGroups:      promiseGroups,
		OwnerPromiseModel:       promiseModel,
		InboxExcludeChats:       excluded,
		InboxExcludeDirectChats: excludeDirect,
		Documents:               documents.Documents,
		WikiSpaces:              documents.WikiSpaces,
		OwnedAllComments:        documents.OwnedAllComments,
		TriageRules:             rules,
	})
	return b
}

func (c *Connector) SetOptions(raw json.RawMessage) error {
	_, publish, err := c.PrepareOptions(raw)
	if err != nil {
		return err
	}
	publish()
	return nil
}

// PrepareOptions validates the connector's options without changing its
// collection rules or advancing any runtime state.
func (c *Connector) PrepareOptions(raw json.RawMessage) (json.RawMessage, func(), error) {
	var wire struct {
		ReleaseCardRules        *[]ReleaseCardRule `json:"release_card_rules"`
		InboxAllChats           json.RawMessage    `json:"inbox_all_chats"`
		OwnerPromiseGroups      *[]string          `json:"owner_promise_groups"`
		OwnerPromiseModel       *bool              `json:"owner_promise_model"`
		InboxExcludeChats       json.RawMessage    `json:"inbox_exclude_chats"`
		InboxExcludeDirectChats bool               `json:"inbox_exclude_direct_chats"`
		TriageRules             *string            `json:"triage_rules"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return nil, nil, fmt.Errorf("options: %v", err)
	}

	if wire.ReleaseCardRules != nil {
		if len(*wire.ReleaseCardRules) > 32 {
			return nil, nil, fmt.Errorf("too many release card rules")
		}
		for _, rule := range *wire.ReleaseCardRules {
			if _, err := releaseRulePathRE(rule); err != nil {
				return nil, nil, err
			}
		}
	}
	var currentOptions map[string]json.RawMessage
	_ = json.Unmarshal(c.Options(), &currentOptions)
	if wire.ReleaseCardRules == nil && currentOptions["release_card_rules"] != nil {
		var next map[string]json.RawMessage
		_ = json.Unmarshal(raw, &next)
		next["release_card_rules"] = currentOptions["release_card_rules"]
		raw, _ = json.Marshal(next)
	}
	var idsValue []string
	if len(wire.InboxAllChats) > 0 && string(wire.InboxAllChats) != "null" {
		if err := json.Unmarshal(wire.InboxAllChats, &idsValue); err != nil {
			return nil, nil, fmt.Errorf("options.inbox_all_chats: must be an array of chat ids")
		}
	}
	seen := make(map[string]struct{}, len(idsValue))
	chats := make(map[string]struct{}, len(idsValue))
	for _, id := range idsValue {
		id = strings.TrimSpace(id)
		if id == "" {
			return nil, nil, fmt.Errorf("options.inbox_all_chats contains an empty chat id")
		}
		if len(id) > 256 {
			return nil, nil, fmt.Errorf("options.inbox_all_chats chat id is too long")
		}
		if _, ok := seen[id]; ok {
			return nil, nil, fmt.Errorf("options.inbox_all_chats contains duplicate chat id %q", id)
		}
		seen[id] = struct{}{}
		chats[id] = struct{}{}
	}

	var promiseGroups map[string]struct{}
	if wire.OwnerPromiseGroups != nil {
		if len(*wire.OwnerPromiseGroups) > maxOwnerPromiseGroups {
			return nil, nil, fmt.Errorf("options.owner_promise_groups allows up to %d group ids", maxOwnerPromiseGroups)
		}
		promiseGroups = make(map[string]struct{}, len(*wire.OwnerPromiseGroups))
		for _, id := range *wire.OwnerPromiseGroups {
			id = strings.TrimSpace(id)
			if !strings.HasPrefix(id, "oc_") || !validOpaqueID(id) {
				return nil, nil, fmt.Errorf("options.owner_promise_groups must contain Lark group ids")
			}
			if _, exists := promiseGroups[id]; exists {
				return nil, nil, fmt.Errorf("options.owner_promise_groups contains duplicate group ids")
			}
			promiseGroups[id] = struct{}{}
		}
	}
	excluded, err := parseExcludedChatIDs(wire.InboxExcludeChats)
	if err != nil {
		return nil, nil, err
	}
	documents, err := parseDocumentOptions(raw)
	if err != nil {
		return nil, nil, err
	}
	rules := ""
	if wire.TriageRules != nil {
		rules = strings.TrimSpace(*wire.TriageRules)
	}
	if len([]rune(rules)) > maxTriageRules {
		return nil, nil, fmt.Errorf("options.triage_rules is longer than %d characters", maxTriageRules)
	}
	// Older clients omit the owner promise fields. Preserve their current
	// choices in the value that will be restored after a restart.
	if wire.OwnerPromiseGroups == nil || wire.OwnerPromiseModel == nil {
		var current, next map[string]json.RawMessage
		_ = json.Unmarshal(c.Options(), &current)
		_ = json.Unmarshal(raw, &next)
		if next == nil {
			next = make(map[string]json.RawMessage)
		}
		if wire.OwnerPromiseGroups == nil && current["owner_promise_groups"] != nil {
			next["owner_promise_groups"] = current["owner_promise_groups"]
		}
		if wire.OwnerPromiseModel == nil && current["owner_promise_model"] != nil {
			next["owner_promise_model"] = current["owner_promise_model"]
		}
		raw, _ = json.Marshal(next)
	}
	return raw, func() {
		c.ensureDocuments()
		c.inboxMu.Lock()
		c.inboxAllChats = chats
		if wire.OwnerPromiseGroups != nil {
			c.ownerPromiseGroups = promiseGroups
			for id := range c.inboxState.PromiseSince {
				if _, selected := promiseGroups[id]; !selected {
					delete(c.inboxState.PromiseSince, id)
				}
			}
		}
		if wire.OwnerPromiseModel != nil {
			c.ownerPromiseModel = *wire.OwnerPromiseModel
		}

		c.inboxExcludeChats = excluded
		c.inboxExcludeDirectChats = wire.InboxExcludeDirectChats
		c.triageRules = rules
		if wire.ReleaseCardRules != nil {
			c.releaseCardRules = *wire.ReleaseCardRules
		}
		c.inboxMu.Unlock()
		c.docs.setOptions(documents)
	}, nil
}

// maxTriageRules is the Inbox's limit for a source's rules.
const maxTriageRules = 4000

// rules are the user's triage rules for lark-cli's items.
func (c *Connector) rules() string {
	c.inboxMu.Lock()
	defer c.inboxMu.Unlock()
	return c.triageRules
}

func (c *Connector) ensureDocuments() {
	if c.docs == nil {
		c.docs = newDocumentInbox()
	}
}
