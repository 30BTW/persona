// Package catalogtools is the assistant's tools on the saved repositories: listing and searching them, reading one,
// and adding one after the owner confirmed it on the phone. The saved catalogue and the providers that check a
// repository stay where Settings and the task workspaces use them; the tools reach them through Ports.
//
//persona:layer application
package catalogtools

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Ports are what the tools ask of the saved catalogue and of the owner's phone.
type Ports = ports

type ports struct {
	// Saved is the catalogue's revision and its repositories in their saved order.
	Saved func(ctx context.Context) (int64, []Entry, error)
	// Propose reads repository_add's arguments (Arguments) and normalizes the repository they name; it writes nothing.
	// Its errors are the tool's answer.
	Propose func(ctx context.Context, args json.RawMessage) (Proposal, error)
	// CheckNew refuses a repository that is saved already (ErrDuplicate).
	CheckNew func(ctx context.Context, id repository.Identity) error
	// Explain is a CheckNew or Save error in the user's language, with its code.
	Explain func(ctx context.Context, err error) error
	Lang    func(ctx context.Context) i18n.Lang
	// NewCardID names a card; CardWait is how long one waits for the owner.
	NewCardID func() string
	CardWait  func() time.Duration
	Confirm   func(ctx context.Context, card proto.Interaction, op approvalops.Operation) (approvalops.Outcome, error)
}

// Entry is one saved repository: its id, the texts a search reads and what a tool answers of it.
type Entry = entry

type entry struct {
	ID    string
	Texts []string
	View  func() (json.RawMessage, error)
}

// Proposal is a repository the assistant asks to save.
type Proposal = proposal

type proposal struct {
	Identity     repository.Identity
	ProviderName string
	Name         string
	Aliases      []string
	Purpose      string
	CloneURL     string
	TaskWorkflow string
	// SaveMode is SaveReference when only the address is saved and no provider checks it, else "".
	SaveMode string
	// AgentCheckURL points to evidence an Agent supplied.
	AgentCheckURL string
	// Durable is the approval as a restarted manager finishes it.
	Durable func(card proto.Interaction, replacement, denied, unanswered string) *approvalops.Durable
	// Save saves it and answers what was saved; ErrDuplicate when the same repository was saved meanwhile.
	Save func(ctx context.Context) (string, error)
}

// SaveReference is the save_mode of a repository whose address alone is saved.
const SaveReference = "reference"

// card is what the owner's card shows: the normalized proposal they are asked to save.
func (p proposal) card() json.RawMessage {
	cloneURL := p.CloneURL
	if repository.IsCustomProvider(p.Identity.Provider) {
		cloneURL = cmp.Or(cloneURL, p.Identity.CanonicalURL)
	}
	shown, _ := json.Marshal(struct {
		URL           string   `json:"url"`
		Provider      string   `json:"provider"`
		ProviderName  string   `json:"provider_name,omitempty"`
		Name          string   `json:"name"`
		Aliases       []string `json:"aliases"`
		Purpose       string   `json:"purpose"`
		CloneURL      string   `json:"clone_url,omitempty"`
		TaskWorkflow  string   `json:"task_workflow,omitempty"`
		SaveMode      string   `json:"save_mode,omitempty"`
		AgentCheckURL string   `json:"agent_check_url,omitempty"`
	}{p.Identity.CanonicalURL, p.Identity.Provider, p.ProviderName, p.Name, p.Aliases, p.Purpose, cloneURL, p.TaskWorkflow,
		p.SaveMode, p.AgentCheckURL})
	return shown
}

// ErrDuplicate matches CheckNew's and Save's error for a repository that is saved already.
var ErrDuplicate = errors.New("the repository is saved already")

// catalogTools are the repositories' tools in the order the assistant lists them. A tool's description and schema are
// in internal/prompts; the checks every call passes first are package assistant's.
var catalogTools = []struct {
	name   string
	answer func(m module, ctx context.Context, machine, self string, args json.RawMessage) (string, error)
}{
	{"repositories_list", module.list},
	{"repository_get", module.get},
	{addTool, module.add},
}

const addTool = "repository_add"

// ToolNames are the names of the repositories' tools, in the order the assistant lists them.
func ToolNames() []string {
	names := make([]string, 0, len(catalogTools))
	for _, t := range catalogTools {
		names = append(names, t.name)
	}
	return names
}

type module struct{ ports ports }

// NewModule is the kernel module that answers the repositories' tools.
func NewModule(p Ports) seam.Module { return module{ports: p} }

func (module) Name() seam.ModuleName { return seam.NewModuleName("repository-tools") }

func (m module) Register(k seam.Kernel) {
	for _, t := range catalogTools {
		k.Tool(seam.NewTool(t.name, func(ctx context.Context, args json.RawMessage) (string, error) {
			machine, self := platform.ToolCallerFromContext(ctx)
			return t.answer(m, ctx, machine, self, args)
		}))
	}
}

// Arguments reads a repository tool's arguments into out: one object without unknown or null fields.
func Arguments(raw []byte, out any) error {
	if len(raw) > 16<<10 {
		return errors.New("repository arguments exceed the limit")
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return errors.New("repository arguments must be an object")
	}
	for _, value := range fields {
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return errors.New("repository arguments must not be null")
		}
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(out); err != nil {
		return errors.New("invalid repository arguments")
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return errors.New("invalid repository arguments")
	}
	return nil
}

