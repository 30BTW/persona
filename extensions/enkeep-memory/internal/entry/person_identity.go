package entry

import (
	"net/mail"
	"regexp"
	"strings"
)

// A KB mail ID can prefix the address with the source and a mail archive ID
// includes the mail account prefix.
var notificationMailbox = regexp.MustCompile(
	`(?i)(^|[-_.+])(?:no[-_]?reply|notifications?)([-_.+]|$)|` +
		`^(?:mail-)?(?:acc_[0-9a-f]{12}-)?(?:mailer(?:[-_.]daemon)?|daemon)(?:\+.*)?$`)

// MailAddress returns the address in a sender label when it contains a mailbox.
func MailAddress(label string) string {
	if strings.Contains(label, "@") {
		if addr, err := mail.ParseAddress(label); err == nil {
			return strings.ToLower(addr.Address)
		}
	}
	return ""
}

// IsNotificationMailbox identifies a shared notification address by its local part.
func IsNotificationMailbox(label string) bool {
	local, _, ok := strings.Cut(MailAddress(label), "@")
	return ok && notificationMailbox.MatchString(local)
}

// IsAutomatedAccount recognizes source identifiers reserved for apps, bots and shared mailboxes.
func IsAutomatedAccount(id string) bool {
	id = strings.ToLower(strings.TrimSpace(id))
	id = strings.TrimPrefix(strings.TrimPrefix(id, "person:"), "people/")
	return strings.HasPrefix(id, "cli_") || strings.HasPrefix(id, "lark-cli_") ||
		strings.HasPrefix(id, "larksync-cli_") ||
		strings.HasPrefix(id, "github-") && strings.HasSuffix(id, "_bot") ||
		IsNotificationMailbox(id)
}

var automatedDisplayName = regexp.MustCompile(
	`(?i)^(?:system(?: messages?| notifications?)?|notifications?|no[- ]?reply|digital employee|通知|` +
		`mailer(?:[\s_.-]+daemon)?|daemon|(?:ai\s*|自动|系统)?助手)$|` +
		`(?:\[bot\]|(?:^|[\s_-])(?:bot|notifications?|digital employee)|机器人|通知号|系统消息|系统通知|官方通知|数字员工)$`)

// IsAutomatedPerson also recognizes conventional system display names on older records.
func IsAutomatedPerson(id, name string) bool {
	return IsAutomatedAccount(id) || IsAutomatedAccount(name) || automatedDisplayName.MatchString(strings.TrimSpace(name))
}

// IsRankableContact checks the identity and any reviewed exclusion before a score is used for ranking.
func IsRankableContact(c *Contact) bool {
	return c != nil && c.FocusExclusion == "" && !c.Automated &&
		strings.TrimSpace(c.Name) != "" && strings.TrimSpace(c.Name) != "?" && !IsAutomatedPerson(c.Person, c.Name)
}
