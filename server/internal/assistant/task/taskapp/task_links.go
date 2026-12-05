package taskapp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/links"
	"github.com/nwverse/persona/server/internal/assistant/task/links/linksadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
)

const maxTaskLinkBody = 64 << 10

const RepositoryLinkPrefix = "repo_link:"

var ErrLinkManaged = errors.New("the workflow that created this link owns it")

type LinkInputError struct{ error }

func (e LinkInputError) Unwrap() error { return e.error }

func InvalidLink(err error) error { return LinkInputError{err} }

// LinksHost supplies the existing repository link projection and edits.
type LinksHost interface {
	platform.Base
	TaskInboxChanged(context.Context, bool)
	RepositoryTaskLinks(context.Context, string) ([]assistantwire.TaskLinkRecord, error)
	AddRegisteredRepositoryTaskLink(context.Context, string, assistantwire.TaskLinkInput, string) (assistantwire.TaskLinkRecord, bool, error)
	EditRepositoryTaskLink(context.Context, string, string, *repository.LinkInput) (assistantwire.TaskLinkRecord, error)
}

// Links handles Task Link reads and generic owner writes.
type Links struct {
	host       LinksHost
	owner      func(http.ResponseWriter, *http.Request) (string, bool)
	writeError func(http.ResponseWriter, error)
}

func NewLinks(host LinksHost) Links { return Links{host: host} }

func (s Links) Register(handle func(string, http.HandlerFunc), owner func(http.ResponseWriter, *http.Request) (string, bool), writeError func(http.ResponseWriter, error)) {
	s.owner, s.writeError = owner, writeError
	handle(assistantwire.RouteTaskListLinks, s.getTaskLinks)
	handle(assistantwire.RouteTaskAddLink, s.writeTaskLink)
	handle(assistantwire.RouteTaskUpdateLink, s.writeTaskLink)
	handle(assistantwire.RouteTaskPatchLink, s.writeTaskLink)
	handle(assistantwire.RouteTaskRemoveLink, s.removeTaskLink)
}

// List combines repository and task context without hiding independently removable Inbox links.
func (s Links) List(ctx context.Context, id string) ([]assistantwire.TaskLinkRecord, error) {
	out := []assistantwire.TaskLinkRecord{}
	seen := map[string]bool{}
	add := func(link assistantwire.TaskLinkRecord) {
		if key := taskLinkURLKey(link.URL); key != "" && !ManagedLink(string(link.Kind), link.ExternalRef) {
			if seen[key] {
				return
			}
			seen[key] = true
		}
		out = append(out, link)
	}
	repo, err := s.host.RepositoryTaskLinks(ctx, id)
	if err != nil {
		return nil, err
	}
	for _, link := range repo {
		add(link)
	}
	if st, ok := TaskLinkStore(s.host.Store()); ok {
		rows, err := st.ListForTask(ctx, id, nil)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if opt.Fold(linksadapt.StateFromRaw(row.State), links.State.IsRejected, func() bool { return false }) {
				continue
			}
			add(LinkRecord(row))
		}
	}
	return out, nil
}

func TaskLinkStore(store platform.Store) (db.TaskLinkStore, bool) {
	if st, ok := store.(interface{ TaskLinks() db.TaskLinkStore }); ok {
		return st.TaskLinks(), true
	}
	return db.TaskLinkStore{}, false
}

func (s Links) getTaskLinks(w http.ResponseWriter, r *http.Request) {
	id, ok := s.owner(w, r)
	if !ok {
		return
	}
	links, err := s.List(r.Context(), id)
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, ErrInboxUnavailable)
		return
	}
	apierr.WriteJSON(w, assistantwire.TaskLinksReply{Links: links})
}

func (s Links) writeTaskLink(w http.ResponseWriter, r *http.Request) {
	id, ok := s.owner(w, r)
	if !ok {
		return
	}
	var in assistantwire.TaskLinkInput
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxTaskLinkBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		var limit *http.MaxBytesError
		status := http.StatusBadRequest
		if errors.As(err, &limit) {
			status = http.StatusRequestEntityTooLarge
		}
		apierr.Write(w, status, err)
		return
	}
	link, err := s.Save(r.Context(), id, in, r.Method == http.MethodPost)
	if err != nil {
		s.writeError(w, err)
		return
	}
	apierr.WriteJSON(w, assistantwire.TaskLinkReply{Link: link})
}

