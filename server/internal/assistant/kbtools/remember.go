package kbtools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kb/kbrel"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/lazyre"
)

const (
	rememberTextMax  = 8000
	rememberIDPrefix = "remember-"
)

var rememberMarkup = lazyre.New(`[<＜][\s\p{Cf}]*[/／a-zA-Z]`) // i18n-ignore: markup delimiters
var rememberOperationIDRe = lazyre.New(`^[A-Za-z0-9._-]{8,128}$`)

type globalRuleCheckKey struct{}

// WithGlobalRuleCheck binds the main owner's managed ledger, never tool-provided labels.
func WithGlobalRuleCheck(ctx context.Context, approved func(context.Context, string) bool) context.Context {
	return context.WithValue(ctx, globalRuleCheckKey{}, approved)
}

type rememberArgs struct {
	Visibility  string `json:"visibility"`
	Text        string `json:"text"`
	ID          string `json:"id"`
	Title       string `json:"title"`
	OperationID string `json:"operation_id"`
}

func (c *Component) remember(ctx context.Context, e *kb.Engine, raw json.RawMessage) (string, error) {
	if e.Store.ReadOnly() {
		return "", kb.ErrReadOnly
	}
	var a rememberArgs
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return "", fmt.Errorf("invalid memory_remember arguments: %w", err)
	}
	if dec.More() {
		return "", errors.New("invalid memory_remember arguments: unexpected trailing data")
	}
	if c.host.OutwardReader(ctx) || requestrole.Outward(ctx) || requestrole.NotOwner(ctx) {
		return "", errors.New("memory_remember is only for the owner's own conversations")
	}
	if caller := kbrel.CallerFromContext(ctx); caller != nil && (!caller.Known || caller.Guest || caller.NoKBWrite || caller.Space != "" && caller.Space != "main") {
		return "", errors.New("memory_remember is only available in the owner's main space; this conversation's space keeps its own memory boundary")
	}
	a.Text = strings.TrimSpace(a.Text)
	if a.Text == "" || len(a.Text) > rememberTextMax || !utf8.ValidString(a.Text) {
		return "", fmt.Errorf("memory_remember text must be valid UTF-8 of 1-%d bytes", rememberTextMax)
	}
	a.Title = strings.TrimSpace(a.Title)
	if utf8.RuneCountInString(a.Title) > kbwire.DocWriteMaxTitleRunes {
		return "", fmt.Errorf("memory_remember title must be at most %d characters", kbwire.DocWriteMaxTitleRunes)
	}
	a.OperationID = strings.TrimSpace(a.OperationID)
	if a.OperationID != "" && !rememberOperationIDRe.MatchString(a.OperationID) {
		return "", errors.New("memory_remember operation_id must be 8-128 characters of A-Z a-z 0-9 . _ -")
	}
	if err := c.host.CheckWrite(ctx, raw); err != nil {
		return "", err
	}
	if a.ID != "" && a.OperationID != "" {
		return "", errors.New("memory_remember accepts either id (revise) or operation_id (retry), not both")
	}

	project, _ := ctx.Value(memoryProjectKey{}).(string)
	var projects []string
	if project != "" {
		projects = []string{project}
	}
	id := strings.TrimSpace(a.ID)
	var expected *int64
	if id != "" {
		if !kbwire.ValidDocID(id) || !strings.HasPrefix(id, rememberIDPrefix) {
			return "", errors.New("memory_remember id must be a document previously returned by memory_remember")
		}
		item, ok := e.Store.Item(kb.KindDoc, id)
		if !ok || !kb.IsUserRemember(item) {
			return "", kb.ErrNotFound
		}
		rev := item.Revision
		expected = &rev
		if a.Title == "" {
			a.Title = item.Title
		}
	} else {
		// A caller-supplied operation id identifies one request. Without one, exact wording is the replay key for the
		// same accidental duplicate; a genuinely new wording gets a new document.
		key := "text\x00" + a.Text
		if a.OperationID != "" {
			key = "operation\x00" + a.OperationID
		}
		if project != "" {
			key = "project\x00" + project + "\x00" + key
		}
		sum := sha256.Sum256([]byte(key))
		id = rememberIDPrefix + hex.EncodeToString(sum[:12])
		if item, ok := e.Store.Item(kb.KindDoc, id); ok {
			if !kb.IsUserRemember(item) {
				return "", errors.New("memory_remember id conflicts with an existing document")
			}
			if a.OperationID != "" && item.Content != a.Text {
				return "", errors.New("memory_remember operation_id was already used with different text")
			}
			rev := item.Revision
			expected = &rev
			if a.Title == "" {
				a.Title = item.Title
			}
		}
	}
	if a.Title == "" {
		a.Title = rememberTitle(a.Text)
	}
	cats := []string(nil)
	if inspect := WriteInspectOf(ctx); inspect != nil {
		detected, err := inspect(a.Text + "\n" + a.Title)
		if err != nil {
			return "", err
		}
		cats = detected
	}
	tags := kb.RememberTags
	visibility := ext.NormalizeMemoryVisibility(a.Visibility)
	if a.Visibility != "" && visibility == "" {
		return "", errors.New("invalid memory visibility")
	}
	old, exists := e.Store.Item(kb.KindDoc, id)
	if exists && (len(old.Projects) > 1 || len(old.Projects) == 1 && old.Projects[0] != project || len(old.Projects) == 0 && project != "") {
		return "", errors.New("memory belongs to a different project")
	}
	// Personal notes stay private. A project binding comes only from the host.
	// An edit without an explicit visibility never promotes a private revision.
	approved, _ := ctx.Value(globalRuleCheckKey{}).(func(context.Context, string) bool)
	global := project == "" && (visibility == ext.MemoryShared || visibility == "" && !exists) &&
		approved != nil && a.Title == rememberTitle(a.Text) && approved(ctx, a.Text)
	if project == "" && visibility == ext.MemoryShared && !global {
		return "", errors.New("global sharing requires an approved rulebook entry")
	}
	if visibility == ext.MemoryShared || global || visibility == "" && project != "" && (!exists || kb.SharedRemember(old)) {
		grant, ok := c.memorySource.(interface{ WorkerMemoryWritable() bool })
		// Apply the same normalized scan to explicit and implicit grants in every scope.
		safe := !rememberMarkup.MatchString(a.Text) && !rememberMarkup.MatchString(a.Title) && !credentialText(a.Text) && !credentialText(a.Title) && !privateFactText(a.Text+" "+a.Title)
		share := safe && ok && grant.WorkerMemoryWritable() && kbrel.CallerFromContext(ctx) != nil && ctx.Value(memoryPersonalKey{}) == true && WriteInspectOf(ctx) != nil && len(cats) == 0 &&
			(project == "" || workerProject(e, project)) && (!exists || len(old.SensitiveCategories) == 0 && !kb.DocSensitive(kb.SensitivityOfItem(old)))
		if share {
			tags = []string{kb.RememberTag, kb.WorkerShareTag}
		} else if visibility == ext.MemoryShared {
			return "", errors.New("worker sharing requires a granted writer and a checked, non-sensitive owner memory")
		}
	}
	res, err := e.PutUserDoc(kb.DocWrite{
		ID: kbwire.DocID(id), Title: a.Title, Summary: rememberTitle(a.Text), Body: a.Text,
		Category: rememberCategory(cats), Sensitive: len(cats) > 0, Tags: tags, Projects: projects, ExpectedRevision: expected,
	}, time.Now())
	if err != nil {
		return "", err
	}
	if len(cats) > 0 {
		if _, err := e.ApplyUser(kb.KindDoc, id, kb.UserUpdate{SensitiveCategories: cats}); err != nil {
			return "", err
		}
	}
	if err := e.PublishRemember(id); err != nil {
		return "", fmt.Errorf("memory_remember saved docs/%s but its durable delivery event failed: %w", id, err)
	}
	out := fmt.Sprintf("Remembered docs/%s at revision %d.", res.ID, res.Revision)
	if res.Unchanged {
		out = fmt.Sprintf("Already remembered docs/%s at revision %d.", res.ID, res.Revision)
	}
	return out + " A configured primary memory engine receives this revision through the durable retain queue.", nil
}

func rememberCategory(cats []string) string {
	if len(cats) == 1 {
		return cats[0]
	}
	return ""
}

func rememberTitle(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	line = strings.TrimSpace(strings.TrimPrefix(line, "-"))
	line = strings.Join(strings.Fields(line), " ")
	r := []rune(line)
	if len(r) > 80 {
		line = string(r[:77]) + "..."
	}
	if line == "" {
		line = "Owner memory"
	}
	return line
}
