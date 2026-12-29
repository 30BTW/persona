package archive

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/github/internal/ghwire"
)

// A thread's updated_at also changes on unrelated activity. Compare its
// description without retaining the text in the cursor or duplicating the
// repository and issue keys in the bounded search checkpoint.
type bodyMark [12]byte
type bodyMarks map[string]bodyMark

func restoreBodyMarks(cur ArchiveCursor) bodyMarks {
	marks := make(bodyMarks, len(cur.Threads))
	const width = len(bodyMark{})
	if len(cur.BodyMarks) != width*len(cur.Threads) {
		return marks
	}
	for i, thread := range slices.Sorted(maps.Keys(cur.Threads)) {
		marks[thread] = bodyMark(cur.BodyMarks[i*width : (i+1)*width])
	}
	return marks
}

// Comment pages are ordered by creation, not by the time of the edit.
// A later page may contain an earlier revision. Keep the original since
// filter until a whole read and remember the newest edit separately.
func editWindow(lines []ghwire.ArchiveMessage, partial *ghwire.ArchivePartial) []ghwire.ArchiveMessage {
	sort.SliceStable(lines, func(i, j int) bool { return lines[i].At.Before(lines[j].At) })
	if n := len(lines); n > 0 && lines[n-1].At.After(partial.EditedThrough) {
		partial.EditedThrough = lines[n-1].At
	}
	return lines
}

func (marks bodyMarks) encode(cur ArchiveCursor) string {
	cur.BodyMarks = nil
	for _, thread := range slices.Sorted(maps.Keys(cur.Threads)) {
		mark := marks[thread]
		cur.BodyMarks = append(cur.BodyMarks, mark[:]...)
	}
	b, _ := json.Marshal(cur)
	return string(b)
}

func description(it Issue) string { return strings.TrimSpace("【" + it.Title + "】\n" + it.Body) }

func descriptionMark(it Issue) bodyMark {
	sum := sha256.Sum256([]byte(description(it)))
	return bodyMark(sum[:len(bodyMark{})])
}

// A legacy checkpoint cannot prove a description changed. Its first
// observation establishes the baseline. Compare only complete reads so a
// revision never advances the comment cursor through an incomplete page.
func (marks bodyMarks) changed(it Issue, me string, after time.Time) (ghwire.ArchiveMessage, bool) {
	key := archiveThread(it)
	old, mark := marks[key], descriptionMark(it)
	marks[key] = mark
	if old == (bodyMark{}) || old == mark {
		return ghwire.ArchiveMessage{}, false
	}
	// Other thread activity can change UpdatedAt between ingest and a
	// checkpoint retry, even though the old and new descriptions still match.
	id := fmt.Sprintf("%s-%x-%x", revisionID("body", after), old, mark)
	return archiveTextLine(id, it.User, it.PerformedViaGitHubApp, it.UpdatedAt, "[edit:body] "+description(it), me), true
}

// The KB retains the original receipt and ignores repeated IDs. Each
// observed edit needs its own repeatable receipt for crash recovery.
func revisionID(id string, at time.Time) string {
	return fmt.Sprintf("%s-edit-%d", id, at.UnixNano())
}

// archiveAuthorType derives author_type solely from GitHub's structured account/app fields
// (user.type and performed_via_github_app). Bot accounts remain bot even when GitHub also attaches
// performed_via_github_app; when uncertain, it returns "" rather than guessing from text or login.
func archiveAuthorType(u User, app *ghwire.GitHubApp) ghwire.ArchiveAuthorType {
	if u.Type == "Bot" {
		return ghwire.ArchiveAuthorBot
	}
	if app.Present() {
		return ghwire.ArchiveAuthorApp
	}
	switch u.Type {
	case "User":
		if strings.TrimSpace(u.Login) != "" {
			return ghwire.ArchiveAuthorHuman
		}
	case "App":
		return ghwire.ArchiveAuthorApp
	}
	return ""
}

func archiveTextLine(id string, u User, app *ghwire.GitHubApp, at time.Time, text, me string) ghwire.ArchiveMessage {
	if r := []rune(text); len(r) > archiveText {
		text = string(r[:archiveText]) + "…"
	}
	return ghwire.ArchiveMessage{
		ID:         ghwire.ArchiveMessageID(id),
		SenderID:   ghwire.SenderID(u.Login),
		SenderName: u.DisplayName(),
		AuthorType: archiveAuthorType(u, app),
		Mine:       Mine(u.Login, me),
		Type:       ghwire.ArchiveText,
		Text:       text,
		At:         at,
	}
}