// list and get have no network dependency: the saved catalogue is their only source, regardless of the model, runtime,
// launcher or machine.
func (m module) get(ctx context.Context, _, _ string, raw json.RawMessage) (string, error) {
	var in struct {
		ID string `json:"id"`
	}
	if err := Arguments(raw, &in); err != nil {
		return "", err
	}
	if in.ID == "" || len(in.ID) > 80 {
		return "", errors.New("give a saved repository id")
	}
	_, saved, err := m.ports.Saved(ctx)
	if err != nil {
		return "", err
	}
	for _, e := range saved {
		if e.ID == in.ID {
			view, err := e.View()
			return string(view), err
		}
	}
	return "", errors.New("not_found")
}

type page struct {
	CatalogRevision int64             `json:"catalog_revision"`
	Repositories    []json.RawMessage `json:"repositories"`
	NextCursor      string            `json:"next_cursor,omitempty"`
}

type cursor struct {
	Revision int64  `json:"revision"`
	Query    string `json:"query"`
	After    string `json:"after"`
}

// start is where the page after the cursor begins in saved. A cursor holds for one revision and one search.
func (m module) start(text string, revision int64, query string, saved []Entry) (int, error) {
	if text == "" {
		return 0, nil
	}
	var at cursor
	decoded, err := base64.RawURLEncoding.DecodeString(text)
	if err != nil || Arguments(decoded, &at) != nil || at.Revision != revision || at.Query != query || at.After == "" {
		return 0, errors.New("invalid or stale repository cursor; restart without a cursor")
	}
	for i, e := range saved {
		if e.ID == at.After {
			return i + 1, nil
		}
	}
	return 0, errors.New("invalid repository cursor")
}

func (m module) list(ctx context.Context, _, _ string, raw json.RawMessage) (string, error) {
	var in struct {
		Query  string `json:"query"`
		Cursor string `json:"cursor"`
		Limit  *int   `json:"limit"`
	}
	if err := Arguments(raw, &in); err != nil {
		return "", err
	}
	if !repository.ValidMetadataText(in.Query, 200) || len(in.Cursor) > 1024 {
		return "", errors.New("repository search exceeds the limit")
	}
	limit := 20
	if in.Limit != nil {
		limit = *in.Limit
	}
	if limit < 1 || limit > 50 {
		return "", errors.New("limit must be between 1 and 50")
	}
	query := strings.ToLower(strings.TrimSpace(in.Query))
	revision, saved, err := m.ports.Saved(ctx)
	if err != nil {
		return "", err
	}
	start, err := m.start(in.Cursor, revision, query, saved)
	if err != nil {
		return "", err
	}
	out, last := page{CatalogRevision: revision, Repositories: []json.RawMessage{}}, ""
	for _, e := range saved[start:] {
		matches := query == ""
		for _, text := range e.Texts {
			matches = matches || strings.Contains(strings.ToLower(text), query)
		}
		if !matches {
			continue
		}
		if len(out.Repositories) == limit {
			next, _ := json.Marshal(cursor{revision, query, last})
			out.NextCursor = base64.RawURLEncoding.EncodeToString(next)
			break
		}
		view, err := e.View()
		if err != nil {
			return "", err
		}
		out.Repositories, last = append(out.Repositories, view), e.ID
	}
	text, err := json.Marshal(out)
	return string(text), err
}

// add asks the owner to save a repository. Everything before the card is proven to have changed nothing and says so;
// what fails after it keeps its own uncertainty.
func (m module) add(ctx context.Context, machine, self string, raw json.RawMessage) (string, error) {
	p, err := m.ports.Propose(ctx, raw)
	if err != nil {
		return "", notApplied(err)
	}
	if err := m.ports.CheckNew(ctx, p.Identity); err != nil {
		return "", notApplied(m.ports.Explain(ctx, err))
	}
	if machine == "" || self == "" {
		return "", notApplied(errors.New("a calling conversation is required"))
	}
	lang := m.ports.Lang(ctx)
	key := "assistant-repository_tools.add"
	if p.SaveMode == SaveReference {
		key = "assistant-repository_tools.add_reference"
	}
	summary := i18n.T(lang, key, i18n.Args{"name": p.Name, "url": p.Identity.CanonicalURL})
	if p.AgentCheckURL != "" {
		summary += "\n" + i18n.T(lang, "assistant-repository_tools.agent_check", i18n.Args{"url": p.AgentCheckURL})
	}
	now := time.Now().UTC()
	card := proto.Interaction{ID: m.ports.NewCardID(), MachineID: machine, SessionID: self,
		Kind: proto.IxPermission, ToolName: addTool, Summary: summary, ToolInput: p.card(), SessionTitle: "Persona",
		DecisionClass: proto.DecisionDirection, CreatedAt: now, ExpiresAt: now.Add(m.ports.CardWait())}
	replacement := machine + "\x00" + self + "\x00repository\x00" + p.Identity.Provider + "\x00" + p.Identity.CanonicalURL
	const denied = "The user declined the change: nothing changed."
	unanswered := prompts.RenderSettingUnanswered()
	outcome, err := m.ports.Confirm(ctx, card, approvalops.Operation{
		Replacement: replacement,
		Denied:      denied,
		Unanswered:  unanswered,
		Durable:     p.Durable(card, replacement, denied, unanswered),
		Apply: func(ctx context.Context, _ proto.Resolution) (string, error) {
			// A duplicate added while the owner read or discussed the card makes this proposal stale; saving the old
			// one is not an approval of it.
			saved, err := p.Save(ctx)
			if errors.Is(err, ErrDuplicate) {
				return "", approvalops.ErrStale
			}
			if err != nil {
				return "", m.ports.Explain(ctx, err)
			}
			return saved, nil
		},
	})
	return outcome.Text, err
}

// notApplied marks only failures proven to precede the card and its save.
func notApplied(err error) error {
	return fmt.Errorf("%w; nothing was applied (%w)", err, approvalops.ErrNotApplied)
}