func (s Links) Save(ctx context.Context, id string, in assistantwire.TaskLinkInput, create bool) (assistantwire.TaskLinkRecord, error) {
	if !create && strings.HasPrefix(string(in.ID), RepositoryLinkPrefix) {
		edit := repository.LinkInput{Role: string(in.Role), Title: in.Label}
		return s.host.EditRepositoryTaskLink(ctx, id, string(in.ID), &edit)
	}
	attributes, err := LinkAttributes(in)
	if err != nil {
		return assistantwire.TaskLinkRecord{}, LinkInputError{err}
	}
	kind, ref := strings.TrimSpace(string(in.Kind)), strings.TrimSpace(in.ExternalRef)
	if create {
		if in.ID != "" {
			return assistantwire.TaskLinkRecord{}, LinkInputError{errors.New("kind and external_ref are required for a new link")}
		}
		if ManagedLink(kind, ref) {
			return assistantwire.TaskLinkRecord{}, ErrLinkManaged
		}
		if link, registered, err := s.host.AddRegisteredRepositoryTaskLink(ctx, id, in, attributes.Role.String()); registered || err != nil {
			return link, err
		}
		if kind == "" || ref == "" {
			return assistantwire.TaskLinkRecord{}, LinkInputError{errors.New("kind and external_ref are required for a new link")}
		}
	}
	st, ok := TaskLinkStore(s.host.Store())
	if !ok {
		return assistantwire.TaskLinkRecord{}, ErrInboxUnavailable
	}
	now := time.Now().UTC()
	var row db.TaskLinkRow
	if create {
		row, err = st.CreateLink(ctx, db.TaskLinkRow{
			ID: "link_" + randomTaskID(), TaskID: id, Kind: kind, ExternalRef: ref,
			TaskLinkAttributes: attributes, CreatedAt: now, UpdatedAt: now,
		})
	} else {
		current, lookupErr := taskLinkForWrite(ctx, st, id, string(in.ID))
		if lookupErr != nil {
			return assistantwire.TaskLinkRecord{}, lookupErr
		}
		if (in.Kind != "" && string(in.Kind) != current.Kind) || (in.ExternalRef != "" && in.ExternalRef != current.ExternalRef) {
			return assistantwire.TaskLinkRecord{}, LinkInputError{errors.New("a link's kind and external_ref cannot change")}
		}
		attributes.SourceExtension = current.SourceExtension
		row, err = st.UpdateLink(ctx, id, current.ID, attributes, now)
	}
	if err == nil {
		s.host.TaskInboxChanged(ctx, false)
	}
	return LinkRecord(row), err
}

func (s Links) removeTaskLink(w http.ResponseWriter, r *http.Request) {
	id, ok := s.owner(w, r)
	if !ok {
		return
	}
	if err := s.Delete(r.Context(), id, r.URL.Query().Get("id")); err != nil {
		s.writeError(w, err)
		return
	}
	apierr.WriteJSON(w, assistantwire.TaskWriteOK{OK: true})
}

func (s Links) Delete(ctx context.Context, taskID, linkID string) error {
	if strings.HasPrefix(linkID, RepositoryLinkPrefix) {
		_, err := s.host.EditRepositoryTaskLink(ctx, taskID, linkID, nil)
		return err
	}
	st, ok := TaskLinkStore(s.host.Store())
	if !ok {
		return ErrInboxUnavailable
	}
	row, err := taskLinkForWrite(ctx, st, taskID, linkID)
	if err != nil {
		return err
	}
	if err := st.DeleteLink(ctx, taskID, row.ID); err != nil {
		return err
	}
	s.host.TaskInboxChanged(ctx, false)
	return nil
}

func taskLinkForWrite(ctx context.Context, st db.TaskLinkStore, taskID, id string) (db.TaskLinkRow, error) {
	if strings.TrimSpace(id) == "" {
		return db.TaskLinkRow{}, LinkInputError{errors.New("link id is required")}
	}
	row, err := st.GetLink(ctx, id)
	switch {
	case err != nil:
		return db.TaskLinkRow{}, err
	case row.TaskID != taskID:
		return db.TaskLinkRow{}, pgx.ErrNoRows
	case ManagedLink(row.Kind, row.ExternalRef):
		return db.TaskLinkRow{}, ErrLinkManaged
	default:
		return row, nil
	}
}

// ParseTaskRepositoryURL accepts repository URLs copied from a browser. Validate the original
// address too if query, fragment, or trailing slash normalization changed it.
func ParseTaskRepositoryURL(raw string) (repository.Identity, repository.TaskLink, bool) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.RawPath != "" {
		return repository.Identity{}, repository.TaskLink{}, false
	}
	u.RawQuery, u.Fragment, u.RawFragment, u.ForceQuery = "", "", "", false
	u.Path = strings.TrimSuffix(u.Path, "/")
	canonicalInput := u.String()
	identity, link, err := repository.ParseTaskLink(canonicalInput)
	if err == nil && canonicalInput != raw {
		_, err = repository.Parse(raw, identity.Provider)
	}
	return identity, link, err == nil
}

func taskLinkURLKey(raw string) string {
	if _, link, ok := ParseTaskRepositoryURL(raw); ok {
		return link.CanonicalURL
	}
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	u.Host = strings.ToLower(u.Host)
	if port := u.Port(); u.Scheme == "https" && port == "443" || u.Scheme == "http" && port == "80" {
		u.Host = strings.TrimSuffix(u.Host, ":"+port)
	}
	if u.Path == "" {
		u.Path = "/"
	}
	return u.String()
}
